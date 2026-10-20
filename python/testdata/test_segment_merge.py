"""硬切+重叠 ASR 分段合并验证脚本（TBD-10 方案实测）。

对照实验：取音频前 LIMIT_MS（≤600s 服务上限内）——
  baseline: 整段一次转写 = ground truth
  test:     定长 SEG_MS 硬切 + OVL_MS 重叠 → 逐段转写 → 重叠区对齐合并
输出：接缝对比、重复/缺失统计、覆盖率、坍缩/回跳计数。

用法：uv run python testdata/test_segment_merge.py [audio_path] [limit_ms]
"""
import hashlib
import json
import os
import sys
import time
import urllib.request
import wave

import numpy as np

sys.path.insert(0, ".")
from upseek_inference.common import decode_audio_16k

API = "http://localhost:8101/v1/asr/transcriptions"
LIMIT_MS = 590_000          # 基线用前 590s（须在 600s 服务上限内）
SEG_MS = 200_000            # 模拟硬切片长（≈3.3min，刻意小于上限以多切几刀）
OVL_MS = 10_000             # 重叠区 10s


def write_wav(path: str, wav16k: np.ndarray):
    pcm = (np.clip(wav16k, -1.0, 1.0) * 32767).astype(np.int16)
    with wave.open(path, "wb") as w:
        w.setnchannels(1)
        w.setsampwidth(2)
        w.setframerate(16000)
        w.writeframes(pcm.tobytes())


def asr(path: str) -> list[dict]:
    body = json.dumps({"audio_url": f"file://{path}"}).encode()
    req = urllib.request.Request(API, data=body, headers={"Content-Type": "application/json"})
    t0 = time.time()
    resp = json.loads(urllib.request.urlopen(req, timeout=3600).read())
    segs = resp.get("segments", [])
    print(f"    asr {path}: {len(segs)} cues, {time.time()-t0:.1f}s")
    return segs


PUNCT = set("，。？！、；：,.?!;:\"'“”‘’（）() ")


def norm_with_map(text: str) -> tuple[str, list[int]]:
    """返回 (归一化字符串, 每个归一化字符对应的原串下标)。"""
    chars, idx_map = [], []
    for idx, ch in enumerate(text or ""):
        if ch.isalnum():
            chars.append(ch.lower())
            idx_map.append(idx)
    return "".join(chars), idx_map


def norm(t: str) -> str:
    return norm_with_map(t)[0]


def raw_cut_pos(raw_text: str, idx_map: list[int], norm_pos: int) -> int:
    """将归一化字符切点 norm_pos 映射回 raw_text 切点，并跳过紧邻后置标点。"""
    if norm_pos <= 0:
        return 0
    if norm_pos >= len(idx_map):
        return len(raw_text)
    # 切在 norm_pos-1 字符之后；若其后紧跟标点空格，把标点归入左半段
    cut = idx_map[norm_pos - 1] + 1
    while cut < len(raw_text) and raw_text[cut] in PUNCT:
        cut += 1
    return cut


def build_char_stream(cues: list[dict]) -> tuple[str, list[dict], list[int]]:
    """将 cue 列表拼成字符流，返回:
      stream_str: 拼接后的归一化字符串
      meta:       每个字符的元信息 {cue_idx, norm_idx_in_cue, raw_idx, time_ms, after_punct}
      cue_starts: 每条 cue 在 stream_str 中的起始下标（末尾附 len(stream_str) 哨兵）
    """
    chars, meta, cue_starts = [], [], []
    for ci, c in enumerate(cues):
        cue_starts.append(len(chars))
        raw = c.get("text", "")
        s_norm, imap = norm_with_map(raw)
        n = max(len(s_norm), 1)
        dur = max(c["end_ms"] - c["start_ms"], 1)
        for k, ch in enumerate(s_norm):
            raw_i = imap[k]
            next_raw_i = imap[k + 1] if k + 1 < len(s_norm) else len(raw)
            has_punct_after = any(raw[p] in PUNCT for p in range(raw_i + 1, next_raw_i)) or (k + 1 == len(s_norm))
            t_ms = c["start_ms"] + int((k + 0.5) / n * dur)
            chars.append(ch)
            meta.append({
                "cue_idx": ci,
                "k": k,
                "raw_idx": raw_i,
                "time_ms": t_ms,
                "after_punct": has_punct_after,
            })
    cue_starts.append(len(chars))
    return "".join(chars), meta, cue_starts


