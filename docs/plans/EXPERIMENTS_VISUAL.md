# 实验记录 — 视觉流抽帧与检索本地验证（`WeMM-Embedding-2B`）

> 与 `DESIGN_AND_RESEARCH.md` 及听觉实验日志（`EXPERIMENTS_ASR.md`）分离的视觉流实验日志。结论会随样本扩大而修正，文中区分【实测】与【推断】。

## 硬性检查清单（每次跑实验/报结果前逐项过，不满足就不发）

1. **只用小文件**：语料里 >5 分钟的（vrchat/vlog_doc/gaming_variety/anime_pv）默认不碰，要用先说明理由并截子片段；
2. **指标必须带占用**：wall/CPU/分段耗时/GPU util/VRAM/decoder——少一项不算跑完；
3. **"预计/推断"不许当结论**：要么实测出数，要么明确标注【未测】；
4. **异常必须追到根因**：指标掉了、行为反常，给出具体案例级解释，不许标"敏感度/噪声"就收工；
5. **评价标尺先从需求推**：先问"产品交付什么"，再决定用什么指标评；拿不准就先写出来再测；
6. **改参数先说在哪个分辨率/配置下测的**：不同配置的数字不可混为一谈；
7. **说了要做的改动当场做完并验证**（grep 清零/重跑确认），"之后会改"不算改；
8. **用词必须能指出代码/实测出处**："自适应""自动""智能"等暗示机制的词，必须能指出具体实现位置；自造术语（"近失"）禁止——说什么是什么。

## 环境与测试语料

- WSL2，RTX 5080（15.9GB），24C / 46GB RAM，Python 3.12.3，`uv` 管理
- `torch 2.11.0+cu128`（Blackwell sm_120 需要 cu128+ 轮子）+ `transformers 5.9.0` + `sentence-transformers 6.1.0` + `torchvision 0.26.0+cu128` + `qwen-vl-utils` + `flash-linear-attention 0.5.2`（Triton 融合线性注意力算子 `chunk_gated_delta_rule` + `FusedRMSNormGated`）+ `nvidia-ml-py 13.615.71`
- 解码：PyAV 19（软解 + NVDEC via `HWAccel('cuda')`）、decord（无 AV1，pip 轮子未编 CUDA）
- 模型：`tencent/WeMM-Embedding-2B`，bf16，`encode_query`/`encode_document`，`truncate_dim` MRL；加载后释放 `WeMMEmbedding.embedding()` 从未调用的冗余生成头 `model[0].model.lm_head = None`（省 `969 MiB` 显存，模型权重显存从 `5,191 MiB` 降至 `4,221 MiB`）
- 视频语料：
  - B站下载 2 段（GeekHour Redis 教程分P，480p H.264）：`terminal_string`（297.3s，852×480，1.46 MiB）、`terminal_stream`（359s）
  - 本地 B站库存 5 段（路径存于 gitignored `python/testdata/local_paths.json`）：`talk_show`（110.2s，1080×1920 竖屏 AV1，7.32 MiB）、`anime_pv`（71s 4K120 H.264）、`vrchat_live`（1746s AV1）、`vlog_doc`（1254s AV1）、`gaming_variety`（1161s AV1）

---

## 一、当前定案管线与全阶段实测基线（`test_dense.py`）

### 1.1 定案两级架构与职责边界

1. **第一级：全量解码 + 严苛像素差静帧折叠（CPU 侧，保召回硬约束）**
   - **输入**：`STEP=1`（全量解码帧 100% 评估，零跳帧）。
   - **判据**：每帧原位转换 `64×64` 灰度图（`4 KiB` 缓冲），计算与当前存活锚点的平均绝对差 `MAD`；仅当 **`MAD <= 3.0` 且距离上一存活帧间隔 `<= MAX_GAP (10.0s)`** 时作为静帧折叠。
   - **职责边界**：像素层无法判断语义等价（实测证明像素微变可能是新文本，也可能是人物微动）。因此第一级**只折像素级近乎全同的帧（误折≈0）**，不做宽松哈希拦截或跨镜头去重；凡像素发生变化的帧一律转 RGB（高度上限 `RES=512`，只降采样不放大）送入第二级。
2. **第二级：`WeMM-2B` 视觉编码 + 全视频范围 Medoid-Ball 聚簇（GPU 编码 + CPU 矩阵聚簇）**
   - **编码参数**：`RES=512`（高上限）、MRL 维度 `DIM=256`、`batch_size=16`、L2 归一化；启用 `flash-linear-attention` Triton 算子并释放无用 `lm_head`；双侧任务指令：
     - 候选帧侧：`DOC = "Describe the visual content of this video frame."`
     - 裁剪查询侧：`CROP_Q = "Find the video frame that contains this cropped region."`
     - 文本查询侧：`TEXT_Q = "Retrieve the video frame matching this description: "`
   - **全视频聚簇算法**：对单视频全部 $n$ 张存活帧向量一次性计算 $n \times n$ 余弦相似度矩阵 $S = V V^T$；在**全视频范围**（不限相邻子片段）按簇间 Medoid 相似度从高到低贪婪合并，硬性满足 **Medoid-Ball 不变式**：
     $$\forall j \in C_k,\quad \cos(v_j, v_{m_k}) \ge \tau \quad \left(m_k = \arg\max_{i \in C_k} \sum_{j \in C_k} S_{ij}\right)$$
     既消除 running-mean 的链式漂移，又能将跨镜头的同场景帧及第一级放行的同镜头微动过渡帧合并为一簇。

