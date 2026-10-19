"""Local benchmark & verification of OpenMOSS-Team/MOSS-Transcribe-Diarize (0.9B).
Measures: static/peak VRAM, GPU util, decode wall, generation wall, RTF,
timestamp monotonicity/coverage, speaker diarization (talk_show), hotword
effectiveness (terminal_string), and BGM behavior (anime_pv). Small videos only."""
import copy, glob, json, os, re, threading, time
os.environ.setdefault("HF_HUB_OFFLINE", "1")
import av
import numpy as np
import pynvml
import torch
import torch.nn.functional as F
import triton
import triton.language as tl
from transformers import AutoModelForCausalLM, AutoProcessor
from transformers.models.qwen3.modeling_qwen3 import apply_rotary_pos_emb

pynvml.nvmlInit()
GPU = pynvml.nvmlDeviceGetHandleByIndex(0)

MODEL_ID = "OpenMOSS-Team/MOSS-Transcribe-Diarize"
DEFAULT_PROMPT = (
    "请将音频转写为文本，每一段需以起始时间戳和说话人编号"
    "（[S01]、[S02]、[S03]…）开头，正文为对应的语音内容，"
    "并在段末标注结束时间戳，以清晰标明该段语音范围。"
)

_NUMBER = r"(?:\d+(?:\.\d+)?|\.\d+)"
_SEGMENT_START = re.compile(r"\[(%s)\]\[(S\d+)\]" % _NUMBER)
_TIMESTAMP = re.compile(r"\[(%s)\]" % _NUMBER)


class GpuMon(threading.Thread):
    def __init__(self, interval=0.1):
        super().__init__(daemon=True)
        self.interval = interval
        self.samples = []
        self._done = threading.Event()

    def run(self):
        while not self._done.is_set():
            u = pynvml.nvmlDeviceGetUtilizationRates(GPU)
            mem = pynvml.nvmlDeviceGetMemoryInfo(GPU).used // 2**20
            self.samples.append((u.gpu, mem))
            time.sleep(self.interval)

    def stop(self):
        self._done.set()
        self.join()

    def report(self):
        if not self.samples:
            return "gpu=n/a"
        g = np.mean([s[0] for s in self.samples])
        mem = max(s[1] for s in self.samples)
        return f"gpu~{g:.0f}% vram_peak={mem}MiB"


def resolve_audio(vid):
    cfg = json.load(open("testdata/local_paths.json"))["videos"]
    p = next(v["path"] for v in cfg if v["id"] == vid)
    for ext in ("*.m4a", "*.wav", "*.flac", "*.mp4"):
        hits = sorted(glob.glob(p + "/" + ext))
        if hits:
            return hits[0]
    return p


def decode_audio_16k(path, max_sec=None):
    """Decode audio stream to 16kHz mono float32 numpy array via PyAV."""
    t0 = time.time()
    c = av.open(path)
    if not c.streams.audio:
        c.close()
        return np.zeros(0, dtype=np.float32), 0.0, 0.0
    s = c.streams.audio[0]
    resampler = av.AudioResampler(format="fltp", layout="mono", rate=16000)
    chunks = []
    tot_samples = 0
    limit = int(max_sec * 16000) if max_sec else None
    for frame in c.decode(s):
        for rf in resampler.resample(frame):
            arr = rf.to_ndarray()[0]
            chunks.append(arr)
            tot_samples += len(arr)
        if limit and tot_samples >= limit:
            break
    if not (limit and tot_samples >= limit):
        for rf in resampler.resample(None):
            chunks.append(rf.to_ndarray()[0])
    c.close()
    wav = np.concatenate(chunks).astype(np.float32, copy=False) if chunks else np.zeros(0, dtype=np.float32)
    if limit and len(wav) > limit:
        wav = wav[:limit]
    wall = time.time() - t0
    return wav, len(wav) / 16000.0, wall


