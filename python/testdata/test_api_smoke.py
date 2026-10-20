"""Smoke test for the two stateless inference services.

Assumes both are already running:
  uv run python -m upseek_inference.serve asr    --port 8101
  uv run python -m upseek_inference.serve visual --port 8102

Checks (real local media via testdata/local_paths.json):
  1. POST /v1/asr/transcriptions  on talk_show (.m4a) -> segments contract,
     monotonicity, hotword variant on anime_pv.
  2. POST /v1/embeddings            on PyAV-extracted frames -> unit-norm 256-d
     vectors, crop-query top-1 self-retrieval, text-only item, base64 format.
"""
import base64
import glob
import io
import json
import sys
import time
import urllib.request

import av
import numpy as np
from PIL import Image

ASR_URL = "http://127.0.0.1:8101"
VIS_URL = "http://127.0.0.1:8102"
RES = 512
DOC = "Describe the visual content of this video frame."
CROP_Q = "Find the video frame that contains this cropped region."


def post(url, payload, timeout=600):
    req = urllib.request.Request(
        url, data=json.dumps(payload).encode(),
        headers={"Content-Type": "application/json"}, method="POST",
    )
    with urllib.request.urlopen(req, timeout=timeout) as r:
        return json.loads(r.read())


def get(url):
    with urllib.request.urlopen(url, timeout=10) as r:
        return json.loads(r.read())


def resolve_media(vid, exts):
    cfg = json.load(open("testdata/local_paths.json"))["videos"]
    p = next(v["path"] for v in cfg if v["id"] == vid)
    for ext in exts:
        hits = sorted(glob.glob(p + "/" + ext))
        if hits:
            return hits[0]
    return p


def grab_frames(path, targets, res=RES):
    """Decode once, keep the frame nearest each target pts (Go-side
    EXTRACT_FRAMES stand-in), resize to <=res height, return (pts, PIL)."""
    c = av.open(path)
    s = c.streams.video[0]
    scale = min(1.0, res / s.height)
    tw, th = round(s.width * scale), round(s.height * scale)
    out, want = {}, sorted(targets)
    wi = 0
    for fr in c.decode(s):
        pts = float(fr.pts * fr.time_base) if fr.pts is not None else 0.0
        while wi < len(want) and pts >= want[wi]:
            out[want[wi]] = (pts, fr.reformat(width=tw, height=th, format="rgb24").to_image())
            wi += 1
        if wi >= len(want):
            break
    c.close()
    return [out[t] for t in targets if t in out]


def data_uri(img: Image.Image) -> str:
    buf = io.BytesIO()
    img.save(buf, format="JPEG", quality=90)
    return "data:image/jpeg;base64," + base64.b64encode(buf.getvalue()).decode()