### 1.2 全阶段帧/簇数漏斗、存储体积与硬件耗时实测全表

JPEG 按 `quality=80` 实测编码字节数统计；向量按 `256 × float32 = 1 KiB/条` 计：

| 阶段 / 指标 | `terminal_string`（852×480, 297.3s, 1.46 MiB）<br>**`STEP=1`（定案）** vs `STEP=3` | `talk_show`（1080×1920, 110.2s, 7.32 MiB）<br>**`STEP=1`（定案）** vs `STEP=3` | 合计（**`STEP=1`** vs `STEP=3`） |
|---|---|---|---|
| **0. 全量解码帧数** | **7,433 帧**（25 fps） | **2,753 帧**（25 fps） | **10,186 帧** |
| **1a. `64×64` 灰度评估帧** | **7,433 帧（100%）** vs 2,477 帧（33.3%） | **2,753 帧（100%）** vs 917 帧（33.3%） | **10,186 帧** vs 3,394 帧 |
| **1b. `MAD_TH=3.0 + MAX_GAP=10s` 存活帧** | **64 帧**（剩 **0.86%** / 折 99.1%）<br>vs 51 帧（剩 0.69%） | **827 帧**（7.5 帧/s，剩 **30.0%** / 折 70.0%）<br>vs 508 帧（4.6 帧/s，剩 18.5%） | **891 帧**（剩 8.75%）<br>vs 559 帧（剩 5.49%） |
| **1b. 存活帧尺寸与未压缩 RGB 内存** | `852×480` × 64 = **74.88 MiB** vs 59.67 MiB | `288×512` × 827 = **348.89 MiB** vs 214.31 MiB | **423.77 MiB** vs 273.98 MiB |
| **1b. 存活帧转 JPEG (q=80) 暂存体积** | **1.26 MiB**（1,286 KiB） vs 1.05 MiB | **12.78 MiB**（13,089 KiB） vs 8.22 MiB | **14.04 MiB** vs 9.27 MiB |
| **1b. 存活帧向量内存（`float32[256]`）** | **64.0 KiB** vs 51.0 KiB | **827.0 KiB** vs 508.0 KiB | **891.0 KiB** vs 559.0 KiB |
| **阶段 1 抽帧耗时（`prod_wall`，优化后）** | **1.84–2.24s**（cpu 7.0–7.8s：decode 0.33–0.42s, g64 1.31–1.58s, crit 0.13–0.16s, surv_conv 0.07–0.09s；初版 9.6s） | **2.63–2.95s**（cpu 16.7–18.8s：decode 1.07–1.18s, g64 0.82–0.95s, crit 0.09–0.11s, **surv_conv 0.66–0.73s**；初版 17.9s） | gpu~0–1% **vram_peak=5,049 MiB**（初版 5,993 MiB） |
| **阶段 2 GPU 编码耗时（`batch=16`，算子与预处理深度融合）** | **~1.1–1.2s**（64 帧） | **~14.6–15.3s**（827 帧） | **15.7–16.5s**（**18ms/帧**，GPU 原生 Patchify + Triton 算子融合 + 零 CPU-GPU 同步；初版 43.3s/49ms，上一轮 23.4–28.0s；**gpu~87–89%**，**vram=6,525 MiB**） |
| **阶段 3 全视频聚簇耗时** | **~1 ms**（$64\times 64$） | **115–153 ms**（$827\times 827$） | 向量化矩阵更新 |
| **全链路总耗时（离线建索引吞吐）** | **~3.0–3.4s**（**87–99× 实时播放速度**，初版 12.3s） | **~17.3–18.2s**（**6.1–6.4× 实时播放速度**，初版 58.7s） | **20.4–21.5s** 处理 407.5s 视频（**19.0–20.0× 实时**，初版 71.0s，**累计提速 3.4×**） |

### 1.3 全视频 Medoid-Ball 聚簇 $\tau$ 扫描实测（`STEP=1`，891 存活帧）

| $\tau$ | 总簇数（压缩比 / 耗时） | `terminal_string`（64帧） | `talk_show`（827帧） | 入库向量体积 | 仅存 Medoid JPEG 体积 | 存活帧查询 hit/cov@3 | 折叠帧查询 hit/cov@3 |
|---|---|---|---|---|---|---|---|
| 0.88 | 96（9.28×, 133ms） | 17 簇（maxSpan=217s, minPair=0.85） | 79 簇（maxSpan=62s, minPair=0.77） | 96 KiB | ~1.61 MiB | 10/10, **10/10** | 30/30, 28/30 |
| 0.90 | 118（7.55×, 123ms） | 18 簇（maxSpan=217s, minPair=0.85） | 100 簇（maxSpan=62s, minPair=0.81） | 118 KiB | ~1.98 MiB | 10/10, **10/10** | 30/30, **29/30** |
| **0.92** | **148（6.02×, 122ms）** | **23 簇（maxSpan=176s, minPair=0.85）** | **125 簇（maxSpan=62s, minPair=0.85）** | **148 KiB** | **~2.49 MiB** | **10/10, 9/10** | **30/30, 28/30**（其余均在 covRank=4/5） |
| 0.94 | 198（4.50×, 118ms） | 33 簇（maxSpan=50s, minPair=0.90） | 165 簇（maxSpan=62s, minPair=0.89） | 198 KiB | ~3.33 MiB | 10/10, 9/10 | 30/30, 28/30 |
| 0.96 | 268（3.32×, 115ms） | 46 簇（maxSpan=20s, minPair=0.94） | 222 簇（maxSpan=62s, minPair=0.91） | 268 KiB | ~4.50 MiB | 10/10, 8/10 | 30/30, 28/30 |

