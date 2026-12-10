"""WeMM-Embedding-2B multimodal embedding engine.

Validated kernel-level optimizations (see docs/plans/EXPERIMENTS_VISUAL.md):
GPU-native patchify (skips redundant CPU BICUBIC when input is already
32-aligned), fused vision RoPE + single batched SDPA per layer (24 calls vs
384), fused GatedDeltaNet in_proj + [B,L,C]-layout causal conv1d+SiLU Triton
kernel, fp32-weight Qwen3_5 RMSNorm Triton kernel, fused MLP Gate+Up +
SwiGLU, cached per-(H,W,text) M-RoPE/template state, zero GPU->CPU sync.
Cosine fidelity vs stock model: 0.9982-0.9997.

Scope note: frame extraction and medoid clustering are Go-side stages; this
engine only exposes stateless batch embedding."""
import os
import threading
import time
from collections import OrderedDict

os.environ.setdefault("HF_HUB_OFFLINE", "1")
import numpy as np
import torch
import torch.nn.functional as F
import triton
import triton.language as tl
from PIL import Image
import transformers.models.qwen3_5.modeling_qwen3_5 as _qwen35_mod
from qwen_vl_utils.vision_process import smart_resize as pvi_smart_resize
from transformers.image_utils import SizeDict
from sentence_transformers import SentenceTransformer

from .common import GpuMon, acquire_with_cancel, check_cancel, vram_used_mib
from .models import VISUAL_MODEL_ID, VISUAL_MODEL_REVISION

# fla (flash-linear-attention) is installed and automatically activates Triton
# chunk_gated_delta_rule + FusedRMSNormGated; silence the causal_conv1d check warning
_qwen35_mod.is_fast_path_available = _qwen35_mod.is_flash_linear_attention_available()

MODEL_ID = VISUAL_MODEL_ID
MODEL_REVISION = VISUAL_MODEL_REVISION
MRL_DIMS = (64, 128, 256, 512, 1024, 2048)


class _GpuLRU(OrderedDict):
    """Bounded LRU for caches holding CUDA tensors — evicted entries drop
    references back to the torch allocator instead of leaking VRAM."""

    def __init__(self, cap):
        super().__init__()
        self._cap = cap

    def __getitem__(self, k):
        v = super().__getitem__(k)
        self.move_to_end(k)
        return v

    def __setitem__(self, k, v):
        super().__setitem__(k, v)
        self.move_to_end(k)
        while len(self) > self._cap:
            self.popitem(last=False)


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