def main():
    for name, url in (("asr", ASR_URL), ("visual", VIS_URL)):
        t0 = time.time()
        while True:
            try:
                r = get(url + "/readyz")
                if r.get("ready"):
                    print(f"[readyz] {name}: model={r['model']} load={r['load']}", flush=True)
                    break
            except Exception:
                pass
            if time.time() - t0 > 180:
                sys.exit(f"{name} not ready after 180s")
            time.sleep(2)

    # ---------- 1. ASR ----------
    m4a = resolve_media("talk_show", ["*.m4a"])
    r = post(ASR_URL + "/v1/asr/transcriptions", {"audio_url": "file://" + m4a})
    segs = r["segments"]
    st = r["stats"]
    mono = all(segs[i]["start_ms"] <= segs[i + 1]["start_ms"] for i in range(len(segs) - 1))
    print(f"\n[asr] talk_show: segments={len(segs)} speakers={st['speakers']} monotonic={mono} "
          f"wall={st['wall_s']}s rtf={st['rtf']} e2e={st['e2e_tok_s']}tok/s vram_peak={st['vram_peak_mib']}MiB")
    for s in segs[:5]:
        print(f"    [{s['start_ms']:>6} -> {s['end_ms']:>6}] [{s['spk']}] {s['text']}")
    assert len(segs) >= 30 and mono and segs[0]["spk"] == "S01", "asr contract check failed"
    assert set(segs[0]) == {"start_ms", "end_ms", "spk", "text"}, "segment field mismatch"

    r = post(ASR_URL + "/v1/asr/transcriptions", {
        "audio_url": "file://" + resolve_media("anime_pv", ["*.m4a"]),
        "hotwords": ["碧蓝航线", "绊爱", "Kizuna AI"],
    })
    hw_hit = any("Kizuna AI" in s["text"] for s in r["segments"])
    print(f"[asr] anime_pv+hotwords: segments={len(r['segments'])} 'Kizuna AI' in transcript={hw_hit} "
          f"wall={r['stats']['wall_s']}s")
    assert hw_hit, "hotword 'Kizuna AI' not reflected"

    # ---------- 2. Visual embeddings ----------
    # Mixed-corpus batch (terminal / anime / talk_show) matching the validated
    # experiment corpus; crop-query checks use DISTINCTIVE frames (same-scene
    # talk-show frames are an inherently ambiguous rank-1 case - see EXPERIMENTS_VISUAL).
    mp4_ts = resolve_media("terminal_string", ["*.mp4"])
    mp4_an = resolve_media("anime_pv", ["*.mp4"])
    mp4_tk = resolve_media("talk_show", ["*.mp4"])
    frames = grab_frames(mp4_ts, [10, 60]) + grab_frames(mp4_an, [20, 50]) + grab_frames(mp4_tk, [60])
    print(f"\n[visual] extracted {len(frames)} frames sizes={[img.size for _, img in frames]}")

    payload = {
        "input": [{"image": data_uri(img), "text": DOC} for _, img in frames],
        "dimensions": 256,
    }
    r = post(VIS_URL + "/v1/embeddings", payload)
    vecs = np.array([d["embedding"] for d in r["data"]], dtype=np.float32)
    norms = np.linalg.norm(vecs, axis=1)
    print(f"[visual] batch: n={len(vecs)} dim={vecs.shape[1]} norms={norms.min():.4f}~{norms.max():.4f} "
          f"wall={r['stats']['wall_ms']}ms ({r['stats']['ms_per_item']}ms/item)")
    assert vecs.shape == (len(frames), 256) and norms.min() > 0.99, "embedding contract failed"

    # crop-query self-retrieval on the two distinctive frames, expect top-1
    for src_i, tag in ((2, "anime@50s"), (0, "terminal@10s")):
        w, h = frames[src_i][1].size
        crop = frames[src_i][1].crop((int(w * 0.05), int(h * 0.05), int(w * 0.55), int(h * 0.55)))
        rq = post(VIS_URL + "/v1/embeddings", {
            "input": [{"image": data_uri(crop), "text": CROP_Q}], "dimensions": 256,
        })
        qe = np.array(rq["data"][0]["embedding"], dtype=np.float32)
        sims = vecs @ qe
        top = int(np.argmax(sims))
        print(f"[visual] {tag} crop vs {len(vecs)} frames: top1=frame[{top}] sim={sims[top]:.4f} "
              f"| sims={np.round(sims, 3)}")
        assert top == src_i, f"crop query top-1 miss (got frame[{top}], want {src_i})"

    # text-only item + base64 encoding_format + 512 dim
    rt = post(VIS_URL + "/v1/embeddings", {
        "input": [{"text": "a doctor consulting a patient in a clinic"}],
        "dimensions": 512, "encoding_format": "base64",
    })
    tv = np.frombuffer(base64.b64decode(rt["data"][0]["embedding"]), dtype=np.float32)
    print(f"[visual] text-only 512d base64: dim={tv.shape[0]} norm={np.linalg.norm(tv):.4f}")
    assert tv.shape == (512,) and abs(np.linalg.norm(tv) - 1) < 0.01

    print("\nALL SMOKE TESTS PASSED")


if __name__ == "__main__":
    main()
