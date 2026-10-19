"""Clustered-index experiment: does the compressed (medoid+timestamps) index
still answer crop/text queries? Evaluates cluster-level recall and interval
fidelity vs the raw frame index. Small videos only (cached JPEGs)."""
import glob, json, re, random
import numpy as np
from PIL import Image
from sentence_transformers import SentenceTransformer

CACHE = "/tmp/upseek_frames"
SMALL_VIDS = ["terminal_string", "terminal_stream", "anime_pv", "talk_show"]
DOC = "Describe the visual content of this video frame."
CROP_Q = "Find the video frame that contains this cropped region."
TEXT_Q = "Retrieve the video frame matching this description: "
DIM = 256
TAUS = [0.88, 0.92, 0.95]

model = SentenceTransformer("tencent/WeMM-Embedding-2B", trust_remote_code=True, device="cuda")

# ---- load frames for small videos, grouped per video in time order ----
frames, meta = [], []   # meta: (vid, pts)
per_video = {}
for vid in SMALL_VIDS:
    items = []
    for f in sorted(glob.glob(f"{CACHE}/{vid}/*.jpg")):
        m = re.match(r"(\d+)_(\d+\.\d+)\.jpg", f.split("/")[-1])
        if m:
            img = Image.open(f).convert("RGB")
            if max(img.size) > 512:
                r = 512 / max(img.size)
                img = img.resize((round(img.width*r), round(img.height*r)))
            items.append((img, float(m.group(2))))
    items.sort(key=lambda x: x[1])
    per_video[vid] = items
    frames.extend(i for i, _ in items)
    meta.extend((vid, t) for _, t in items)
print(f"{len(frames)} frames: " + ", ".join(f"{v}={len(per_video[v])}" for v in SMALL_VIDS))

# ---- encode all frames once (doc instr), then cluster on the SAME embs ----
emb_all = model.encode_document([{"image": f, "text": DOC} for f in frames],
    truncate_dim=DIM, normalize_embeddings=True, batch_size=16, convert_to_numpy=True)
print("encoded", emb_all.shape)

def cluster_video(vecs):
    """Greedy sequential merge: fold frame into current cluster if cos(frame, cluster_mean)>=tau.
    Returns list of clusters; each = dict(indices, times, medoid_idx)."""
    clusters = []
    cur = [0]
    mean = vecs[0].copy()
    for j in range(1, len(vecs)):
        if float(vecs[j] @ mean) >= TAU:
            cur.append(j)
            mean = vecs[cur].mean(axis=0); mean /= np.linalg.norm(mean)
        else:
            clusters.append(cur); cur = [j]; mean = vecs[j].copy()
    clusters.append(cur)
    out = []
    for idxs in clusters:
        sub = vecs[idxs]
        sim = sub @ sub.T
        medoid = idxs[int(np.argmax(sim.mean(axis=1)))]
        out.append({"idx": idxs, "medoid": medoid})
    return out

def build_index(vecs_by_vid):
    """Returns (cluster_embs, cluster_meta) — meta: (vid, [timestamps], source_indices)."""
    ce, cm = [], []
    for vid in SMALL_VIDS:
        vs, ts = vecs_by_vid[vid]
        for cl in cluster_video(vs):
            ce.append(vs[cl["medoid"]])
            cm.append((vid, [ts[j] for j in cl["idx"]], cl["idx"]))
    return np.array(ce), cm

def eval_queries(cluster_emb, cluster_meta, tag):
    random.seed(7)
    picks = random.sample(range(len(frames)), min(10, len(frames)))
    hits, cover = 0, 0
    for i in picks:
        vid, sec = meta[i]
        w, h = frames[i].size
        crop = frames[i].crop((int(w*0.05), int(h*0.05), int(w*0.55), int(h*0.55)))
        ce = model.encode_query({"image": crop, "text": CROP_Q}, truncate_dim=DIM,
                                normalize_embeddings=True, convert_to_numpy=True)
        sims = cluster_emb @ np.asarray(ce)
        order = np.argsort(-sims)[:3]
        top = [(cluster_meta[j], float(sims[j])) for j in order]
        vid_hit = any(c[0][0] == vid for c in top)
        cov = any(c[0][0] == vid and any(abs(t-sec) <= 15 for t in c[0][1]) for c in top)
        hits += vid_hit; cover += cov
        if i == picks[0]:
            print(f"   e.g. {vid}@{int(sec)}s -> {[(c[0], [int(x) for x in c[1]], round(s,3)) for c,s in top]}")
    print(f"   {tag}: cluster vid-hit@3={hits}/{len(picks)}  src-interval-covered@3={cover}/{len(picks)}")

for TAU in TAUS:
    vecs_by_vid = {}
    off = 0
    for vid in SMALL_VIDS:
        n = len(per_video[vid])
        vecs_by_vid[vid] = (emb_all[off:off+n], [t for _, t in per_video[vid]])
        off += n
    ce, cm = build_index(vecs_by_vid)
    comp = len(frames) / len(ce)
    sizes = [len(c[1]) for c in cm]
    print(f"\n=== tau={TAU}: {len(frames)} -> {len(ce)} clusters ({comp:.2f}x compression), "
          f"cluster sizes 1-{max(sizes)} mean {np.mean(sizes):.1f} ===")
    eval_queries(ce, cm, f"tau={TAU}")