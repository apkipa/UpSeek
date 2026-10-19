"""Fold-decision audit: for every evaluated frame, compare the dHash(9x8 gray)
fold decision against a higher-fidelity RGB pixel diff vs the last kept frame.
Reports how many folded frames were actually meaningfully different
(= false folds: content lost) and how many kept frames were near-identical
(= missed folds: wasted embeddings)."""
import glob, json, time
import av
from av.codec.hwaccel import HWAccel
import numpy as np

STEP = 3
DHASH_THRESH = 8
SMALL_VIDS = ["terminal_string", "talk_show"]


def resolve(vid):
    cfg = json.load(open("testdata/local_paths.json"))["videos"]
    p = next(v["path"] for v in cfg if v["id"] == vid)
    hits = sorted(glob.glob(p + "/*.mp4"))
    return hits[0] if hits else p


def dhash_arr(g9x8):
    return g9x8[:, 1:] > g9x8[:, :-1]


for vid in SMALL_VIDS:
    c = av.open(resolve(vid), hwaccel=HWAccel("cuda", allow_software_fallback=True))
    s = c.streams.video[0]
    prev_hash, prev_rgb = None, None
    n = folded = 0
    fold_diffs, keep_diffs = [], []
    color_only = 0          # gray says same but color channels differ
    t0 = time.time()
    for fr in c.decode(s):
        n += 1
        if n % STEP:
            continue
        g = fr.reformat(width=9, height=8, format='gray').to_ndarray()
        h = dhash_arr(g.astype(np.int16))
        rgb = fr.reformat(width=96, height=54, format='rgb24').to_ndarray().astype(np.int16)
        if prev_hash is not None:
            diff = float(np.abs(rgb - prev_rgb).mean())          # mean |RGB| diff 0-255
            ch = np.abs(rgb - prev_rgb).mean(axis=(0, 1))        # per-channel diff
            gdiff = float(np.abs(rgb.mean(2) - prev_rgb.mean(2)).mean())
            if int(np.count_nonzero(h != prev_hash)) <= DHASH_THRESH:
                folded += 1
                fold_diffs.append(diff)
                if gdiff < 2 and ch.max() - gdiff > 8:           # luminance same, chroma moved
                    color_only += 1
                continue
            keep_diffs.append(diff)
        prev_hash, prev_rgb = h, rgb
    c.close()
    fd, kd = np.asarray(fold_diffs), np.asarray(keep_diffs)
    def q(a):
        return f"p50={np.percentile(a,50):.1f} p95={np.percentile(a,95):.1f} max={a.max():.1f}" if len(a) else "none"
    # false-fold proxy: folded but RGB diff >= 10 (clearly visible change)
    ff = int((fd >= 10).sum()); ff2 = int((fd >= 25).sum())
    print(f"{vid} ({time.time()-t0:.1f}s): evals={len(fd)+len(kd)} kept={len(kd)} folded={len(fd)}")
    print(f"  folded RGB-diff: {q(fd)} | kept RGB-diff: {q(kd)}")
    print(f"  false-fold(diff>=10)={ff}  severe(>=25)={ff2}  color-only-changes={color_only}", flush=True)