def suffix_prefix_align(
    sL: str, metaL: list[dict], sR: str, metaR: list[dict], ov_start: int, ov_end: int
) -> tuple[list[tuple[int, int]], float]:
    """后缀-前缀半全局对齐（允许 L 在 ov_start 前自由前导，允许 R 在 ov_end 后自由尾随）。
    返回:
      matched_pairs: 对齐路径上所有相等字符对 [(iL, jR), ...]
      match_ratio:   重叠区匹配字符覆盖率
    """
    n, m = len(sL), len(sR)
    if n == 0 or m == 0:
        return [], 0.0

    # DP: dp[i][j] 为 sL[:i] 与 sR[:j] 的最高分
    # 自由前导：sL 中任何位置 i 都可以作为与 sR[0] 对齐的起点（若 i 在 ov_end 之前）
    NEG_INF = -1e9
    dp = [[NEG_INF] * (m + 1) for _ in range(n + 1)]
    bt = [[0] * (m + 1) for _ in range(n + 1)]  # 0: stop, 1: diag, 2: up(del L), 3: left(ins R)

    for i in range(n + 1):
        # 只要 i 对应的时间未超过 ov_end，允许免费跳过 L 的前导部分
        if i == 0 or metaL[i - 1]["time_ms"] <= ov_end:
            dp[i][0] = 0.0
    for j in range(1, m + 1):
        # R 头部在 ov_start 附近的少量冷启动差异只给轻惩罚
        dp[0][j] = -0.5 * j if metaR[j - 1]["time_ms"] <= ov_start + 2500 else dp[0][j - 1] - 1.0
        bt[0][j] = 3

    for i in range(1, n + 1):
        chL = sL[i - 1]
        tL = metaL[i - 1]["time_ms"]
        row_dp = dp[i]
        prev_dp = dp[i - 1]
        row_bt = bt[i]
        for j in range(1, m + 1):
            chR = sR[j - 1]
            tR = metaR[j - 1]["time_ms"]
            if chL == chR:
                # 同一字符若时间接近给锚点加分；即使超长 cue 内语速不均导致线性时间偏移大，也保持正匹配分
                dt = abs(tL - tR)
                step = 2.5 if dt <= 3500 else (2.0 if dt <= 10000 else 1.5)
            else:
                step = -1.0
            v_diag = prev_dp[j - 1] + step
            v_up = prev_dp[j] - 1.0
            v_left = row_dp[j - 1] - 1.0
            if v_diag >= v_up and v_diag >= v_left:
                row_dp[j] = v_diag
                row_bt[j] = 1
            elif v_up >= v_left:
                row_dp[j] = v_up
                row_bt[j] = 2
            else:
                row_dp[j] = v_left
                row_bt[j] = 3

    # 自由尾随：R 在 ov_end 之后的后缀免费跳过；L 贴近硬切口末尾若有少量失真字符按 -0.5*(n-i) 轻罚
    best_score = NEG_INF
    best_i, best_j = n, m
    for i in range(1, n + 1):
        tail_pen = -0.5 * (n - i)
        for j in range(1, m + 1):
            sc = dp[i][j] + tail_pen
            if sc > best_score:
                best_score = sc
                best_i, best_j = i, j

    pairs = []
    i, j = best_i, best_j
    while i > 0 and j > 0 and bt[i][j] != 0:
        move = bt[i][j]
        if move == 1:
            if sL[i - 1] == sR[j - 1]:
                pairs.append((i - 1, j - 1))
            i -= 1
            j -= 1
        elif move == 2:
            i -= 1
        else:
            j -= 1
    pairs.reverse()

    if not pairs:
        return [], 0.0
    span_L = pairs[-1][0] - pairs[0][0] + 1
    span_R = pairs[-1][1] - pairs[0][1] + 1
    denom = max(min(span_L, span_R), 1)
    return pairs, len(pairs) / denom


