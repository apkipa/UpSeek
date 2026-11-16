# 视觉检索全图/封面召回退化排查、双路融合消融与 Medoid $\tau$ 实测（2026）

> **定位**：由一次真实生产复现触发的视觉检索引擎专项调研与消融实验——外部上传 `#4 VRChat | KizunaAI | 现场录制` 一张位于原片 **`13:13`** 附近的封面截图，视频级排序虽能将 `#4` 排在第 `1` 名（`0.7254`，远高于 `#3` 的 `0.5599`），但 `#4` 内部命中时间点却把 `14:42`（`882.10s`）排在第 `1`、把真正覆盖 `13:13` 的聚簇排到第 **`26` / `30` / `62`** 名（按 Qdrant 点位或重叠区间口径）。本报告通过原片逐帧溯源、Stage-1/Stage-2 拆解、8 组免重刷融合消融（Part A）、`τ` 扫参（Part B）、46 帧稀疏池零指令对比（Part C）以及后续 **`5,897` 点现网全库实测反转复盘 + 单线程 `SSE2`/剪枝聚簇优化（§4.4 / §6）** 给出现场实测依据。
>
> **可复现脚本**：[`python/testdata/test_visual_query_ablation.py`](../../python/testdata/test_visual_query_ablation.py)（基于在线 `:8102 WeMM-Embedding-2B`、`:6333 Qdrant` `5,648` 向量点、S3 `blobs/` 原片与本地 `redis_p05/p11` 语料）

---

## 1. 三个核心疑问的直接核查结论

### 1.1 `13:13` 这帧有没有被 Stage 1「静帧折叠」吞掉？——没有，是 Stage 2 `Medoid-Ball (τ=0.96)` 语义聚簇合并

