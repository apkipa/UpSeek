"""Dense-frame pipeline experiment: full decode -> 64x64 gray MAD fold ->
embed survivors -> whole-video medoid clustering -> clustered-index eval.
Small videos only."""
import glob, json, os, random, threading, time
os.environ.setdefault("HF_HUB_OFFLINE", "1")
import av
from av.codec.hwaccel import HWAccel
from av.video.reformatter import VideoReformatter
import numpy as np
import pynvml
import torch
import torch.nn.functional as F
import triton
import triton.language as tl
from PIL import Image
import transformers.models.qwen3_5.modeling_qwen3_5 as _qwen35_mod
from qwen_vl_utils.vision_process import smart_resize as pvi_smart_resize
from transformers.image_utils import SizeDict
from sentence_transformers import SentenceTransformer

# fla (flash-linear-attention) is installed and automatically activates Triton
# chunk_gated_delta_rule + FusedRMSNormGated; silence the causal_conv1d check warning
_qwen35_mod.is_fast_path_available = _qwen35_mod.is_flash_linear_attention_available()


@triton.jit
def _qwen35_rmsnorm_kernel(
    x_ptr, w1_fp32_ptr, out_ptr, eps,
    D: tl.constexpr,
):
    row = tl.program_id(0)
    offs = tl.arange(0, D)
    x = tl.load(x_ptr + row * D + offs).to(tl.float32)
    var = tl.sum(x * x, axis=0) / D
    rstd = tl.rsqrt(var + eps)
    w1 = tl.load(w1_fp32_ptr + offs)
    out = x * rstd * w1
    tl.store(out_ptr + row * D + offs, out.to(tl.bfloat16))


@triton.jit
def _vision_qkv_rope_permute_kernel(
    qkv_ptr, cos_ptr, sin_ptr,
    q_out_ptr, k_out_ptr, v_out_ptr,
    L,
    BLOCK_D: tl.constexpr, HALF_D: tl.constexpr,
):
    b = tl.program_id(0)
    l = tl.program_id(1)
    h = tl.program_id(2)
    offs_half = tl.arange(0, HALF_D)

    c1 = tl.load(cos_ptr + l * BLOCK_D + offs_half).to(tl.float32)
    c2 = tl.load(cos_ptr + l * BLOCK_D + HALF_D + offs_half).to(tl.float32)
    s1 = tl.load(sin_ptr + l * BLOCK_D + offs_half).to(tl.float32)
    s2 = tl.load(sin_ptr + l * BLOCK_D + HALF_D + offs_half).to(tl.float32)

    row_base = (b * L + l) * 3072
    q_base = row_base + h * BLOCK_D
    k_base = row_base + 1024 + h * BLOCK_D
    v_base = row_base + 2048 + h * BLOCK_D
    out_base = ((b * 16 + h) * L + l) * BLOCK_D

    q1 = tl.load(qkv_ptr + q_base + offs_half).to(tl.float32)
    q2 = tl.load(qkv_ptr + q_base + HALF_D + offs_half).to(tl.float32)
    tl.store(q_out_ptr + out_base + offs_half, (q1 * c1 - q2 * s1).to(tl.bfloat16))
    tl.store(q_out_ptr + out_base + HALF_D + offs_half, (q2 * c2 + q1 * s2).to(tl.bfloat16))

    k1 = tl.load(qkv_ptr + k_base + offs_half).to(tl.float32)
    k2 = tl.load(qkv_ptr + k_base + HALF_D + offs_half).to(tl.float32)
    tl.store(k_out_ptr + out_base + offs_half, (k1 * c1 - k2 * s1).to(tl.bfloat16))
    tl.store(k_out_ptr + out_base + HALF_D + offs_half, (k2 * c2 + k1 * s2).to(tl.bfloat16))

    offs_d = tl.arange(0, BLOCK_D)
    v_val = tl.load(qkv_ptr + v_base + offs_d)
    tl.store(v_out_ptr + out_base + offs_d, v_val)


