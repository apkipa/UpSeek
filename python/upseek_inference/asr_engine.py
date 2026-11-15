"""MOSS-Transcribe-Diarize 0.9B inference engine.

Validated kernel-level optimizations (see docs/plans/EXPERIMENTS_ASR.md):
in-place QKV / Gate+Up weight fusion (0 extra VRAM), Triton Split-K GQA
Flash-Decoding, fused QKNorm+RoPE+KV-write / Add+RMSNorm / SwiGLU, static
KV cache, and 32-step batched single-graph CUDAGraph replay.
~300-365 end-to-end tok/s on RTX 5080 vs ~41 tok/s stock generate()."""
import os
import threading
import time
from collections.abc import Callable

os.environ.setdefault("HF_HUB_OFFLINE", "1")
import numpy as np
import torch
import torch.nn.functional as F
import triton
import triton.language as tl
from transformers import AutoModelForCausalLM, AutoProcessor
from transformers.models.qwen3.modeling_qwen3 import apply_rotary_pos_emb

from .common import (
    GpuMon,
    InferenceCancelled,
    acquire_with_cancel,
    check_cancel,
    trim_trailing_silence,
    vram_used_mib,
)
from .models import ASR_MODEL_ID, ASR_MODEL_REVISION

MODEL_ID = ASR_MODEL_ID
MODEL_REVISION = ASR_MODEL_REVISION
DEFAULT_PROMPT = (
    "请将音频转写为文本，每一段需以起始时间戳和说话人编号"
    "（[S01]、[S02]、[S03]…）开头，正文为对应的语音内容，"
    "并在段末标注结束时间戳，以清晰标明该段语音范围。"
)


def _parse_ts_chars(chars: list[str]) -> float | None:
    if not chars:
        return None
    dots = 0
    digits = 0
    for ch in chars:
        if "0" <= ch <= "9":
            digits += 1
        elif ch == ".":
            dots += 1
            if dots > 1:
                return None
        else:
            return None
    return float("".join(chars)) if digits > 0 else None


def _parse_spk_chars(chars: list[str]) -> str | None:
    if len(chars) < 2 or chars[0] != "S":
        return None
    for ch in chars[1:]:
        if not ("0" <= ch <= "9"):
            return None
    return "".join(chars)


