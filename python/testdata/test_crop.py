"""Crop-query A/B: does a task instruction help cropped-image->frame retrieval?"""
import numpy as np
import torch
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

# crop the text-rich left/upper region of p05@250s (the redis-cli command area)
src_idx = meta.index((0, 250.0))
src = frames[src_idx]
w, h = src.size
crop = src.crop((0, 0, int(w * 0.75), int(h * 0.75)))
crop.save("testdata/_crop2.png")


def topk(qe, k=5):
    sims = doc_emb @ np.asarray(qe)
    return [(meta[i], float(sims[i])) for i in np.argsort(-sims)[:k]]


for label, q in [
    ("no-prompt dict", {"image": crop}),
    ("MMEB-style i2i inst", {"image": crop, "text": "Find a day-to-day image that looks similar to the provided image."}),
    ("crop-region inst", {"image": crop, "text": "Given a cropped image region, retrieve the original image containing this region."}),
    ("earlier custom inst", {"image": crop, "text": "Retrieve the original video frame that contains this cropped image region."}),
]:
    ce = model.encode_query(q, truncate_dim=256, normalize_embeddings=True, convert_to_numpy=True)
    print(f"\n[{label}]")
    for (vi, sec), s in topk(ce):
        mark = " <== SOURCE(p05@250s)" if (vi, sec) == meta[src_idx] else ""
        print(f"   p{'05' if vi==0 else '11'} @ {sec:6.0f}s  sim={s:.4f}{mark}")
