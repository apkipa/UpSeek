"""Semantic redundancy audit of fold decisions: is a folded frame really
redundant? Encode folded frames and measure cos similarity to the anchor they
were folded under. sim>=TAU means clustering would have merged it anyway ->
folding loses nothing. sim<TAU on a pixel-diff-visible frame = real content
dropped at pixel-filter level."""
import glob, json, random, time
import av
from av.codec.hwaccel import HWAccel
import numpy as np
from sentence_transformers import SentenceTransformer

STEP, MAD_TH, RES, DIM, TAU = 3, 3.0, 512, 256, 0.92
MAX_GAP = 10.0   # mirrors test_dense.py conservative fold + coverage floor
                 # (no ping-pong here: audit measures fold policy coverage only)
VIDS = ["terminal_string", "talk_show"]
DOC = "Describe the visual content of this video frame."

model = SentenceTransformer("tencent/WeMM-Embedding-2B", trust_remote_code=True, device="cuda")


def resolve(vid):
    cfg = json.load(open("testdata/local_paths.json"))["videos"]
    p = next(v["path"] for v in cfg if v["id"] == vid)
    hits = sorted(glob.glob(p + "/*.mp4"))
    return hits[0] if hits else p


def to_res(img, h=RES):
    if img.height <= h:
        return img
    return img.resize((round(img.width * h / img.height), h))


random.seed(0)
for vid in VIDS:
    c = av.open(resolve(vid), hwaccel=HWAccel("cuda", allow_software_fallback=True))
    s = c.streams.video[0]
    anchor_g = anchor_img = last_pts = None
    folded_lo, folded_hi, surv = [], [], []   # reservoir-sampled folded recs
    n_lo = n_hi = 0
    n = 0
    for fr in c.decode(s):
        n += 1
        if n % STEP:
            continue
        g64 = fr.reformat(width=64, height=64, format='gray').to_ndarray().astype(np.float32)
        pts = float(fr.pts * fr.time_base) if fr.pts is not None else 0.0
        if anchor_g is not None:
            forced = last_pts is not None and (pts - last_pts) > MAX_GAP
            if float(np.abs(g64 - anchor_g).mean()) <= MAD_TH and not forced:
                # folded -> reservoir-sample for the embedding audit (cap 300/class)
                rgb = fr.reformat(width=96, height=54, format='rgb24').to_ndarray().astype(np.float32)
                diff = float(np.abs(rgb - prev_rgb).mean()) if prev_rgb is not None else 0.0
                rec = (to_res(fr.to_image()), anchor_img, diff)
                if diff >= 10:
                    n_hi += 1
                    if len(folded_hi) < 300: folded_hi.append(rec)
                    elif random.random() < 300 / n_hi: folded_hi[random.randrange(300)] = rec
                else:
                    n_lo += 1
                    if len(folded_lo) < 300: folded_lo.append(rec)
                    elif random.random() < 300 / n_lo: folded_lo[random.randrange(300)] = rec
                continue
            anchor_g = g64
            last_pts = pts
            prev_rgb = fr.reformat(width=96, height=54, format='rgb24').to_ndarray().astype(np.float32)
            anchor_img = to_res(fr.to_image())
            surv.append(anchor_img)
        else:
            anchor_g = g64
            last_pts = pts
            prev_rgb = fr.reformat(width=96, height=54, format='rgb24').to_ndarray().astype(np.float32)
            anchor_img = to_res(fr.to_image())
            surv.append(anchor_img)
    c.close()
    sample = folded_hi + folded_lo
    emb_s = model.encode_document([{"image": im, "text": DOC} for im in surv],
        truncate_dim=DIM, normalize_embeddings=True, batch_size=16, convert_to_numpy=True)
    qf = [r[0] for r in sample]
    emb_f = model.encode_document([{"image": im, "text": DOC} for im in qf],
        truncate_dim=DIM, normalize_embeddings=True, batch_size=16, convert_to_numpy=True)
    emb_a = model.encode_document([{"image": r[1], "text": DOC} for r in sample],
        truncate_dim=DIM, normalize_embeddings=True, batch_size=16, convert_to_numpy=True)
    sims = np.sum(emb_f * emb_a, axis=1)
    cov = (emb_f @ emb_s.T).max(axis=1)   # max sim to ANY survivor = index coverage
    for name, mask in (("folded lo-diff(<10)", np.array([r[2] < 10 for r in sample])),
                       ("folded hi-diff(>=10)", np.array([r[2] >= 10 for r in sample]))):
        v, c2 = sims[mask], cov[mask]
        if len(v):
            print(f"{vid} {name}: n={len(v)} sim->anchor p50={np.percentile(v,50):.3f} "
                  f">=TAU:{(v>=TAU).mean():.0%} | **coverage(max vs all surv)** "
                  f"p10={np.percentile(c2,10):.3f} p50={np.percentile(c2,50):.3f} "
                  f">=TAU:{(c2>=TAU).mean():.0%} <0.85:{(c2<0.85).mean():.0%}")
    print(f"  (surv={len(surv)} folded_lo={n_lo} folded_hi={n_hi} sampled={len(sample)})", flush=True)