def parse_transcript(transcript: str, default_speaker: str | None = "S01") -> list[dict]:
    """O(N) single-pass parser for `[start][Sxx]text[end]` (and `[start]text[end]`
    when MOSS omits speaker labels on continuous speech, OpenMOSS #40 / PR #42)."""
    segments: list[dict] = []
    # States: 0=SEEK_START, 1=READ_START, 2=EXPECT_SPK, 3=READ_SPK, 4=READ_TEXT, 5=READ_END, 6=AFTER_END
    state = 0
    tok: list[str] = []
    text_buf: list[str] = []
    pending_ws: list[str] = []
    cur_start: float | None = None
    cur_end: float | None = None
    end_tok = ""
    cur_spk: str | None = None

    def reset() -> None:
        nonlocal state, cur_start, cur_end, end_tok, cur_spk
        state = 0
        tok.clear()
        text_buf.clear()
        pending_ws.clear()
        cur_start = None
        cur_end = None
        end_tok = ""
        cur_spk = None

    def emit_current() -> None:
        if cur_start is not None and cur_end is not None and cur_spk is not None and cur_end >= cur_start:
            txt = "".join(text_buf).strip()
            if txt:
                segments.append({
                    "start_ms": round(cur_start * 1000),
                    "end_ms": round(cur_end * 1000),
                    "spk": cur_spk,
                    "text": txt,
                })
        reset()

    for ch in transcript:
        if state == 0:  # SEEK_START
            if ch == "[":
                tok.clear()
                state = 1
        elif state == 1:  # READ_START
            if ch == "]":
                ts = _parse_ts_chars(tok)
                tok.clear()
                if ts is None:
                    reset()
                else:
                    cur_start = ts
                    state = 2
            elif ("0" <= ch <= "9" or ch == ".") and len(tok) < 32:
                tok.append(ch)
            else:
                reset()
                if ch == "[":
                    state = 1
        elif state == 2:  # EXPECT_SPK
            if ch == "[":
                tok.clear()
                state = 3
            elif ch.isspace():
                pass
            elif default_speaker is not None:
                cur_spk = default_speaker
                text_buf.clear()
                text_buf.append(ch)
                state = 4
            else:
                reset()
        elif state == 3:  # READ_SPK
            if ch == "]":
                spk = _parse_spk_chars(tok)
                ts2 = _parse_ts_chars(tok) if spk is None else None
                if spk is not None:
                    cur_spk = spk
                    text_buf.clear()
                    tok.clear()
                    state = 4
                elif ts2 is not None:
                    # `[end_ts][next_start_ts]` (mid-stream slice or empty `[0.0][1.0]` span):
                    # re-synchronize on `ts2` as the new segment start.
                    cur_start = ts2
                    tok.clear()
                    state = 2
                elif default_speaker is not None and len(tok) > 0:
                    cur_spk = default_speaker
                    text_buf.clear()
                    text_buf.append("[")
                    text_buf.extend(tok)
                    text_buf.append("]")
                    tok.clear()
                    state = 4
                else:
                    reset()
            elif (ch in ("S", ".") or ("0" <= ch <= "9")) and len(tok) < 32:
                tok.append(ch)
            elif ch == "[":
                reset()
                state = 1
            elif default_speaker is not None:
                # Non-speaker literal bracket at start of unlabelled segment (e.g. `[0.0][笑声]你好[1.0]`)
                cur_spk = default_speaker
                text_buf.clear()
                text_buf.append("[")
                text_buf.extend(tok)
                text_buf.append(ch)
                tok.clear()
                state = 4
            else:
                reset()
        elif state == 4:  # READ_TEXT
            if ch == "[":
                tok.clear()
                state = 5
            else:
                text_buf.append(ch)
        elif state == 5:  # READ_END
            if ch == "]":
                end_ts = _parse_ts_chars(tok)
                if end_ts is not None and cur_start is not None and end_ts >= cur_start:
                    cur_end = end_ts
                    end_tok = "".join(tok)
                    pending_ws.clear()
                    state = 6
                else:
                    text_buf.append("[")
                    text_buf.extend(tok)
                    text_buf.append("]")
                    state = 4
                tok.clear()
            elif ("0" <= ch <= "9" or ch == ".") and len(tok) < 32:
                tok.append(ch)
            elif ch == "[":
                text_buf.append("[")
                text_buf.extend(tok)
                tok.clear()
            else:
                text_buf.append("[")
                text_buf.extend(tok)
                text_buf.append(ch)
                tok.clear()
                state = 4
        elif state == 6:  # AFTER_END
            if ch == "[":
                if "".join(text_buf).strip():
                    emit_current()
                    state = 1
                else:
                    # Empty `[0.00][S01][0.06]` followed by `[`: `0.06` may be the start of the next segment
                    new_start = cur_end
                    reset()
                    cur_start = new_start
                    state = 3
            elif ch.isspace():
                pending_ws.append(ch)
            else:
                text_buf.append("[")
                text_buf.append(end_tok)
                text_buf.append("]")
                text_buf.extend(pending_ws)
                text_buf.append(ch)
                pending_ws.clear()
                cur_end = None
                end_tok = ""
                state = 4

    if state == 6:
        emit_current()
    return segments


def _trailing_empty_marker_start(text: str, min_markers: int = 24) -> int | None:
    """If `text` ends with >= `min_markers` consecutive empty `[ts]` / `[Sxx]`
    brackets with zero spoken text in between, return the char offset where that
    trailing empty-marker run starts (preserving any preceding segment's closing
    `[end_ts]`); otherwise return None."""
    first_l = text.find("[")
    last_r = text.rfind("]")
    if first_l < 0 or last_r <= first_l:
        return None
    suffix = text[last_r + 1 :].lstrip()
    if suffix and (not suffix.startswith("[") or not all(c in "S.0123456789" for c in suffix[1:])):
        return None

    # Check if spoken text appeared right before `first_l` (after any mid-token `]`)
    prefix_r = text.rfind("]", 0, first_l)
    lead = text[prefix_r + 1 : first_l] if prefix_r >= 0 else text[:first_l]
    awaiting_end_ts = bool(lead.strip())

    run_start = first_l
    consecutive = 0
    i = first_l
    while i <= last_r:
        ch = text[i]
        if ch == "[":
            r = text.find("]", i + 1, last_r + 1)
            if r < 0:
                awaiting_end_ts = False
                consecutive = 0
                i += 1
                continue
            inner = list(text[i + 1 : r])
            is_ts = _parse_ts_chars(inner) is not None
            is_spk = False if is_ts else (_parse_spk_chars(inner) is not None)
            if is_ts or is_spk:
                if awaiting_end_ts and is_ts:
                    # Closing `[end_ts]` of preceding spoken text — keep it!
                    awaiting_end_ts = False
                    consecutive = 0
                    run_start = r + 1
                else:
                    awaiting_end_ts = False
                    if consecutive == 0:
                        run_start = i
                    consecutive += 1
            else:
                # Literal bracket content like `[笑声]` or `[2024年]`
                awaiting_end_ts = True
                consecutive = 0
            i = r + 1
        elif ch.isspace():
            i += 1
        else:
            awaiting_end_ts = True
            consecutive = 0
            i += 1

    if consecutive >= min_markers:
        return 0 if first_l == 0 and run_start == 0 else run_start
    return None


