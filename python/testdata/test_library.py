"""Expanded library validation: multi-domain frame index + text/crop retrieval.

Reads video paths from gitignored local_paths.json; logs reference ids only.
Pipeline: seek-sample frames -> cache JPEGs in /tmp -> encode (per-res cache) -> query A/B.
Resource usage is sampled via pynvml (gpu util, decoder util, VRAM) per phase.
"""
import glob
import json
import os
import random
import re
import threading
import time

import av
from av.codec.hwaccel import HWAccel
import numpy as np
import pynvml
from PIL import Image
from sentence_transformers import SentenceTransformer

MODEL_ID = "tencent/WeMM-Embedding-2B"
SAMPLE_EVERY_SEC = 15.0
MAX_FRAMES_PER_VIDEO = 80
TRUNCATE_DIM = 256
CACHE_DIR = "/tmp/upseek_frames"
MASTER_SIDE = 1280          # JPEG cache master size (decode once)
ENCODE_SIDES = [512, 1280]  # resolution A/B for embedding quality vs cost

pynvml.nvmlInit()
GPU = pynvml.nvmlDeviceGetHandleByIndex(0)


class GpuMon(threading.Thread):
    def __init__(self, interval=0.2):
        super().__init__(daemon=True)
        self.interval = interval
        self.samples = []
        self._done = threading.Event()

    def run(self):
        while not self._done.is_set():
            u = pynvml.nvmlDeviceGetUtilizationRates(GPU)
            mem = pynvml.nvmlDeviceGetMemoryInfo(GPU).used // 2**20
            dec = None
            try:
                d = pynvml.nvmlDeviceGetDecoderUtilization(GPU)
                dec = d[0] if isinstance(d, (tuple, list)) else d
            except Exception:
                pass
            self.samples.append((u.gpu, mem, dec))
            time.sleep(self.interval)

    def stop(self):
        self._done.set()
        self.join()

    def report(self):
        if not self.samples:
            return "gpu=n/a"
        g = np.mean([s[0] for s in self.samples])
        mem = max(s[1] for s in self.samples)
        decs = [s[2] for s in self.samples if s[2]]
        d = f" dec~{np.mean(decs):.0f}%" if decs else ""
        return f"gpu~{g:.0f}%{d} vram_peak={mem}MiB"


def resolve_path(p):
    if os.path.isfile(p):
        return p
    hits = sorted(glob.glob(os.path.join(p, "*.mp4")))
    return hits[0] if hits else None


def video_duration(path):
    c = av.open(path, hwaccel=HWAccel("cuda", allow_software_fallback=True))
    s = c.streams.video[0]
    d = float(s.duration * s.time_base) if s.duration is not None else (c.duration or 0) / 1_000_000
    c.close()
    return d


def downscale(img, side):
    if max(img.size) <= side:
        return img
    r = side / max(img.size)
    return img.resize((round(img.width * r), round(img.height * r)))


def cached_frames(vid):
    """Load cached JPEGs -> [(img, pts)] sorted by pts."""
    out = []
    for f in sorted(glob.glob(os.path.join(CACHE_DIR, vid, "*.jpg"))):
        m = re.match(r"(\d+)_(\d+\.\d+)\.jpg", os.path.basename(f))
        if m:
            out.append((Image.open(f).convert("RGB"), float(m.group(2))))
    return sorted(out, key=lambda x: x[1])


def sample_frames(vid, path):
    """Seek-sample; write downscaled JPEGs to /tmp cache. Returns [(img, pts)]."""
    dur = video_duration(path)
    targets = [t for t in np.arange(0.0, dur, SAMPLE_EVERY_SEC)][:MAX_FRAMES_PER_VIDEO]
    out = []
    have = {int(m.group(1)) for f in glob.glob(os.path.join(CACHE_DIR, vid, "*.jpg"))
            if (m := re.match(r"(\d+)_", os.path.basename(f)))}
    c = av.open(path, hwaccel=HWAccel("cuda", allow_software_fallback=True))
    s = c.streams.video[0]
    os.makedirs(os.path.join(CACHE_DIR, vid), exist_ok=True)
    for k, ts in enumerate(targets):
        if k in have:
            continue
        c.seek(int(ts / s.time_base), stream=s)
        for fr in c.decode(s):
            pts = float(fr.pts * fr.time_base) if fr.pts is not None else (fr.time or 0.0)
            if pts >= ts - 0.05:
                img = downscale(fr.to_image(), MASTER_SIDE)
                img.save(os.path.join(CACHE_DIR, vid, f"{k:03d}_{pts:.3f}.jpg"), quality=90)
                out.append((img, pts))
                break
    c.close()
    return out


