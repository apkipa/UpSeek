"""For failing crops: are top hits temporal neighbors (harmless) or far misses?"""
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

CROPS = [
    (0, 120, (0.00, 0.08, 0.62, 0.80)),
    (0, 120, (0.05, 0.15, 0.55, 0.55)),
    (1, 180, (0.00, 0.15, 0.50, 0.68)),
    (1, 180, (0.00, 0.55, 0.50, 0.85)),
    (0, 0,   (0.60, 0.00, 1.00, 0.35)),
]

for vi, sec, box in CROPS:
    src_idx = meta.index((vi, float(sec)))
    w, h = frames[src_idx].size
    crop = frames[src_idx].crop((int(box[0]*w), int(box[1]*h), int(box[2]*w), int(box[3]*h)))
    ce = model.encode_query({"image": crop}, truncate_dim=256,
                            normalize_embeddings=True, convert_to_numpy=True)
    sims = doc_emb @ np.asarray(ce)
    print(f"\ncrop p{'05' if vi==0 else '11'}@{sec}s {box}")
    for i in np.argsort(-sims)[:6]:
        (v, s), sim = meta[i], float(sims[i])
        dist = abs(s - sec) if v == vi else None
        print(f"   p{'05' if v==0 else '11'} @ {s:6.0f}s  sim={sim:.4f}"
              + (f"  (same-video, {dist:.0f}s away)" if v == vi else "  (OTHER VIDEO)")
              + (" <== SOURCE" if i == src_idx else ""))