def detect_token_loop(
    tail_ids: list[int],
    decode_fn: Callable[[list[int]], str],
) -> int | None:
    """Detect degenerate autoregressive loops in the trailing token window.

    Returns the number of trailing tokens to discard (> 0) when either:
    1. An exact periodic token loop (1 <= period <= 64, span >= max(64, 4*p))
       is active at the end of `tail_ids` (keeps a single period copy).
    2. `tail_ids` (>= 128 tokens) ends with >= 24 consecutive empty `[ts]` /
       `[Sxx]` markers with zero spoken words (OpenMOSS #63 / HF #27)."""
    n = len(tail_ids)
    if n < 64:
        return None
    max_p = min(64, n // 4)
    for p in range(1, max_p + 1):
        span = max(64, 4 * p)
        if span <= n and tail_ids[-span + p :] == tail_ids[-span : -p]:
            start = n - p
            while start > 0 and tail_ids[start - 1] == tail_ids[start - 1 + p]:
                start -= 1
            return n - (start + p)
    if n >= 128:
        tail_text = decode_fn(tail_ids)
        run_start = _trailing_empty_marker_start(tail_text)
        if run_start is not None:
            if run_start == 0:
                return n
            lo, hi = 0, n
            while lo < hi:
                mid = (lo + hi) // 2
                if len(decode_fn(tail_ids[:mid])) >= run_start:
                    hi = mid
                else:
                    lo = mid + 1
            return max(1, n - lo)
    return None


@triton.jit
def _add_rmsnorm_kernel(
    x_ptr, res_ptr, w_ptr, out_ptr, eps,
    BLOCK_D: tl.constexpr,
):
    offs = tl.arange(0, BLOCK_D)
    x = tl.load(x_ptr + offs).to(tl.float32) + tl.load(res_ptr + offs).to(tl.float32)
    tl.store(x_ptr + offs, x.to(tl.bfloat16))
    var = tl.sum(x * x, axis=0) / BLOCK_D
    rstd = tl.rsqrt(var + eps)
    w = tl.load(w_ptr + offs).to(tl.float32)
    h = x * rstd * w
    tl.store(out_ptr + offs, h.to(tl.bfloat16))


@triton.jit
def _qknorm_rope_kv_kernel(
    qkv_ptr, q_w_ptr, k_w_ptr, cos_ptr, sin_ptr, pos_ptr,
    q_out_ptr, k_cache_ptr, v_cache_ptr,
    max_seq, eps,
    BLOCK_D: tl.constexpr, HALF_D: tl.constexpr,
):
    pid = tl.program_id(0)
    pos = tl.load(pos_ptr)
    offs_half = tl.arange(0, HALF_D)
    c = tl.load(cos_ptr + pos * BLOCK_D + offs_half).to(tl.float32)
    s = tl.load(sin_ptr + pos * BLOCK_D + offs_half).to(tl.float32)

    if pid < 16:
        base = pid * BLOCK_D
        x1 = tl.load(qkv_ptr + base + offs_half).to(tl.float32)
        x2 = tl.load(qkv_ptr + base + HALF_D + offs_half).to(tl.float32)
        var = (tl.sum(x1 * x1, axis=0) + tl.sum(x2 * x2, axis=0)) / BLOCK_D
        rstd = tl.rsqrt(var + eps)
        w1 = tl.load(q_w_ptr + offs_half).to(tl.float32)
        w2 = tl.load(q_w_ptr + HALF_D + offs_half).to(tl.float32)
        x1 = x1 * rstd * w1
        x2 = x2 * rstd * w2
        o1 = x1 * c - x2 * s
        o2 = x2 * c + x1 * s
        tl.store(q_out_ptr + base + offs_half, o1.to(tl.bfloat16))
        tl.store(q_out_ptr + base + HALF_D + offs_half, o2.to(tl.bfloat16))
    else:
        kv_head = pid - 16
        k_base = 2048 + kv_head * BLOCK_D
        x1 = tl.load(qkv_ptr + k_base + offs_half).to(tl.float32)
        x2 = tl.load(qkv_ptr + k_base + HALF_D + offs_half).to(tl.float32)
        var = (tl.sum(x1 * x1, axis=0) + tl.sum(x2 * x2, axis=0)) / BLOCK_D
        rstd = tl.rsqrt(var + eps)
        w1 = tl.load(k_w_ptr + offs_half).to(tl.float32)
        w2 = tl.load(k_w_ptr + HALF_D + offs_half).to(tl.float32)
        x1 = x1 * rstd * w1
        x2 = x2 * rstd * w2
        o1 = x1 * c - x2 * s
        o2 = x2 * c + x1 * s
        kc_offset = (kv_head * max_seq + pos) * BLOCK_D
        tl.store(k_cache_ptr + kc_offset + offs_half, o1.to(tl.bfloat16))
        tl.store(k_cache_ptr + kc_offset + HALF_D + offs_half, o2.to(tl.bfloat16))
        v_base = 3072 + kv_head * BLOCK_D
        offs_d = tl.arange(0, BLOCK_D)
        v_val = tl.load(qkv_ptr + v_base + offs_d)
        tl.store(v_cache_ptr + kc_offset + offs_d, v_val)


@triton.jit
def _flash_decode_gqa_stage1(
    q_ptr, k_cache_ptr, v_cache_ptr, pos_ptr,
    mid_o_ptr, mid_m_ptr, mid_l_ptr,
    max_seq, scale,
    BLOCK_N: tl.constexpr, SPLIT_SIZE: tl.constexpr, BLOCK_D: tl.constexpr,
):
    kv_head = tl.program_id(0)
    split_idx = tl.program_id(1)
    seq_len = tl.load(pos_ptr) + 1
    start_n = split_idx * SPLIT_SIZE
    if start_n >= seq_len:
        return
    end_n = tl.minimum(start_n + SPLIT_SIZE, seq_len)
    offs_d = tl.arange(0, BLOCK_D)
    h0 = kv_head * 2
    h1 = h0 + 1
    q0 = tl.load(q_ptr + h0 * BLOCK_D + offs_d).to(tl.float32) * scale
    q1 = tl.load(q_ptr + h1 * BLOCK_D + offs_d).to(tl.float32) * scale

    m0 = -float("inf")
    l0 = 0.0
    acc0 = tl.zeros([BLOCK_D], dtype=tl.float32)
    m1 = -float("inf")
    l1 = 0.0
    acc1 = tl.zeros([BLOCK_D], dtype=tl.float32)
    kv_base = kv_head * max_seq * BLOCK_D

    for cur_n in range(start_n, end_n, BLOCK_N):
        offs_n = cur_n + tl.arange(0, BLOCK_N)
        mask = offs_n < end_n
        kv_offs = kv_base + offs_n[:, None] * BLOCK_D + offs_d[None, :]
        k = tl.load(k_cache_ptr + kv_offs, mask=mask[:, None], other=0.0).to(tl.float32)
        v = tl.load(v_cache_ptr + kv_offs, mask=mask[:, None], other=0.0).to(tl.float32)

        qk0 = tl.where(mask, tl.sum(k * q0[None, :], axis=1), -float("inf"))
        new_m0 = tl.maximum(m0, tl.max(qk0, axis=0))
        alpha0 = tl.exp(m0 - new_m0)
        p0 = tl.exp(qk0 - new_m0)
        acc0 = acc0 * alpha0 + tl.sum(p0[:, None] * v, axis=0)
        l0 = l0 * alpha0 + tl.sum(p0, axis=0)
        m0 = new_m0

        qk1 = tl.where(mask, tl.sum(k * q1[None, :], axis=1), -float("inf"))
        new_m1 = tl.maximum(m1, tl.max(qk1, axis=0))
        alpha1 = tl.exp(m1 - new_m1)
        p1 = tl.exp(qk1 - new_m1)
        acc1 = acc1 * alpha1 + tl.sum(p1[:, None] * v, axis=0)
        l1 = l1 * alpha1 + tl.sum(p1, axis=0)
        m1 = new_m1

    num_splits = tl.num_programs(1)
    slot0 = h0 * num_splits + split_idx
    slot1 = h1 * num_splits + split_idx
    tl.store(mid_o_ptr + slot0 * BLOCK_D + offs_d, acc0)
    tl.store(mid_m_ptr + slot0, m0)
    tl.store(mid_l_ptr + slot0, l0)
    tl.store(mid_o_ptr + slot1 * BLOCK_D + offs_d, acc1)
    tl.store(mid_m_ptr + slot1, m1)
    tl.store(mid_l_ptr + slot1, l1)


@triton.jit
def _flash_decode_stage2(
    mid_o_ptr, mid_m_ptr, mid_l_ptr, pos_ptr, out_ptr,
    SPLIT_SIZE: tl.constexpr, NUM_SPLITS: tl.constexpr, BLOCK_D: tl.constexpr,
):
    head_idx = tl.program_id(0)
    seq_len = tl.load(pos_ptr) + 1
    offs_s = tl.arange(0, NUM_SPLITS)
    offs_d = tl.arange(0, BLOCK_D)
    valid = (offs_s * SPLIT_SIZE) < seq_len
    slot = head_idx * NUM_SPLITS + offs_s
    m_s = tl.load(mid_m_ptr + slot, mask=valid, other=-float("inf"))
    l_s = tl.load(mid_l_ptr + slot, mask=valid, other=0.0)
    o_s = tl.load(mid_o_ptr + slot[:, None] * BLOCK_D + offs_d[None, :], mask=valid[:, None], other=0.0)
    m_max = tl.max(m_s, axis=0)
    scale_s = tl.where(valid, tl.exp(m_s - m_max), 0.0)
    l_sum = tl.sum(l_s * scale_s, axis=0)
    out = tl.sum(o_s * scale_s[:, None], axis=0) / l_sum
    tl.store(out_ptr + head_idx * BLOCK_D + offs_d, out.to(tl.bfloat16))


@triton.jit
def _silu_mul_kernel(gu_ptr, out_ptr, HALF_N: tl.constexpr, BLOCK: tl.constexpr):
    pid = tl.program_id(0)
    offs = pid * BLOCK + tl.arange(0, BLOCK)
    g = tl.load(gu_ptr + offs).to(tl.float32)
    u = tl.load(gu_ptr + HALF_N + offs).to(tl.float32)
    res = (g * tl.sigmoid(g)) * u
    tl.store(out_ptr + offs, res.to(tl.bfloat16))


class AsrEngine:
    """Stateful MOSS engine: one GPU decode graph, serialize via `lock`."""

    # MAX_SEQ must satisfy: MAX_SEQ // SPLIT_SIZE is a power of two (tl.arange constraint
    # in the flash-decode reduction kernel). Valid ladder: 8192, 16384, 32768, ...
    MAX_SEQ = 32768
    MAX_AUDIO_S = 600.0  # service contract: reject longer audio (Go side splits >10min)
    SPLIT_SIZE = 256
    REPLAY_BATCH = 32  # decode-graph replays per EOS/cancel checkpoint

    def __init__(self, model_id=MODEL_ID, device="cuda", revision=None):
        if revision is None and model_id == MODEL_ID:
            revision = MODEL_REVISION
        self.model_id = model_id
        self._lock = threading.Lock()
        t0 = time.time()
        vram_before = vram_used_mib()

        self.processor = AutoProcessor.from_pretrained(
            model_id,
            revision=revision,
            trust_remote_code=True,
            local_files_only=True,
        )
        self.model = AutoModelForCausalLM.from_pretrained(
            model_id,
            revision=revision,
            trust_remote_code=True,
            dtype=torch.bfloat16,
            attn_implementation="sdpa",
            local_files_only=True,
        ).to(device).eval()

        lm = self.lm = self.model.model.language_model
        self.eps = lm.config.rms_norm_eps
        self.n_layers = lm.config.num_hidden_layers
        self.n_heads = lm.config.num_attention_heads
        self.n_kv = lm.config.num_key_value_heads
        self.head_dim = lm.config.head_dim
        self.scale = self.head_dim ** -0.5

        # Fuse QKV (2048+1024+1024=4096) and Gate+Up (3072+3072=6144) in-place, free originals (0 extra VRAM)
        self.qkv_weights, self.gu_weights = [], []
        for _layer in lm.layers:
            _sa, _mlp = _layer.self_attn, _layer.mlp
            self.qkv_weights.append(torch.cat([_sa.q_proj.weight, _sa.k_proj.weight, _sa.v_proj.weight], dim=0).contiguous())
            self.gu_weights.append(torch.cat([_mlp.gate_proj.weight, _mlp.up_proj.weight], dim=0).contiguous())
            for _p in (_sa.q_proj.weight, _sa.k_proj.weight, _sa.v_proj.weight, _mlp.gate_proj.weight, _mlp.up_proj.weight):
                _p.untyped_storage().resize_(0)
            _sa.q_proj = _sa.k_proj = _sa.v_proj = None
            _mlp.gate_proj = _mlp.up_proj = None
        torch.cuda.empty_cache()

        self.n_params = (
            sum(p.numel() for p in self.model.parameters() if p.untyped_storage().size() > 0)
            + sum(w.numel() for w in self.qkv_weights)
            + sum(w.numel() for w in self.gu_weights)
        )
        self.param_mib = (
            sum(p.numel() * p.element_size() for p in self.model.parameters() if p.untyped_storage().size() > 0)
            + sum(w.numel() * w.element_size() for w in self.qkv_weights)
            + sum(w.numel() * w.element_size() for w in self.gu_weights)
        ) // 2**20

        NUM_SPLITS = self.NUM_SPLITS = self.MAX_SEQ // self.SPLIT_SIZE
        dev = torch.device(device)
        self.k_cache = torch.zeros((self.n_layers, 1, self.n_kv, self.MAX_SEQ, self.head_dim), dtype=torch.bfloat16, device=dev)
        self.v_cache = torch.zeros((self.n_layers, 1, self.n_kv, self.MAX_SEQ, self.head_dim), dtype=torch.bfloat16, device=dev)
        pos_ids_all = torch.arange(self.MAX_SEQ, device=dev).unsqueeze(0)
        cos_all, sin_all = lm.rotary_emb(self.k_cache[0, :, 0, :, :], pos_ids_all)
        self.cos_all = cos_all.squeeze(0).contiguous()
        self.sin_all = sin_all.squeeze(0).contiguous()

        self.cur_token = torch.zeros((1, 1), dtype=torch.long, device=dev)
        self.cur_pos = torch.zeros((1,), dtype=torch.long, device=dev)
        self.step_idx = torch.zeros((1,), dtype=torch.long, device=dev)
        self.out_tokens = torch.zeros((self.MAX_SEQ,), dtype=torch.long, device=dev)

        self.h_buf = torch.empty((1, 1, 1024), dtype=torch.bfloat16, device=dev)
        self.q_buf = torch.empty((1, self.n_heads, 1, self.head_dim), dtype=torch.bfloat16, device=dev)
        self.mid_o = torch.empty((self.n_heads, NUM_SPLITS, self.head_dim), dtype=torch.float32, device=dev)
        self.mid_m = torch.empty((self.n_heads, NUM_SPLITS), dtype=torch.float32, device=dev)
        self.mid_l = torch.empty((self.n_heads, NUM_SPLITS), dtype=torch.float32, device=dev)
        self.attn_out = torch.empty((1, 1, 2048), dtype=torch.bfloat16, device=dev)
        self.mlp_mid = torch.empty((1, 1, 3072), dtype=torch.bfloat16, device=dev)

        # Warm up all Triton kernels, then capture single-step decode into one CUDA Graph
        _cap_stream = torch.cuda.Stream()
        _cap_stream.wait_stream(torch.cuda.current_stream())
        with torch.cuda.stream(_cap_stream), torch.inference_mode():
            for _ in range(3):
                self.cur_pos.fill_(0)
                self.step_idx.fill_(0)
                self._decode_one_step()
        torch.cuda.current_stream().wait_stream(_cap_stream)
        self._decode_graph = torch.cuda.CUDAGraph()
        self.cur_pos.fill_(0)
        self.step_idx.fill_(0)
        with torch.cuda.graph(self._decode_graph, stream=_cap_stream), torch.inference_mode():
            self._decode_one_step()
        # Warm up GPU STFT & Whisper encoder once
        with torch.inference_mode():
            _w_feat = self.processor.feature_extractor(
                [np.zeros(16000, dtype=np.float32)], sampling_rate=16000,
                return_tensors="pt", device="cuda",
            )["input_features"].to("cuda", torch.bfloat16)
            _ = self.model.model.get_audio_features(
                _w_feat, torch.tensor([13], device=dev), torch.tensor([0], device=dev),
            )
            del _w_feat
        torch.cuda.synchronize()

        self.load_stats = {
            "load_s": round(time.time() - t0, 1),
            "params_m": round(self.n_params / 1e6, 1),
            "weight_mib": int(self.param_mib),
            "alloc_mib": int(torch.cuda.memory_allocated() // 2**20),
            "vram_before_mib": vram_before,
            "vram_after_mib": vram_used_mib(),
        }

    def _decode_one_step(self):
        lm = self.lm
        eps = self.eps
        x = lm.embed_tokens(self.cur_token)
        h = F.rms_norm(x, (1024,), lm.layers[0].input_layernorm.weight, eps)
        for i, layer in enumerate(lm.layers):
            sa = layer.self_attn
            mlp = layer.mlp
            qkv = F.linear(h, self.qkv_weights[i])
            _qknorm_rope_kv_kernel[(24,)](
                qkv, sa.q_norm.weight, sa.k_norm.weight, self.cos_all, self.sin_all, self.cur_pos,
                self.q_buf, self.k_cache[i], self.v_cache[i], self.MAX_SEQ, eps, BLOCK_D=128, HALF_D=64
            )
            _flash_decode_gqa_stage1[(8, self.NUM_SPLITS)](
                self.q_buf, self.k_cache[i], self.v_cache[i], self.cur_pos, self.mid_o, self.mid_m, self.mid_l,
                self.MAX_SEQ, self.scale, BLOCK_N=64, SPLIT_SIZE=self.SPLIT_SIZE, BLOCK_D=128, num_warps=4
            )
            _flash_decode_stage2[(16,)](
                self.mid_o, self.mid_m, self.mid_l, self.cur_pos, self.attn_out,
                SPLIT_SIZE=self.SPLIT_SIZE, NUM_SPLITS=self.NUM_SPLITS, BLOCK_D=128, num_warps=4
            )
            o_out = sa.o_proj(self.attn_out)
            _add_rmsnorm_kernel[(1,)](x, o_out, layer.post_attention_layernorm.weight, self.h_buf, eps, BLOCK_D=1024)
            gu = F.linear(self.h_buf, self.gu_weights[i])
            _silu_mul_kernel[(12,)](gu, self.mlp_mid, HALF_N=3072, BLOCK=256)
            d_out = mlp.down_proj(self.mlp_mid)
            next_norm_w = lm.layers[i + 1].input_layernorm.weight if i + 1 < self.n_layers else lm.norm.weight
            _add_rmsnorm_kernel[(1,)](x, d_out, next_norm_w, self.h_buf, eps, BLOCK_D=1024)
            h = self.h_buf
        logits = self.model.lm_head(h)
        nxt = logits.argmax(dim=-1)
        self.out_tokens.index_copy_(0, self.step_idx, nxt.view(1))
        self.cur_token.copy_(nxt)
        self.cur_pos.add_(1)
        self.step_idx.add_(1)

    def transcribe(self, wav: np.ndarray, duration_s: float, decode_ms: float = 0.0,
                   hotwords=None, max_new_tokens=32768, cancel=None):
        """Transcribe a 16kHz mono float32 waveform. Returns contract dict +
        raw_text and stats. Serialized: one decode graph, one request at a time.
        `cancel` (threading.Event) aborts the lock wait or mid-decode."""
        if duration_s > self.MAX_AUDIO_S:
            raise ValueError(
                f"audio duration {duration_s:.1f}s exceeds limit {self.MAX_AUDIO_S:.0f}s "
                "(10-min cap is a service contract; longer audio must be split and merged upstream)"
            )
        trimmed = trim_trailing_silence(wav)
        if trimmed.size == 0:
            return {
                "segments": [],
                "raw_text": "",
                "stats": {
                    "duration_s": round(duration_s, 2),
                    "trimmed_duration_s": 0.0,
                    "audio_decode_ms": round(decode_ms, 1),
                    "silent_short_circuit": True,
                    "gen_tok": 0,
                    "speakers": [],
                    "monotonic": True,
                },
            }
        acquire_with_cancel(self._lock, cancel)
        try:
            mon = GpuMon(interval=0.05)
            mon.start()
            try:
                return self._transcribe_locked(
                    trimmed, duration_s, decode_ms, hotwords, max_new_tokens, cancel, mon
                )
            finally:
                mon.stop()
        finally:
            self._lock.release()

    def _transcribe_locked(self, wav, duration_s, decode_ms, hotwords, max_new_tokens, cancel, mon):
        check_cancel(cancel)
        trimmed_duration_s = len(wav) / 16000.0
        prompt = DEFAULT_PROMPT
        if hotwords:
            prompt = f"{DEFAULT_PROMPT}热词提示：{', '.join(hotwords)}"

        messages = [
            {
                "role": "user",
                "content": [
                    {"type": "audio", "audio": wav},
                    {"type": "text", "text": prompt},
                ],
            }
        ]
        text_prompt = self.processor.apply_chat_template(messages, tokenize=False, add_generation_prompt=True)

        torch.cuda.reset_peak_memory_stats()
        t0 = time.time()

        t_pre0 = time.time()
        inputs = self.processor(
            text=text_prompt,
            audio=[wav],
            max_length=131072,
            return_tensors="pt",
            audio_kwargs={"device": "cuda"},
        ).to("cuda")
        if "input_features" in inputs:
            inputs["input_features"] = inputs["input_features"].to(torch.bfloat16)
        torch.cuda.synchronize()
        t_pre = time.time() - t_pre0

        input_ids = inputs["input_ids"]
        prompt_len = int(input_ids.shape[1])
        if prompt_len >= self.MAX_SEQ - 2:
            raise ValueError(
                f"prompt_len={prompt_len} exceeds static MAX_SEQ={self.MAX_SEQ}; "
                "audio too long for this engine build"
            )
        eos_ids = self.model.generation_config.eos_token_id
        if isinstance(eos_ids, int):
            eos_ids = [eos_ids]
        eos_t = torch.tensor(eos_ids, device="cuda")

        lm = self.lm
        eps = self.eps
        n_heads, n_kv, head_dim = self.n_heads, self.n_kv, self.head_dim
        with torch.inference_mode():
            t_pf0 = time.time()
            inputs_embeds = self.model.model.get_input_embeddings()(input_ids)
            inputs_embeds = self.model.model.inject_audio_features(
                input_ids=input_ids,
                inputs_embeds=inputs_embeds,
                input_features=inputs["input_features"],
                audio_feature_lengths=inputs["audio_feature_lengths"],
                audio_chunk_mapping=inputs["audio_chunk_mapping"],
            )
            cos_p = self.cos_all[:prompt_len].unsqueeze(0)
            sin_p = self.sin_all[:prompt_len].unsqueeze(0)
            x = inputs_embeds
            for i, layer in enumerate(lm.layers):
                sa = layer.self_attn
                mlp = layer.mlp
                h = F.rms_norm(x, (1024,), layer.input_layernorm.weight, eps)
                qkv = F.linear(h, self.qkv_weights[i])
                q, k, v = qkv.split((2048, 1024, 1024), dim=-1)
                q = F.rms_norm(q.view(1, prompt_len, n_heads, head_dim), (head_dim,), sa.q_norm.weight, eps).transpose(1, 2)
                k = F.rms_norm(k.view(1, prompt_len, n_kv, head_dim), (head_dim,), sa.k_norm.weight, eps).transpose(1, 2)
                v = v.view(1, prompt_len, n_kv, head_dim).transpose(1, 2)
                q, k = apply_rotary_pos_emb(q, k, cos_p, sin_p)
                self.k_cache[i, :, :, :prompt_len, :].copy_(k)
                self.v_cache[i, :, :, :prompt_len, :].copy_(v)
                ao = F.scaled_dot_product_attention(q, k, v, is_causal=True, enable_gqa=True)
                x = x + sa.o_proj(ao.transpose(1, 2).reshape(1, prompt_len, n_heads * head_dim))
                h = F.rms_norm(x, (1024,), layer.post_attention_layernorm.weight, eps)
                gu = F.linear(h, self.gu_weights[i])
                g_proj, u_proj = gu.chunk(2, dim=-1)
                x = x + mlp.down_proj(F.silu(g_proj) * u_proj)
            x_last = F.rms_norm(x[:, -1:, :], (1024,), lm.norm.weight, eps)
            first_tok = self.model.lm_head(x_last).argmax(dim=-1)
            torch.cuda.synchronize()
            t_prefill = time.time() - t_pf0

            t_dec0 = time.time()
            self.out_tokens[0] = first_tok.view(())
            self.cur_token.copy_(first_tok)
            self.cur_pos.fill_(prompt_len)
            self.step_idx.fill_(1)

            max_steps = min(max_new_tokens, self.MAX_SEQ - prompt_len - 1)
            n_step = 1
            cancelled = False
            loop_broken = False
            next_loop_check = 256
            if not torch.isin(first_tok, eos_t).any().item():
                while n_step < max_steps:
                    if cancel is not None and cancel.is_set():
                        cancelled = True
                        break
                    batch_steps = min(self.REPLAY_BATCH, max_steps - n_step)
                    for _ in range(batch_steps):
                        self._decode_graph.replay()
                    n_step += batch_steps
                    if torch.isin(self.out_tokens[n_step - batch_steps : n_step], eos_t).any().item():
                        break
                    if n_step >= next_loop_check:
                        next_loop_check += 256
                        win_len = min(288, n_step)
                        tail_ids = self.out_tokens[n_step - win_len : n_step].tolist()
                        trim_n = detect_token_loop(
                            tail_ids,
                            lambda ids: self.processor.tokenizer.decode(ids, skip_special_tokens=True),
                        )
                        if trim_n is not None:
                            n_step = max(0, n_step - trim_n)
                            loop_broken = True
                            break
            torch.cuda.synchronize()
            t_decode = time.time() - t_dec0

        wall = time.time() - t0
        if cancelled:
            raise InferenceCancelled()

        hits = torch.nonzero(torch.isin(self.out_tokens[:n_step], eos_t), as_tuple=False)
        end_idx = int(hits[0].item()) + 1 if len(hits) else n_step
        gen_ids = self.out_tokens[:end_idx]
        n_tok = int(gen_ids.numel())
        raw_text = self.processor.tokenizer.decode(gen_ids, skip_special_tokens=True).strip()
        segs = parse_transcript(raw_text)

        monotonic = all(segs[i]["start_ms"] <= segs[i + 1]["start_ms"] for i in range(len(segs) - 1))
        rtf = wall / max(duration_s, 1e-6)
        stats = {
            "duration_s": round(duration_s, 2),
            "trimmed_duration_s": round(trimmed_duration_s, 2),
            "audio_decode_ms": round(decode_ms, 1),
            "preprocess_ms": round(t_pre * 1000, 1),
            "prefill_ms": round(t_prefill * 1000, 1),
            "decode_s": round(t_decode, 2),
            "wall_s": round(wall, 2),
            "prompt_tok": prompt_len,
            "gen_tok": n_tok,
            "loop_broken": loop_broken,
            "dec_tok_s": round(n_tok / max(t_decode, 1e-6), 1),
            "e2e_tok_s": round(n_tok / max(wall, 1e-6), 1),
            "rtf": round(rtf, 3),
            "realtime_x": round(1 / max(rtf, 1e-9), 1),
            "speakers": sorted({s["spk"] for s in segs}),
            "monotonic": bool(monotonic),
            "torch_peak_mib": int(torch.cuda.max_memory_allocated() // 2**20),
            **mon.stats(),
        }
        return {"segments": segs, "raw_text": raw_text, "stats": stats}
