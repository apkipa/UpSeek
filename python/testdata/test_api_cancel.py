"""Cancellation regression: dead clients must not keep burning GPU.

Mechanism under test (common.py): each request carries a threading.Event;
disconnect_watcher sets it on http.disconnect; engines check it while waiting
on the lock, at phase boundaries, and at decode/sub-batch checkpoints, raising
InferenceCancelled. Network fetch runs through httpx (with_cancel) so the
in-flight socket read itself is aborted.

Cases:
  A) queued-cancel  — B aborted while waiting on the engine lock must NOT
     consume a full inference cycle after A finishes;
  B) mid-decode cancel — A aborted in-flight frees the lock at the next
     checkpoint, so the following request does not wait out A's remainder;
  C) same queued-cancel shape against /v1/embeddings (visual engine);
  D) fetch-phase abort — client dies while the service is pulling audio_url
     over http(s): the httpx task must be cancelled mid-read (observed as the
     media server hitting BrokenPipe long before EOF).

Timed requests go through a persistent keep-alive connection: sporadic
localhost connect stalls (observed ~1.3s on WSL2) would otherwise poison
wall-clock assertions.

Run:  uv run python testdata/test_api_cancel.py
Prereq: asr :8101 and visual :8102 services up, testdata/local_paths.json.
"""
import http.client
import http.server
import io
import base64
import json
import sys
import threading
import time

import av

ASR_PATH = "/v1/asr/transcriptions"
VIS_PATH = "/v1/embeddings"


class Client:
    """Persistent keep-alive client: connect once, reuse — wall timings are
    not polluted by per-request connect latency."""

    def __init__(self, port):
        self.port = port
        self.c = http.client.HTTPConnection("127.0.0.1", port)

    def post(self, path, payload):
        body = json.dumps(payload)
        for attempt in range(2):
            try:
                self.c.request("POST", path, body=body,
                               headers={"Content-Type": "application/json"})
                return json.loads(self.c.getresponse().read())
            except (http.client.HTTPException, OSError):
                if attempt:
                    raise
                # uvicorn closes idle keep-alive conns (~5s); reconnect once
                self.c = http.client.HTTPConnection("127.0.0.1", self.port)

    def timed(self, path, payload):
        t0 = time.time()
        r = self.post(path, payload)
        return time.time() - t0, r


def fire_and_forget(port, path, payload):
    """Send a request then close the socket — server sees http.disconnect."""
    conn = http.client.HTTPConnection("127.0.0.1", port)
    conn.request("POST", path, body=json.dumps(payload),
                 headers={"Content-Type": "application/json"})
    return conn


