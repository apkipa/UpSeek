"""Cheap fold-criterion shootout: per evaluated frame compute all candidate
features + a hi-res RGB diff oracle policy. Each criterion sweeps its own
threshold; decisions compared against the oracle's keep/fold trajectory.
  A  = 64x64 gray MAD vs anchor
  B  = 4x4-block HSV histogram distance vs anchor (bottom 15% cropped)
  C1 = 64-bit dHash (9x8)          (current baseline)
  C2 = 256-bit dHash (17x16)
Oracle = 96x54 RGB MAD vs oracle anchor, thresh 10.
Also counts C's ping-pong hits: kept-by-base frames matching a cached anchor
256-hash (non-adjacent duplicate)."""
import glob, json, time
import av
from av.codec.hwaccel import HWAccel
import numpy as np

STEP = 3
ORACLE_TH = 10.0
SMALL_VIDS = ["terminal_string", "talk_show"]


def resolve(vid):
    cfg = json.load(open("testdata/local_paths.json"))["videos"]
    p = next(v["path"] for v in cfg if v["id"] == vid)
    hits = sorted(glob.glob(p + "/*.mp4"))
    return hits[0] if hits else p


def rgb2hsv(a):  # a: HxWx3 float 0-255 -> H 0-1, S 0-1, V 0-1
    r, g, b = a[..., 0] / 255, a[..., 1] / 255, a[..., 2] / 255
    mx, mn = a.max(-1) / 255, a.min(-1) / 255
    d = mx - mn + 1e-9
    h = np.where(mx == r, (g - b) / d % 6, np.where(mx == g, (b - r) / d + 2, (r - g) / d + 4)) / 6
    s = np.where(mx > 0, d / (mx + 1e-9), 0)
    return h, s, mx


def block_hist(h, s, v):
    """4x4 blocks over top 85%: per block H-hist(8, sat-weighted) + mean S,V -> 40-dim."""
    hh = int(h.shape[0] * 0.85) // 4 * 4
    h, s, v = h[:hh], s[:hh], v[:hh]
    bs = hh // 4
    out = []
    for i in range(4):
        for j in range(4):
            bh, bs_, bv = (x[i*bs:(i+1)*bs, j*bs:(j+1)*bs] for x in (h, s, v))
            hist = np.bincount((bh * 8).astype(int).clip(0, 7).ravel(), weights=bs_.ravel(), minlength=8)
            out.extend([*(hist / (hist.sum() + 1e-9)), bs_.mean(), bv.mean()])
    return np.array(out)


def fold_traj(feat, dist_fn, th):
    """Return bool array keep[i]; anchor = last kept feature."""
    keep = np.zeros(len(feat), bool)
    anchor = feat[0]
    keep[0] = True
    for i in range(1, len(feat)):
        if dist_fn(feat[i], anchor) > th:
            keep[i] = True
            anchor = feat[i]
    return keep