@triton.jit
def _causal_conv1d_silu_blc_kernel(
    x_ptr, w_ptr, out_ptr,
    L, stride_b, stride_l,
    C: tl.constexpr, BLOCK_C: tl.constexpr,
):
    b = tl.program_id(0)
    l = tl.program_id(1)
    c_blk = tl.program_id(2)
    offs_c = c_blk * BLOCK_C + tl.arange(0, BLOCK_C)

    w0 = tl.load(w_ptr + offs_c * 4 + 0).to(tl.float32)
    w1 = tl.load(w_ptr + offs_c * 4 + 1).to(tl.float32)
    w2 = tl.load(w_ptr + offs_c * 4 + 2).to(tl.float32)
    w3 = tl.load(w_ptr + offs_c * 4 + 3).to(tl.float32)

    base_b = x_ptr + b * stride_b + offs_c
    acc = tl.load(base_b + l * stride_l).to(tl.float32) * w3
    if l >= 1:
        acc += tl.load(base_b + (l - 1) * stride_l).to(tl.float32) * w2
    if l >= 2:
        acc += tl.load(base_b + (l - 2) * stride_l).to(tl.float32) * w1
    if l >= 3:
        acc += tl.load(base_b + (l - 3) * stride_l).to(tl.float32) * w0

    out_val = acc * tl.sigmoid(acc)
    out_off = (b * L + l) * C + offs_c
    tl.store(out_ptr + out_off, out_val.to(tl.bfloat16))


@triton.jit
def _silu_mul_2d_kernel(
    gu_ptr, out_ptr,
    HALF_D: tl.constexpr, BLOCK_D: tl.constexpr,
):
    row = tl.program_id(0)
    col_blk = tl.program_id(1)
    offs = col_blk * BLOCK_D + tl.arange(0, BLOCK_D)
    base = row * (HALF_D * 2)
    g = tl.load(gu_ptr + base + offs).to(tl.float32)
    u = tl.load(gu_ptr + base + HALF_D + offs).to(tl.float32)
    res = (g * tl.sigmoid(g)) * u
    tl.store(out_ptr + row * HALF_D + offs, res.to(tl.bfloat16))

pynvml.nvmlInit()
GPU = pynvml.nvmlDeviceGetHandleByIndex(0)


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
            dec = None
            try:
                d = pynvml.nvmlDeviceGetDecoderUtilization(GPU)
                dec = d[0] if isinstance(d, (tuple, list)) else d
            except Exception:
                pass
            self.samples.append((u.gpu, mem, dec))
            time.sleep(self.interval)

    def stop(self):
        self._done.set()
        self.join()

    def report(self):
        if not self.samples:
            return "gpu=n/a"
        g = np.mean([s[0] for s in self.samples])
        mem = max(s[1] for s in self.samples)
        decs = [s[2] for s in self.samples if s[2]]
        d = f" dec~{np.mean(decs):.0f}%" if decs else ""
        return f"gpu~{g:.0f}%{d} vram_peak={mem}MiB"

SMALL_VIDS = ["terminal_string", "talk_show"]
DOC = "Describe the visual content of this video frame."
CROP_Q = "Find the video frame that contains this cropped region."
DIM = 256
TAUS = [0.88, 0.90, 0.92, 0.94, 0.96]
RES = 512            # height in px (16:9 -> 910x512)
MAD_TH = 3.0         # 64x64 gray mean-abs-diff vs current anchor -> fold if <=
MAX_GAP = 10.0       # seconds: force a survivor if no frame indexed for this long
STEP = 1             # evaluate every decoded frame (true un-skipped baseline)

model = SentenceTransformer("tencent/WeMM-Embedding-2B", trust_remote_code=True, device="cuda", local_files_only=True)
model[0].model.lm_head = None

_m0 = model[0]
_inner = _m0.model.model
_vis = _inner.visual
_txt = _inner.language_model
_ip = _m0.processor.image_processor
_txt.config.use_cache = False