def parse_transcript(transcript):
    """Official FunASR/OpenMOSS parser for [start][Sxx]text[end]."""
    segments = []
    cursor = 0
    while True:
        start_match = _SEGMENT_START.search(transcript, cursor)
        if start_match is None:
            break
        text_start = start_match.end()
        candidate_cursor = text_start
        end_match = None
        while True:
            candidate = _TIMESTAMP.search(transcript, candidate_cursor)
            if candidate is None:
                break
            tail = candidate.end()
            next_start = _SEGMENT_START.match(transcript, tail)
            if next_start is None:
                ws_tail = tail
                while ws_tail < len(transcript) and transcript[ws_tail].isspace():
                    ws_tail += 1
                next_start = _SEGMENT_START.match(transcript, ws_tail)
                at_end = ws_tail == len(transcript)
            else:
                at_end = False
            if next_start is not None or at_end:
                end_match = candidate
                break
            candidate_cursor = candidate.end()
        if end_match is None:
            cursor = start_match.end()
            continue
        start = float(start_match.group(1))
        end = float(end_match.group(1))
        if end >= start:
            text = transcript[text_start:end_match.start()].strip()
            if text:
                segments.append({
                    "start_s": start,
                    "end_s": end,
                    "start_ms": int(round(start * 1000)),
                    "end_ms": int(round(end * 1000)),
                    "spk": start_match.group(2),
                    "text": text,
                })
        cursor = end_match.end()
    return segments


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


# ---- 1. Load model, fuse weights & build CUDA-graphed Flash-Decoding engine ----
vram_before = pynvml.nvmlDeviceGetMemoryInfo(GPU).used // 2**20
t_load0 = time.time()
processor = AutoProcessor.from_pretrained(MODEL_ID, trust_remote_code=True, local_files_only=True)
model = AutoModelForCausalLM.from_pretrained(
    MODEL_ID,
    trust_remote_code=True,
    dtype=torch.bfloat16,
    attn_implementation="sdpa",
    local_files_only=True,
).to("cuda").eval()

lm = model.model.language_model
eps = lm.config.rms_norm_eps
n_layers = lm.config.num_hidden_layers
n_heads = lm.config.num_attention_heads
n_kv = lm.config.num_key_value_heads
head_dim = lm.config.head_dim
scale = head_dim ** -0.5

# Fuse QKV (2048+1024+1024=4096) and Gate+Up (3072+3072=6144) in-place & free original weights (0 extra VRAM)
qkv_weights, gu_weights = [], []
for _layer in lm.layers:
    _sa, _mlp = _layer.self_attn, _layer.mlp
    qkv_weights.append(torch.cat([_sa.q_proj.weight, _sa.k_proj.weight, _sa.v_proj.weight], dim=0).contiguous())
    gu_weights.append(torch.cat([_mlp.gate_proj.weight, _mlp.up_proj.weight], dim=0).contiguous())
    for _p in (_sa.q_proj.weight, _sa.k_proj.weight, _sa.v_proj.weight, _mlp.gate_proj.weight, _mlp.up_proj.weight):
        _p.untyped_storage().resize_(0)
    _sa.q_proj = _sa.k_proj = _sa.v_proj = None
    _mlp.gate_proj = _mlp.up_proj = None
torch.cuda.empty_cache()

n_params = sum(p.numel() for p in model.parameters() if p.untyped_storage().size() > 0) + sum(w.numel() for w in qkv_weights) + sum(w.numel() for w in gu_weights)
param_mib = (
    sum(p.numel() * p.element_size() for p in model.parameters() if p.untyped_storage().size() > 0)
    + sum(w.numel() * w.element_size() for w in qkv_weights)
    + sum(w.numel() * w.element_size() for w in gu_weights)
) // 2**20
vram_weights = pynvml.nvmlDeviceGetMemoryInfo(GPU).used // 2**20
torch_weights = torch.cuda.memory_allocated() // 2**20

MAX_SEQ = 8192
SPLIT_SIZE = 256
NUM_SPLITS = MAX_SEQ // SPLIT_SIZE