def map_L_to_R(pairs: list[tuple[int, int]], pos_L: int, metaR: list[dict] | None = None) -> int | None:
    """给定 L 流中的字符切点 pos_L（切在 pos_L 之前），用对齐锚点映射到 R 流的字符切点 pos_R。
    若前后锚点间存在未匹配间隙，优先吸附到间隙内的标点断句处。"""
    if not pairs:
        return None
    before = [j for i, j in pairs if i < pos_L]
    after = [j for i, j in pairs if i >= pos_L]
    if before and after:
        lo, hi = before[-1] + 1, after[0]
        if lo <= hi and metaR is not None:
            for k in range( before[-1], hi ):
                if 0 <= k < len(metaR) and metaR[k]["after_punct"]:
                    return k + 1
        return (lo + hi) // 2 if lo <= hi else lo
    if before:
        return before[-1] + 1
    if after:
        return after[0]
    return None


def map_R_to_L(pairs: list[tuple[int, int]], pos_R: int, metaL: list[dict] | None = None) -> int | None:
    """给定 R 流中的字符切点 pos_R（切在 pos_R 之前），用对齐锚点映射到 L 流的字符切点 pos_L。
    若前后锚点间存在未匹配间隙，优先吸附到间隙内的标点断句处。"""
    if not pairs:
        return None
    before = [i for i, j in pairs if j < pos_R]
    after = [i for i, j in pairs if j >= pos_R]
    if before and after:
        lo, hi = before[-1] + 1, after[0]
        if lo <= hi and metaL is not None:
            for k in range( before[-1], hi ):
                if 0 <= k < len(metaL) and metaL[k]["after_punct"]:
                    return k + 1
        return (lo + hi) // 2 if lo <= hi else lo
    if before:
        return before[-1] + 1
    if after:
        return after[0]
    return None