for vid in SMALL_VIDS:
    c = av.open(resolve(vid), hwaccel=HWAccel("cuda", allow_software_fallback=True))
    s = c.streams.video[0]
    F = {"dh64": [], "dh256": [], "g64": [], "hsvb": [], "rgb96": [], "g128": []}
    t_acc = {"reformat": 0.0, "hsv": 0.0, "blur": 0.0}
    n = 0
    for fr in c.decode(s):
        n += 1
        if n % STEP:
            continue
        t1 = time.time()
        g9 = fr.reformat(width=9, height=8, format='gray').to_ndarray().astype(np.int16)
        g17 = fr.reformat(width=17, height=16, format='gray').to_ndarray().astype(np.int16)
        g64 = fr.reformat(width=64, height=64, format='gray').to_ndarray().astype(np.float32)
        rgb96 = fr.reformat(width=96, height=54, format='rgb24').to_ndarray().astype(np.float32)
        rgb48 = fr.reformat(width=48, height=48, format='rgb24').to_ndarray().astype(np.float32)
        g128 = fr.reformat(width=128, height=128, format='gray').to_ndarray().astype(np.float32)
        t_acc["reformat"] += time.time() - t1
        t1 = time.time()
        # 3x3 gaussian blur via shifted sums (kernel [1,2,1]x[1,2,1]/16)
        p = np.pad(g128, 1, mode='edge')
        g128 = (p[:-2, :-2] + 2*p[:-2, 1:-1] + p[:-2, 2:] +
                2*p[1:-1, :-2] + 4*p[1:-1, 1:-1] + 2*p[1:-1, 2:] +
                p[2:, :-2] + 2*p[2:, 1:-1] + p[2:, 2:]) / 16
        t_acc["blur"] += time.time() - t1
        t1 = time.time()
        F["hsvb"].append(block_hist(*rgb2hsv(rgb48)))
        t_acc["hsv"] += time.time() - t1
        F["dh64"].append(g9[:, 1:] > g9[:, :-1])
        F["dh256"].append(g17[:, 1:] > g17[:, :-1])
        F["g64"].append(g64)
        F["rgb96"].append(rgb96)
        F["g128"].append(g128)
    c.close()
    m = len(F["g64"])
    print(f"\n{vid}: evals={m} feat_reformat={t_acc['reformat']/m*1e3:.2f}ms "
          f"blur={t_acc['blur']/m*1e3:.2f}ms hsvblk={t_acc['hsv']/m*1e3:.2f}ms")

    mad = lambda a, b: float(np.abs(a - b).mean())
    ham = lambda a, b: float(np.count_nonzero(a != b))
    l1 = lambda a, b: float(np.abs(a - b).sum())

    def grid_stats(a, b, k):
        d = np.abs(a - b).reshape(8, 16, 8, 16).mean(axis=(1, 3)).ravel()
        return float(np.sort(d)[-k:].mean())

    gmax = lambda a, b: grid_stats(a, b, 1)
    gtop2 = lambda a, b: grid_stats(a, b, 2)

    oracle = fold_traj(F["rgb96"], mad, ORACLE_TH)
    print(f"oracle(th={ORACLE_TH}): kept={oracle.sum()} fold={1-oracle.mean():.0%}")

    crits = [
        ("A:g64 MAD", F["g64"], mad, [4, 6, 8, 10, 14, 20, 30]),
        ("B:hsvblk L1", F["hsvb"], l1, [0.2, 0.4, 0.6, 0.8, 1.2, 1.6, 2.4]),
        ("C1:dh64 ham", F["dh64"], ham, [4, 8, 12, 16, 24, 32]),
        ("C2:dh256 ham", F["dh256"], ham, [8, 16, 24, 32, 48, 64]),
        ("D:grid-max", F["g128"], gmax, [8, 12, 16, 20, 28, 40, 60]),
        ("D2:grid-top2", F["g128"], gtop2, [6, 8, 12, 16, 20, 28, 40]),
    ]
    for name, feat, df, ths in crits:
        rows = []
        for th in ths:
            keep = fold_traj(feat, df, th)
            ff = int((~keep & oracle).sum())     # criterion folded, oracle kept = lost content
            mf = int((keep & ~oracle).sum())     # criterion kept, oracle folded = wasted emb
            rows.append((th, keep.mean(), ff, mf))
        r_min_ff = min(rows, key=lambda r: (r[2], r[3], -r[1]))
        r_bal = min(rows, key=lambda r: (r[2] + r[3], -r[1]))
        for tag, (th, kr, ff, mf) in (("minFF", r_min_ff), ("bal", r_bal)):
            print(f"  {name:<12} {tag:<5} th={th:<5} fold={1-kr:.0%} false-fold={ff} missed-fold={mf}")

    # union criterion: keep if MAD>th1 OR grid-max>th2 (parallel sensors)
    print("  union MAD|grid-max:")
    for th1 in [6, 8, 10, 14]:
        for th2 in [16, 24, 32, 48]:
            keep = np.zeros(m, bool)
            keep[0] = True
            a64, a128 = F["g64"][0], F["g128"][0]
            for i in range(1, m):
                if mad(F["g64"][i], a64) > th1 or gmax(F["g128"][i], a128) > th2:
                    keep[i] = True
                    a64, a128 = F["g64"][i], F["g128"][i]
            ff = int((~keep & oracle).sum())
            mf = int((keep & ~oracle).sum())
            print(f"    th1={th1:<3} th2={th2:<3} fold={1-keep.mean():.0%} ff={ff} mf={mf}")

    # C ping-pong: on oracle-kept frames, does a 256-hash match a cached anchor?
    anc = []
    ping = 0
    keep = oracle
    for i in range(m):
        h = F["dh256"][i]
        if keep[i]:
            if anc and min(ham(h, a) for a in anc[-100:]) <= 24:
                ping += 1
            anc.append(h)
    print(f"  ping-pong@256hash<=24: {ping} of {int(keep.sum())} kept frames match a cached anchor", flush=True)