k_cache = torch.zeros((n_layers, 1, n_kv, MAX_SEQ, head_dim), dtype=torch.bfloat16, device="cuda")
v_cache = torch.zeros((n_layers, 1, n_kv, MAX_SEQ, head_dim), dtype=torch.bfloat16, device="cuda")
pos_ids_all = torch.arange(MAX_SEQ, device="cuda").unsqueeze(0)
cos_all, sin_all = lm.rotary_emb(k_cache[0, :, 0, :, :], pos_ids_all)
cos_all = cos_all.squeeze(0).contiguous()
sin_all = sin_all.squeeze(0).contiguous()

cur_token = torch.zeros((1, 1), dtype=torch.long, device="cuda")
cur_pos = torch.zeros((1,), dtype=torch.long, device="cuda")
step_idx = torch.zeros((1,), dtype=torch.long, device="cuda")
out_tokens = torch.zeros((MAX_SEQ,), dtype=torch.long, device="cuda")

h_buf = torch.empty((1, 1, 1024), dtype=torch.bfloat16, device="cuda")
q_buf = torch.empty((1, n_heads, 1, head_dim), dtype=torch.bfloat16, device="cuda")
mid_o = torch.empty((n_heads, NUM_SPLITS, head_dim), dtype=torch.float32, device="cuda")
mid_m = torch.empty((n_heads, NUM_SPLITS), dtype=torch.float32, device="cuda")
mid_l = torch.empty((n_heads, NUM_SPLITS), dtype=torch.float32, device="cuda")
attn_out = torch.empty((1, 1, 2048), dtype=torch.bfloat16, device="cuda")
mlp_mid = torch.empty((1, 1, 3072), dtype=torch.bfloat16, device="cuda")


def _decode_one_step():
    x = lm.embed_tokens(cur_token)
    h = F.rms_norm(x, (1024,), lm.layers[0].input_layernorm.weight, eps)
    for i, layer in enumerate(lm.layers):
        sa = layer.self_attn
        mlp = layer.mlp
        qkv = F.linear(h, qkv_weights[i])
        _qknorm_rope_kv_kernel[(24,)](
            qkv, sa.q_norm.weight, sa.k_norm.weight, cos_all, sin_all, cur_pos,
            q_buf, k_cache[i], v_cache[i], MAX_SEQ, eps, BLOCK_D=128, HALF_D=64
        )
        _flash_decode_gqa_stage1[(8, NUM_SPLITS)](
            q_buf, k_cache[i], v_cache[i], cur_pos, mid_o, mid_m, mid_l,
            MAX_SEQ, scale, BLOCK_N=64, SPLIT_SIZE=SPLIT_SIZE, BLOCK_D=128, num_warps=4
        )
        _flash_decode_stage2[(16,)](
            mid_o, mid_m, mid_l, cur_pos, attn_out,
            SPLIT_SIZE=SPLIT_SIZE, NUM_SPLITS=NUM_SPLITS, BLOCK_D=128, num_warps=4
        )
        o_out = sa.o_proj(attn_out)
        _add_rmsnorm_kernel[(1,)](x, o_out, layer.post_attention_layernorm.weight, h_buf, eps, BLOCK_D=1024)
        gu = F.linear(h_buf, gu_weights[i])
        _silu_mul_kernel[(12,)](gu, mlp_mid, HALF_N=3072, BLOCK=256)
        d_out = mlp.down_proj(mlp_mid)
        next_norm_w = lm.layers[i + 1].input_layernorm.weight if i + 1 < n_layers else lm.norm.weight
        _add_rmsnorm_kernel[(1,)](x, d_out, next_norm_w, h_buf, eps, BLOCK_D=1024)
        h = h_buf
    logits = model.lm_head(h)
    nxt = logits.argmax(dim=-1)
    out_tokens.index_copy_(0, step_idx, nxt.view(1))
    cur_token.copy_(nxt)
    cur_pos.add_(1)
    step_idx.add_(1)


# Capture single-step decode into CUDA Graph
_cap_stream = torch.cuda.Stream()
_cap_stream.wait_stream(torch.cuda.current_stream())
with torch.cuda.stream(_cap_stream), torch.inference_mode():
    for _ in range(3):
        cur_pos.fill_(0)
        step_idx.fill_(0)
        _decode_one_step()