**定案结论**：
1. **两级协同符合预期**：`talk_show` 在第一级放行 827 帧像素变化帧，随后在第二级被向量聚簇合并为 125~131 个语义簇（如 `[3.76, 3.84, 3.92, 4.00, 4.08]` 合并为一簇）。这不是前端冗余缺陷，而是“前端保召回不猜语义、后端用检索向量做真去重”的正常分工结果。
2. **同机位多时刻命中解释清楚**：`STEP=1` 下 `surv_q` 的 `talk_show@33.68s`（`covRank=5`）是因为测试裁剪框固定切左上角 `5%–55%`（只含灰色窗帘 + 医生额头眼镜，切掉了底部不同台词的硬字幕与动作），排在 `#1~#3` 的 `7.84s / 8.28s / 3.76s` 同样真实包含该左上角画面。

### 1.4 `WeMM-Embedding-2B` 推理算子级深度剖析与四阶段加速实测

用 `torch.profiler` 与 CUDA Event 对单批（16 帧 `288×512`）的前处理与模型前向做逐模块解剖，定位并消除了以下 6 处底层瓶颈：

1. **跳过 `Qwen2VLImageProcessorFast` 冗余 CPU `BICUBIC` 缩放 + GPU 原生 Patchify（单批预处理 `356.1ms → 0.72ms`）**：
   - 核查 `image_processing_qwen2_vl_fast.py` 发现：只要 `do_resize=True`，即便输入帧尺寸已完全等于 `smart_resize` 目标尺寸（如 `288×512`），仍无条件在 CPU 上执行带抗锯齿的 `BICUBIC` 缩放与 `float32` 归一化（耗时 `356.1 ms/批`，慢于 GPU 推理的 `311.5 ms/批`，导致预取线程仍卡在 CPU）；
   - 改为仅当 `(H, W)` 未对齐时执行缩放，将 `uint8 [B, H, W, 3]` 直接传至 GPU 完成归一化与网格重排（与原 Processor 输出 `max diff = 1.19e-7`）。
2. **视觉编码器 `Qwen3_5VisionAttention` 批量 SDPA + Triton 融合旋转位置编码（24 层耗时 `54.9ms → 18.0ms/批`）**：
   - 原实现在 `sdpa` 模式下每层调 `cu_seqlens.tolist()`（触发 24 次 GPU→CPU 同步阻塞），再用 `torch.split` 拆成 16 个单图张量循环调 16 次 SDPA（单批发射 **384 次** FlashAttention），且 `apply_rotary_pos_emb_vision` 每层强转 `fp32` 切片拼接耗时 `29.40 ms/批`；
   - 编写 Triton 算子 `_vision_qkv_rope_permute_kernel` 在寄存器内一次完成 Q/K 的 `fp32` 旋转位置编码并将 Q/K/V 直接输出为 `[B, 16, L, 64]` 布局，随后每层仅调 **1 次**批量 `F.scaled_dot_product_attention`，并按 `(gh, gw)` 缓存视觉 `pos_embed` 与 `cos/sin`。
3. **`Qwen3_5GatedDeltaNet` 四合一投影 + Triton `[B, L, C]` 因果深度卷积（18 层卷积耗时 `15.6ms → 2.0ms/批`）**：
   - 原 18 层线性注意力的 `nn.Conv1d` 要求 `[B, C, L]` 布局，每层对 `[16, 159, 6144]` 来回 `.transpose(1, 2)` 两次并分配带 padding 的中间张量（耗时 `15.59 ms/批`，比核心 `chunk_gated_delta_rule` 的 `8.11 ms` 慢近一倍）；
   - 编写无需转置、无 `@triton.autotune` 重调优开销的 Triton 算子 `_causal_conv1d_silu_blc_kernel` 直接在 `[B, L, C]` 步幅上完成 `k=4` 因果卷积与 `SiLU`（压至 `2.00 ms/批`，快 `7.8×`），同时将 `in_proj_qkv / z / b / a` 4 个线性层原位拼接为单次 GEMM 并释放原权重存储（0 额外显存）。
4. **`Qwen3_5MLP` 权重原位拼接 + Triton `_silu_mul_2d_kernel` + Triton `_qwen35_rmsnorm_kernel`**：
   - 注意：`Qwen3_5RMSNorm` 定义为 `output * (1.0 + weight.float())`，其 `weight` 是围绕 `0` 的微小偏移；若将 `1.0 + weight` 预截断为 `bfloat16`（1.0 附近精度步长仅 `0.0078`）会抹掉小权重偏移。因此编写 `_qwen35_rmsnorm_kernel` 在 SRAM 内保持 `w1_fp32` 为 `float32` 乘完后再写回 `bfloat16`（48 次调用从 `6.96ms` 降至 `~1.0ms` 且精度与原实现一致）。
