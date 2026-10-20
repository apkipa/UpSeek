"""跨片说话人全局重打标实验（TBD-10 ④：对齐复刻 CrispASR remap_speakers_via_embeddings）。

CrispASR 方案（examples/cli/crispasr_diarize_cli.cpp + src/core/spectral_diarize.cpp）：
  1. 对合并后的每个语音段按其时间窗从原音频取段算声纹嵌入，<0.25s 不嵌入；
  2. 余弦相似度 -> 亲和度 aff=clip((sim+1)/2,0)；p10(off-diag sim)>=0.16 -> 判单人；
     PCA(d<=8) + 全协方差 GMM/BIC 扫 k 得锚点；再对 k ∈ [min_k, max_k] 全区间跑
     NJW 谱聚类 + spherical kmeans 精修，按 silhouette + 0.04*log(k) 取最优 k；
  3. 簇编号即全局说话人号。

本脚本的两处适配（与 CrispASR 的差异，诚实记录）：
  a. 嵌入模型用 CAM++ zh-cn 192d（FunASR iic/speech_campplus_sv_zh-cn_16k-common，
     即设计文档 FunASR 管线同款）；CrispASR 用 TitaNet/ECAPA-TDNN（英文 VoxCeleb 系）。
  b. 嵌入单位是 (slice, local_spk) 组级拼接音频，而非逐 cue：
     - 逐 cue 嵌入在 1~3s 窗上是噪声（issue #60 实测 <1s 余弦 0.18~0.48），
       实测逐 cue 聚类被 silhouette 压成 k=2 的过宽两簇；
     - MOSS 片内 [Sxx] 标签可信（语义+音色联合跟踪，跨片才是局部序数），
       组内全部 cue 音频按时序拼接后只算一次嵌入，等于用 5s+ 的稳定声纹估计；
     - 组级嵌入把 366 次前向压到 ~50 次，同时消化掉 <1s 短 cue 的归属问题
       （短 cue 随组继承，无需为噪声片段建身份）。
  min_k 不取局部标签数下界（MOSS 片内标签数自身会膨胀漂移，不是可靠下界）。

校验：合并后全局标签与单次基线（整段 ASR，标签全局自洽）按时间重叠做
多对一映射（每个基线说话人 -> 其重叠时长最大的全局簇），报告一致率。

用法：uv run python testdata/test_speaker_remap.py [audio_path] [limit_ms] [seg_ms] [ovl_ms]
"""
import contextlib
import hashlib
import io
import json
import os
import sys
import time
from collections import Counter, defaultdict

import numpy as np

sys.path.insert(0, ".")
sys.path.insert(0, "testdata")
import test_segment_merge as tsm  # noqa: E402  复用 decode/asr/merge/缓存约定
from upseek_inference.common import decode_audio_16k  # noqa: E402

CAMPP_MODEL = "iic/speech_campplus_sv_zh-cn_16k-common"
GROUP_MIN_MS = 250       # 组总时长低于此不嵌入（对应 CrispASR MIN_EMBED_CS=25）
RELIABLE_MS = 1000       # issue #60：总时长 <1s 的组嵌入是噪声，不参与聚类拟合
PCA_DIM = 8              # crispasr kPcaDim
P10_SINGLE_SPK = 0.16    # crispasr kSingleSpeakerSimP10
SIL_K_BONUS = 0.04       # crispasr kSilhouetteKBonus
MAX_SPK = 8              # crispasr diarize_max_speakers 默认值
SEED = 42


def l2n(X):
    return X / np.maximum(np.linalg.norm(X, axis=1, keepdims=True), 1e-9)


# ---------- CrispASR core_spectral 的 sklearn 复刻 ----------

def gmm_bic(Xp, k, seed=SEED):
    """全协方差 GMM + sklearn 约定 BIC = -2*LL + n_params*log(n)。"""
    from sklearn.mixture import GaussianMixture
    try:
        g = GaussianMixture(n_components=k, covariance_type="full",
                            n_init=5, max_iter=300, reg_covar=1e-6,
                            random_state=seed)
        g.fit(Xp)
        return float(g.bic(Xp))
    except Exception:
        return None