torch.cuda.current_stream().wait_stream(_cap_stream)
_decode_graph = torch.cuda.CUDAGraph()
cur_pos.fill_(0)
step_idx.fill_(0)
with torch.cuda.graph(_decode_graph, stream=_cap_stream), torch.inference_mode():
    _decode_one_step()
# Warm up GPU STFT & Whisper encoder once
with torch.inference_mode():
    _w_feat = processor.feature_extractor([np.zeros(16000, dtype=np.float32)], sampling_rate=16000, return_tensors="pt", device="cuda")["input_features"].to("cuda", torch.bfloat16)
    _ = model.model.get_audio_features(_w_feat, torch.tensor([13], device="cuda"), torch.tensor([0], device="cuda"))
    del _w_feat
torch.cuda.synchronize()

t_load = time.time() - t_load0
vram_after = pynvml.nvmlDeviceGetMemoryInfo(GPU).used // 2**20
print(f"Loaded {MODEL_ID} + CUDAGraph in {t_load:.1f}s | params={n_params/1e6:.1f}M ({param_mib}MiB bf16) | "
      f"weights_alloc={torch_weights}MiB (+896MiB static KV cache -> alloc={torch.cuda.memory_allocated()//2**20}MiB, "
      f"vram: {vram_before}->{vram_weights}->{vram_after}MiB)", flush=True)