5. **关闭无用的 `use_cache=True` 并消除 `get_rope_index` / `masked_scatter` 的 GPU→CPU 同步**：
   - 设 `text_config.use_cache = False`（避免单次编码白算并缓存 24 层 `DynamicCache` / `recurrent_state`），按 `(H, W, prompt)` 缓存 3D M-RoPE `cos/sin` 与图像 Token 起止切片 `[img_start:img_end]`，用零同步切片赋值替代触发 `nonzero()` 同步的布尔 `masked_scatter`，且最后一层 `norm` 仅对末尾 `<embedding>` Token 计算。

| 优化阶段（`STEP=1`，891 存活帧） | 阶段 1 抽帧耗时 | 阶段 2 编码耗时（单帧） | 阶段 2 GPU 利用率 | 阶段 2 显存峰值 | 全链路总耗时（实时倍率） |
|---|---|---|---|---|---|
| 0. 初始基线（PyTorch 回退 + 含 `lm_head` + 旧抽帧） | `27.6s` | `43.3s` (`49 ms/帧`) | `~55%` | `7,709~7,895 MiB` | `71.0s` (**5.7× 实时**) |
| 1. 启用 `fla` Triton + 释放无用 `lm_head` | `27.5s` | `36.3s` (`41 ms/帧`) | `~52%` | `6,737 MiB` | `63.9s` (**6.4× 实时**) |
| 2. 独立 `VideoReformatter` + CPU/GPU 异步预取 | `5.07s` | `23.4–28.0s` (`26–31 ms/帧`) | `~68–78%` | `6,735 MiB` | `28.6–33.2s` (**12.3–14.2× 实时**) |
| **3. GPU Patchify + 视觉/DeltaNet/MLP Triton 融合 + 零同步** | **`4.59–5.17s`** | **`15.7–16.5s` (`18 ms/帧`)** | **`~87–89%`** | **`6,525 MiB`** | **`20.4–21.5s` (19.0–20.0× 实时)** |

#### 逐模块叠加后的向量余弦保真度对账（以原生未改动 `SentenceTransformer` 输出为基准，`fp32` 归一化）

| 叠加的优化步骤 | `terminal_string` (16帧) 余弦相似度 (`min` / `mean`) | `talk_show` (16帧) 余弦相似度 (`min` / `mean`) | 数值差异来源说明 |
|---|---|---|---|
| 0. GPU 原生 Patchify（替代 CPU `m0.preprocess`） | `pixel_values max_diff = 1.19e-7` | `pixel_values max_diff = 1.19e-7` | 与原 Processor 输出逐像素等价（`fp32` 机器精度上限） |
| 1. + Triton `_qwen35_rmsnorm_kernel`（保留 `fp32` `1+w`） | `0.999920` / **`0.999941`** | `0.999918` / **`0.999937`** | 仅 Triton 树状归约与 PyTorch 归约的 `1 ULP` 舍入差 |
| 2. + `Qwen3_5MLP` 权重合并 + Triton `SwiGLU` | `0.999913` / **`0.999936`** | `0.999926` / **`0.999935`** | cuBLAS `N=12288` vs `2×6144` 分块累加顺序差异 |
| 3. + `GatedDeltaNet` 四合一投影 + Triton `[B,L,C]` 因果卷积 | `0.999922` / **`0.999934`** | `0.999910` / **`0.999930`** | 消除转置后与原 `nn.Conv1d` 误差仅 `1 ULP` |
| 4. + 视觉塔 Triton RoPE + 单次批量 SDPA + 全链路零同步 | `0.999362` / **`0.999656`** | `0.998221` / **`0.999540`** | Triton FMA 指令与批量 FlashAttention 分块差异 |

---

## 二、视频解码、采样与编码兼容性实测

### 2.1 解码瓶颈定位（顺序全解码 → 剖析 → seek → NVDEC）

最初脚本对长视频顺序解码取每 15s 一帧超时。剖析（`profile_sampling.py`）：

| 视频 | 9p I/O 吞吐 | 顺序解码吞吐 | 结论 |
|---|---|---|---|
| gaming (AV1 1080p60) | ~322MB/s | ~780fps | I/O 无瓶颈 |
| vlog (AV1 1080p60) | ~340MB/s | ~910fps | 长视频帧数大（~7万帧） |
| anime_pv (H.264 4K120) | ~400MB/s | **~115fps（慢于实时）** | 4K 高帧率是真瓶颈 |

稀疏采样时改为 seek 到关键帧再解一个 GOP（`anime_pv`：seek 本身 0–1ms；GOP=5.0s × 120fps = 每目标须顺序解 ~595 帧 @ ~112fps ≈ 5.3s）。

### 2.2 稀疏采样耗时对比（每 15s 一帧，封顶 80）

| 视频 | 软解 | NVDEC（PyAV `hwaccel=cuda`） |
|---|---|---|
| terminal_string | 0.7s | 1.7s（含 cuda ctx 初始化 ~1s） |
| terminal_stream | 0.9s | 2.2s |
| anime_pv | 24.8s | **8.0s** |
| vrchat_live | 5.1s | 4.6s |
| talk_show | 0.9s | 0.9s |
| vlog_doc | 20.0s | 16.5s |
| gaming_variety | 1.4s | 1.6s |
| **合计 295 帧** | ~54s | **~35s** |

