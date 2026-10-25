"""WeMM-Embedding-2B smoke test: text->frame & cropped-image->frame retrieval.

Simulates UpSeek's core visual search path on two real Bilibili tutorial
segments (p05 String, p11 Stream): sample frames, build a small index,
run text queries and a crop-query, report top-k hits + latency.
"""
import time

import numpy as np
import torch
from PIL import Image
from sentence_transformers import SentenceTransformer
import decord

MODEL_ID = "tencent/WeMM-Embedding-2B"
VIDEOS = ["testdata/redis_p05.mp4", "testdata/redis_p11.mp4"]
SAMPLE_EVERY_SEC = 10.0
TRUNCATE_DIM = 256

print(f"torch {torch.__version__}, cuda: {torch.cuda.is_available()}", flush=True)

# --- 1. sample frames ---
frames, meta = [], []
for vi, path in enumerate(VIDEOS):
    vr = decord.VideoReader(path)
    fps = vr.get_avg_fps()
    step = int(SAMPLE_EVERY_SEC * fps)
    for fi in range(0, len(vr), step):
        img = Image.fromarray(vr[fi].asnumpy())
        frames.append(img)
        meta.append((vi, float(vr.get_frame_timestamp(fi)[0])))
    print(f"{path}: sampled {sum(1 for m in meta if m[0] == vi)} frames", flush=True)

# --- 2. load model ---
t0 = time.time()
model = SentenceTransformer(MODEL_ID, trust_remote_code=True, device="cuda")
print(f"model loaded in {time.time()-t0:.1f}s; prompts={getattr(model, 'prompts', None)}", flush=True)

# --- 3. encode frames (documents) ---
t0 = time.time()
doc_emb = model.encode_document(
    [{"image": f} for f in frames],
    truncate_dim=TRUNCATE_DIM,
    normalize_embeddings=True,
    batch_size=8,
    convert_to_numpy=True,
    show_progress_bar=True,
)
enc_time = time.time() - t0
print(f"encoded {len(frames)} frames in {enc_time:.1f}s ({enc_time/len(frames)*1000:.0f} ms/frame), shape {doc_emb.shape}", flush=True)


def topk(query_emb, k=3):
    sims = doc_emb @ np.asarray(query_emb)
    idx = np.argsort(-sims)[:k]
    return [(meta[i], float(sims[i])) for i in idx]


# --- 4. text -> frame queries ---
queries = [
    "Redis 字符串 SET 命令的用法",
    "Redis Stream 消息队列",
    "终端命令行演示",
    "PPT 幻灯片讲解数据结构",
]
for q in queries:
    t0 = time.time()
    qe = model.encode_query(q, truncate_dim=TRUNCATE_DIM, normalize_embeddings=True, convert_to_numpy=True)
    qt = (time.time() - t0) * 1000
    hits = topk(qe)
    print(f"\nQ: {q}  (query encode {qt:.0f} ms)")
    for (vi, sec), s in hits:
        print(f"   p{'05' if vi == 0 else '11'} @ {sec:6.0f}s  sim={s:.4f}")

# --- 5. crop -> frame query ---
crop_src = 25  # pick a frame index, crop a subregion, find it back
src_img = frames[crop_src]
w, h = src_img.size
crop = src_img.crop((int(w * 0.5), int(h * 0.45), w, h))  # bottom-right quarter
crop.save("testdata/_crop_query.png")
src_img.save("testdata/_crop_source.png")
t0 = time.time()
ce = model.encode_query({"image": crop}, truncate_dim=TRUNCATE_DIM, normalize_embeddings=True, convert_to_numpy=True)
ct = (time.time() - t0) * 1000
print(f"\nCrop query (bottom-right quarter of frame#{crop_src} = p{'05' if meta[crop_src][0]==0 else '11'} @ {meta[crop_src][1]:.0f}s), encode {ct:.0f} ms")
for (vi, sec), s in topk(ce, k=5):
    mark = " <== SOURCE" if (vi, sec) == meta[crop_src] else ""
    print(f"   p{'05' if vi == 0 else '11'} @ {sec:6.0f}s  sim={s:.4f}{mark}")