def estimate_k(X, min_k, max_k):
    """CrispASR estimate_speakers_impl：p10 单人否决 -> PCA -> BIC 扫 k。"""
    n = X.shape[0]
    if n < 4:
        return 1, "too_few_samples", {}
    sim = l2n(X) @ l2n(X).T
    off = sim[~np.eye(n, dtype=bool)]
    p10 = float(np.quantile(off, 0.10))
    if p10 >= P10_SINGLE_SPK and min_k <= 1:
        return 1, f"cosine_similarity_single_speaker(p10={p10:.3f})", {"p10": p10}
    # n/(pca+1) 个成分封顶；不够时降维换成分（kMinReachableK=4）
    pca_dim = PCA_DIM if n // (PCA_DIM + 1) >= 4 else max(2, n // 4 - 1)
    pca_dim = min(pca_dim, X.shape[1], n - 1)
    from sklearn.decomposition import PCA
    Xp = PCA(n_components=pca_dim, random_state=SEED).fit_transform(l2n(X))
    k_upper = max(min_k + 1, min(max_k + 1, n // 2 + 1, n // (pca_dim + 1) + 1))
    bics = {}
    for k in range(max(1, min_k), k_upper):
        b = gmm_bic(Xp, k)
        if b is not None:
            bics[k] = b
    if not bics:
        return max(1, min_k), "gmm_failed", {"p10": p10}
    best_k = min(bics, key=bics.get)
    return best_k, "gmm_bic", {"p10": p10, "pca_dim": pca_dim, "bics": bics}


def spectral_labels(aff, k, seed=SEED):
    """NJW：L_sym = D^-1/2 A D^-1/2 的 top-k 特征向量行归一化后 kmeans。"""
    n = aff.shape[0]
    k = min(k, n)
    if k <= 1:
        return [0] * n
    from scipy.linalg import eigh
    from sklearn.cluster import KMeans
    deg = aff.sum(axis=1)
    dinv = np.where(deg > 1e-12, 1.0 / np.sqrt(deg), 0.0)
    L = dinv[:, None] * aff * dinv[None, :]
    _, V = eigh(L, subset_by_index=[n - k, n - 1])
    emb = V / np.maximum(np.linalg.norm(V, axis=1, keepdims=True), 1e-12)
    return KMeans(n_clusters=k, n_init=10, max_iter=300,
                  random_state=seed).fit_predict(emb).tolist()


def refine_spherical(X, labels, max_iter=300):
    """球面 kmeans 精修：簇质心归一化后按最大点积重分配（出现空簇即停）。"""
    k = len(set(labels))
    if k <= 1:
        return [0] * len(labels)
    uniq = {v: i for i, v in enumerate(sorted(set(labels)))}
    cur = np.array([uniq[v] for v in labels])
    emb = l2n(np.asarray(X, dtype=np.float64))
    for _ in range(max_iter):
        cent = np.zeros((k, emb.shape[1]))
        cnt = np.zeros(k, dtype=int)
        for i, c in enumerate(cur):
            cent[c] += emb[i]
            cnt[c] += 1
        if (cnt == 0).any():
            break
        cent /= np.linalg.norm(cent, axis=1, keepdims=True)
        nxt = np.argmax(emb @ cent.T, axis=1)
        if len(set(nxt.tolist())) < k or (nxt == cur).all():
            cur = nxt
            break
        cur = nxt
    return cur.tolist()


def silhouette(dist, labels):
    """孤立簇贡献 0（与 crispasr silhouette_precomputed 同约定）。"""
    from sklearn.metrics import silhouette_score
    if len(set(labels)) < 2 or len(labels) < 3:
        return 0.0
    return float(silhouette_score(dist, labels, metric="precomputed"))


def cluster_speakers(X, min_k, max_k):
    """CrispASR cluster_speakers 主流程：BIC 锚点 -> 全区间 silhouette 精修。"""
    n = X.shape[0]
    Xn = l2n(np.asarray(X, dtype=np.float64))
    aff = np.clip((Xn @ Xn.T + 1.0) / 2.0, 0.0, None)
    np.fill_diagonal(aff, 1.0)
    if n < 2:
        return [0] * n, {"reason": "n<2"}

    est_k, reason, diag = estimate_k(Xn, min_k, max_k)
    diag["anchor_k"] = est_k
    if est_k < 2:
        return [0] * n, {"reason": reason, **diag}

    lower, upper = max(2, min_k), min(max_k, n - 1)
    if upper <= lower:
        return refine_spherical(Xn, spectral_labels(aff, est_k)), {"reason": reason, **diag}

    dist = np.clip(1.0 - aff, 0.0, None)
    sweep = {}
    best_score, best_k, best_lab = -np.inf, est_k, None
    for c in range(lower, upper + 1):
        lab = refine_spherical(Xn, spectral_labels(aff, c))
        sil = silhouette(dist, lab)
        score = sil + SIL_K_BONUS * np.log(max(c, 1))
        sweep[c] = round(sil, 4)
        if score > best_score:
            best_score, best_k, best_lab = score, c, lab
    if best_k != est_k:
        reason = "silhouette"
    return best_lab, {"reason": reason, "k": best_k, "sil_sweep": sweep, **diag}


# ---------- 组级嵌入 ----------

def load_embedder():
    from funasr import AutoModel
    return AutoModel(model=CAMPP_MODEL, disable_update=True, device="cpu")


def embed_groups(model, wav, merged, groups, by_group):
    """每个 (seg, spk) 组把成员 cue 音频按时序拼接后算一次 CAM++ 嵌入。"""
    out = {}
    for g in groups:
        parts = [wav[merged[i]["start_ms"] * 16: merged[i]["end_ms"] * 16]
                 for i in sorted(by_group[g], key=lambda i: merged[i]["start_ms"])]
        a = np.concatenate(parts) if parts else np.zeros(0, dtype=np.float32)
        if len(a) < GROUP_MIN_MS * 16:
            continue
        try:
            r = model.generate(input=a)
            v = np.asarray(r[0]["spk_embedding"], dtype=np.float32).ravel()
            n = np.linalg.norm(v)
            if n > 0:
                out[g] = v / n
        except Exception:
            continue
    return out


def main():
    default_src = "/mnt/d/MyData/Videos/BiliBili/BV1QNRVBZEGS-卧底探访去打工？躺平日结大神大调查！/卧底探访去打工？躺平日结大神大调查！.m4a"
    src = sys.argv[1] if len(sys.argv) > 1 else default_src
    req_limit_ms = int(sys.argv[2]) if len(sys.argv) > 2 else tsm.LIMIT_MS
    seg_ms = int(sys.argv[3]) if len(sys.argv) > 3 else tsm.SEG_MS
    ovl_ms = int(sys.argv[4]) if len(sys.argv) > 4 else tsm.OVL_MS

    wav, dur_s, _ = decode_audio_16k(src, max_sec=req_limit_ms / 1000 + 5)
    dur_ms = int(dur_s * 1000)
    limit_ms = min(req_limit_ms, dur_ms)
    tag = "" if (src == default_src and limit_ms == tsm.LIMIT_MS and
                 seg_ms == tsm.SEG_MS and ovl_ms == tsm.OVL_MS) else \
        "_" + hashlib.md5(f"{src}:{limit_ms}:{seg_ms}:{ovl_ms}".encode()).hexdigest()[:8]
    print(f"audio={os.path.basename(src)} limit={limit_ms}ms seg={seg_ms} ovl={ovl_ms} tag='{tag}'")

    step = seg_ms - ovl_ms
    slices, offsets, pos, idx = [], [], 0, 0
    while pos < limit_ms:
        end = min(pos + seg_ms, limit_ms)
        slices.append((idx, pos / 1000, end / 1000))
        offsets.append(pos)
        pos += step
        idx += 1
        if end >= limit_ms:
            break

    seg_cues = []
    for i, s, e in slices:
        cache = f"/tmp/_merge_seg{i}{tag}.json"
        if os.path.exists(cache):
            cues = json.load(open(cache))
            print(f"  slice{i}: {len(cues)} cues (cached)")
        else:
            p = f"/tmp/_merge_seg{i}{tag}.wav"
            tsm.write_wav(p, wav[int(s * 16000): int(e * 16000)])
            cues = tsm.asr(p)
            for c in cues:
                c["start_ms"] += offsets[i]
                c["end_ms"] += offsets[i]
            json.dump(cues, open(cache, "w"))
            print(f"  slice{i}: {len(cues)} cues (asr)")
        for c in cues:
            c["_seg"] = i
        seg_cues.append(cues)

    merged, logs, collapse_cnt, regress_cnt = tsm.merge(seg_cues, offsets, ovl_ms)
    tsm.report("merged", merged, limit_ms)
    print(f"collapse={collapse_cnt} regressions={regress_cnt}")

    base = None
    base_cache = f"/tmp/_merge_base{tag}.json"
    if os.path.exists(base_cache):
        base = json.load(open(base_cache))
    elif limit_ms <= 600_000:
        p = f"/tmp/_merge_base{tag}.wav"
        tsm.write_wav(p, wav[: int(limit_ms / 1000 * 16000)])
        base = tsm.asr(p)
        json.dump(base, open(base_cache, "w"))
        print(f"  baseline: {len(base)} cues (asr)")

    # ---- (seg, spk) 分组 + 组级拼接嵌入 ----
    by_group = defaultdict(list)
    for i, c in enumerate(merged):
        if c.get("spk"):
            by_group[(c["_seg"], c["spk"])].append(i)
    groups = sorted(by_group)

    emb_cache = f"/tmp/_spkgrp{tag}.json"
    cached = json.load(open(emb_cache)) if os.path.exists(emb_cache) else {}
    # 组内成员窗变化则 key 变化，merge 结果变动不会误读旧嵌入
    gkey = {}
    for g in groups:
        h = hashlib.md5("|".join(f"{merged[i]['start_ms']}_{merged[i]['end_ms']}"
                                 for i in sorted(by_group[g], key=lambda x: merged[x]["start_ms"])).encode()).hexdigest()[:12]
        gkey[g] = f"{g[0]}:{g[1]}:{h}"
    need = [g for g in groups if gkey[g] not in cached]
    if need:
        t0 = time.time()
        model = load_embedder()
        with contextlib.redirect_stderr(io.StringIO()):
            embs = embed_groups(model, wav, merged, need, by_group)
        for g, v in embs.items():
            cached[gkey[g]] = v.tolist()
        json.dump(cached, open(emb_cache, "w"))
        print(f"embedded {len(embs)} groups in {time.time()-t0:.1f}s (cache {len(cached)})")

    g_ok = [g for g in groups if gkey[g] in cached]
    C = np.array([cached[gkey[g]] for g in g_ok], dtype=np.float64)
    n_skip = len(groups) - len(g_ok)
    gsec = {g: sum(merged[i]["end_ms"] - merged[i]["start_ms"] for i in by_group[g]) / 1000
            for g in groups}
    tiny = [g for g in g_ok if gsec[g] < 1.0]
    local_per_slice = [len({c.get("spk") for c in seg_cues[i] if c.get("spk")})
                       for i in range(len(seg_cues))]
    print(f"groups={len(groups)} embedded={len(g_ok)} skipped(<{GROUP_MIN_MS}ms)={n_skip} "
          f"tiny(<1s)={len(tiny)} | distinct local labels per slice: {local_per_slice}")

    # ---- 谱聚类 + 全区间 silhouette ----
    # issue #60：总时长 <1s 的组嵌入是噪声 —— 不参与聚类拟合、不得自建身份，
    # 拟合完成后归到最近质心（沿余弦相似度，无门槛：它只是被吸进既有簇）。
    if not g_ok:
        print("[cluster] no embedded groups — 全部 cue 保留局部标签")
        for c in merged:
            c["gspk"] = None
        return
    fit_pos = [j for j, g in enumerate(g_ok) if gsec[g] >= RELIABLE_MS / 1000]
    if len(fit_pos) < 4:
        fit_pos = list(range(len(g_ok)))
    Cn = l2n(C)
    Cfit = Cn[fit_pos]
    labels_fit, info = cluster_speakers(Cfit, 1, MAX_SPK)
    k = len(set(labels_fit)) if labels_fit else 0
    print(f"[cluster] n={len(C)} n_fit={len(fit_pos)} k={k} reason={info.get('reason')} "
          f"p10={info.get('p10')} pca_dim={info.get('pca_dim')} anchor_k={info.get('anchor_k')}")
    if "bics" in info:
        print("  BIC:", {kk: round(v, 1) for kk, v in info["bics"].items()})
    if "sil_sweep" in info:
        print("  silhouette:", info["sil_sweep"])
    print("  cluster sizes(fit groups):", sorted(Counter(labels_fit).values(), reverse=True))

    cent = np.zeros((k, Cn.shape[1]))
    for c in range(k):
        rows = Cfit[[j for j, l in enumerate(labels_fit) if l == c]]
        if len(rows):
            m = rows.mean(0)
            cent[c] = m / max(np.linalg.norm(m), 1e-9)
    labels = [0] * len(g_ok)
    fit_set = set(fit_pos)
    for pos, j in enumerate(fit_pos):
        labels[j] = labels_fit[pos]
    for j, g in enumerate(g_ok):
        if j not in fit_set:
            labels[j] = int(np.argmax(Cn[j] @ cent.T)) if k else 0
            print(f"  tiny group {g} ({gsec[g]:.1f}s) -> nearest G{labels[j]:02d}")

    gmap = {g: int(l) for g, l in zip(g_ok, labels)}
    n_none = 0
    for i, c in enumerate(merged):
        c["gspk"] = gmap.get((c["_seg"], c.get("spk")))
        if c["gspk"] is None and c.get("text"):
            n_none += 1
    print(f"[assign] labeled={len(merged)-n_none} unlabeled={n_none}")

    print("== local -> global per slice ==")
    for si in range(len(seg_cues)):
        pairs = sorted({(c.get("spk"), c["gspk"]) for c in merged
                        if c["_seg"] == si and c.get("spk")})
        print(f"  slice{si}: " + " ".join(
            f"{a}->G{b:02d}" if b is not None else f"{a}->None" for a, b in pairs))

    # ---- 与基线标签的时间加权一致性（多对一：每个基线说话人取其重叠最大的簇） ----
    if base is not None:
        b_spk = sorted({c.get("spk") for c in base if c.get("spk")})
        b_idx = {s: i for i, s in enumerate(b_spk)}
        W = np.zeros((k, len(b_spk)))
        total = 0
        for c in merged:
            if c["gspk"] is None:
                continue
            for bc in base:
                ov = min(c["end_ms"], bc["end_ms"]) - max(c["start_ms"], bc["start_ms"])
                if ov > 0 and bc.get("spk"):
                    W[c["gspk"], b_idx[bc["spk"]]] += ov
                    total += ov
        agree = sum(W[:, s].max() for s in range(len(b_spk))) / max(total, 1) * 100
        print(f"[vs baseline] 多对一一致率(每个基线 spk 取其主导簇): {agree:.1f}% "
              f"({total/1000:.0f}s speech)")
        for gi in range(k):
            top = np.argsort(-W[gi])[:3]
            print(f"    G{gi:02d}: " + " ".join(f"{b_spk[s]}={W[gi,s]/1000:.0f}s"
                                                 for s in top if W[gi, s] > 0))

    print("== seam windows (merged, global labels) ==")
    for off in offsets[1:]:
        lo, hi = off - 3000, off + 8000
        print(f"-- {off//1000}s --")
        for c in merged:
            if c["end_ms"] > lo and c["start_ms"] < hi:
                g = f"G{c['gspk']:02d}" if c["gspk"] is not None else " -- "
                print(f"   {c['start_ms']/1000:7.2f}-{c['end_ms']/1000:7.2f} "
                      f"seg{c['_seg']} {c.get('spk') or '-'}->{g} {c['text'][:28]}")


if __name__ == "__main__":
    main()