| 阶段 | 判据与代码位置 | `#4 @ 13:13` 邻域实测数据 | 真实作用与影响 |
|---|---|---|---|
| **Stage 1：静帧折叠** | [`golang/internal/media/fold.go`](../../golang/internal/media/fold.go#L88)<br>`64×64` Y 平面灰度 `MAD <= 3.0`、`MaxGap = 10s` | `792.98s..794.73s` 与 `793.98s` 之间 `gray64_MAD = 9.36 ~ 36.78`（远高于 `3.0`）；仅 `[750s..900s]` 就保留 **`1,498` / `4,501`** 个锚点帧，其中 `[792.53s..794.23s]` 有 **39 个存活锚点帧** | **绝对没有被 Stage 1 折叠**：Stage 1 只合并静止不动或极微动帧 |
| **Stage 2：Medoid-Ball 聚簇** | [`golang/internal/cluster/cluster.go`](../../golang/internal/cluster/cluster.go#L82)<br>2048 维余弦相似度 `>= 0.960` | 同在 `1.7s` 窗口内，`792.98s..794.48s` 之间余弦普遍达 **`0.9575 ~ 0.9713`**；结果 `39` 个锚点帧合并为 1 簇，选出的中心代表帧落在稍后已放下双剪刀手的 **`793.97s`（`13:13.97`）** | 舞台大景构图 95% 不变（同舞台、同角色、Hello Kitty / My Melody 背景灯效），导致同一广角镜头的轻微手势/舞步变化在语义向量上仍 $\ge 0.96$ 而合并 |

- **逐帧 `MAD` 滑窗溯源原片（`#4` S3 `video_hash`，`3840×2160`）**：
  - 全帧直比：封面 `640×360` 对原片 `12:50..15:00` 所有帧全图 `MAD >= 55.50`（差异较大，因原片远景四周有大片观众与舞台地板）；
  - 居中裁切对比：取原片中心 **`60%` 区域** `(scale=0.6, x=126, y=72)` 后，在 **`793.45s`（`13:13.45`）**处 `MAD` 骤降至 **`28.08`**（相邻帧明显升高：`792.95s` `37.00`、`793.93s` `34.62`、`794.78s` `44.61`）。确认封面并非原生全帧截图，而是对 `13:13.45` 做了约 `1.67×` **居中放大裁切 + 重编码**，因此在**构图比例（人物占画面高度比）**上反而逼近录制者走到舞台前近景的 **`14:42`（`882.10s`）**（后者中心 `60%` 裁切 `MAD` 也高达 `40.47`）。

### 1.2 `"Find the video frame that contains this cropped region."` 是官方指令吗？——不是，它是本仓库自研词条

1. **核查 Hugging Face 权重缓存**：`~/.cache/huggingface/hub/models--tencent--WeMM-Embedding-2B/.../config_sentence_transformers.json` 中 **`"prompts": {}, "default_prompt_name": null`**，`WeMM-Embedding-2B` 原生 README 示例也不注入写死的裁剪指令。
2. **溯源仓库历史**：[`docs/plans/DESIGN_AND_RESEARCH.md`](../plans/DESIGN_AND_RESEARCH.md#L626) 与 [`EXPERIMENTS_VISUAL.md` §3.3](../plans/EXPERIMENTS_VISUAL.md#L183-L201) 明确记载：MMEB 官方榜单是“按数据集分任务定制指令”（整图相似用 `"Find a day-to-day image that looks similar to the provided image."`，部分到整体才用 crop 指令）；项目早前只用 **12 个局部小裁剪块** 做了 Prompt 消融，就把 [`visual.go`](../../golang/internal/search/visual.go#L143-L145) 的 `imageInstruction` 统一写死了 `"Find the video frame that contains this cropped region."`，并把「整帧图搜图 / 外部截图搜帧测试」留在 [`EXPERIMENTS_VISUAL.md` 待办](../plans/EXPERIMENTS_VISUAL.md#L303) 未测。
3. **为什么不对称指令在这里伤得特别重？**
   - 索引端用 `"Describe the visual content of this video frame."`（`v_doc`），查询端用 `cropped region`（`v_crop`），两者编码同一张封面图的余弦本身就只有 **`0.7457`**（相当于向量偏转约 $41.8^\circ$）；
   - **`cropped region` 指令压低并拉扁了所有同舞台镜头的分数分布**（`#4` 内前 100 名全挤在 `0.70 ~ 0.725` 极窄区间），令 `793.45s` 原帧本身得分反而不如 `882.10s`（单帧对称下 `0.9369 vs 0.9385`、`792.95s` 可达 `0.9400` 排第 `1`；而在 `cropped region` 下 `793.45s` 仅 `0.6972` vs `882.10s` 的 `0.7281`，差出 `0.0309`）。
   - 不改任何入库向量、仅把查询指令换为对称的 `"Describe the visual content of this video frame."`，该封面在 `#4` Qdrant 内的目标时间簇（`13:13`, `793.97s`）立刻从 **第 `62` 名（覆盖区最早第 `26` 名）升至第 `3` 名（`0.9333`）**。

---

## 2. 八种查询与融合策略跨场景盲测（现网 Qdrant `5,648` 点）

### 2.1 实验设计
从本地 S3 `blobs/` 与 MySQL 提取当前归档视频 `#1..#5` 构建三类互补测试集（全部按线上 `max_side=640, JPEG q=90` 编码），对比 8 种策略（耗时口径：`:8102` 单图 `batch=1` 实测 `156.4 ms`，`batch=2` 双指令单次请求实测 **`208.5 ms`**，仅多 `52.1 ms`）：
- **`G1_zoom_cover`（`n=11`）**：外部 `#4 @ 13:13` 封面（`640×360`）+ `#3/#4/#5` 已知时刻 `60%` 居中放大推近裁切（`0.2..0.8`，命中容差 `±2.0s`）。
- **`G1_s3_covers`（`n=5`）**：线上库 `#1..#5` 各自 S3 `cover_hash` 原封面（检验视频级 Top-1）。
- **`G2_whole_frame`（`n=11`）**：`#1/#3/#4/#5` 原帧 100% 构图截图（`±2.0s`）。
- **`G3_sub_crop`（`n=10`）**：`#1/#3/#4/#5` 真正的局部主体截图（`50%×50% = 25%` 面积与 `35%×35% = 12.25%` 面积，避开纯色空白角，`±2.0s`）。

### 2.2 实测对比全表（越靠前越好：`Top-K` 越高、`MeanRank/WorstRank` 越低越好）

所有 8 种策略在 `G1_zoom_cover (11/11)`、`G1_s3_covers (5/5)`、`G2_whole_frame (11/11)`、`G3_sub_crop (10/10)` 上均实现 **`100%` 视频级 Top-1 命中**；真正拉开差距的是**视频内准确时刻点排名**：

| 策略 | 说明 | 查询代价<br>(`:8102` + Qdrant) | `G1_zoom_cover (n=11)`<br>`Top1/3/5` \| `Mean / Med / Worst` | **`ext_cover @ 13:13` 排名** | `G2_whole_frame (n=11)`<br>`Top1/3/5` \| `Mean / Med / Worst` | `G3_sub_crop (n=10)`<br>`Top1/3/5` \| `Mean / Med / Worst` |
|---|---|---|---|---|---|---|
| **`S1_prod_crop`**（线上现状） | `"Find ... cropped region."` | 1× 编码 (`156ms`) + 1 查 | `4 / 6 / 8` \| `6.36 / 3.0 / 26` | **`#26`**（`13:13` 簇 `#62`） | `8 / 10 / 10` \| `1.82 / 1.0 / 6` | `3 / 5 / 6` \| `25.00 / 4.0 / 193` |
| **`S2_sym_doc`**（全对称指令） | `"Describe the visual content..."` | 1× 编码 + 1 查 | `4 /` **`9`** `/ 10` \| `2.55 / 2.0 / 6` | **`#3`** | `9 / 10 / 11` \| `1.36 / 1.0 / 4` | `3 / 4 / 5` \| **`7.80`** `/ 5.5 /` **`18`** |
| **`S3_raw_image`**（空指令） | `{"image": uri}` | 1× 编码 + 1 查 | `3 / 6 / 7` \| `8.27 / 3.0 / 24` | `#3` | `6 / 8 / 9` \| `5.09 / 1.0 / 32` | `4 / 4 / 4` \| `14.30 / 8.0 / 55` |
| **`S4_match_image`**（图匹配指令） | `"Find ... matches this image."` | 1× 编码 + 1 查 | `4 / 7 / 8` \| `4.00 / 2.0 / 16` | `#16` | `7 / 9 / 9` \| `6.36 / 1.0 / 42` | `3 / 4 / 4` \| `15.30 / 9.0 / 77` |
| **`S5_hybrid_prompt`**（单串“或”指令） | `"matches image or contains crop"` | 1× 编码 + 1 查 | `3 / 7 / 9` \| `4.45 / 2.0 / 21` | `#21` | `8 / 10 / 11` \| `1.64 / 1.0 / 5` | `3 / 4 / 5` \| `18.60 / 5.5 / 126` |
| **`S6_vec_lerp_50`** ⭐ | `L2Norm(0.5·v_doc + 0.5·v_crop)` | **`batch=2` (`208.5ms`) + 1 查** | **`5 / 7 / 11`** \| **`2.45 / 2.0 / 5`** | **`#5`** | **`10 / 11 / 11` \| `1.09 / 1.0 / 2`** | `3 / 5 / 6` \| `11.30 /` **`3.5`** `/ 62` |
| **`S7_vec_lerp_65_crop`** | `L2Norm(0.35·v_doc + 0.65·v_crop)` | `batch=2` (`208.5ms`) + 1 查 | `5 / 7 / 9` \| `3.18 / 2.0 / 9` | `#8` | `9 / 11 / 11` \| `1.18 / 1.0 / 2` | `3 / 5 / 6` \| `14.20 /` **`3.0`** `/ 93` |
| **`S8_dual_rrf`** ⭐ | `RRF(r_doc, r_crop), k=60` | `batch=2` (`208.5ms`) + 2 查 | **`5 / 8 / 9`** \| `2.73 / 2.0 / 7` | `#6` | **`10 / 11 / 11` \| `1.09 / 1.0 / 2`** | **`4 / 5 / 6`** \| `10.20 / 4.0 / 51` |

### 2.3 关键发现与机制拆解
1. **单提示词对比（不改索引时的核心结论）**：
   - 之前认为 `"cropped region"` 是最佳单提示词，只是 12 张局部裁剪小样本下的片面结论；本次扩到 32 张样本发现：**在整图 (`G2`) 和推近图 (`G1`) 上，`S2_sym_doc` 大幅吊打 `S1_prod_crop`（`G1` MeanRank `6.36 → 2.55`，`G2` `1.82 → 1.36`，外部封面 `#26 → #3`）**；即便在 **`G3_sub_crop` 上，`S1_prod_crop` 的长尾也反而更差**（`c35_v4@793` 掉到 **`#193`**，而 `S2_sym_doc` 是 **`#16`**；仅在个别中等裁剪如 `c50_v4@1150` 上 `S1` 胜出：`#3 vs #15`）。
   - `S3_raw_image`（空指令）与 `S4_match_image`（`"matches this image"`）都明显不如对称的 `S2_sym_doc`（`G2 MeanRank` 分别劣化为 `5.09` 与 `6.36`）；把“整图或裁剪”写成一句自然语言（`S5_hybrid_prompt`）同样几乎退化回 `S4/S1` 之间，无法兼得。
2. **向量平均融合（`S6_vec_lerp_50`）与双路 `RRF`（`S8_dual_rrf`）同时跑赢单一指令**：
   - **为什么不能用 `max(score_doc, score_crop)` 做双路融合？** 实测 `v_doc` 对同片画面的余弦落在 `0.89~0.95`，而 `v_crop` 落在 `0.68~0.75`，两者存在 **~0.20 的系统性基线差**，若直接取分数 `max`，`v_crop` 会被完全架空，必须用与分值量纲无关的 **RRF** 或 **向量加权归一化后单次查询（`S6`）**。
   - **兼顾成本与收益的最优解是 `S6_vec_lerp_50`（或 `S8_dual_rrf`）**：
     - 只需一次 `batch=2` 请求送 `:8102`（`208.5ms`，比线上多 `~52ms`）即可拿到 `v_doc` 和 `v_crop`，对二者取等权均值再 `L2` 归一化（**仍只查一次 Qdrant、不改索引、不加缓存复杂度**）；
     - 它让 `G1_zoom_cover` **`Top-5 = 11/11`（`WorstRank` 从 `26` 收敛到 `5`！）**、`G2_whole_frame` **`Top-1 = 10/11, Top-3 = 11/11`（`MeanRank = 1.09`）**，且 `G3_sub_crop` 中位排名比 `S1` 更锐利（`3.5 vs 4.0`，`WorstRank` 从 `193` 降到 `62`），`c50_v4@1150` 也保留住了裁剪优势（`#15 → #2`）。

---

## 3. `Medoid-Ball τ` 聚簇扫参对比（`#4 [750s..900s]`，150s 舞台片段）

对 `#4` 原片 `[750s..900s]` 解码 **`4,501` 帧**，经 Stage 1（`MAD <= 3.0, MaxGap=10s`）折叠为 **`1,498` 个锚点帧**并全量送入 `:8102` 编码，按 [`golang/internal/cluster/cluster.go`](../../golang/internal/cluster/cluster.go#L82) 完全一致的贪心 `Medoid-Ball` 逻辑扫描 $\tau \in [0.96, 1.00]$，考察外部封面（`target = 793.45s ± 1.5s`）在片段内的排名变化：

| `τ` | 存活锚点 | 聚簇点数 | 压缩比 (点/锚) | 最大簇帧数 | `S1_prod_crop` 排名 (Top1时刻) | `S2_sym_doc` 排名 (得分) | `S6_vec_lerp_50` 排名 (Top1时刻) | `S8_dual_rrf` 排名 (Top1时刻) |
|---:|---:|---:|---:|---:|---|---|---|---|
| **`0.960`**（线上） | `1,498` | `156` | `9.6×` | `78` | `#6` (`881.9s`) | **`#1`** (`0.9291`) | `#5` (`883.07s`) | `#5` (`883.07s`) |
| `0.970` | `1,498` | `382` | `3.9×` | `28` | `#35` (`881.9s`) | **`#1`** (`0.9377`) | `#7` (`883.07s`) | `#22` (`883.07s`) |
| `0.975` | `1,498` | `606` | `2.5×` | `16` | `#59` (`881.9s`) | **`#1`** (`0.9377`) | `#4` (`769.47s`) | `#11` (`769.47s`) |
| `0.980` | `1,498` | `973` | `1.5×` | `8` | `#85` (`881.9s`) | **`#1`** (`0.9413`) | **`#1`** (`792.60s`) | `#11` (`882.10s`) |
| `0.985` | `1,498` | `1,334` | `1.1×` | `4` | `#142` (`881.9s`) | **`#1`** (`0.9413`) | `#5` (`769.47s`) | `#19` (`769.47s`) |
| `0.990` | `1,498` | `1,488` | `1.01×` | `2` | `#155` (`881.9s`) | **`#1`** (`0.9413`) | `#5` (`769.47s`) | `#21` (`769.47s`) |
| `1.000`（不聚簇） | `1,498` | `1,498` | `1.0×` | `1` | `#155` (`881.9s`) | **`#1`** (`0.9413`) | `#5` (`769.47s`) | `#21` (`769.47s`) |

**扫参结论**：
1. **调高 $\tau$ 绝对救不了 `S1_prod_crop`**：当 $\tau$ 从 `0.96` 收到 `1.00` 释放出更多相似单帧后，反而放大了 `14:42 (881.9s)` 等近景镜头群的噪声竞争，把 `S1_prod_crop` 的目标排名一路从 `#6` 拖垮到 **`#155`**。
2. **主因是查询指令不匹配，`τ=0.96` 本身代价极高地压缩了 9.6× 向量点**：若配合对称指令或 `S6_vec_lerp_50` 查询，`τ=0.960` 在兼顾 `9.6×` 存储压缩的同时已能稳定落入 **Top 1~5**（`τ=0.980` 虽能额外挤出 `+0.012` 动作峰值相似度并让 `S6` 拿到 `#1`，但点数暴涨 `6.2×`，也会显著推高如 `#5` 高动视频的 `visual.json` 体积与 Qdrant 存储）。

---

## 4. 全链路零指令（`ALL NO-PROMPT`）端到端消融与「为何被 MMEB 官方评测带偏」复盘

### 4.1 复盘：为什么会被 MMEB 评测范式与早期消融“带坑里”？（三重机制陷阱）

1. **陷阱一：混淆了 MMEB「单数据集单任务隔离索引」与生产「单库多任务共享索引」**
   - `WeMM-Embedding-2B` 汇报的 MMEB-v2（78 个数据集）与 MMEB-v3（190 个任务）在学术评测（`mmeb_v3_eval`）中，**每个数据集都独立构建只服务单一查询形态的一次性候选池**：例如局部框定位数据集（RefCOCO 等）的候选池**只会收到裁剪框查询**，绝不会收到整图封面或自由文本；部分数据集甚至需要指令去消除“找动作前后结果图”vs“找同一物体”的人为任务歧义。
   - UpSeek 生产环境中**每个视频聚簇在 Qdrant 中只有唯一一份共享向量**，必须同时服务四类混合查询：① 自由中文/英文文本搜画面、② 外部封面/整帧搜画面、③ 局部小裁剪搜画面、④ 图文联合搜画面。把单任务专用指令硬套进多任务共享索引，必然出现“顾头不顾尾”的冲突。
2. **陷阱二：`WeMM-Embedding-2B` 原生即为零指令统一跨模态空间，强加英文人工指令反而引发子空间坍缩与偏转**
   - 核查本机 Hugging Face 权重缓存 `config_sentence_transformers.json`，确认其 **`"prompts": {}, "default_prompt_name": null`**；官方 `README.md` 的 `SentenceTransformer` 快速上手示例也直接传入裸文本 `queries` 与裸图 `{"image": ...}`，不注入人工前缀。甚至本仓早期终端裁剪实验 [`python/testdata/test_crop_grid.py`](../../python/testdata/test_crop_grid.py#L20-L42) 在候选文档侧原本用的也是无指令 `[{"image": f}]`。
   - **入库侧负作用**：给所有入库帧统一加 `doc="Describe the visual content of this video frame."`，等价于把高分辨率视觉表征投影进“粗粒度图像描述（Captioning）子空间”——不仅推高了同场景不同动作帧之间的余弦相似度（`#4` 同舞台舞姿可达 `0.9575 ~ 0.9713`），还会将跨模态中文文搜图的正负样本平均余弦间隔压缩约 **24%**（`+0.1402 → +0.1067`）。
   - **查询侧负作用**：给所有图搜图查询统一加 `q="Find the video frame that contains this cropped region."`（[`visual.go`](../../golang/internal/search/visual.go#L144)），又把查询向量相对 `v_doc` 偏转约 **$41.8^\circ$**（同一封面 `cos = 0.7457`），直接打散了封面与整帧的全局构图排序。
3. **陷阱三：[`EXPERIMENTS_VISUAL.md` §3.3](../plans/EXPERIMENTS_VISUAL.md#L183-L201) 的「单边控制变量盲区（局部最优假象）」**
   - 第一轮测试**固定候选侧已有任务指令**，仅把查询改为 `noprompt`，结果从 `meanRank 6.2` 掉到 `7.8`——那其实是“一侧带指令、一侧不带指令”的**不对称惩罚**（与本文 §2 现网库上 `S3_raw_image` 劣化的机制完全相同）；
   - 第二轮测试**固定查询侧使用 `"Find the video frame that contains this cropped region."`**，仅把候选改为 `doc=none`，结果从 `3.6` 掉到 `5.1`——同样是“查询强绑定 crop 指令、文档无指令”的**反向不对称错位**（本次 §4.2 实测 `doc=none + q=crop` 在自然裁剪上 `MeanRank` 从 `1.75` 恶化到 `4.38`、`Worst` 从 `3` 掉到 `26`，在终端裁剪上从 `2.40` 掉到 `3.20`，1:1 复现了当年假象）；
   - **唯独漏测了「双侧同时清零（`doc=none + qry=none / raw_text`）」这一原生对称基线**，从而用两个不对称劣解误推出“双侧都必须加人工英文指令”。

### 4.2 全链路重编码实测：`ALL NO-PROMPT` vs 双侧指令 / 线上不对称（五大场景对照）

为彻底排除存量 Qdrant 向量携带 `DOC_PROMPT` 的历史包袱，分别在两套候选池上以相同预处理（候选帧 `WEBP q=80, max_side=640`、查询图 `JPEG q=85/90, max_side=640`，`2048d` 全维）全量重编码对比：

- **候选池 A（46 帧跨视频+密集强竞争帧池）**：视频 `#3`（8 帧）+ `#4`（28 帧，包含 `13:13` 邻域逐帧 `792.37s / 792.95s / 793.45s / 793.97s / 797.27s` 与强干扰近景 `880.4s / 882.1s`）+ `#5`（10 帧）；覆盖 **外部 `#4 @ 13:13` 封面**、**`Zoom 60%`（`n=8`）**、**`12.25%~25%` 局部主体裁剪（`n=8`）** 与 **中文文搜图（`n=6`）**。
- **候选池 B（66 帧终端 OCR 录屏帧池）**：复刻 [`test_crop_grid.py`](../../python/testdata/test_crop_grid.py#L25-L36)，对 `redis_p05.mp4`（30 帧）与 `redis_p11.mp4`（36 帧）每 `10s` 抽一帧并用完全相同的 **10 个终端命令行/标题区域裁剪块** 检索精确源帧。

#### 表 1：纯视觉检索四大场景重编码对比（越靠前越好）

| 方案组合（索引侧 + 查询侧） | 外部 `13:13` 封面 (`46` 帧池)<br>命中排名（得分 \| `#1` 帧） | `Zoom 60%` (`n=8`)<br>`Top1/3` \| `Mean` \| `Worst` | `12%~25%` 局部裁剪 (`n=8`)<br>`Top1/3` \| `Mean / Worst` \| `ranks` | 终端 OCR 局部裁剪 (`n=10`, `66` 帧池)<br>`Top1/3` \| `Mean` \| `ranks` |
|---|---|---|---|---|
| **`ALL NO-PROMPT`**<br>(`doc=none, q=none`) ⭐ | **`#1 / 46`** (`0.9328` \| `v4@793.43s` 原帧！) | **`8/8` \| `8/8` \| `1.00` \| `1`** | `5/8` \| **`8/8 (100%)` \| `1.75 / 3`**<br>`[3, 1, 1, 3, 3, 1, 1, 1]` | `4/10` \| **`8/10` \| `2.40`**<br>`[1, 1, 3, 5, 1, 1, 2, 6, 2, 2]` |
| `NO-PROMPT DOC + CROP_Q`<br>(`doc=none, q=crop`，复现 §3.3 假象) | — | — | `6/8` \| `7/8` \| `4.38 / 26`<br>`[3, 1, 1, 1, 26, 1, 1, 1]` | `4/10` \| `7/10` \| `3.20`<br>`[1, 1, 5, 7, 1, 1, 3, 9, 2, 2]` |
| `BOTH DOC-PROMPT`<br>(`doc=desc, q=desc`) | **`#1 / 46`** (`0.9412` \| `v4@792.93s`) | **`8/8` \| `8/8` \| `1.00` \| `1`** | `7/8` \| `7/8` \| `3.00 / 17`<br>`[1, 1, 1, 1, 17, 1, 1, 1]` | **`5/10`** \| **`8/10` \| `2.20`**<br>`[1, 1, 3, 5, 1, 1, 1, 5, 2, 2]` |
| `PROD ASYM`（线上现状）<br>(`doc=desc, q=crop`) | `#4 / 46` (`0.7097` \| 误选 `v4@882.07s` `0.7286`) | `7/8` \| `8/8` \| `1.12` \| `2` | `7/8` \| `7/8` \| `4.25 / 27`<br>`[1, 1, 1, 1, 27, 1, 1, 1]` | `5/10` \| `7/10` \| `2.70`<br>`[1, 1, 6, 5, 1, 1, 1, 7, 2, 2]` |
| `PROD INDEX + LERP50`<br>(`doc=desc, q=0.5·doc+0.5·crop`) | `#2 / 46` (`0.8837` \| `#1` 仍为 `v4@882.07s` `0.8852`) | **`8/8` \| `8/8` \| `1.00` \| `1`** | `7/8` \| `7/8` \| `3.50 / 21`<br>`[1, 1, 1, 1, 21, 1, 1, 1]` | — |

#### 表 2：跨模态中文文本搜画面对比（`n=6`，`46` 帧池）

测试 6 条跨视频中文描述（覆盖 `#3` 碧蓝航线联动 PV、`#4` 舞台 Hello Kitty/剪刀手、`#5` 蒙面抢劫/燃烧汽车）：

| 方案组合（索引侧 + 文本查询侧） | `vid_top1` | `avg_margin`（最佳目标帧 − 最佳干扰视频帧） | `min_margin`（最难一条） |
|---|---:|---:|---:|
| **`ALL NO-PROMPT` (`doc=none, q=raw_text`)** ⭐ | **`6 / 6`** | **`+0.1402`**（相对线上 **`+31%`**） | **`+0.0992`**（相对线上 **`+42%`**） |
| `DOC-PROMPT + RAW TEXT` (`doc=desc, q=raw_text`) | `6 / 6` | `+0.1234` | `+0.0849` |
| `NO-PROMPT DOC + TEXT_INSTR` (`doc=none, q=inst`) | `6 / 6` | `+0.1165` | `+0.0704` |
| `PROD` 线上现状 (`doc=desc, q=TEXT_INSTR`) | `6 / 6` | `+0.1067` | `+0.0700` |

**Part C 稀疏池局部现象（后在 §4.4 全库现网实测中被反转）**：
1. 在上述 **46 帧稀疏池** 上，`ALL NO-PROMPT` 曾看似全面胜出（外部封面 `#1`、`Zoom 60%` `8/8`、`12%~25%` 裁剪 `100% Top-3`、文搜图 margin `+31%`）；
2. **重要教训**：46 帧池平均每分钟只取 1 帧，**严重低估了长视频内部“同舞台同色灯光但不同姿态/景别”的高密度干扰竞争**。真实全库上线实测结果见下文 **§4.4**——切勿凭稀疏小样本直接推翻 `DOC_PROMPT`！

### 4.3 补充实测：裸拼 `{"image", "text"}` 在零指令池上的自吸附现象

核查模型 Hugging Face 权重快照（`tencent/WeMM-Embedding-2B`）：`sentence_bert_config.json` 将 `"image+text"` 作为原生支持的模态，`additional_chat_templates/sentence_transformers.jinja` 直接渲染 `<|vision_start|><|image_pad|><|vision_end|>{text}` 且无默认系统提示词。在零指令候选池上测试发现：

| 查询构造 | `#3/#4/#5` 跨场景 CIR (`n=5`)<br>`Top1/3` \| `Mean` \| **自吸附到原图数** | `redis_p05/p11` (`66` 帧)<br>跨命令 `MOD(n=4)` `Mean` \| `ranks` | `redis_p05/p11` (`66` 帧)<br>模糊角裁+字 `REF(n=2)` `ranks` | 综合混合集 (`13:13` 封面+字 / 跨视频)<br>`MeanRank` \| `ranks` |
|---|---|---|---|---|
| **裸拼 `{"image": u, "text": txt}`** | `0/5` \| `2/5` \| `4.00` \| **`5/5`（全部卡死原图自身，`cos_self=0.62~0.87`）** | `13.00` \| `[21, 1, 16, 14]`（自吸附 `1/4`） | `[5, 1]`（`Mean 3.00`） | `2.67` \| `[1, 5, 2]` |
| **Late Fusion** (`0.25·E(img)+0.75·E(txt)`) | `1/5` \| `3/5` \| `4.00` \| `2/5` | — | — | — |
| **旧 `cropped region` 图文指令** (`Find ... cropped region and matches ...`) | — | `5.00` \| `[2, 1, 15, 2]` | **`[1, 1]`** | `1.67` \| `[2, 1, 2]` |
| **中性关系桥接前缀**<br>`"Find the video frame that matches this image and description: " + txt` | —（同族关系引导自吸附 **`0/5`**） | `6.25` \| `[3, 1, 17, 4]`（`0/4` 自吸附） | **`[1, 1]`** | **`1.33`** \| **`[1, 1, 2]`** |

### 4.4 全量 `5,897` 点 `turbo8` 现网反转复盘：为什么「全零指令」在真实长视频上翻车？

当我们将生产环境实际切到 `ALL NO-PROMPT`（入库纯图 + 纯图/纯文零指令 + 图文桥接）并重刷 `#1..#5` 写入 **`5,897` 点 `Qdrant turbo8` 全量索引**后，按 §2.1 完全相同的 **32 样本盲测** 重测，却发生了显著退化——前几名充斥动作毫不相干的干扰帧：

#### 1. 全量真实 Qdrant 库（~5,700 点 `turbo8`）同口径反转对照

| 方案组合（均为全库 ~5,700 点真实 Qdrant 检索） | `G1_zoom_cover (n=11)`<br>`Top1/3/5` \| `Mean / Med / Worst` | **外部 `13:13` 封面**<br>片内排名 | `G2_whole_frame (n=11)`<br>`Top1/3/5` \| `Mean / Worst` | `G3_sub_crop (n=10)`<br>`Top1/3/5` \| `Mean / Med / Worst` |
|---|---|---|---|---|
| **旧现网** (`doc=desc, q=crop`, `5,648` 点) | `4 / 6 / 8` \| `6.36 / 3.0 / 26` | `#26`（`14:42` 排 `#1`） | `8 / 10 / 10` \| `1.82 / 6` | `3 / 5 / 6` \| `25.00 / 4.0 / 193` |
| **全零指令 `ALL NO-PROMPT`** (`5,897` 点) ❌ | `4 / 5 /` **`5`** \| `6.09 / 6.0 / 16` | `#6 ~ #10`（`01:56`、`00:20`、`00:19` 霸前五） | **`10 / 11 / 11` \| `1.09 / 2`** | `3 / 3 /` **`3`** \| `11.50 /` **`8.0`** `/ 24` |
| **`S2_sym_doc` 对称指令** (`doc=desc, q=desc`, `5,648` 点) ⭐ | `4 /` **`9 / 10`** \| `2.55 /` **`2.0`** `/ 6` | **`#3`** | `9 / 10 / 11` \| `1.36 / 4` | `3 / 4 / 5` \| **`7.80`** `/ 5.5 /` **`18`** |
| **`S6_vec_lerp_50`** (`doc=desc, q=0.5·doc+0.5·crop`, `batch=2`) | **`5 / 7 / 11`** \| **`2.45 / 2.0 / 5`** | **`#5`** | **`10 / 11 / 11` \| `1.09 / 2`** | `3 /` **`5 / 6`** \| `11.30 /` **`3.5`** `/ 62` |

#### 2. 逐帧解码与 `RGB_MAD` 排查出的物理真凶
1. **去掉 `DOC_PROMPT` 后，模型退化为“舞台灯光/色温直方图匹配”**：
   - 全片 `#4`（29 分钟）RGB 滑窗溯源找到封面真正的像素来源帧是 **`793.13s`（`13:13.13`，唯一 `RGB_MAD = 20.04`，`scale=0.6`）**——仅 `0.3s` 后的 `793.43s` 舞台聚光灯刚从**青蓝色**切换到**亮黄色**。
   - 肉眼核查 `ALL NO-PROMPT` 在 `/api/v1/search/visual` 里排在最前面的干扰帧：`#1 116.7s`（`01:56.7`，双手抱胸）、`#2 20.1s`（`00:20.1`，双手低垂）、`#4 19.2s`（`00:19.2`，**大字站立 T-pose**）、`#5 401.7s`（`06:41.7`，单手举天）。它们和“眨眼比剪刀手”**人物姿态毫不相干，唯独舞台都打着完全一致的青蓝色斜射聚光灯**。
   - 对同一批 12 张代表帧直接重编码对比（精确 `float32`）：
     - 无 `DOC_PROMPT`：`116.7s` 得 **`0.9392`** 反超真值帧 `793.13s`（`0.9365`）与 `793.97s`（`0.9368`）；
     - **加上 `DOC_PROMPT`（`doc=desc, q=desc`）**：`VLM` 被迫提取“角色动作与画面语义”而非表层灯色，`793.13s`（**`0.9387`**）与 `793.97s`（**`0.9364`**）升至 **`#1 / #2`**，而青蓝灯光异姿态干扰帧 `116.7s`（`0.9165`）与 `20.1s`（`0.9158`）**立降 `~0.020`** 退居 `#9 / #11`。
2. **`Qdrant turbo8` 对窄分差帧有 `±0.009`（单对相对 `~0.017`）量化抖动**：
   - 在 `float32` 下 `793.97s`（`0.9368`）原本领先 `401.7s`（`0.9226`）`+0.0142`；落入 `turbo8` 8-bit 量化后变成了 `0.9279` vs `0.9302`。当保持 `turbo8` 不变时，唯有让查询保持与入库**$0^\circ$ 对称的语义空间（避免 `CROP_PROMPT` 把分数全压扁在 `0.68 ~ 0.73`）**并保留 `DOC_PROMPT` 对语义主体的约束，才能稳住前排排序。

#### 3. 补测加验（保持 `DOC_PROMPT` 入库）：纯图查询用对称 `DOC_PROMPT` vs 原 `CROP_PROMPT`（6 组 62 样本全胜）

为验证在原版 `DOC_PROMPT` 入库与 `turbo8` 下，纯图查询改用对称 `DOC_PROMPT`（单图 `batch=1`）是否会输在**极小局部裁剪**上，额外在 **154 帧高密混合池**（`redis_p05/p11` 66 帧 + `#4` 全片每 `20s` 88 帧）补测 `9%~16%` 与 `25%~36%` 两组裁剪，汇总全部 6 组：

| 测试组（入库均为 `DOC_PROMPT`） | `CROP_PROMPT`（原纯图指令） | **对称 `DOC_PROMPT`**（纯图定案）⭐ |
|---|---|---|
| 全库 `turbo8` `G1_zoom_cover` (`n=11`) | `Top-3 = 6/11`，`Mean = 6.36`（`13:13` **`#26`**） | **`Top-3 = 9/11`，`Mean = 2.55`（`13:13` `#3`）** |
| 全库 `turbo8` `G2_whole_frame` (`n=11`) | `Top-5 = 10/11`，`Mean = 1.82` | **`Top-5 = 11/11`，`Mean = 1.36`** |
| 全库 `turbo8` `G3_sub_crop` (`n=10`) | `Mean = 25.00`，`Worst = 193` | **`Mean = 7.80`，`Worst = 18`** |
| `redis` 终端 OCR 裁剪 (`n=10`, 66 帧池) | `Top-3 = 7/10`，`Mean = 2.70` | **`Top-3 = 8/10`，`Mean = 2.20`** |
| 154 帧混合池 `9%~16%` 极小裁剪 (`n=12`) | `Top-3 = 4/12, Top-5 = 6/12, Mean = 12.00` | **`Top-3 = 5/12, Top-5 = 7/12, Mean = 9.08`** |
| 154 帧混合池 `25%~36%` 中等裁剪 (`n=8`) | `Top-1 = 4/8, Top-3 = 4/8, Mean = 5.62` | **`Top-1 = 5/8, Top-3 = 7/8, Mean = 3.75`** |

### 4.5 官方 `mmeb_v3_eval` 源码与 `MMEB_Test_Instruct` 原始样本溯源（为什么名词替换不 OOD 而 `cropped region` 会 OOD）

为彻底厘清“哪些改写安全、哪些指令才是分布外（OOD）”以及确定图文融合（`image_text`）的最终默认 Prompt，直接拉取官方 `Tencent/WeMM-Embedding`（`mmeb_v3_eval/README.md` 声明 *"Dataset instructions aligned with our released model. Instruction strings are hardcoded in the per-dataset parser files."*）源码树及 HuggingFace 原始评测集 `ziyjiang/MMEB_Test_Instruct` 进行逐行核验，并在 `:8102` + 现网 `5,648` 点 `turbo8` Qdrant 上补齐对比实测：

1. **官方评测源码硬编码原句核查**：
   - `msvd_dataset.py`（视频检索）：`TASK_INST_QRY = "Retrieve a video that matches this description:"` / `TASK_INST_TGT = "Describe the visual content of this video."`（UpSeek 入库帧即改自此句）；
   - `msrvtt_dataset.py`（视频检索）：`TASK_INST_QRY = "Find a video that contains the following visual content:"` / `TASK_INST_TGT = "Understand the content of the provided video."`；
   - `momentseeker_dataset.py`（文本 / 图+文 搜视频片段）：`TASK_INST_QRY_IMG = "Select the video clip that aligns with the given text and image:"` / `TASK_INST_TGT = "Understand the content of the provided video clip."`；
   - `visrag_dataset.py` / `vidore_dataset.py`（含 PPT / 文档页）：`TASK_INST_QRY = "Find a document image that matches the given query:"` / `TASK_INST_TGT = "Describe the content of this document image."`。
2. **官方 `I-VG`（`RefCOCO` / `MSCOCO` / `Visual7W-Pointing`）为什么不是 `crop → full frame`？**
   - 拉取 `ziyjiang/MMEB_Test_Instruct` 原始样本确认：`qry_img_path` 为单张完整原图（`RefCOCO/image_1537681.jpg` + `"Select the portion of the image that follows the language expressions."` + 指代短语），`tgt_img_path` 才是候选裁剪小图数组（`RefCOCO/image_1537681_crop.jpg` + `"Represent the given cropped image of the object"`）。学术界为将目标定位改造成“多选一向量排序”，构建的是 **单向 `全图 + 文字 → 裁剪小图`**；官方从未在训练集中教授 **`纯裁剪图 → 包含它的大图`** 这一反向空间算子。
   - **安全词替换 vs 算子级 OOD 实测验证**（`#3/#4/#5` 真实 8 帧，`2048d`）：

| `DOC_PROMPT` 词槽对照 | 与现网 `...video frame.` 同图平均余弦（最小） | 向量夹角 | `#4 @ 13:13` 放大封面得分 \| 对青蓝灯光异姿态负样本间隔 (`Margin↑`) |
|---|---:|---:|---|
| `"Describe the visual content of this video frame."`（现网） | `1.0000` | `0.00°` | `0.9424` \| **`+0.0340`**（最高，贴合单帧 `<\|image_pad\|>` 输入） |
| `"Describe the visual content of this video."`（官方 `msvd` 原句） | `0.98806` (`0.97726`) | `8.86°` | `0.9409` \| `+0.0328` |
| `"Describe the visual content of this image."` | `0.98407` (`0.97722`) | `10.24°` | `0.9415` \| `+0.0295` |
| 对比：`CROP_PROMPT`（自拟空间包含算子 `Find ... contains this cropped region.`） | **`0.7457`** | **`41.78°`** | 将同舞台镜头压缩到 `0.68 ~ 0.73` 窄带并放大 `turbo8` 噪声 |

   - 结论：**只替换宾语名词槽位（`video` → `video frame`）落在模型语义内插区内，无 OOD 风险且无需重刷 Qdrant**；真正造成 OOD 偏转的是自创且从未被训练过的空间包含指令 `contains this cropped region`。
3. **图文融合（`image_text`）15 样本跨场景对比（去掉 `cropped`）**：
   - 在现网 `5,648` 点 Qdrant 上测 **7 条自然视频**（4 条「整图换场景 `CIR`」+ 3 条「局部框+文字消歧」）并叠加 `redis_p05/p11` 66 帧池 **8 条终端 OCR**（4 条 `MOD` 跨命令切换 + 4 条 `REF` 小框消歧）：

| `image_text` 候选指令 | 15 样本总均排名 (`↓`) | 自然视频整图换场景 `CIR` (`n=4`, `Mean↓`) | 自然视频 `CROP+TXT` (`n=3`, `Mean↓`) | `redis` `MOD` (`n=4`, `Mean↓` \| 自吸附) | `redis` `REF` (`n=4`, `Mean↓`) |
|---|---:|---:|---:|---|---:|
| 旧版 `Find the video frame that contains this cropped region and matches this description:` | `12.93` | `31.25` `[17, 19, 10, 79]`（`#5` 锁死 `25s` 原图） | **`6.00`** `[10, 1, 7]` | `8.00` \| ❌ `1/4` 自吸附 | **`4.75`** |
| `Find the video frame that matches this image and description:` | `12.67` | `26.50` `[7, 13, 6, 80]` | `9.67` `[18, 1, 10]` | `8.50` \| ❌ `1/4` 自吸附 | `5.25` |
| `Given this image, find the video frame that matches this description:`（`CIRR` 风格） | `12.33` | **`21.75`** `[10, 14, 5, 58]` | `12.33` `[21, 1, 15]` | `8.00` \| ✅ `0/4` 自吸附 | `7.25` |
| **官方 `MomentSeeker` 同构**：<br>**`Select the video frame that aligns with the given text and image:`** ⭐ | **`12.00`** | `24.50` `[8, 15, 11, 64]` | `10.00` `[22, 1, 7]` | **`8.00` \| ✅ `0/4` 自吸附** | **`5.00`** |

   - **机制权衡与选型**：`Given this image...` 虽然最弱化原图版式绑定、跨场景跳转距离最远（`CIR Mean 21.75`），但在需要保留局部细节像素锚定的小框消歧（`redis REF` `7.25`）上偏松；而官方 `momentseeker_dataset.py` 同构句 **`"Select the video frame that aligns with the given text and image:"`** 在将两类图池的原图自吸附均降为 `0` 的同时，兼顾局部小框消歧（`5.00` 紧贴旧版 `4.75`），15 样本总均排名 `12.00` 全场最佳。

---

## 5. 最终工程定案（全对齐官方模板 + 对称纯图 + `turbo8` 不变）

- **Prompt 契约**（均接入 `sys_config` `search.visual.prompts` 热配置与缓存版本自动隔离）：
  - **入库侧** [`golang/internal/infer/embed.go`](../../golang/internal/infer/embed.go#L18-L62)：`DocumentInstruction = "Describe the visual content of this video frame."`（对应 `msvd_dataset.py`，单帧替换余弦 `0.9881`）；
  - **纯文本** [`DefaultVisualTextPrompt`](../../golang/internal/search/visual.go#L140-L170)：`"Find the video frame that matches this description:"`；
  - **纯图与局部裁剪** [`DefaultVisualImagePrompt`](../../golang/internal/search/visual.go#L140-L170)：`infer.DocumentInstruction`（`"Describe the visual content of this video frame."`，严格单指令、`batch=1` 对称空间对齐）；
  - **图文融合** [`DefaultVisualImageTextPrompt`](../../golang/internal/search/visual.go#L140-L170)：`"Select the video frame that aligns with the given text and image:"`（对应 `momentseeker_dataset.py`，替代带 `cropped region` 的自拟 OOD 句式）。
- **结论依据**：既守住原版 `DOC_PROMPT` 防止退化为色彩直方图匹配的护栏、清除自造 `cropped region` 算子带来的偏转与原图自吸附，又在全部 6 组纯视觉对比与 15 样本图文融合测试中取得最佳平衡。

---

## 6. 单线程 `Medoid-Ball` 聚簇 `7.5 分钟 → ~21 秒` 优化实测

重跑 `#4`（存活 `n = 15,799` 锚点帧、`2048d`、`τ = 0.960 → 956` 簇）时发现单线程 CPU 聚簇曾阻塞 **`450.6 秒`（`7 分 30 秒`）**，且进入聚簇时未打印日志导致任务日志长达 7 分钟空白。遵守**不开启多线程/不加并发协程**约束下的根因拆解与实测结果如下：

1. **双瓶颈根因**：
   - 矩阵构图：原 `[][]float64` 占约 `2.0 GB` 内存，上三角镜像写 `sim[j][i] = s` 按 `126 KB` 跨行随机写穿 L3 Cache，叠单核标量累加耗时 `~220s`；
   - **算法冗余（更大头的 `~230s`）**：[cluster.go](../../golang/internal/cluster/cluster.go) 原先在初始阶段也按松弛下界 `minSim = 2τ² - 1 - 0.02 = 0.8232` 把所有帧对入堆——但初始单元素簇在存活期永不原地扩容，**一对初始单帧 `(i, j)` 当且仅当 `sim >= τ (0.96)` 时才可能合并**；演唱会同舞台高相似帧却把上亿对 `[0.8232, 0.96)` 废对全塞进最大堆再逐个 `Pop` 丢弃。
2. **严格单线程优化落地（与参考实现 `clusterReference` 100% 划分等价）**：
   - `amd64 && cgo` 下采用 **2003 年 `x86-64-v1` 强制基线 `SSE2`**（`128-bit`、`64×64` 缓存分块 + `3×3` XMM 寄存器分块 + 块内顺序镜像写、`[]float32` 展平矩阵降至 `1 GB`，无任何 AVX/CPUID 指令集版本兼容隐患；非 `amd64` 或 `!cgo` 自动走纯 Go 分块内核）；
   - 堆阶段初始仅推入 `sim >= τ` 的帧对（同构长视频实验入堆数从 **`1.248 亿` 降至 `14.8 万`（减少 `842×`）**），并用紧凑活跃簇表 + `canPossiblyMerge` 中心可达性剪枝，同步在 [`worker/visual.go`](../../golang/internal/worker/visual.go) 补上聚簇开始 `emitLog`。
3. **本机同规模严格单线程基准（`n = 15,799, d = 2048 → 800 簇`）**：
   - 原版：矩阵 `~220s` + 堆合并 `~230s` = **`450.6s`**；
   - 纯 Go 单线程优化（展平 `[]float32` + 分块 + 堆剪枝）：`68.16s + 9.55s` = **`77.71s`**（快 `5.8×`）；
   - **定案：基线 `SSE2`（显式 `-msse2 -mno-avx` 验证）单线程 + 堆剪枝**：`11.72s + 9.55s` = **`~21.3s`**（提速 **`21×`**）。