class VisualEngine:
    """Stateful WeMM engine: template/grid caches + fused forward. Serialize via `lock`."""

    def __init__(self, model_id=MODEL_ID, device="cuda", revision=None):
        if revision is None and model_id == MODEL_ID:
            revision = MODEL_REVISION
        self.model_id = model_id
        self.device = device
        self._lock = threading.Lock()
        t0 = time.time()
        vram_before = vram_used_mib()

        self.model = SentenceTransformer(
            model_id,
            revision=revision,
            trust_remote_code=True,
            device=device,
            local_files_only=True,
        )
        self.model[0].model.lm_head = None

        _m0 = self._m0 = self.model[0]
        _inner = self._inner = _m0.model.model
        self._vis = _inner.visual
        self._txt = _inner.language_model
        self._ip = _m0.processor.image_processor
        self._txt.config.use_cache = False
        # /readyz exposes the model's token sequence ceiling alongside the MRL
        # dimensions (§6.4); text and image tokens share this position budget.
        self.MAX_SEQ = int(getattr(self._txt.config, "max_position_embeddings", 32768))

        # 1. Fuse Qwen3_5RMSNorm -> Triton kernel preserving float32 (1 + weight)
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

        # 2. Fuse Qwen3_5MLP (gate+up -> 1 GEMM + Triton SwiGLU) with 0 extra VRAM
        for _layer in self._txt.layers:
            _mlp = _layer.mlp
            _gu_w = torch.cat([_mlp.gate_proj.weight, _mlp.up_proj.weight], dim=0).contiguous()
            _mlp.gate_proj.weight.untyped_storage().resize_(0)
            _mlp.up_proj.weight.untyped_storage().resize_(0)
            _mlp.gate_proj = _mlp.up_proj = None
            _mlp.gu_w = _gu_w

            def _mlp_fwd(x, m=_mlp):
                gu = F.linear(x, m.gu_w)
                n_rows = int(np.prod(x.shape[:-1]))
                mid = torch.empty((*x.shape[:-1], 6144), dtype=x.dtype, device=x.device)
                _silu_mul_2d_kernel[(n_rows, 6144 // 256)](gu, mid, HALF_D=6144, BLOCK_D=256)
                return m.down_proj(mid)

            _mlp.forward = _mlp_fwd

        # 3. Fuse Qwen3_5GatedDeltaNet (in_proj_qkv+z+b+a -> 1 GEMM + Triton causal conv1d+SiLU)
        for _layer in self._txt.layers:
            if _layer.layer_type == "linear_attention":
                _la = _layer.linear_attn
                _in_all_w = torch.cat(
                    [_la.in_proj_qkv.weight, _la.in_proj_z.weight, _la.in_proj_b.weight, _la.in_proj_a.weight],
                    dim=0,
                ).contiguous()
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
                        proj_all, _l.conv_w_contig, mixed_qkv, L, proj_all.stride(0), proj_all.stride(1),
                        C=6144, BLOCK_C=256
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
                        q, k, v, g=g, beta=beta, initial_state=None, output_final_state=False,
                        use_qk_l2norm_in_kernel=True
                    )
                    core_attn_out = _l.norm(core_attn_out.reshape(-1, _l.head_v_dim), z).reshape(B, L, -1)
                    return _l.out_proj(core_attn_out)

                _la.forward = _la_fwd

        # 4. Vision encoder fast path: cached per-grid pos_embeds & cos/sin +
        #    Triton QKV-RoPE-permute + single batched SDPA per layer
        self._vis_grid_cache = _GpuLRU(64)
        for _blk in self._vis.blocks:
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

        self._vis.forward = self._fast_vis_fwd
        torch.cuda.empty_cache()

        self._norm_mean = torch.tensor(self._ip.image_mean, dtype=torch.float32, device=device).view(1, 3, 1, 1)
        self._norm_std = torch.tensor(self._ip.image_std, dtype=torch.float32, device=device).view(1, 3, 1, 1)
        self._norm_scale = (1.0 / 255.0) / self._norm_std
        self._norm_bias = -self._norm_mean / self._norm_std
        self._template_cache = _GpuLRU(128)
        self._doc_prompt = _m0.prompts.get("document", "") if hasattr(_m0, "prompts") and _m0.prompts else ""
        if not self._doc_prompt and hasattr(self.model, "prompts") and self.model.prompts:
            self._doc_prompt = self.model.prompts.get("document", "")

        self.load_stats = {
            "load_s": round(time.time() - t0, 1),
            "doc_prompt": self._doc_prompt,
            "alloc_mib": int(torch.cuda.memory_allocated() // 2**20),
            "vram_before_mib": vram_before,
            "vram_after_mib": vram_used_mib(),
        }

    def _fast_vis_fwd(self, hidden_states, grid_thw, **kwargs):
        _vis = self._vis
        B = grid_thw.shape[0]
        t0, gh, gw = int(grid_thw[0, 0]), int(grid_thw[0, 1]), int(grid_thw[0, 2])
        key = (t0, gh, gw)
        if key not in self._vis_grid_cache:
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
            self._vis_grid_cache[key] = (pos_1, (cos_1, sin_1))
        pos_1, pos_emb_1 = self._vis_grid_cache[key]
        L = gh * gw
        hs = _vis.patch_embed(hidden_states.to(_vis.dtype)).view(B, L, -1) + pos_1
        hs = hs.view(B * L, -1)
        for blk in _vis.blocks:
            hs = blk(hs, cu_seqlens=None, position_embeddings=pos_emb_1)
        merged = _vis.merger(hs)
        return _qwen35_mod.BaseModelOutputWithPooling(last_hidden_state=hs, pooler_output=merged)

    def _get_cached_template(self, pil_img, text_str):
        W, H = pil_img.size
        key = (H, W, text_str)
        if key not in self._template_cache:
            feat_1 = self._m0.preprocess([{"image": pil_img, "text": text_str}])
            iids_1 = feat_1["input_ids"].to(self.device)
            am_1 = feat_1["attention_mask"].to(self.device)
            mmt_1 = feat_1["mm_token_type_ids"].to(self.device)
            thw_1 = feat_1["image_grid_thw"].to(self.device)
            rh = int(thw_1[0, 1].item()) * 16
            rw = int(thw_1[0, 2].item()) * 16
            with torch.inference_mode():
                base_emb_1 = self._inner.get_input_embeddings()(iids_1)
                pids_1, _ = self._inner.get_rope_index(iids_1, mmt_1, image_grid_thw=thw_1, attention_mask=am_1)
                cos_t1, sin_t1 = self._txt.rotary_emb(base_emb_1, pids_1)
                img_mask_1 = (iids_1[0] == self._inner.config.image_token_id).nonzero(as_tuple=False).squeeze(-1)
                img_start = int(img_mask_1[0].item())
                img_end = int(img_mask_1[-1].item()) + 1
            self._template_cache[key] = (rh, rw, base_emb_1, img_start, img_end, cos_t1.contiguous(), sin_t1.contiguous())
        return self._template_cache[key]

    def _encode_items(self, items, batch_size, dim, cancel=None):
        """GPU-native batch encoder over items [{"image": PIL, "text": str}].
        Groups contiguous same-(size,text) runs, GPU patchify + fused forward.
        Returns (vecs, prompt_tokens): prompt_tokens = sum of template
        input_ids length over all items (for OpenAI-style `usage` reporting)."""
        if not items:
            return np.empty((0, dim), dtype=np.float32), 0
        outs = [None] * len(items)
        groups = []
        for idx, it in enumerate(items):
            sz = it["image"].size
            txt = (self._doc_prompt + it["text"]) if self._doc_prompt else it["text"]
            if not groups or groups[-1][0] != (sz, txt):
                groups.append(((sz, txt), []))
            groups[-1][1].append((idx, it["image"], txt))

        total_prompt_tokens = 0
        with torch.inference_mode():
            for (_, txt), grp in groups:
                check_cancel(cancel)
                rh, rw, base_emb_1, img_start, img_end, cos_t1, sin_t1 = self._get_cached_template(grp[0][1], txt)
                total_prompt_tokens += base_emb_1.shape[1] * len(grp)
                W0, H0 = grp[0][1].size
                h_bar, w_bar = pvi_smart_resize(H0, W0, factor=32)
                gh, gw = rh // 16, rw // 16
                for start in range(0, len(grp), batch_size):
                    check_cancel(cancel)
                    sub = grp[start:start + batch_size]
                    B = len(sub)
                    if (h_bar, w_bar) != (H0, W0):
                        arr = np.stack([np.asarray(x[1].resize((w_bar, h_bar), Image.BICUBIC)) for x in sub])
                    else:
                        arr = np.stack([np.asarray(x[1]) for x in sub])
                    x_img = torch.from_numpy(arr).to(self.device, non_blocking=True).permute(0, 3, 1, 2)
                    if (h_bar, w_bar) != (rh, rw):
                        x_img = self._ip.resize(x_img, SizeDict(height=rh, width=rw), resample=self._ip.resample)
                    x_img = x_img.to(torch.float32) * self._norm_scale + self._norm_bias
                    x_img = x_img.reshape(B, 3, gh // 2, 2, 16, gw // 2, 2, 16).permute(0, 2, 5, 3, 6, 1, 4, 7)
                    pv = x_img.unsqueeze(6).expand(-1, -1, -1, -1, -1, -1, 2, -1, -1).reshape(B * gh * gw, 1536)

                    thw = torch.tensor([[1, gh, gw]] * B, dtype=torch.long, device=self.device)
                    img_embeds = self._vis(pv, thw).pooler_output
                    inputs_embeds = base_emb_1.expand(B, -1, -1).clone()
                    inputs_embeds[:, img_start:img_end, :] = img_embeds.view(B, img_end - img_start, -1)

                    hs = inputs_embeds
                    pos_emb = (cos_t1.expand(B, -1, -1), sin_t1.expand(B, -1, -1))
                    for layer in self._txt.layers:
                        hs = layer(hs, position_embeddings=pos_emb, attention_mask=None, use_cache=False)
                    last_hs = F.normalize(self._txt.norm(hs[:, -1, :]), p=2, dim=-1)[:, :dim]
                    emb = F.normalize(last_hs, p=2, dim=-1).float().cpu().numpy()
                    for (orig_idx, _, _), vec in zip(sub, emb):
                        outs[orig_idx] = vec
        return np.vstack(outs), total_prompt_tokens

    def _encode_texts(self, texts, dim):
        """Text-only items: canonical SentenceTransformer encode (still runs the
        fused/patched layers), then MRL truncate + renormalize.
        Returns (vecs, prompt_tokens)."""
        n_tok = int(self.model.preprocess(texts)["attention_mask"].sum().item())
        emb = self.model.encode(texts, normalize_embeddings=True)
        emb = np.asarray(emb, dtype=np.float32)[:, :dim]
        norms = np.maximum(np.linalg.norm(emb, axis=1, keepdims=True), 1e-12)
        emb = emb / norms
        return emb, n_tok

    def embed(self, items, dim=256, batch_size=16, cancel=None):
        """items: [{"image": PIL.Image|None, "text": str}]. Returns (n, dim) fp32
        L2-normalized embeddings preserving input order. Serialized via lock.
        `cancel` (threading.Event) aborts the lock wait or between sub-batches."""
        acquire_with_cancel(self._lock, cancel)
        try:
            return self._embed_locked(items, dim, batch_size, cancel)
        finally:
            self._lock.release()

    def _embed_locked(self, items, dim, batch_size, cancel):
        mon = GpuMon(interval=0.05)
        mon.start()
        try:
            check_cancel(cancel)
            t0 = time.time()
            outs = np.empty((len(items), dim), dtype=np.float32)
            img_idx = [i for i, it in enumerate(items) if it.get("image") is not None]
            txt_idx = [i for i, it in enumerate(items) if it.get("image") is None]
            prompt_tokens = 0
            if img_idx:
                img_items = [{"image": items[i]["image"], "text": items[i].get("text") or ""} for i in img_idx]
                outs[img_idx], pt = self._encode_items(img_items, batch_size=batch_size, dim=dim, cancel=cancel)
                prompt_tokens += pt
            if txt_idx:
                check_cancel(cancel)
                outs[txt_idx], pt = self._encode_texts([items[i].get("text") or "" for i in txt_idx], dim)
                prompt_tokens += pt
            wall = time.time() - t0
            stats = {
                "items": len(items),
                "images": len(img_idx),
                "texts": len(txt_idx),
                "prompt_tokens": prompt_tokens,
                "wall_ms": round(wall * 1000, 1),
                "ms_per_item": round(wall * 1000 / max(len(items), 1), 2),
                "torch_alloc_mib": int(torch.cuda.memory_allocated() // 2**20),
                **mon.stats(),
            }
            return outs, stats
        finally:
            mon.stop()