裸解码基准：4K120 H.264 — CPU ~112fps → **NVDEC ~353fps（3.2×）**。AV1 1080p60 软解本就有 800–900fps。
- 【实测】`EXTRACT_FRAMES` 生产路径走 `HWAccel('cuda', allow_software_fallback=True)`：4K/高帧率源硬解快 3 倍，1080p AV1 多核软解已足够。
- 【实测】4K 原图直接送 embedding 会 OOM（batch=8 时视觉塔激活超显存），调用方必须先缩放到合理分辨率。

### 2.3 编码格式兼容性（影响 Extractor 选流）

- B站低清晰度分片（480p 档）给的是 **AV1/HEVC**（format 100023/30033），本地库存也大量 AV1。
- decord 自带 ffmpeg 不含 dav1d → **解不了 AV1**；PyAV（含 libdav1d）可正常解码。
- 【推断→设计】`FETCH_MEDIA` 选流优先 `avc1`（H.264，B站 format 30032 有 480p）可避开多数兼容问题；全量兼容需确保 ffmpeg 链接 `dav1d`。

---

## 三、模型编码参数、双侧指令与 MRL 维度验证

模型加载 ~20s；单条查询编码 ~200–250ms。

### 3.1 分辨率 A/B（295 帧）与官方像素预算核对

| max-side | 耗时 | ms/帧 | GPU util | VRAM 峰值 |
|---|---|---|---|---|
| 512 | 21.9s | **74**（batch=4） | ~33% | 6.4GB |
| 1280 | 59.1s | 200 | ~67% | 7.1GB |

- 【实测】1280 耗 2.7× 成本但检索质量无系统性差异（crop top1 均为 6/12；文搜帧视频归属一致）→ **默认高度上限 512 足够**（360p 对照检索指标同样一致）。
- **官方 `mmeb_v3_eval` 源码核对**：
  - 官方像素预算按总像素数定义：`WEMM_IMAGE_KWARGS = {min: 64×32², max: 8192×32²(8MP)}`；`WEMM_VIDEO_KWARGS = {min: 4×32², max: 256×32²(262,144 px/帧 ≈ 16:9 的 683×384)}`；
  - `sentence-transformers` 封装（`encode_query`/`encode_document`）不传尺寸参数，走处理器默认上限（~16.7MP），因此**调用方必须自己限制输入图像尺寸**。

### 3.2 编码吞吐 vs batch（r512，doc=describe）

| batch | ms/帧 |
|---|---|
| 4 | 61 |
| 8 | 46 |
| **16** | **36**（饱和，~28 帧/s） |
| 32 | 37 |

- 【实测】吞吐饱和点在 **`batch=16`**（早期 batch=4 下 GPU util 33% 是 batch 偏小所致，非 CPU 预处理瓶颈）。

### 3.3 双侧指令（Task Prompt）消融验证

早期误用 MMEB 通用指令（`"find a similar everyday image"`）导致掉分；对齐官方 `mmeb_v3_eval` 的简短任务陈述句后：

**查询侧（Query）指令对比（n=12 crop）**：

| crop 指令 | r512 meanRank | r512 z | r1280 meanRank | r1280 top5 | vrchat@900s |
|---|---|---|---|---|---|
| noprompt | 7.8 | 2.78 | 7.5 | 9/12 | 17→28 |
| MMEB 通用 | 9.6 | 2.72 | 8.2 | 9/12 | 28→39 |
| **"Find the video frame that contains this cropped region."** | **6.2** | **2.96** | **5.8** | **11/12** | **2→5** |
| "Retrieve the original full frame from which this image region was cropped." | 10.1 | 2.67 | 10.0 | 9/12 | 28→42 |
| "找出包含该裁剪区域的原始视频帧。" | 6.7 | 2.87 | 7.1 | 10/12 | 3→6 |

**候选侧（Document）指令对比（搭配最优查询指令）**：

| 配置 | crop top1 | crop top5 | meanRank | z |
|---|---|---|---|---|
| doc=none + qry=task | 5/12 | 11/12 | 5.1 | 3.11 |
| doc="Understand the content of the provided video frame." | 6/12 | 10/12 | 4.8 | 3.12 |
| **doc="Describe the visual content of this video frame."** | **6/12** | **11/12** | **3.6** | **3.24** |

- 【实测】双侧简短任务陈述句一致最优（与官方 VisRAG/MSVD 候选指令同构），中英等效，词级替换鲁棒。

### 3.4 MRL 截断维度对比（r512 + 双侧指令，crop n=12）

| dim | top1 | top5 | meanRank | z | 文本归属 | 编码耗时 |
|---|---|---|---|---|---|---|
| **256** | 6/12 | **11/12** | **3.6** | 3.24 | **6/6** | 14s |
| 512 | 7/12 | 11/12 | 4.0 | 3.39 | 6/6 | 13s |
| 1024 | 7/12 | 11/12 | 4.1 | 3.43 | 6/6 | 14s |

- 【实测】256 维与 512/1024 基本持平，编码耗时与维度无关（瓶颈在视觉塔）→ **默认取 256 维，512 维作可配升级档**。

### 3.5 裁剪形状与面积边界（`test_crop_grid.py`，8 源 × 5 形状）