# 1. Fuse Qwen3_5RMSNorm -> Triton _qwen35_rmsnorm_kernel preserving float32 (1 + weight)
for _mod in _inner.modules():
    if type(_mod).__name__ == "Qwen3_5RMSNorm":
        _w1_fp32 = (1.0 + _mod.weight.float()).contiguous()
        _mod.w1_fp32 = _w1_fp32
        def _rmsnorm_fwd(x, w=_w1_fp32, eps=_mod.eps):
            orig_shape = x.shape
            D = orig_shape[-1]
            x_2d = x.contiguous().view(-1, D)
            out = torch.empty_like(x_2d)
            _qwen35_rmsnorm_kernel[(x_2d.shape[0],)](x_2d, w, out, eps, D=D)
            return out.view(orig_shape)
        _mod.forward = _rmsnorm_fwd

# 2. Fuse Qwen3_5MLP (gate_proj + up_proj -> 1 GEMM + Triton _silu_mul_2d_kernel) with 0 extra VRAM
for _layer in _txt.layers:
    _mlp = _layer.mlp
    _gu_w = torch.cat([_mlp.gate_proj.weight, _mlp.up_proj.weight], dim=0).contiguous()
    _mlp.gate_proj.weight.untyped_storage().resize_(0)
    _mlp.up_proj.weight.untyped_storage().resize_(0)
    _mlp.gate_proj = _mlp.up_proj = None
    _mlp.gu_w = _gu_w
    def _mlp_fwd(x, m=_mlp):
        gu = F.linear(x, m.gu_w)
        n_rows = x.shape[0] * x.shape[1]
        mid = torch.empty((*x.shape[:-1], 6144), dtype=x.dtype, device=x.device)
        _silu_mul_2d_kernel[(n_rows, 6144 // 256)](gu, mid, HALF_D=6144, BLOCK_D=256)
        return m.down_proj(mid)
    _mlp.forward = _mlp_fwd

# 3. Fuse Qwen3_5GatedDeltaNet (in_proj_qkv+z+b+a -> 1 GEMM + Triton _causal_conv1d_silu_blc_kernel)
for _layer in _txt.layers:
    if _layer.layer_type == "linear_attention":
        _la = _layer.linear_attn
        _in_all_w = torch.cat([_la.in_proj_qkv.weight, _la.in_proj_z.weight, _la.in_proj_b.weight, _la.in_proj_a.weight], dim=0).contiguous()
        for _p in (_la.in_proj_qkv.weight, _la.in_proj_z.weight, _la.in_proj_b.weight, _la.in_proj_a.weight):
            _p.untyped_storage().resize_(0)
        _la.in_proj_qkv = _la.in_proj_z = _la.in_proj_b = _la.in_proj_a = None
        _la.in_all_w = _in_all_w
        _la.conv_w_contig = _la.conv1d.weight.squeeze(1).contiguous()
        _la.neg_A = (-_la.A_log.float().exp()).contiguous()
        def _la_fwd(hidden_states, cache_params=None, attention_mask=None, _l=_la, **kwargs):
            if attention_mask is not None:
                hidden_states = _qwen35_mod.apply_mask_to_padding_states(hidden_states, attention_mask)
            B, L, _ = hidden_states.shape
            proj_all = F.linear(hidden_states, _l.in_all_w)
            mixed_qkv = torch.empty((B, L, 6144), dtype=hidden_states.dtype, device=hidden_states.device)
            _causal_conv1d_silu_blc_kernel[(B, L, 6144 // 256)](
                proj_all, _l.conv_w_contig, mixed_qkv, L, proj_all.stride(0), proj_all.stride(1), C=6144, BLOCK_C=256
            )
            z = proj_all[:, :, 6144:8192].reshape(-1, _l.head_v_dim)
            b = proj_all[:, :, 8192:8208]
            a = proj_all[:, :, 8208:8224]
            q, k, v = torch.split(mixed_qkv, [2048, 2048, 2048], dim=-1)
            q = q.reshape(B, L, -1, _l.head_k_dim)
            k = k.reshape(B, L, -1, _l.head_k_dim)
            v = v.reshape(B, L, -1, _l.head_v_dim)
            beta = b.sigmoid()
            g = _l.neg_A * F.softplus(a.float() + _l.dt_bias)
            core_attn_out, _ = _l.chunk_gated_delta_rule(
                q, k, v, g=g, beta=beta, initial_state=None, output_final_state=False, use_qk_l2norm_in_kernel=True
            )
            core_attn_out = _l.norm(core_attn_out.reshape(-1, _l.head_v_dim), z).reshape(B, L, -1)
            return _l.out_proj(core_attn_out)
        _la.forward = _la_fwd

# 4. Vision Encoder fast path: cached per-grid pos_embeds & cos/sin + Triton _vision_qkv_rope_permute_kernel + batched SDPA
_vis_grid_cache = {}
for _blk in _vis.blocks:
    _attn = _blk.attn
    def _vis_attn_fwd(hidden_states, cu_seqlens, rotary_pos_emb=None, position_embeddings=None, _a=_attn, **kwargs):
        seq_length = hidden_states.shape[0]
        qkv = _a.qkv(hidden_states)
        cos_1, sin_1 = position_embeddings
        L = cos_1.shape[0]
        B = seq_length // L
        q_out = torch.empty((B, 16, L, 64), dtype=hidden_states.dtype, device=hidden_states.device)
        k_out = torch.empty((B, 16, L, 64), dtype=hidden_states.dtype, device=hidden_states.device)
        v_out = torch.empty((B, 16, L, 64), dtype=hidden_states.dtype, device=hidden_states.device)
        _vision_qkv_rope_permute_kernel[(B, L, 16)](
            qkv, cos_1, sin_1, q_out, k_out, v_out, L, BLOCK_D=64, HALF_D=32
        )
        ao = F.scaled_dot_product_attention(q_out, k_out, v_out, is_causal=False, scale=_a.scaling)
        return _a.proj(ao.transpose(1, 2).reshape(seq_length, 1024))
    _attn.forward = _vis_attn_fwd

def _fast_vis_fwd(hidden_states, grid_thw, **kwargs):
    B = grid_thw.shape[0]
    t0, gh, gw = int(grid_thw[0, 0]), int(grid_thw[0, 1]), int(grid_thw[0, 2])
    key = (t0, gh, gw)
    if key not in _vis_grid_cache:
        thw_1 = grid_thw[:1]
        b_idx, b_w = _qwen35_mod.get_vision_bilinear_indices_and_weights(
            thw_1, num_grid_per_side=_vis.num_grid_per_side, spatial_merge_size=_vis.config.spatial_merge_size, kwargs={}
        )
        pos_1 = (_vis.pos_embed(b_idx) * b_w[:, :, None]).sum(0).to(_vis.dtype).contiguous()
        pids_1 = _qwen35_mod.get_vision_position_ids(thw_1, _vis.spatial_merge_size, kwargs={})
        rpe_1 = _vis.rotary_pos_emb(pids_1).reshape(gh * gw, -1)
        emb_1 = torch.cat((rpe_1, rpe_1), dim=-1)
        cos_1 = emb_1.cos().contiguous()
        sin_1 = emb_1.sin().contiguous()
        _vis_grid_cache[key] = (pos_1, (cos_1, sin_1))
    pos_1, pos_emb_1 = _vis_grid_cache[key]
    L = gh * gw
    hs = _vis.patch_embed(hidden_states.to(_vis.dtype)).view(B, L, -1) + pos_1
    hs = hs.view(B * L, -1)
    for blk in _vis.blocks:
        hs = blk(hs, cu_seqlens=None, position_embeddings=pos_emb_1)
    merged = _vis.merger(hs)
    return _qwen35_mod.BaseModelOutputWithPooling(last_hidden_state=hs, pooler_output=merged)

_vis.forward = _fast_vis_fwd
torch.cuda.empty_cache()

_norm_mean = torch.tensor(_ip.image_mean, dtype=torch.float32, device="cuda").view(1, 3, 1, 1)
_norm_std = torch.tensor(_ip.image_std, dtype=torch.float32, device="cuda").view(1, 3, 1, 1)
_norm_scale = (1.0 / 255.0) / _norm_std
_norm_bias = -_norm_mean / _norm_std
_template_cache = {}
_doc_prompt = _m0.prompts.get("document", "") if hasattr(_m0, "prompts") and _m0.prompts else ""
if not _doc_prompt and hasattr(model, "prompts") and model.prompts:
    _doc_prompt = model.prompts.get("document", "")


def _get_cached_template(pil_img, text_str):
    W, H = pil_img.size
    key = (H, W, text_str)
    if key not in _template_cache:
        feat_1 = _m0.preprocess([{"image": pil_img, "text": text_str}])
        iids_1 = feat_1["input_ids"].to("cuda")
        am_1 = feat_1["attention_mask"].to("cuda")
        mmt_1 = feat_1["mm_token_type_ids"].to("cuda")
        thw_1 = feat_1["image_grid_thw"].to("cuda")
        rh = int(thw_1[0, 1].item()) * 16
        rw = int(thw_1[0, 2].item()) * 16
        with torch.inference_mode():
            base_emb_1 = _inner.get_input_embeddings()(iids_1)
            pids_1, _ = _inner.get_rope_index(iids_1, mmt_1, image_grid_thw=thw_1, attention_mask=am_1)
            cos_t1, sin_t1 = _txt.rotary_emb(base_emb_1, pids_1)
            img_mask_1 = (iids_1[0] == _inner.config.image_token_id).nonzero(as_tuple=False).squeeze(-1)
            img_start = int(img_mask_1[0].item())
            img_end = int(img_mask_1[-1].item()) + 1
        _template_cache[key] = (rh, rw, base_emb_1, img_start, img_end, cos_t1.contiguous(), sin_t1.contiguous())
    return _template_cache[key]


def resolve(vid):
    cfg = json.load(open("testdata/local_paths.json"))["videos"]
    p = next(v["path"] for v in cfg if v["id"] == vid)
    hits = sorted(glob.glob(p + "/*.mp4"))
    return hits[0] if hits else p


def target_wh(w0, h0, max_h=RES):
    if h0 <= max_h:
        return w0, h0
    return round(w0 * max_h / h0), max_h


def video_fps_frames(vid):
    """Two-tier extract:
    every evaluated frame -> 64x64 gray MAD vs current anchor; fold if
    mad <= MAD_TH and gap <= MAX_GAP. Uses two dedicated VideoReformatter
    instances (avoids SwsContext rebuild thrashing) and scales YUV->RGB24
    directly to 32-aligned target resolution in C libswscale."""
    path = resolve(vid)
    c = av.open(path)
    s = c.streams.video[0]
    if max(s.width, s.height) > 1920:
        c.close()
        c = av.open(path, hwaccel=HWAccel("cuda", allow_software_fallback=True))
        s = c.streams.video[0]
    else:
        s.thread_type = "AUTO"
    tw, th = target_wh(s.width, s.height, RES)
    ref_g = VideoReformatter()
    ref_rgb = VideoReformatter()
    survivors, anchor_g, n = [], None, 0
    folded_res, n_fold = [], 0
    last_pts = None
    t0, tc = time.time(), time.process_time()
    t_nd = t_crit = t_conv = t_samp = 0.0
    for fr in c.decode(s):
        n += 1
        if n % STEP:
            continue
        t1 = time.time()
        g64 = ref_g.reformat(fr, width=64, height=64, format='gray').to_ndarray().astype(np.float32)
        t_nd += time.time() - t1
        pts = float(fr.pts * fr.time_base) if fr.pts is not None else 0.0
        if anchor_g is not None:
            t1 = time.time()
            mad = float(np.abs(g64 - anchor_g).mean())
            forced = last_pts is not None and (pts - last_pts) > MAX_GAP
            t_crit += time.time() - t1
            if mad <= MAD_TH and not forced:
                t1 = time.time()
                n_fold += 1
                if len(folded_res) < 60:
                    folded_res.append((ref_rgb.reformat(fr, width=tw, height=th, format='rgb24', interpolation='BILINEAR').to_image(), pts))
                elif random.random() < 60 / n_fold:
                    folded_res[random.randrange(60)] = (ref_rgb.reformat(fr, width=tw, height=th, format='rgb24', interpolation='BILINEAR').to_image(), pts)
                t_samp += time.time() - t1
                continue
        anchor_g = g64
        t1 = time.time()
        img = ref_rgb.reformat(fr, width=tw, height=th, format='rgb24', interpolation='BILINEAR').to_image()
        t_conv += time.time() - t1
        survivors.append((img, pts))
        last_pts = pts
    c.close()
    wall = time.time() - t0
    prod_wall = wall - t_samp
    dec = prod_wall - (t_nd + t_crit + t_conv)
    print(f"{vid} ({tw}x{th}): decoded={n} eval={n//STEP} surv={len(survivors)} fold={1-len(survivors)/max(1,n//STEP):.0%} "
          f"prod_wall={prod_wall:.2f}s (eval_samp={t_samp:.2f}s) cpu={time.process_time()-tc:.1f}s | "
          f"decode~{dec:.2f}s g64={t_nd:.2f}s crit={t_crit:.2f}s surv_conv={t_conv:.2f}s", flush=True)
    return survivors, folded_res


def encode_documents_pipelined(items, batch_size=16, dim=DIM):
    """GPU-native batch encoder: groups same-resolution frames, runs GPU patchify
    (skipping redundant CPU BICUBIC resize when already 32-aligned), and executes
    the fused Vision + Qwen3.5 backbone with cached 3D M-RoPE embeddings and zero
    GPU-to-CPU synchronization stalls."""
    if not items:
        return np.empty((0, dim), dtype=np.float32)
    outs = [None] * len(items)
    # Group contiguous runs of same image size & text prompt
    groups = []
    for idx, it in enumerate(items):
        sz = it["image"].size
        txt = (_doc_prompt + it["text"]) if _doc_prompt else it["text"]
        if not groups or groups[-1][0] != (sz, txt):
            groups.append(((sz, txt), []))
        groups[-1][1].append((idx, it["image"], txt))

    with torch.inference_mode():
        for (_, txt), grp in groups:
            rh, rw, base_emb_1, img_start, img_end, cos_t1, sin_t1 = _get_cached_template(grp[0][1], txt)
            W0, H0 = grp[0][1].size
            h_bar, w_bar = pvi_smart_resize(H0, W0, factor=32)
            gh, gw = rh // 16, rw // 16
            for start in range(0, len(grp), batch_size):
                sub = grp[start:start + batch_size]
                B = len(sub)
                if (h_bar, w_bar) != (H0, W0):
                    arr = np.stack([np.asarray(x[1].resize((w_bar, h_bar), Image.BICUBIC)) for x in sub])
                else:
                    arr = np.stack([np.asarray(x[1]) for x in sub])
                x_img = torch.from_numpy(arr).to("cuda", non_blocking=True).permute(0, 3, 1, 2)
                if (h_bar, w_bar) != (rh, rw):
                    x_img = _ip.resize(x_img, SizeDict(height=rh, width=rw), resample=_ip.resample)
                x_img = x_img.to(torch.float32) * _norm_scale + _norm_bias
                x_img = x_img.reshape(B, 3, gh // 2, 2, 16, gw // 2, 2, 16).permute(0, 2, 5, 3, 6, 1, 4, 7)
                pv = x_img.unsqueeze(6).expand(-1, -1, -1, -1, -1, -1, 2, -1, -1).reshape(B * gh * gw, 1536)

                thw = torch.tensor([[1, gh, gw]] * B, dtype=torch.long, device="cuda")
                img_embeds = _vis(pv, thw).pooler_output
                inputs_embeds = base_emb_1.expand(B, -1, -1).clone()
                inputs_embeds[:, img_start:img_end, :] = img_embeds.view(B, img_end - img_start, -1)

                hs = inputs_embeds
                pos_emb = (cos_t1.expand(B, -1, -1), sin_t1.expand(B, -1, -1))
                for layer in _txt.layers:
                    hs = layer(hs, position_embeddings=pos_emb, attention_mask=None, use_cache=False)
                last_hs = F.normalize(_txt.norm(hs[:, -1, :]), p=2, dim=-1)[:, :dim]
                emb = F.normalize(last_hs, p=2, dim=-1).float().cpu().numpy()
                for (orig_idx, _, _), vec in zip(sub, emb):
                    outs[orig_idx] = vec
    return np.vstack(outs)


# ---- 1. dense decode + static fold ----
random.seed(7)
mon = GpuMon(); mon.start()
per_video, folded_samples = {}, {}
for vid in SMALL_VIDS:
    per_video[vid], folded_samples[vid] = video_fps_frames(vid)
mon.stop()
total = sum(len(v) for v in per_video.values())
print(f"survivors total={total} | {mon.report()}")

# ---- 2. embed survivors at RES ----
frames, meta = [], []
for vid in SMALL_VIDS:
    frames.extend(i for i, _ in per_video[vid])
    meta.extend((vid, t) for _, t in per_video[vid])
mon = GpuMon(); mon.start()
t0 = time.time()
emb_all = encode_documents_pipelined([{"image": f, "text": DOC} for f in frames], batch_size=16, dim=DIM)
et = time.time() - t0
mon.stop()
print(f"encoded {len(frames)} in {et:.1f}s ({et/len(frames)*1000:.0f} ms/frame) {mon.report()}")


# ---- 3. whole-video clustering (vectorized) ----
def cluster_whole_video(vecs, times, tau):
    """Whole-video greedy medoid-ball clustering on the n x n cosine matrix S.
    Vectorized pair selection: maintains medoid-to-medoid similarity matrix M
    with ineligible pairs masked to -1."""
    n = len(vecs)
    S = vecs @ vecs.T
    clusters = [[i] for i in range(n)]
    medoids = list(range(n))
    M = S.copy()
    np.fill_diagonal(M, -1.0)
    M[M < tau] = -1.0

    while len(clusters) > 1:
        idx = int(np.argmax(M))
        best_sim = float(M.flat[idx])
        if best_sim < tau:
            break
        k = len(clusters)
        a, b = divmod(idx, k)
        if a > b:
            a, b = b, a
        comb = clusters[a] + clusters[b]
        sub = S[np.ix_(comb, comb)]
        med = comb[int(np.argmax(sub.mean(axis=1)))]
        if float(S[med, comb].min()) < tau:
            M[a, b] = M[b, a] = -1.0
            continue
        clusters[a] = comb
        medoids[a] = med
        # update row/col a for new medoid, then remove b
        new_sims = S[med, medoids].copy()
        new_sims[new_sims < tau] = -1.0
        new_sims[a] = -1.0
        M[a, :] = new_sims
        M[:, a] = new_sims
        M = np.delete(np.delete(M, b, axis=0), b, axis=1)
        del clusters[b]
        del medoids[b]

    out = []
    for idxs, med in zip(clusters, medoids):
        sub_s = S[np.ix_(idxs, idxs)]
        min_pair = float(sub_s.min())
        min_med = float(S[med, idxs].min())
        ts = sorted(times[j] for j in idxs)
        out.append((med, ts, idxs, min_med, min_pair))
    return out


# Pre-encode query crops in batch so we can evaluate across all TAUS quickly
random.seed(7)
picks = random.sample(range(len(frames)), 10)
surv_crops = []
for i in picks:
    w, h = frames[i].size
    surv_crops.append({"image": frames[i].crop((int(w*0.05), int(h*0.05), int(w*0.55), int(h*0.55))), "text": CROP_Q})
surv_q_embs = encode_documents_pipelined(surv_crops, batch_size=16, dim=DIM)
surv_queries = [(i, meta[i][0], meta[i][1], surv_q_embs[k]) for k, i in enumerate(picks)]

fold_meta, fold_crops = [], []
for vid in SMALL_VIDS:
    for img, pts in folded_samples[vid][:15]:
        w, h = img.size
        fold_meta.append((vid, pts))
        fold_crops.append({"image": img.crop((int(w*0.05), int(h*0.05), int(w*0.55), int(h*0.55))), "text": CROP_Q})
fold_q_embs = encode_documents_pipelined(fold_crops, batch_size=16, dim=DIM)
fold_queries = [(vid, pts, fold_q_embs[k]) for k, (vid, pts) in enumerate(fold_meta)]

for tau in TAUS:
    t_c0 = time.time()
    ce, cm = [], []
    off = 0
    per_vid_stats = []
    for vid in SMALL_VIDS:
        n = len(per_video[vid])
        v_emb, v_ts = emb_all[off:off+n], [t for _, t in per_video[vid]]
        off += n
        cls = cluster_whole_video(v_emb, v_ts, tau)
        spans = [c[1][-1] - c[1][0] for c in cls]
        min_pairs = [c[4] for c in cls]
        per_vid_stats.append(f"{vid}:{n}->{len(cls)}(maxSpan={max(spans):.0f}s,minPair={min(min_pairs):.2f})")
        for med, ts, idxs, min_med, min_pair in cls:
            ce.append(v_emb[med])
            cm.append((vid, ts, med, off - n + np.array(idxs)))
    t_cluster = (time.time() - t_c0) * 1000
    ce = np.array(ce)

    hits = cover = 0
    for i, vid, sec, qe in surv_queries:
        sims = ce @ qe; order = np.argsort(-sims)[:3]
        top = [(cm[j], float(sims[j])) for j in order]
        hits += any(c[0] == vid for c, _ in top)
        cover += any(c[0] == vid and any(abs(t-sec) <= 15 for t in c[1]) for c, _ in top)

    fh = fc_ = 0
    f_misses = []
    for vid, pts, qe in fold_queries:
        sims = ce @ qe; order = np.argsort(-sims)[:3]
        top = [(cm[j], float(sims[j])) for j in order]
        fh += any(c[0] == vid for c, _ in top)
        cov = any(c[0] == vid and any(abs(t-pts) <= 15 for t in c[1]) for c, _ in top)
        fc_ += cov
        if not cov and tau == 0.92:
            full = np.argsort(-sims)
            cr = next((r for r, j in enumerate(full, 1)
                       if cm[j][0] == vid and any(abs(t-pts) <= 15 for t in cm[j][1])), None)
            cr_sim = float(sims[full[cr-1]]) if cr else -1.0
            # also find nearest survivor in time for this folded frame
            v_surv_idx = [idx for idx, (v, _) in enumerate(meta) if v == vid]
            nearest_i = min(v_surv_idx, key=lambda idx: abs(meta[idx][1] - pts))
            own_cl = next((j for j, c in enumerate(cm) if nearest_i in c[3]), None)
            top1_j = int(order[0])
            f_prev_to_top1 = float(emb_all[nearest_i] @ ce[top1_j])
            f_misses.append(
                f"    FOLD-MISS {vid}@{pts:.2f}s nearestSurv={meta[nearest_i][1]:.2f}s "
                f"covRank={cr}(sim={cr_sim:.3f}) ownClusterRank={int(np.where(full==own_cl)[0][0])+1}(sim={float(sims[own_cl]):.3f}) "
                f"fullFrameSim(nearestSurv,top1Med)={f_prev_to_top1:.3f} "
                f"top3={[(c[0], [round(x, 2) for x in c[1]][:5], round(s,3)) for c,s in top]}"
            )

    print(f"\n[TAU={tau:.2f}] {len(frames)}->{len(ce)} ({len(frames)/len(ce):.2f}x, {t_cluster:.1f}ms) "
          f"| {' '.join(per_vid_stats)} "
          f"| surv_q: hit={hits}/10 cov={cover}/10 | fold_q: hit={fh}/{len(fold_queries)} cov={fc_}/{len(fold_queries)}")
    if tau == 0.92:
        for i, vid, sec, qe in surv_queries:
            sims = ce @ qe; order = np.argsort(-sims)[:3]
            top = [(cm[j], float(sims[j])) for j in order]
            full = np.argsort(-sims)
            cov_rank = next((r for r, j in enumerate(full, 1)
                             if cm[j][0] == vid and any(abs(t-sec) <= 15 for t in cm[j][1])), None)
            own = next((r for r, j in enumerate(full, 1) if i in cm[j][3]), None)
            print(f"    {vid}@{sec:.2f}s covRank={cov_rank} ownCluster={own} "
                  f"-> {[(c[0], [round(x, 2) for x in c[1]][:5], round(s,3)) for c,s in top]}")
        for m in f_misses:
            print(m)