def splice_seam(
    L_ov: list[dict], R_ov: list[dict], ov_start: int, ov_end: int
) -> tuple[list[dict], str]:
    """在重叠区 [ov_start, ov_end] 内对 L_ov 与 R_ov 做单点交接（4 级退避）：
      Level 1: 句间同步锚点交接（零破句）
      Level 2: 单侧超长融合 cue（借对侧真实句界时间戳切分）
      Level 3: 双侧同时超长跨满整个重叠区（后缀-前缀锚点缝合 + [S,E] 有界时间映射）
      Level 4: 无文本锚点兜底（静默间隙 / 中点交接）
    """
    mid = (ov_start + ov_end) // 2
    half_ov = max((ov_end - ov_start) // 2, 1)
    sL, metaL, startsL = build_char_stream(L_ov)
    sR, metaR, startsR = build_char_stream(R_ov)
    pairs, match_ratio = suffix_prefix_align(sL, metaL, sR, metaR, ov_start, ov_end)

    # 判断边缘 cue 是否跨过硬切口
    # 若 L_ov[0] 未跨过 ov_start，且 R_ov[0] 首字与 L_ov[0] 首字对齐 (允许首字 1 字同音漂移)，或两侧首句前均有静默且时间同步，说明 R_ov[0] 未被切点截断
    l_crosses_start = L_ov[0]["start_ms"] < ov_start - 100
    r0_intact_at_start = (
        not l_crosses_start
        and (
            (bool(pairs) and pairs[0][0] <= 1 and pairs[0][1] <= 1 and abs(pairs[0][0] - pairs[0][1]) == 0 and match_ratio >= 0.50)
            or (
                L_ov[0]["start_ms"] >= ov_start + 300
                and R_ov[0]["start_ms"] >= ov_start + 300
                and abs(L_ov[0]["start_ms"] - R_ov[0]["start_ms"]) <= 450
                and (not pairs or (pairs[0][0] <= 1 and pairs[0][1] <= 1))
            )
        )
    )
    l_touches_end = L_ov[-1]["end_ms"] >= ov_end - 300
    r_touches_start = R_ov[0]["start_ms"] <= ov_start + 300 and not r0_intact_at_start
    r_crosses_end = R_ov[-1]["end_ms"] > ov_end + 100
    ov_len = max(ov_end - ov_start, 1)

    # --- Level 1: 寻找 (u, v) 句间同步交接点（越过 S 处跨界句后尽早切入 R，远离 E 硬切口） ---
    best_l1 = None
    for u in range(0, len(L_ov) + 1):
        if u == 0 and not r0_intact_at_start:
            continue
        if u == len(L_ov) and l_touches_end and (r_crosses_end or R_ov[-1]["end_ms"] >= ov_end - 300):
            continue

        tL_end = L_ov[u - 1]["end_ms"] if u > 0 else ov_start
        L_drop_start = L_ov[u]["start_ms"] if u < len(L_ov) else ov_end
        if u > 0 and not (ov_start + 150 <= tL_end <= ov_end - 200):
            continue

        pos_L = startsL[u]
        mapped_R = map_L_to_R(pairs, pos_L, metaR) if (0 < u < len(L_ov) and match_ratio >= 0.35) else None

        for v in range(0, len(R_ov) + 1):
            if u == 0 and v == 0 and r0_intact_at_start:
                score = 1.0 + 0.5
                if best_l1 is None or score > best_l1[0]:
                    best_l1 = (score, 0, 0, ov_start, R_ov[0]["start_ms"])
                continue
            if v == len(R_ov) and (r_crosses_end or R_ov[-1]["end_ms"] >= ov_end - 300):
                continue

            tR_start = R_ov[v]["start_ms"] if v < len(R_ov) else ov_end
            R_drop_end = R_ov[v - 1]["end_ms"] if v > 0 else ov_start
            if v < len(R_ov) and not (ov_start + 150 <= tR_start <= ov_end - 200):
                continue

            # 交接处的公共静默区间 [silence_lo, silence_hi]：
            # 同时约束“不重复保留同一句”(tR_start >= tL_end - 200) 与“不双侧同丢同一句”(L_drop_start >= R_drop_end - 200)
            silence_lo = max(tL_end, R_drop_end)
            silence_hi = min(tR_start, L_drop_start)
            shared_gap = silence_hi - silence_lo
            if shared_gap < -200:
                continue

            # 只要不是纯尾部静默交接，检查交接点处两侧句界在时间与文本锚点上的同步性
            dt_candidates = []
            if u < len(L_ov) and v < len(R_ov):
                dt_candidates.append(abs(L_ov[u]["start_ms"] - tR_start))
            if u > 0 and v > 0:
                dt_candidates.append(abs(R_ov[v - 1]["end_ms"] - tL_end))
            time_sync = min(dt_candidates) if dt_candidates else 0
            if dt_candidates and time_sync > 450:
                continue
            if 0 < u < len(L_ov) and v < len(R_ov):
                pos_R = startsR[v]
                if mapped_R is not None and abs(mapped_R - pos_R) > 3:
                    continue

            t_handoff = (silence_lo + silence_hi) // 2
            early_score = (ov_end - t_handoff) / ov_len
            pause_bonus = min(max(shared_gap, 0), 2000) / 4000.0
            sync_bonus = (450 - time_sync) / 900.0
            score = early_score + pause_bonus + sync_bonus
            if best_l1 is None or score > best_l1[0]:
                best_l1 = (score, u, v, tL_end, tR_start)

    if best_l1 is not None:
        _, u, v, tL_end, tR_start = best_l1
        l_desc = L_ov[u - 1]["text"][:15] if u > 0 else "<ov_start_silence>"
        r_desc = R_ov[v]["text"][:15] if v < len(R_ov) else "<ov_end_silence>"
        log = (
            f"L1_CUE_HANDOFF@{tL_end}->{tR_start}ms "
            f"L_keep={u}/{len(L_ov)}('{l_desc}') "
            f"R_from={v}/{len(R_ov)}('{r_desc}')"
        )
        return L_ov[:u] + R_ov[v:], log

    # --- Level 2: 单侧超长融合 cue（一侧在重叠区内有句界，另一侧单条超长 cue 跨过该句界） ---
    if match_ratio >= 0.30 and pairs:
        l_internal = [
            u for u in range(1, len(L_ov))
            if ov_start + 500 <= L_ov[u - 1]["end_ms"] <= ov_end - 500
        ]
        r_internal = [
            v for v in range(1, len(R_ov))
            if ov_start + 500 <= R_ov[v]["start_ms"] <= ov_end - 500
        ]

        # 2R: L 有内部句界 u，越过首句后尽早借 L 的真实句界时间戳切开 R 的超长 cue
        if l_internal and (not r_internal or len(L_ov) > len(R_ov)):
            for u in l_internal:
                pos_L = startsL[u]
                pos_R = map_L_to_R(pairs, pos_L, metaR)
                if pos_R is not None and 0 < pos_R < len(sR):
                    rc_idx = metaR[pos_R]["cue_idx"]
                    k_in_rc = metaR[pos_R]["k"]
                    rc = R_ov[rc_idx]
                    _, imap_rc = norm_with_map(rc["text"])
                    raw_cut = raw_cut_pos(rc["text"], imap_rc, k_in_rc)
                    tail_text = rc["text"][raw_cut:].strip()
                    borrowed_start = max(L_ov[u]["start_ms"], L_ov[u - 1]["end_ms"])
                    if tail_text and borrowed_start < rc["end_ms"]:
                        out = list(L_ov[:u])
                        out.append(dict(rc, start_ms=borrowed_start, text=tail_text))
                        out.extend(R_ov[rc_idx + 1 :])
                        log = (
                            f"L2R_BORROW_TIME@{borrowed_start}ms "
                            f"L_end='{L_ov[u-1]['text'][:12]}' | R_split='{rc['text'][:12]}...->...{tail_text[:15]}'"
                        )
                        return out, log

        # 2L: R 有内部句界 v，越过首句后尽早借 R 的真实句界时间戳切开 L 的超长 cue
        if r_internal:
            for v in r_internal:
                pos_R = startsR[v]
                pos_L = map_R_to_L(pairs, pos_R, metaL)
                if pos_L is not None and 0 < pos_L < len(sL):
                    lc_idx = metaL[pos_L - 1]["cue_idx"]
                    k_in_lc = metaL[pos_L - 1]["k"] + 1
                    lc = L_ov[lc_idx]
                    _, imap_lc = norm_with_map(lc["text"])
                    raw_cut = raw_cut_pos(lc["text"], imap_lc, k_in_lc)
                    head_text = lc["text"][:raw_cut].strip()
                    borrowed_end = min(R_ov[v]["start_ms"], R_ov[v - 1]["end_ms"])
                    if head_text and lc["start_ms"] < borrowed_end:
                        out = list(L_ov[:lc_idx])
                        out.append(dict(lc, end_ms=borrowed_end, text=head_text))
                        out.extend(R_ov[v:])
                        log = (
                            f"L2L_BORROW_TIME@{borrowed_end}ms "
                            f"L_split='{head_text[-15:]}' | R_start='{R_ov[v]['text'][:12]}'"
                        )
                        return out, log

    # --- Level 3: 双侧同时超长 cue 跨满整个 [ov_start, ov_end]（后缀-前缀锚点缝合 + 重叠窗有界时间映射） ---
    if match_ratio >= 0.30 and len(pairs) >= 2:
        i_first, j_first = pairs[0]
        i_last, j_last = pairs[-1]
        span_R = max(j_last - j_first, 1)
        # 在公共重叠子串中间挑选锚点（优先选标点断句处）
        best_pair = None
        for idx_p, (iL, jR) in enumerate(pairs):
            alpha = (jR - j_first) / span_R
            if not (0.15 <= alpha <= 0.85):
                continue
            punct_bonus = 0.25 if (metaL[iL]["after_punct"] or metaR[jR]["after_punct"]) else 0.0
            center_score = 1.0 - abs(alpha - 0.5) * 2.0 + punct_bonus
            if best_pair is None or center_score > best_pair[0]:
                best_pair = (center_score, iL, jR, alpha)
        if best_pair is None:
            mid_p = len(pairs) // 2
            iL, jR = pairs[mid_p]
            alpha = (jR - j_first) / span_R
            best_pair = (0.0, iL, jR, alpha)

        _, iL, jR, alpha = best_pair
        lc_idx = metaL[iL]["cue_idx"]
        rc_idx = metaR[jR]["cue_idx"]
        lc = L_ov[lc_idx]
        rc = R_ov[rc_idx]

        # 时间戳严格锁死在重叠窗 [t_ov0, t_ov1] ⊆ [ov_start, ov_end] 内，绝不跨全句插值
        t_ov0 = max(ov_start, lc["start_ms"], rc["start_ms"])
        t_ov1 = min(ov_end, lc["end_ms"], rc["end_ms"])
        if t_ov1 <= t_ov0:
            t_ov0, t_ov1 = ov_start, ov_end
        t_split = int(round(t_ov0 + alpha * (t_ov1 - t_ov0)))

        _, imap_lc = norm_with_map(lc["text"])
        _, imap_rc = norm_with_map(rc["text"])
        raw_cut_L = raw_cut_pos(lc["text"], imap_lc, metaL[iL]["k"] + 1)
        raw_cut_R = raw_cut_pos(rc["text"], imap_rc, metaR[jR]["k"] + 1)

        head_text = lc["text"][:raw_cut_L].strip()
        tail_text = rc["text"][raw_cut_R:].strip()

        out = list(L_ov[:lc_idx])
        if head_text:
            out.append(dict(lc, end_ms=max(t_split, lc["start_ms"] + 100), text=head_text))
        if tail_text:
            out.append(dict(rc, start_ms=min(t_split, rc["end_ms"] - 100), text=tail_text))
        out.extend(R_ov[rc_idx + 1 :])
        log = (
            f"L3_SUFFIX_PREFIX_SPLICE@{t_split}ms(alpha={alpha:.2f}) "
            f"L_head='...{head_text[-12:]}' + R_tail='{tail_text[:12]}...'"
        )
        return out, log

    # --- Level 4: 兜底（重叠区文本完全发散时，在中点附近保守交接，宁重勿漏） ---
    l_keep = [c for c in L_ov if (c["start_ms"] + c["end_ms"]) // 2 <= mid]
    r_keep = [c for c in R_ov if (c["start_ms"] + c["end_ms"]) // 2 > mid]
    return l_keep + r_keep, f"L4_FALLBACK@{mid}ms (match_ratio={match_ratio:.2f})"


def merge(slices: list[list[dict]], offsets_ms: list[int], ovl_ms: int):
    """重叠区单点交接 + 4 级退避合并。
    返回 (merged_cues, seam_logs, collapse_cnt, regress_cnt)。"""
    merged: list[dict] = []
    seam_logs, collapse_cnt, regress_cnt = [], 0, 0
    for i, cues in enumerate(slices):
        if cues and all(not c.get("spk") for c in cues):
            collapse_cnt += 1
            seam_logs.append(f"[slice{i}] COLLAPSE suspected: {len(cues)} cues all missing spk")
        if i == 0:
            merged.extend(cues)
            continue
        ov_start, ov_end = offsets_ms[i], offsets_ms[i] + ovl_ms
        L_pre = [c for c in merged if c["end_ms"] <= ov_start]
        L_ov = [c for c in merged if c["end_ms"] > ov_start]
        R_ov = [c for c in cues if c["start_ms"] < ov_end]
        R_post = [c for c in cues if c["start_ms"] >= ov_end]

        if not L_ov or not R_ov:
            merged = L_pre + L_ov + R_ov + R_post
            seam_logs.append(f"[seam@{ov_start}ms] EMPTY_OVL L_ov={len(L_ov)} R_ov={len(R_ov)}")
            continue

        spliced, log_msg = splice_seam(L_ov, R_ov, ov_start, ov_end)
        merged = L_pre + spliced + R_post
        seam_logs.append(f"[seam@{ov_start}..{ov_end}ms] {log_msg}")

    for a, b in zip(merged, merged[1:]):
        if b["start_ms"] < a["start_ms"]:
            regress_cnt += 1
    return merged, seam_logs, collapse_cnt, regress_cnt


def report(name, cues, dur_ms):
    total_txt = sum(len(norm(c.get("text", ""))) for c in cues)
    last_end = cues[-1]["end_ms"] if cues else 0
    cov = last_end / dur_ms * 100 if dur_ms else 0
    spk = len({c.get("spk") for c in cues if c.get("spk")})
    print(f"[{name}] cues={len(cues)} text_chars={total_txt} speakers={spk} last_end={last_end}ms coverage={cov:.1f}%")
    return cues


def verify_overlong_cases(seg_cues: list[list[dict]]):
    """用接缝③ (570..580s) 的真实转写构造 3 类超长台词压测：
      - Case 2R: 右侧单条 16.0s 超长 cue [570.11s, 586.01s] 跨满重叠区并延伸到重叠区后，左侧正常断句
      - Case 2L: 左侧单条 13.8s 超长 cue [566.01s, 579.81s] 从重叠区前跨满整个重叠区，右侧正常断句
      - Case 3:  双侧同时为单条超长 cue（[566.01s, 579.81s] × [570.11s, 586.01s]），重叠区内双侧均无断句
    """
    ov_start, ov_end = 570_000, 580_000
    L_ov = [c for c in seg_cues[2] if c["end_ms"] > ov_start]
    R_ov = [c for c in seg_cues[3] if c["start_ms"] < ov_end]
    R_post = [c for c in seg_cues[3] if c["start_ms"] >= ov_end]
    L_pre_tail = [c for c in seg_cues[2] if 565_000 <= c["start_ms"] and c["end_ms"] <= ov_start]

    L_all = L_pre_tail + L_ov
    L_fused = [{
        "start_ms": L_all[0]["start_ms"],
        "end_ms": L_all[-1]["end_ms"],
        "spk": "S15",
        "text": "，".join(c["text"] for c in L_all),
    }]
    R_all = R_ov + R_post[:2]
    R_fused = [{
        "start_ms": R_all[0]["start_ms"],
        "end_ms": R_all[-1]["end_ms"],
        "spk": "S01",
        "text": "".join(c["text"] for c in R_all),
    }]

    # 2R 用例：让右片单条 16s 超长 cue 在 570s 处缺损前导句（左片含跨 570s 的前导句），验证 L2R 借左片真实时间戳切分
    R_fused_cut = [{
        "start_ms": 570_000,
        "end_ms": R_all[-1]["end_ms"],
        "spk": "S01",
        "text": "没干了不好找，现在活少多了。" + "".join(c["text"] for c in R_all[1:]),
    }]

    print("== overlong stress tests (on seam 570..580s) ==")
    for label, l_in, r_in in [
        ("2R_intact_at_S_16s", L_ov, R_fused),
        ("2R_cut_at_S_16s", L_ov, R_fused_cut),
        ("2L_left_overlong_13.8s", L_fused, R_ov),
        ("3_both_overlong_no_gap", L_fused, R_fused),
    ]:
        out, log = splice_seam(l_in, r_in, ov_start, ov_end)
        regress = sum(1 for a, b in zip(out, out[1:]) if b["start_ms"] < a["start_ms"])
        print(f"  [{label}] {log} (regress={regress})")
        for c in out:
            print(f"    {c['start_ms']/1000:6.2f}-{c['end_ms']/1000:6.2f} [{c['spk']}] {c['text']}")


def main():
    default_src = "/mnt/d/MyData/Videos/BiliBili/BV1QNRVBZEGS-卧底探访去打工？躺平日结大神大调查！/卧底探访去打工？躺平日结大神大调查！.m4a"
    src = sys.argv[1] if len(sys.argv) > 1 else default_src
    req_limit_ms = int(sys.argv[2]) if len(sys.argv) > 2 else LIMIT_MS

    print("== decode ==")
    wav, dur_s, _ = decode_audio_16k(src, max_sec=req_limit_ms / 1000 + 5)
    dur_ms = int(dur_s * 1000)
    limit_ms = min(req_limit_ms, dur_ms)
    print(f"decoded {dur_s:.1f}s (16k mono), effective limit={limit_ms}ms")

    # 默认参数走已有 /tmp/_merge_*.json 缓存；自定义音频或参数按哈希隔离缓存，防止串读旧缓存
    is_default = (src == default_src and limit_ms == LIMIT_MS and SEG_MS == 200_000 and OVL_MS == 10_000)
    tag = "" if is_default else "_" + hashlib.md5(f"{src}:{limit_ms}:{SEG_MS}:{OVL_MS}".encode()).hexdigest()[:8]

    # 硬切 + 重叠
    slices, offsets = [], []
    pos, idx = 0, 0
    step = SEG_MS - OVL_MS
    while pos < limit_ms:
        end = min(pos + SEG_MS, limit_ms)
        slices.append((idx, pos / 1000, end / 1000))
        offsets.append(pos)
        pos += step
        idx += 1
        if end >= limit_ms:
            break
    print(f"== {len(slices)} slices: {[(i, f'{s:.0f}-{e:.0f}s') for i, s, e in slices]} ==")

    base = None
    if limit_ms <= 600_000:
        print("== baseline (single-shot) ==")
        base_cache = f"/tmp/_merge_base{tag}.json"
        if os.path.exists(base_cache):
            base = json.load(open(base_cache))
            report("baseline(cached)", base, limit_ms)
        else:
            base_wav = wav[: int(limit_ms / 1000 * 16000)]
            write_wav(f"/tmp/_merge_base{tag}.wav", base_wav)
            base = report("baseline", asr(f"/tmp/_merge_base{tag}.wav"), limit_ms)
            json.dump(base, open(base_cache, "w"))
    else:
        print(f"== baseline skipped (limit_ms={limit_ms} > 600000ms service max) ==")

    print("== per-slice ASR ==")
    seg_cues = []
    for i, s, e in slices:
        cache = f"/tmp/_merge_seg{i}{tag}.json"
        if os.path.exists(cache):
            cues = json.load(open(cache))
            print(f"    slice{i}: {len(cues)} cues (cached)")
        else:
            p = f"/tmp/_merge_seg{i}{tag}.wav"
            write_wav(p, wav[int(s * 16000): int(e * 16000)])
            cues = asr(p)
            for c in cues:  # 时间戳平移
                c["start_ms"] += offsets[i]
                c["end_ms"] += offsets[i]
            json.dump(cues, open(cache, "w"))
        seg_cues.append(cues)

    merged, logs, collapse_cnt, regress_cnt = merge(seg_cues, offsets, OVL_MS)
    report("merged", merged, limit_ms)
    print(f"collapse={collapse_cnt} regressions={regress_cnt}")
    print("== seam logs ==")
    for l in logs:
        print(" ", l)
    if base is not None:
        print("== seam windows: baseline vs merged ==")
        for off in offsets[1:]:
            lo, hi = off - 5000, off + 15000
            b_txt = " | ".join(c["text"][:40] for c in base if c["end_ms"] > lo and c["start_ms"] < hi)
            m_txt = " | ".join(c["text"][:40] for c in merged if c["end_ms"] > lo and c["start_ms"] < hi)
            print(f"-- around {off//1000}s --")
            print("  base:  ", b_txt)
            print("  merged:", m_txt)
    if is_default and len(seg_cues) >= 4:
        verify_overlong_cases(seg_cues)


if __name__ == "__main__":
    main()