| 形状 | 结果 |
|---|---|
| half（50% 方块） | 7/8 rank≤3 |
| quarter（25% 方块） | 多数 OK，落在低信息量纯色角落时退化至 r31/r41 |
| small（15% 中心块） | 最差：r4–r30，窗口命中也会丢 |
| 横/纵细条（15% 高 × 全宽） | r1–r4（保留单维全局上下文） |

- 【实测】**裁剪区域的信息量是主变量**：小框落在背景墙/纯色角落等低区分度区域时失锚。

---

## 四、前端帧折叠判据演进与证伪记录

### 4.1 两级抽帧消除 PIL 转换瓶颈
- 初版每帧调 `fr.to_image()` + PIL `resize` 耗 `7.4ms/帧`（占抽帧墙钟 87%）；
- 改为每帧先调 `fr.reformat(width=64, height=64, format='gray').to_ndarray()`（~0.4–1.0ms/帧）做像素差判定，仅存活帧转 PIL RGB，彻底消除未保留帧的 RGB 转换开销。

### 4.2 证伪一：`9×8`（64-bit）灰度 dHash 误折率审计（`test_foldcheck.py`）
以 `96×54` RGB 均值差 `diff >= 10` 作为可见变化参考：
- `terminal_string`：折叠帧 RGB-diff p50=1.2，仅 2 帧 `diff>=10`；
- `talk_show`：折叠帧 RGB-diff p50=7.2、p95=24.4，**280 帧（占折叠帧 37%）带可见差异（`diff>=10`）被误折，33 帧带显著差异（`diff>=25`）被误折**。
- **根因**：实拍人物运动是分布式小幅度变化，降采样到 `9×8` 后局部变化被平均抹平，梯度方向不变，导致大量变化帧被误判为静帧丢弃。

### 4.3 候选廉价判据对照（`test_foldcrit.py`，以 `96×54 RGB MAD>=10` 为代理真值）

| 判据 | `terminal_string`（误折/漏折） | `talk_show`（误折/漏折） | 结论 |
|---|---|---|---|
| **A：`64×64` 灰度 MAD vs 锚点** | 2 / 10 | **21 / 18** | **胜出**：与高分辨率像素差同族，耗时 <0.1ms |
| B：4×4 块 HSV 直方图（裁底 15%） | 0 / 69 | 6 / 406 | 淘汰：对“布局不变内容变”太钝，漏折爆炸；且裁掉底部会漏检 B 站硬字幕变化 |
| C1：64-bit dHash (9×8) | 1 / 195 | 76 / 74 | 淘汰：静态漏折、动态误折 |
| C2：256-bit dHash (17×16) | 1 / 14 | 26 / 298 | 淘汰：对连续运动噪声敏感，阈值无法平衡 |
| D：Grid Max-Pooling（128² 高斯模糊 + 8×8 网格取 max） | 0 / 12 | 71 / 51（同折叠率）<br>或 ff=2 时折叠率崩至 38% | 淘汰：64 格取 OR 在“每帧都有某处微动”的实拍内容下持续报警；与 A 并联（union）同折叠率下 ff=21 无增益 |

- **术语定义**：“运动内容”指相邻帧像素差持续为正、空间分布式、中等幅度（mean-diff ~5–30）的实拍内容（如 `talk_show`）；与之相对的是渲染静帧主导内容（如 `terminal_*`，99% 帧 MAD<2 + 偶发跳变）。

### 4.4 证伪二：`MAD_TH=8` 的语义丢失审计与不对称错误结构（`test_foldloss.py`）
对被折叠帧算 embedding，测其与全索引存活帧的最大余弦相似度（`coverage`）：
- 在 `MAD_TH=8`（无 `MAX_GAP`）下，`terminal_string` 297s 仅留 11 帧，**2,321 个折叠帧中 72% 在全索引 `coverage < 0.85`（`>=0.92` 仅 1%）**。
- **根因**：
  1. **像素相似 ≠ 语义冗余**：终端新增一行命令仅改变全屏 1%~2% 像素，全图平均 `MAD < 8`，但文字语义完全改变；
  2. **累积漂移折叠**：逐行滚动每步 `MAD < 8`，长期不触发新锚点；
  3. **错误代价不对称**：“折叠帧冗余”的契约定义是**丢掉它后任何查询返回的 `(video, interval)` 答案不变**（需同时满足向量有代表 + 时刻误差有界）。前端误折一旦发生，画面永不入索引，后端无法补救。
- **修正落地**：将阈值收紧至 **`MAD_TH = 3.0`**（只折近乎逐像素相同的帧）并加 **`MAX_GAP = 10.0s`** 强制保底。修正后两段视频 `hi-diff` 误折降为 **0**，折叠帧 `coverage >= 0.92` 均达 **94%**；直接抽取被折叠帧做端到端裁剪查询，`vid-hit@3 = 30/30`、`interval-covered@3 = 30/30`（或 29/30）。

