"""Expanded crop->frame A/B: 5 source frames x 2 crops x 3 query variants."""
import numpy as np
from PIL import Image
from sentence_transformers import SentenceTransformer
import decord

MODEL_ID = "tencent/WeMM-Embedding-2B"
VIDEOS = ["testdata/redis_p05.mp4", "testdata/redis_p11.mp4"]
SAMPLE_EVERY_SEC = 10.0

frames, meta = [], []
for vi, path in enumerate(VIDEOS):
    vr = decord.VideoReader(path)
    fps = vr.get_avg_fps()
    for fi in range(0, len(vr), int(SAMPLE_EVERY_SEC * fps)):
        frames.append(Image.fromarray(vr[fi].asnumpy()))
        meta.append((vi, float(vr.get_frame_timestamp(fi)[0])))

model = SentenceTransformer(MODEL_ID, trust_remote_code=True, device="cuda")
doc_emb = model.encode_document([{"image": f} for f in frames],
                                truncate_dim=256, normalize_embeddings=True,
                                batch_size=8, convert_to_numpy=True)

# (video_idx, sec, crop_box_fractions) — fractions of (w,h): left,top,right,bottom
CROPS = [
    (0, 250, (0.00, 0.00, 0.75, 0.75)),   # terminal cmd block (orig test)
    (0, 250, (0.00, 0.00, 0.45, 0.50)),   # smaller text block
    (0, 120, (0.00, 0.08, 0.62, 0.80)),   # light terminal SET/GET area
    (0, 120, (0.05, 0.15, 0.55, 0.55)),   # smaller: SET name/GET name lines
    (1, 60,  (0.00, 0.00, 0.55, 0.55)),   # XADD command lines
    (1, 60,  (0.00, 0.30, 0.45, 0.62)),   # XLEN part only
    (1, 180, (0.00, 0.15, 0.50, 0.68)),   # XREAD output block
    (1, 180, (0.00, 0.55, 0.50, 0.85)),   # lower XREAD + subtitle area
    (0, 0,   (0.30, 0.30, 0.70, 0.70)),   # title card center (low content)
    (0, 0,   (0.60, 0.00, 1.00, 0.35)),   # title card top-right logos
]

VARIANTS = [
    ("no-prompt", lambda c: {"image": c}),
    ("mmeb-i2i",  lambda c: {"image": c, "text": "Find a day-to-day image that looks similar to the provided image."}),
    ("crop-inst", lambda c: {"image": c, "text": "Given a cropped image region, retrieve the original image containing this region."}),
]

sims_doc = doc_emb
print(f"{'crop':>16} | {'variant':>10} | rank | src_sim | margin(vs best non-src)")
print("-" * 72)
agg = {}
for vi, sec, box in CROPS:
    src_idx = meta.index((vi, float(sec)))
    src = frames[src_idx]
    w, h = src.size
    crop = src.crop((int(box[0]*w), int(box[1]*h), int(box[2]*w), int(box[3]*h)))
    for vname, mk in VARIANTS:
        ce = model.encode_query(mk(crop), truncate_dim=256,
                                normalize_embeddings=True, convert_to_numpy=True)
        sims = sims_doc @ np.asarray(ce)
        order = np.argsort(-sims)
        rank = int(np.where(order == src_idx)[0][0]) + 1
        src_sim = float(sims[src_idx])
        best_other = max(float(sims[i]) for i in order if i != src_idx)
        margin = src_sim - best_other
        tag = f"p{'05' if vi==0 else '11'}@{sec}s{box}"
        print(f"{tag[:16]:>16} | {vname:>10} | {rank:>4} | {src_sim:.4f} | {margin:+.4f}")
        agg.setdefault(vname, []).append((rank, src_sim, margin))
print("-" * 72)
for vname, rs in agg.items():
    ranks = [r[0] for r in rs]
    ms = [r[2] for r in rs]
    print(f"{vname:>10}: top1={sum(1 for r in ranks if r==1)}/{len(ranks)}  "
          f"avg_margin={np.mean(ms):+.4f}  min_margin={min(ms):+.4f}")