def main():
    cfg = {v["id"]: v["path"] for v in json.load(open("testdata/local_paths.json"))["videos"]}
    import glob
    m4a = sorted(glob.glob(cfg["talk_show"] + "/*.m4a"))[0]   # .mp4 is video-only
    mp4 = sorted(glob.glob(cfg["talk_show"] + "/*.mp4"))[0]
    asr_payload = {"audio_url": m4a, "max_new_tokens": 32768}
    asr = Client(8101)
    vis = Client(8102)

    base, _ = asr.timed(ASR_PATH, asr_payload)
    print(f"[asr] baseline single-request wall: {base:.2f}s")

    # --- A) queued-cancel: B dies while waiting on the lock -------------------
    res_a = {}
    t_a = threading.Thread(
        target=lambda: res_a.setdefault("r", asr.post(ASR_PATH, asr_payload)))
    t0 = time.time()
    t_a.start()
    time.sleep(0.5)                      # A is fetching/decoding -> will hold lock
    conn_b = fire_and_forget(8101, ASR_PATH, asr_payload)
    time.sleep(1.0)                      # B finished its own decode, now waits on lock
    conn_b.close()                       # client goes away mid-queue
    t_a.join()
    a_wall = time.time() - t0
    assert res_a["r"]["segments"], "A should still complete normally"
    c_wall, _ = asr.timed(ASR_PATH, asr_payload)
    print(f"[asr] A wall={a_wall:.2f}s | C wall={c_wall:.2f}s (baseline {base:.2f}s)")
    assert c_wall < base + 1.0, \
        f"C waited for a phantom B cycle: {c_wall:.2f}s vs baseline {base:.2f}s"

    # --- B) mid-decode cancel: A dies in-flight --------------------------------
    # vrchat_live is 1746s; max_sec=400 keeps prompt < MAX_SEQ while giving a
    # ~6s decode window — abort lands mid-flight even under connect jitter.
    vr = sorted(glob.glob(cfg["vrchat_live"] + "/*.m4a"))[0]
    long_payload = {"audio_url": vr, "max_new_tokens": 32768, "max_sec": 400}
    conn_a = fire_and_forget(8101, ASR_PATH, long_payload)
    time.sleep(3.0)                      # A: fetch+decode done, deep in GPU decode
    conn_a.close()
    b_wall, _ = asr.timed(ASR_PATH, asr_payload)
    print(f"[asr] post-abort B wall={b_wall:.2f}s (baseline {base:.2f}s)")
    assert b_wall < base + 1.0, \
        f"B waited out aborted A's remainder: {b_wall:.2f}s"

    # --- C) visual queued-cancel ----------------------------------------------
    container = av.open(mp4)
    stream = container.streams.video[0]
    img = None
    for fr in container.decode(stream):
        if float(fr.pts * fr.time_base or 0) >= 30.0:
            img = fr.reformat(format="rgb24").to_image()
            break
    container.close()
    buf = io.BytesIO()
    img.save(buf, "JPEG", quality=90)
    uri = "data:image/jpeg;base64," + base64.b64encode(buf.getvalue()).decode()
    vis_a = {"input": [{"image": uri, "text": "Describe the visual content of this video frame."}] * 64}
    vis_c = {"input": [{"image": uri, "text": "x"}]}

    res_va = {}
    t_va = threading.Thread(
        target=lambda: res_va.setdefault("r", vis.post(VIS_PATH, vis_a)))
    t_va.start()
    time.sleep(0.25)                     # A holds the engine lock (4 sub-batches)
    conn_vb = fire_and_forget(8102, VIS_PATH, vis_a)
    time.sleep(0.3)
    conn_vb.close()
    t_va.join()
    assert len(res_va["r"]["data"]) == 64
    vc_wall, _ = vis.timed(VIS_PATH, vis_c)
    print(f"[visual] post-abort C wall={vc_wall:.2f}s")
    assert vc_wall < 2.0, f"visual C waited for aborted B: {vc_wall:.2f}s"

    # --- D) fetch-phase abort: trickling media server -------------------------
    data = open(m4a, "rb").read()
    sent = [0]

    class Trickle(http.server.BaseHTTPRequestHandler):
        def do_GET(self):
            self.send_response(200)
            self.send_header("Content-Length", str(len(data)))
            self.end_headers()
            for i in range(0, len(data), 16384):
                try:
                    self.wfile.write(data[i:i + 16384])
                    self.wfile.flush()
                    sent[0] = i + 16384
                except (BrokenPipeError, ConnectionResetError):
                    return
                time.sleep(0.05)  # ~320 KB/s: fetch takes seconds

        def log_message(self, *a):
            pass

    srv = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Trickle)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    port = srv.server_address[1]

    conn_f = fire_and_forget(
        8101, ASR_PATH,
        {"audio_url": f"http://127.0.0.1:{port}/a.m4a", "max_new_tokens": 32768})
    time.sleep(1.0)                     # service is mid-fetch on the slow server
    conn_f.close()
    time.sleep(1.5)                     # watcher (≤0.1s) + with_cancel (≤0.05s) -> abort
    frac = sent[0] / len(data)
    print(f"[asr] fetch-abort: media server sent {sent[0]/1e6:.2f}/{len(data)/1e6:.2f} MB ({frac:.0%})")
    srv.shutdown()
    assert frac < 0.6, \
        f"fetch was not aborted mid-read: server sent {frac:.0%} of payload"
    d_wall, _ = asr.timed(ASR_PATH, asr_payload)
    print(f"[asr] post-fetch-abort request wall={d_wall:.2f}s (baseline {base:.2f}s)")
    assert d_wall < base + 1.0

    print("\nALL CANCELLATION TESTS PASSED")


if __name__ == "__main__":
    sys.exit(main())