### 4.5 证伪三：移除前端矛盾的 `256-bit dHash` 乒乓分支（`attach`）
此前在 `MAD > 3.0` 之后串联了 `17×16` 256-bit dHash（`PING_TH=24`）扫描最近 100 个锚点：
- **逻辑漏洞**：`MAD <= 3.0` 与 `dHash256 <= 24` 构成了 **OR（或）丢弃关系**，且锚点池包含当前锚点自身——导致刚被 `MAD_TH=3.0` 和 `MAX_GAP=10s` 放行的帧（`terminal_string` 35 帧、`talk_show` 265 帧）转身被粗糙的 `dHash256 <= 24` 拦截跳过 embedding，并在终端录屏上发生“同布局不同文字”哈希碰撞丢召回；
- **结论**：彻底移除前端 dHash 乒乓池，跨镜头同场景合并全部交由第二级全视频向量聚簇完成。

---

## 五、后端聚簇演进与画面逐帧核查

### 5.1 第一性原理：为什么做单视频内聚簇？
- 产品交付契约是 **`(video_id, 时间区间列表)`**，而非单帧排名；
- 高雷同场景（如 `vrchat_live` 舞蹈帧、`talk_show` 同机位帧）在单帧排序下必然相互挤压名次；将其在单视频内聚簇为“1 个真实 Medoid 代表帧向量 + 成员时间戳列表”，查询命中代表帧即返回该场景出现的全部时间段，同时压缩 Qdrant 向量点数与候选规模（**硬约束：绝不跨视频聚簇**）。

### 5.2 证伪一维相邻 running-mean `merge()` $\rightarrow$ 升级全视频 Medoid-Ball 聚簇
- 旧 `merge()` 只比较相邻帧与当前簇的算术均值 `mean`：
  1. **链式漂移过并**：算术均值随新帧加入不断漂移，把 `terminal_string` 约 70s 的不同终端状态链式吞进同一簇；
  2. **非相邻同场景分裂**：中间一旦插入别的镜头，旧簇即封死，切回同场景时无法回并。
- 改为**全视频范围 $n \times n$ 矩阵 Medoid-Ball 聚簇**（要求簇内每帧与真实帧 Medoid 的余弦相似度 $\ge \tau$）：向量化后 891 帧耗时仅 `~120ms`，同时解决了链式漂移与跨镜头回并。

### 5.3 `talk_show` 解码画面逐帧核查记录（澄清测试现象）
将 `talk_show` 在 `7~9s`、`15~17s`、`42s`、`48s`、`60~63s` 的存活帧解码出图逐一核查：
1. **为何同一个 `7.92s~8.76s` 特写镜头分成 `[7.92, 8.04, 8.28]` 与 `[8.52, 8.76]` 两簇**：
   - `7.92~8.28s` 是女医生无字幕面部特写；`8.52~8.76s` 是同一面部特写但下方弹出烧录硬字幕 **`“啊”`**。`WeMM-2B` 将画面硬字幕编入向量，有无字幕的两段余弦相似度 `< 0.92`，因此在全图语义上分为两簇（合理行为：硬字幕本就是画面可检索内容的一部分）。
2. **为何 `@42s` 与 `@48s` 在 1 秒内存在多个簇**：
   - `41.88~42.84s` 实为夜景窗外放烟花（升空亮线 $\to$ 红光炸开 $\to$ 蓝光散落，`MAD = 27~34`），1 秒内确实经历 3 个不同视觉阶段；
   - `48.00~48.80s` 实为暗室手持镜头快速甩向头顶日光灯管（`MAD = 35~73`）。
3. **为何 `talk_show@60.1s / @62.3s` 左上角裁剪查询命中的是 `7.9s / 15.8s`**：
   - `60.0s / 62.4s` 的显著特征在**下半屏（`y > 0.55h`）**：双手举黑色听诊器 + 长硬字幕 `“你还抑郁了” / “哎呀你愁死我算了”`；
   - 测试脚本固定裁左上角 `(0.05w..0.55w, 0.05h..0.55h)`，恰好从鼻子上方切开，把听诊器、双手、字幕全部切在框外，框内只剩“灰窗帘 + 额头眼镜”，因此与“纯脸+灰窗帘、无听诊器无长字幕”的 `7.9s / 15.8s` 特写原图更匹配（0.74 vs 0.60）。

   - `73.84s / 75.56s`（`ts_73.84s.jpg` / `ts_75.56s.jpg`）是诊室门口远景，两名人物、诊室门牌与字幕全部位于画面**右下半区（`x > 0.40w, y > 0.45h`）**，左上角 `(0.05w..0.55w, 0.05h..0.55h)` 框内 **100% 是空白米色墙面与门框竖线**，无任何人物或文字信息（最高分仅 `0.53`，源簇紧随其后排在 `covRank=4/5`，分差仅 `0.001~0.02`）。

---

## 六、待做事项（Open Items）

- [x] MRL 维度对比（默认 256，可配 512）
- [x] 双侧 Task Prompt 消融与官方 eval 对齐
- [x] 编码吞吐饱和点测定（`batch=16`，~36–49ms/帧）
- [x] 前端折叠判据选型、纠偏与 `STEP=1` 全帧基线验证（`MAD_TH=3.0 + MAX_GAP=10s`，移除矛盾的 dHash 乒乓池）
- [x] 全视频范围向量化 Medoid-Ball 聚簇与 $\tau \in [0.88, 0.96]$ 扫描
- [ ] **簇时间戳列表 → 连续时间区间 `[start_sec, end_sec]` 聚合输出逻辑**（含检索端同一视频内重叠/紧邻命中区间的合并展示）
- [ ] **高冗余长视频子片段 $\tau$ 压力测试**（截取 `vrchat_live` 5–10 分钟片段，检验高雷同场景下的压缩比与误合并边界）
- [ ] **7 视频语料跨视频检索压测**（对 >5min 视频截取子片段，测跨视频误命中率与同 UI 域干扰）
- [ ] **整帧图搜图 / 外部截图搜帧测试**（目前仅测了内部帧裁剪查询与文本查询）
- [ ] **ASR / LLM 文本侧实验（B2 / A6 组）**