def load_or_encode(model, frames, meta, res, tag):
    """Per-resolution embedding cache."""
    key = os.path.join(CACHE_DIR, f"emb_r{res}_d{TRUNCATE_DIM}")
    meta_file = key + "_meta.json"
    if os.path.exists(key + ".npy") and os.path.exists(meta_file):
        saved = json.load(open(meta_file))
        if saved == [list(m) for m in meta]:
            print(f"  [{tag}] emb cache hit r{res}", flush=True)
            return np.load(key + ".npy")
    mon = GpuMon(); mon.start()
    t0 = time.time()
    imgs = [downscale(f, res) for f in frames]
    emb = model.encode_document([{"image": f} for f in imgs],
                                truncate_dim=TRUNCATE_DIM, normalize_embeddings=True,
                                batch_size=max(2, int(16 * 512 / res)),  # measured saturation: 16 @ r512
                                convert_to_numpy=True)
    mon.stop()
    et = time.time() - t0
    print(f"  [{tag}] r{res}: {len(imgs)} in {et:.1f}s ({et/len(imgs)*1000:.0f} ms/frame) {mon.report()}", flush=True)
    np.save(key + ".npy", emb)
    json.dump([list(m) for m in meta], open(meta_file, "w"))
    return emb


def encode_q(model, q, res):
    t0 = time.time()
    e = model.encode_query(q, truncate_dim=TRUNCATE_DIM, normalize_embeddings=True,
                           convert_to_numpy=True)
    return e, (time.time() - t0) * 1000


def topk(emb, meta, qe, k=4):
    sims = emb @ np.asarray(qe)
    return [(meta[i], float(sims[i])) for i in np.argsort(-sims)[:k]], sims


def rank_of(emb, qe, idx):
    sims = emb @ np.asarray(qe)
    order = np.argsort(-sims)
    return int(np.where(order == idx)[0][0]) + 1, order, sims


TEXT_QUERIES = [
    "终端里输入 Redis 命令",
    "动漫角色舞蹈",
    "游戏场景",
    "街头实拍画面",
    "人物访谈对话",
    "PPT 或文字幻灯片",
]
# Task-matched instructions, measured best on this corpus (see docs/plans/EXPERIMENTS_VISUAL.md).
TEXT_INSTR = "Retrieve the video frame matching this description: "
CROP_INSTR = "Find the video frame that contains this cropped region."


def main():
    videos = json.load(open("testdata/local_paths.json"))["videos"]

    # ---- phase 1: sample -> /tmp jpeg cache ----
    print("== phase 1: sampling (jpeg cache in /tmp) ==", flush=True)
    mon = GpuMon(); mon.start()
    frames, meta = [], []
    for v in videos:
        path = resolve_path(v["path"])
        if not path:
            print(f"{v['id']}: no file at configured path", flush=True)
            continue
        t0, c0 = time.time(), time.process_time()
        n_before = len(frames)
        try:
            got = sample_frames(v["id"], path)
        except Exception as e:
            print(f"{v['id']}: DECODE FAIL {str(e)[:80]}", flush=True)
            continue
        allf = cached_frames(v["id"])
        frames.extend(img for img, _ in allf)
        meta.extend((v["id"], t) for _, t in allf)
        print(f"{v['id']}: {len(allf)} frames ({len(got)} new) wall={time.time()-t0:.1f}s cpu={time.process_time()-c0:.1f}s", flush=True)
    mon.stop()
    print(f"total index: {len(frames)} frames | {mon.report()}", flush=True)

    model = SentenceTransformer(MODEL_ID, trust_remote_code=True, device="cuda")

    # ---- phase 2: encode A/B across resolutions ----
    print("\n== phase 2: encode ==", flush=True)
    embs = {r: load_or_encode(model, frames, meta, r, "doc") for r in ENCODE_SIDES}

    # ---- phase 3: text queries, no-prompt vs instruction, per res ----
    print("\n== phase 3: text queries ==")
    for r in ENCODE_SIDES:
        emb = embs[r]
        for label, instr in [("noprompt", None), ("instr", TEXT_INSTR)]:
            for q in TEXT_QUERIES:
                qq = q if instr is None else {"text": f"{instr}{q}"}
                qe, qt = encode_q(model, qq, r)
                tops, _ = topk(emb, meta, qe)
                vids = ",".join(f"{v}@{int(t)}" for (v, t), s in tops[:3])
                print(f"  r{r} {label}: {q[:14]:<16} -> {vids} ({qt:.0f}ms)")

    # ---- phase 4: crop grid, no-prompt vs instruction ----
    print("\n== phase 4: crop grid ==")
    random.seed(7)
    picks = sorted(random.sample(range(len(frames)), min(12, len(frames))))
    for r in ENCODE_SIDES:
        emb = embs[r]
        for label, instr in [("noprompt", None), ("instr", CROP_INSTR)]:
            ranks = []
            for i in picks:
                vid, sec = meta[i]
                w, h = frames[i].size
                crop = frames[i].crop((int(w*0.05), int(h*0.05), int(w*0.55), int(h*0.55)))
                q = {"image": downscale(crop, r)}
                if instr:
                    q["text"] = instr
                ce, _ = encode_q(model, q, r)
                rank, order, sims = rank_of(emb, ce, i)
                ranks.append(rank)
                tops = [(meta[j][0], int(meta[j][1]), round(float(sims[j]), 3)) for j in order[:3]]
                print(f"  r{r} {label}: {vid}@{int(sec)}s rank={rank:<3} top3={tops}")
            print(f"  r{r} {label}: top1={sum(x==1 for x in ranks)}/{len(ranks)} top5={sum(x<=5 for x in ranks)}/{len(ranks)}")


if __name__ == "__main__":
    main()