def run_transcribe(vid, hotwords=None, max_new_tokens=6144, max_sec=None):
    path = resolve_audio(vid)
    wav, dur, t_dec = decode_audio_16k(path, max_sec=max_sec)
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
    text_prompt = processor.apply_chat_template(messages, tokenize=False, add_generation_prompt=True)

    torch.cuda.reset_peak_memory_stats()
    mon = GpuMon(interval=0.05); mon.start()
    t0, tc0 = time.time(), time.process_time()
    t_pre0 = time.time()
    inputs = processor(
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
    eos_ids = model.generation_config.eos_token_id
    if isinstance(eos_ids, int):
        eos_ids = [eos_ids]
    eos_t = torch.tensor(eos_ids, device="cuda")

    with torch.inference_mode():
        t_pf0 = time.time()
        inputs_embeds = model.model.get_input_embeddings()(input_ids)
        inputs_embeds = model.model.inject_audio_features(
            input_ids=input_ids,
            inputs_embeds=inputs_embeds,
            input_features=inputs["input_features"],
            audio_feature_lengths=inputs["audio_feature_lengths"],
            audio_chunk_mapping=inputs["audio_chunk_mapping"],
        )
        cos_p = cos_all[:prompt_len].unsqueeze(0)
        sin_p = sin_all[:prompt_len].unsqueeze(0)
        x = inputs_embeds
        for i, layer in enumerate(lm.layers):
            sa = layer.self_attn
            mlp = layer.mlp
            h = F.rms_norm(x, (1024,), layer.input_layernorm.weight, eps)
            qkv = F.linear(h, qkv_weights[i])
            q, k, v = qkv.split((2048, 1024, 1024), dim=-1)
            q = F.rms_norm(q.view(1, prompt_len, n_heads, head_dim), (head_dim,), sa.q_norm.weight, eps).transpose(1, 2)
            k = F.rms_norm(k.view(1, prompt_len, n_kv, head_dim), (head_dim,), sa.k_norm.weight, eps).transpose(1, 2)
            v = v.view(1, prompt_len, n_kv, head_dim).transpose(1, 2)
            q, k = apply_rotary_pos_emb(q, k, cos_p, sin_p)
            k_cache[i, :, :, :prompt_len, :].copy_(k)
            v_cache[i, :, :, :prompt_len, :].copy_(v)
            ao = F.scaled_dot_product_attention(q, k, v, is_causal=True, enable_gqa=True)
            x = x + sa.o_proj(ao.transpose(1, 2).reshape(1, prompt_len, n_heads * head_dim))
            h = F.rms_norm(x, (1024,), layer.post_attention_layernorm.weight, eps)
            gu = F.linear(h, gu_weights[i])
            g_proj, u_proj = gu.chunk(2, dim=-1)
            x = x + mlp.down_proj(F.silu(g_proj) * u_proj)
        x_last = F.rms_norm(x[:, -1:, :], (1024,), lm.norm.weight, eps)
        first_tok = model.lm_head(x_last).argmax(dim=-1)
        torch.cuda.synchronize()
        t_prefill = time.time() - t_pf0

        t_dec0 = time.time()
        out_tokens[0] = first_tok.view(())
        cur_token.copy_(first_tok)
        cur_pos.fill_(prompt_len)
        step_idx.fill_(1)

        max_steps = min(max_new_tokens, MAX_SEQ - prompt_len - 1)
        n_step = 1
        while n_step < max_steps:
            batch_steps = min(32, max_steps - n_step)
            for _ in range(batch_steps):
                _decode_graph.replay()
            n_step += batch_steps
            chunk = out_tokens[n_step - batch_steps : n_step]
            if torch.isin(chunk, eos_t).any().item():
                break
        torch.cuda.synchronize()
        t_decode = time.time() - t_dec0

    wall = time.time() - t0
    cpu = time.process_time() - tc0
    mon.stop()

    hits = torch.nonzero(torch.isin(out_tokens[:n_step], eos_t), as_tuple=False)
    end_idx = int(hits[0].item()) + 1 if len(hits) else n_step
    gen_ids = out_tokens[:end_idx]
    n_tok = int(gen_ids.numel())
    raw_text = processor.tokenizer.decode(gen_ids, skip_special_tokens=True).strip()
    segs = parse_transcript(raw_text)

    spks = sorted({s["spk"] for s in segs})
    monotonic = all(segs[i]["start_ms"] <= segs[i + 1]["start_ms"] for i in range(len(segs) - 1))
    span_str = f"{segs[0]['start_s']:.2f}s..{segs[-1]['end_s']:.2f}s" if segs else "none"
    rtf = wall / max(dur, 1e-6)
    hw_tag = f"+hotwords({len(hotwords)})" if hotwords else "no-hotwords"
    print(f"\n=== {vid} [{hw_tag}] dur={dur:.1f}s ===", flush=True)
    print(f"  decode={t_dec*1000:.0f}ms pre={t_pre*1000:.0f}ms prefill={t_prefill*1000:.0f}ms "
          f"dec_loop={t_decode:.2f}s ({n_tok/t_decode:.1f} dec_tok/s) | "
          f"gen_wall={wall:.2f}s cpu={cpu:.2f}s ({n_tok/wall:.1f} e2e_tok/s) | "
          f"RTF={rtf:.3f} ({1/rtf:.1f}x realtime) | prompt_tok={prompt_len} gen_tok={n_tok} | "
          f"{mon.report()} torch_peak={torch.cuda.max_memory_allocated()//2**20}MiB", flush=True)
    print(f"  segments={len(segs)} speakers={spks} monotonic={monotonic} covered_span={span_str}", flush=True)
    for s in segs[:40]:
        print(f"    [{s['start_s']:6.2f} -> {s['end_s']:6.2f}] [{s['spk']}] {s['text']}")
    if len(segs) > 40:
        print(f"    ... ({len(segs) - 44} middle segments omitted) ...")
        for s in segs[-4:]:
            print(f"    [{s['start_s']:6.2f} -> {s['end_s']:6.2f}] [{s['spk']}] {s['text']}")
    return segs, raw_text


# ---- 2. Run on talk_show (110.2s), anime_pv (71.4s), and 180s sub-clip of vlog_doc ----
run_transcribe("talk_show")
run_transcribe("talk_show", hotwords=["口口医生", "疑难门诊", "布洛芬", "头孢"])
run_transcribe("anime_pv")
run_transcribe("anime_pv", hotwords=["碧蓝航线", "绊爱", "Kizuna AI"])
run_transcribe("vlog_doc", max_sec=180.0, hotwords=["日结", "三和大神"])