---

## 七、REST API 无状态服务封装与实测（`upseek_inference.api_visual`）

按架构文档 §3.1.3 / §7.6.3 契约将上述加速编码路径封装为独立 FastAPI 服务（代码：`python/upseek_inference/`），引擎同源移植为 `VisualEngine` 类（GPU patchify、融合视觉塔 / GatedDeltaNet / MLP / RMSNorm、模板与网格缓存逻辑不变，`threading.Lock` 串行化）。**抽帧、像素折叠与 Medoid 聚簇按架构划分归 Go 侧，不在本服务内**。

- **启动**：`uv run python -m upseek_inference.serve visual --port 8102`；lifespan 加载实测 `8.6s`（去 `lm_head` 后 `alloc=4,221 MiB`），`GET /readyz` 未就绪返回 `503`，就绪后暴露 `mrl_dims` 与 `max_batch_size=32`（与 Go `EmbeddingProvider` 契约对齐）。
- **契约接口**：`POST /v1/embeddings`（与云端 SiliconFlow `Qwen/Qwen3-VL-Embedding` 多模态接口**严格超集**对齐——已逐字段核对官方 OpenAPI）：
  - 请求：`input` 接受官方三种形态——裸字符串、单对象、混合数组（数组内裸字符串自动按 `{"text"}` 处理）；对象项支持 `{"text"}`、`{"image"}` 及**扩展的图文融合项 `{"image","text"}`**（指令+裁剪图融成 1 个查询向量，对齐 WeMM SentenceTransformer 原生 item 契约与百炼 `contents` 语义）；`image` 字段兼容 data-URI base64、裸 base64、`file://` 与 `http(s)://`；`dimensions ∈ {64,128,256,512,1024,2048}`；`encoding_format ∈ {"float","base64"}`；`model` 字段按末段名匹配（如 `WeMM-Embedding-2B` 亦可），不匹配返回 `400`；单请求上限 `64` 项。
  - 响应：`{"object":"list","data":[{"object":"embedding","index":i,"embedding":[..]|"<base64-fp32>"}],"model":"tencent/WeMM-Embedding-2B","usage":{"prompt_tokens","completion_tokens":0,"total_tokens"},"stats":{...}}`（`usage` 按官方规范补齐：图像项计模板 `input_ids` 长度、文本项计 `attention_mask` 和）。
  - 图文项走实测融合编码路径（`batch=16` 内部分批），纯文本项走 `model.encode` + MRL 截断归一化。
- **实测**（`python/testdata/test_api_smoke.py`）：
  - 混合语料 5 帧批编码（`852×480` / `910×512` / `288×512` 混尺寸同批，按 `(size,text)` 连续段自动分组）：返回 `256` 维向量范数 `0.9987~1.0023`（bf16 归一化固有 ±0.3%，与脚本实验同源）；
  - **逐位确定性**：同一输入重复请求 `max|Δvec| = 0.0`，同批重复项亦 `0.0`；
  - 裁剪图检索自查：对 `anime@50s` / `terminal@10s` 帧裁 `(5%~55%)` 子图带 `CROP_Q` 查询，5 帧中均 **top-1 命中自身**（`0.633` / `0.774`，次高 `0.39` / `0.72`）——注：同场景连续帧（如诊室近景互裁）属实验已记录的模型固有 rank 歧义，非 API 引入；
  - 纯文本项 + `dimensions=512` + `encoding_format=base64`：返回 `512` 维 fp32 base64，范数 `1.0000`；
  - 规范对齐回归（对照 SiliconFlow OpenAPI）：裸字符串 input → 256 维单位向量、`usage.prompt_tokens=10`；单对象（非数组）→ `159 tok`；混合数组 `[裸文本, {image}, {image,text}]` → 3 向量、images/texts 正确分流；裸 base64 图片（无 data-URI 前缀）→ 正常；`model` 末段匹配 `200`、错模型 `400`；空 input `422`；
  - 预热后单帧项 `wall≈51ms`（含 HTTP + JPEG 解码 + 单件批固定开销），批编码与实验一致 `~18-20ms/帧`；
  - 取消回归（`testdata/test_api_cancel.py`）：64 项请求占锁时，另一 64 项请求等锁中被断连即放弃（后续 1 项请求 `wall=0.38s` 未等幽灵批），解码中取消在每 16 项子批边界生效，服务端日志出现 `embeddings cancelled: client disconnected`。并发语义与 ASR 服务一致：HTTP 层并行收请求、图像解码在锁外、GPU 编码经 `Lock` 串行（模板/网格缓存为可变状态）。http(s) 图像项经共享 `httpx.AsyncClient` **并发拉取**且 `task.cancel()` 可中断在飞读；`asyncio.gather` 首错传播时其余子任务会被显式取消+排空，不留孤儿下载。
