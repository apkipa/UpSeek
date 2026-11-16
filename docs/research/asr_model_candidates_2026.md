# 开源 ASR 候选模型调研与解码范式对比（2026）

> **定位**：开源 ASR 候选模型与解码范式横向调研归档。本机已实测数据以 [`docs/plans/EXPERIMENTS_ASR.md`](../plans/EXPERIMENTS_ASR.md) §5.12（FunASR 双模型）、§5.13（MOSS 四项护栏）与 **§5.14（`Qwen3-ASR-1.7B + ForcedAligner-0.6B` 同片实测）** 为准；未来若对下列其余新候选做本机实测，再将实测指标迁入 `EXPERIMENTS_ASR.md`。

## 1. UpSeek 听觉流硬约束

1. **硬件与同卡共生**：RTX 5080（16 GB），需与 `:8102` 视觉嵌入服务（`WeMM-Embedding-2B`，常驻 `~4.2 GiB`、批编码峰值 `~6.7 GiB`）同卡常驻，因此 ASR 侧常驻 + 峰值预算宜控制在 **`≤ 7 GiB`**。
2. **多语种刚需**：归档内容不可预知语种，至少需覆盖 **中文（含方言口音）、英语、日语**（二次元 PV、日系翻唱/VTB、外语访谈）。
3. **BGM 与翻唱歌声鲁棒性**：B 站音乐区翻唱、混剪、高响度 BGM 口播不能因器乐前奏/尾奏静音直接早停或幻觉刷屏。
4. **句级/字级时间戳**：字幕倒排检索（`gapMax=20` 时间窗 DP）与点击跳转秒数强依赖单调、准确的 `[start_ms, end_ms]`。
5. **热词偏置**：需支持注入 `creator.name` 与稿件短标签（人名、UP 主 ID、专有名词）。

---

## 2. 主力开源模型横评总表

| 模型方案 | 团队 / 协议 | 参数规模与显存量级 | 解码范式 | 语种覆盖 | 时间戳机制 | 热词能力 | BGM / 歌唱表现 | 对本项目的核心短板 |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| **`MOSS-Transcribe-Diarize`**（**现用主力**） | OpenMOSS<br>Apache-2.0 | `0.91B`（Whisper-Med + Qwen3-0.6B）<br>权重 `1.7 GiB`，32K KV 后常驻 `~5.3 GiB` | **自回归逐 Token**（文本+时间戳+`[Sxx]` 同流生成） | **50+ 语种**（MLC-SLM 冠军，含中英日） | Token 流内生软时间戳（每 5s 注入硬锚点） | Prompt 原生支持 | 可识别，但对片尾静音敏感（已靠 `trim_trailing_silence` 等四项护栏兜底） | 单窗上限 `600s`（`>600s` Go 侧切分合并）；单流软格式需前/后置确定性护栏 |
| **`Qwen3-ASR-1.7B / 0.6B`<br>+ `Qwen3-ForcedAligner-0.6B`** | 阿里 Qwen<br>Apache-2.0 | `1.7B+0.6B`（权重 `~4.6 GB`；**本机 BF16 实测静态 NVML `6,151 MiB`、180s 峰值 `10,227 MiB`**，叠加 32K 静态 KV 推断需 `~9.5 GiB`） | **ASR 自回归逐 Token**（仅出纯文本，`39.5~48.5 tok/s` HF 原生；比未优化 HF MOSS 快 `3.4~4.3×`，且可同源移植 `CUDAGraph`）+ **Aligner 非自回归（NAR）单次前向**（`0.06s~0.24s`） | **52 语种 + 22 中文方言**（中英日粤全覆盖） | `ForcedAligner-0.6B` 并行槽位预测（支持 11 语种、单窗 `≤5min` 字/句级对齐；需 `transformers` git-main + `nagisa`） | 原生支持层级上下文 / 热词注入 | 中文高密度口播错字少且自带标点（`vlog_doc`）；`anime_pv` 纯净日语+BGM 稳健 | ① 无原生 `[Sxx]`；② **本机实测 `vrchat_live` 日语混音切片默认 Auto-LID 误判 `English`（输出 `"Beat your base"` 英文胡译或 `4,096 tok` 循环 `96.69s`），强行传 `Japanese`+剧透热词虽能命中 `Future Base` 但报幕仍弱于 MOSS（零热词两模型均未写出英文 `Future Base`，见 [`EXPERIMENTS_ASR.md`](../plans/EXPERIMENTS_ASR.md) §5.14）**；③ 16GB 卡难与 `:8102` 同驻且要求 `transformers >= 5.13` / git-main（与视觉服务 `5.9.0` 冲突） |
| **`FireRedASR2-AED`**（`FireRedASR2S` 套件） | 小红书<br>Apache-2.0 | `~1.1B` AED + `0.6M` VAD（另有 `8B` LLM 版）<br>权重 `~2.2 GB` | **轻量 AED 自回归 Beam Search**（非 LLM 大词表解码） | 普通话、20+ 中文方言、英语、中英混说（**不含日语**） | AED 内部注意力原生输出**字级时间戳**与置信度 | 套件支持上下文/词表偏置（LLM 版更强） | **中文短视频 / 直播 / 唱歌歌词 SOTA 级** | **不支持日语及其他多语种**，不满足二次元/日文稿件归档需求 |
| **`VibeVoice-ASR`** | 微软<br>MIT | 主力 `8.7B`（另有 `~2.8B`）<br>主力 BF16 权重 `~17.3 GB` | **自回归逐 Token**（64K 长上下文联合生成 Who+When+What） | **50+ 语种** | 内生结构化轮次时间戳（单遍最长 **60 分钟**） | 支持上下文提示 | 侧重长对话/会议多说话人 | **显存超限**：主力 `8.7B` 需 24GB+ 卡，无法与 `WeMM-2B` 同驻 16GB RTX 5080 |
| **`GLM-ASR-Nano-2512`** | 智谱<br>开源权重 | `~1.5B`<br>权重 `~3.0 GB` | **自回归逐 Token** | 中文（强粤语/方言）、英语等 | 原生偏纯文本，需外挂 VAD / Forced Aligner | 支持词表 / 术语注入 | 强于低音量耳语与复杂噪声口播 | 缺原生高精度句/字级时间戳管线，需自行拼装对齐器 |
| **`SenseVoice-Small`**（**已本机实测**） | 阿里 FunASR<br>自定义协议 | `~230M` + `fsmn-vad` + `cam++` | **纯非自回归（NAR CTC）**，单次前向并行出字 | 5 语（中粤英日韩） | VAD 硬切点 + CTC 帧对齐 | **不支持热词** | **纯 BGM 段实测触发严重日语假名注入幻觉** | 无热词 + BGM 日语假名幻觉（见 `EXPERIMENTS_ASR.md` §5.12） |
| **`SeACo-Paraformer-zh`**（**已本机实测**） | 阿里 FunASR<br>自定义协议 | `~220M` + `fsmn-vad` + `ct-punc` | **纯非自回归（NAR CIF + 并行解码器）** | **仅中文** | VAD 硬切点 + CIF 字级时间戳 | SeACo 原生热词偏置 | BGM/噪声段实测易吐纯标点垃圾段 | 仅限中文 + 实测存在 VAD 边界削字劣化（见 `EXPERIMENTS_ASR.md` §5.12.1） |
| **`Whisper large-v3-turbo` / `WhisperX`** | OpenAI / 社区<br>MIT | `0.8B`（4 层解码器蒸馏版） | **自回归逐 Token**（WhisperX 外挂 wav2vec2 对齐） | 99 语种 | 原生 30s 窗软时间戳 / WhisperX 强制对齐 | `initial_prompt` 脆弱易污染首句 | BGM/静音段“谢谢观看/字幕组”幻觉重灾区 | 中文口语/方言 CER 与热词可控性落后于国产新一代基座 |

---

## 3. 架构深挖：`Qwen3-ASR` 的解码方式与 MOSS 有何异同？

### 3.1 `Qwen3-ASR` 本体：**同样是自回归逐 Token 解码**
- **编码器（`AuT Encoder`）**：128 维 Fbank 输入经 `8×` 下采样输出 **`12.5 Hz` 音频特征流**（与 MOSS 的 `Whisper-Medium + 4× Time Merge = 12.5 Hz` 帧率完全相同），配合 `1s~8s` 动态 FlashAttention 窗口统一流式与离线长音频。
- **解码器（`Qwen3 LLM Decoder`）**：底座源自 `Qwen3-Omni`，`0.6B` 档与 MOSS 所用的 `Qwen3-0.6B` 解码器同代同构，**按 Token 顺序自回归生成文本**。
- **工程含义**：
  1. **加速同源**：我们已在 `asr_engine.py` 验证成熟的 Qwen3 权重原位融合、Triton Split-K GQA Flash-Decoding、32 步批式 `CUDAGraph`（或直接走 `vLLM`）同样适用于它。
  2. **关键差异（纯文本流 vs 交错标记流）**：`Qwen3-ASR` 只自回归吐语种与纯文本，**不在解码流里夹杂 `[start][Sxx]text[end]`**。因此：
     - **输出 Token 总量比 MOSS 少约 35%~45%**（省去每句首尾约 12~16 个数字/括号/说话人格式 Token），同等 `tok/s` 下解码墙钟更快；
     - **物理消除了标记耦合故障**：不会发生 MOSS 因尾部静音在首步 `'['` vs `'<|im_end|>'` 临界翻转、漏打 `[Sxx]` 坍缩或 `[0.00][S01][0.06][S02]...` 空时间戳死循环；
     - **但仍保留通用自回归文本复读风险**：在极端同音热词偏置或强噪声下仍可能出现词语级重复，常规周期复读护栏（`detect_token_loop`）依然有保留价值。

### 3.2 `Qwen3-ForcedAligner-0.6B`：**非自回归（NAR）单次前向**
- 共享音频编码塔与 `0.6B` 骨干，但**将自回归 `lm_head` 替换为并行槽位分类头（Token Classification Head）**。
- 输入「音频 + `Qwen3-ASR` 转写出的纯文本」，**一次前向传播（无逐 Token 循环）** 即可并行预测所有词/句的起止时间边界（支持中英日粤等 11 语种，单窗最长 `5min`）。

### 3.3 为什么 `Qwen3-ASR` 的解码加速与当前 `asr_engine.py` 完全同源？
- 核查 `Qwen/Qwen3-ASR-0.6B` 的 `config.json`：其文本解码器为 **`28` 层、`hidden_size=1024`、`16` Q Heads / `8` KV Heads（2:1 GQA）、`head_dim=128`、带 `q_norm / k_norm`（QK-RMSNorm）+ RoPE + SwiGLU**——与 `MOSS-Transcribe-Diarize` 内部的 `Qwen3-0.6B` 解码器张量规格 **100% 相同**（`1.7B` 档同为 `28` 层、`16/8` GQA、`head_dim=128`，仅 `hidden_size=2048`）。
- ASR 端到端耗时中 90%+ 在解码器自回归步上，因此 `asr_engine.py` 已实现的 **原位 `QKV / Gate+Up` 融合、`_qknorm_rope_kv_kernel`、Triton Split-K GQA Flash-Decoding、融合 `Add+RMSNorm / SwiGLU`、单步 `CUDAGraph` 32 步批式重放** 可直接平移复用（`1.7B` 仅改隐藏维常量，或直接走官方 `vLLM` 后端）。

### 3.4 官方公开榜单 CER / WER 表现对照

#### （0）[`hf-audio/open_asr_leaderboard`](https://huggingface.co/spaces/hf-audio/open_asr_leaderboard) 同台直测对比（`v1.16.0`，`2026-11-13` 最新版）
该榜（[Open ASR Leaderboard Space](https://huggingface.co/spaces/hf-audio/open_asr_leaderboard)）在 `2026-07-31` 同时纳入 [`MOSS-Transcribe-Diarize`](https://huggingface.co/OpenMOSS-Team/MOSS-Transcribe-Diarize) 与 [`Qwen3-ASR-hf`](https://huggingface.co/Qwen/Qwen3-ASR-1.7B-hf)，并于 `2026-11-13` 新增 `🇨🇳 Chinese`（`FLEURS CER` 与 `AISHELL-1 CER` 宏平均）：

1. **Multilingual → `🇨🇳 Chinese` 中文同台排名（共 28 个模型）**：
   | 中文总排（开源排位） | 模型 | `🇨🇳 Chinese Avg` (CER $\downarrow$) | `FLEURS CER` $\downarrow$ | `AISHELL-1 CER` $\downarrow$ | 类型 |
   | :---: | :--- | :---: | :---: | :---: | :---: |
   | 1 | `microsoft/azure-speech-09-2026` | `1.89%` | `2.08%` | `1.70%` | 闭源 API |
   | **3（开源 #1）** | **`Qwen/Qwen3-ASR-1.7B-hf`** | **`2.12%`** | **`2.72%`** | **`1.51%`** | **开源** |
   | **5（开源 #2）** | **`Qwen/Qwen3-ASR-0.6B-hf`** | **`2.66%`** | **`3.24%`** | **`2.09%`** | **开源** |
   | 7 | `openai/gpt-transcribe` | `3.04%` | `3.15%` | `2.93%` | 闭源 API |
   | **9（开源并列 #3）** | `nvidia/NVIDIA-Nemotron-3.5-Transcribe-30B-A4B` | `3.16%` | `4.51%` | `1.80%` | 开源 (30B MoE) |
   | **10（开源并列 #3）** | **`OpenMOSS-Team/MOSS-Transcribe-Diarize` (`0.9B`)** | **`3.16%`** | **`3.73%`** | **`2.59%`** | **开源 (现用)** |
   | 14 | `openai/whisper-large-v3` | `4.78%` | `4.16%` | `5.40%` | 开源 |
   | 15 | `openai/whisper-large-v3-turbo` | `5.50%` | `4.84%` | `6.15%` | 开源 |
   | 19 | `microsoft/VibeVoice-ASR-HF` | `7.12%` | `8.65%` | `5.58%` | 开源 |
   *(注：因 MOSS 未测 `🇮🇳 Hindi`、覆盖率为 `7/8`，在 Multilingual 总览默认页未给总排名而沉在底部 `—` 区，切入 `🇨🇳 Chinese` 单语视图可见完整排位。)*

2. **English 主榜（9 数据集宏平均 WER $\downarrow$，含 2 个非公开抗刷榜真实语音集）**：
   | 主榜排名 | 模型 | `Average WER` $\downarrow$ | HF 测得 `RTFx` $\uparrow$ | `AMI-Cleaned` (会议) | `Gigaspeech` (播客/视频) | `Private (conv)` (真实对话) |
   | :---: | :--- | :---: | :---: | :---: | :---: | :---: |
   | **14** | **`Qwen/Qwen3-ASR-1.7B-hf`** | **`6.15%`** | `835.6` | `8.31%` | `7.22%` | **`12.29%`** |
   | **26** | **`OpenMOSS-Team/MOSS-Transcribe-Diarize`** | **`6.91%`** | `387.5` | `8.33%` | `7.69%` | `13.52%` |
   | **38** | **`Qwen/Qwen3-ASR-0.6B-hf`** | **`7.07%`** | `749.5` | `9.33%` | `7.62%` | `13.47%` |
   | 48 | `openai/whisper-large-v3` | `8.24%` | `470.7` | `13.63%` | `8.35%` | `15.66%` |
   | 53 | `openai/whisper-large-v3-turbo` | `8.75%` | `808.9` | `13.88%` | `8.47%` | `15.95%` |
   | 57 | `microsoft/VibeVoice-ASR-HF` | `9.54%` | `217.9` | `12.02%` | `7.87%` | `17.17%` |

#### （1）两篇论文各自专项榜单指标补充

1. **`Qwen3-ASR` 官方报告指标（互联网多域 / 方言 / 歌唱）**：
   | 评测集 | 指标 | `Qwen3-ASR-0.6B` | `Qwen3-ASR-1.7B` | 场景说明 |
   | :--- | :---: | :---: | :---: | :--- |
   | **AISHELL-2 test** | CER $\downarrow$ | `3.15%` | **`2.71%`** | 标准中文朗读/口语 |
   | **FLEURS-zh** | CER $\downarrow$ | `2.88%` | **`2.41%`** | 多语基准中文子集 |
   | **WenetSpeech test-net** | CER $\downarrow$ | `5.97%` | **`4.97%`** | 互联网音视频（最贴近 B 站口播/混剪） |
   | **WenetSpeech test-meeting** | CER $\downarrow$ | `6.88%` | **`5.88%`** | 真实远场/会议长语音 |
   | **KeSpeech（中文方言）** | CER $\downarrow$ | `7.08%` | **`5.10%`** | 覆盖官话及多地区方言（粤语 `FLEURS-yue` 1.7B 为 `3.98%`） |
   | **LibriSpeech clean / other** | WER $\downarrow$ | `2.11% / 4.55%` | **`1.63% / 3.38%`** | 英文标准榜（Open ASR Leaderboard 第一梯队） |
   | **FLEURS-en** | WER $\downarrow$ | `4.39%` | **`3.35%`** | 多语基准英文子集 |
   | **Singing（歌唱识别）** | SAC $\uparrow$ | — | **`92.1%`** | 带 BGM 歌曲歌词专项 |

2. **`MOSS-Transcribe-Diarize` 官方 GitHub README 指标（长对话联合评测，区分开源 `0.9B` 与闭源 `Pro`）**：
   | 评测集 | **`MOSS 0.9B`（开源现用）**<br>CER / cpCER $\downarrow$ | `MOSS Pro`（闭源 API）<br>CER / cpCER $\downarrow$ | `VibeVoice-ASR`<br>CER / cpCER $\downarrow$ | 豆包商用 API<br>CER / cpCER $\downarrow$ | Gemini 3 Pro<br>CER / cpCER $\downarrow$ |
   | :--- | :---: | :---: | :---: | :---: | :---: |
   | **AISHELL-4**（远场多人会议） | **`14.84%` / `15.83%`** | `13.78%` / `14.02%` | `21.40%` / `24.99%` | `18.18%` / `27.86%` | `22.75%` / `27.43%` |
   | **Alimeeting**（多人交叠会议） | **`24.86%` / `22.17%`** | `18.22%` / `13.94%` | `27.40%` / `29.33%` | `25.25%` / `37.57%` | `26.75%` / `32.84%` |
   | **Podcast**（多人播客长对话） | **`5.97%` / `7.37%`** | `4.46%` / `6.97%` | `27.94%` / `48.30%` | `7.93%` / `10.54%` | —（2.5 Pro 为 `7.38% / 10.23%`） |
   | **Movies**（影视高交叠台词） | **`6.36%` / `12.76%`** | `5.86%` / `11.78%` | `14.59%` / `42.54%` | `9.94%` / `30.88%` | `8.62%` / `14.73%` |
   - **重要口径提示**：MOSS 在 INTERSPEECH 2026 第 2 届 MLC-SLM 挑战赛（14 语种长对话，上海期智研究院等队伍亦用 `CAM++` + 微调 `Qwen3-ASR-1.7B` 同场参赛）夺冠的参赛系统使用的是 **`Whisper-large-v3 + Qwen3-8B` 大模型规格**，而非开源裁剪后的 `0.9B`（`Whisper-Medium + Qwen3-0.6B`）。
   - 另一张常用横评表为 `FireRedASR2` 技术报告 Table 2（将 `Qwen3-ASR`、`FireRedASR2-AED/LLM`、豆包 ASR、FunASR 同框对比普通话、19 方言集与 Sing-1/Opencpop 歌唱集，未纳入 2026-07 才开源的 MOSS 0.9B）。

### 3.5 当前开源 ASR 的两套解码路线总结
1. **自回归（AR）逐 Token 派**：`MOSS`、`Qwen3-ASR`、`VibeVoice-ASR`、`GLM-ASR`、`Whisper`（以及轻量非 LLM 的 `FireRedASR2-AED`）。强在语言模型语义纠错、多语泛化与 Prompt 热词；弱在串行解码需专门算子/CUDAGraph 加速且需防复读。
2. **纯非自回归（NAR）并行派**：`SenseVoice-Small`（CTC）、`SeACo-Paraformer-zh`（CIF + 单步并行解码）以及只做对齐的 `Qwen3-ForcedAligner`。一次前向出全句，天然无逐 Token 延迟与自回归死循环，但声学歧义纠错、跨语种泛化或开放式热词理解上限受限。

---

## 4. 后续演进建议（何时值得启动切换实验）

- **当前维持 `MOSS-Transcribe-Diarize`**：单模型静态 `6,157 MiB` NVML（180s 峰值 `6,675 MiB`）+ `313~372 dec_tok/s` CUDAGraph + 四项确定性护栏已闭环。
- **已完成本机 `Qwen3-ASR-1.7B + ForcedAligner-0.6B` 对照实测（结论不切换，脚本保留于 [`python/testdata/test_qwen3_asr.py`](../../python/testdata/test_qwen3_asr.py)）**：RTX 5080 BF16 同切片对比（`vrchat_live` 3 片 / `anime_pv` / `talk_show` / `vlog_doc`）完整数据与逐句对比已归档于 [`EXPERIMENTS_ASR.md`](../plans/EXPERIMENTS_ASR.md) §5.14——虽然在纯中文纪录片 `vlog_doc` 上 Qwen3 同音准确度与标点显著更优、且同在未优化 HF 路径下因少生成 ~70% Token 比初版 MOSS 快 `3.4~4.3×`（可同源移植 `CUDAGraph` 追平速度），但 **`180s` 峰值显存 `10,227 MiB`（`~4.6 GB` 权重 + KV 难与 `:8102` 共驻 16GB 卡）、缺失原生说话人分离、与视觉服务 `transformers==5.9.0` 冲突，以及演唱会混音切片上 Auto-LID 误判 `English` 引发跨语种英文胡译（两模型无“剧透热词”下均未写对英文 `Future Base`）及 `4,096 token` 解码循环**，综合考量维持 `MOSS` 不做更换。

---

## 5. 参考链接（榜单与模型仓库）

- **评测榜单与赛事**：
  - Hugging Face Open ASR Leaderboard：https://huggingface.co/spaces/hf-audio/open_asr_leaderboard
  - INTERSPEECH 2026 第 2 届 MLC-SLM 挑战赛：https://www.nexdata.ai/competition/mlc-slm
- **候选模型与官方仓库**：
  - `MOSS-Transcribe-Diarize`（现用主力）：[GitHub](https://github.com/OpenMOSS/MOSS-Transcribe-Diarize) · [HuggingFace](https://huggingface.co/OpenMOSS-Team/MOSS-Transcribe-Diarize)
  - `Qwen3-ASR` 系列：[GitHub](https://github.com/QwenLM/Qwen3-ASR) · [Qwen3-ASR-1.7B](https://huggingface.co/Qwen/Qwen3-ASR-1.7B)（[HF Transformers 版](https://huggingface.co/Qwen/Qwen3-ASR-1.7B-hf)） · [Qwen3-ASR-0.6B](https://huggingface.co/Qwen/Qwen3-ASR-0.6B)（[HF Transformers 版](https://huggingface.co/Qwen/Qwen3-ASR-0.6B-hf)） · [Qwen3-ForcedAligner-0.6B](https://huggingface.co/Qwen/Qwen3-ForcedAligner-0.6B)
  - `FireRedASR2S` / `FireRedASR`：[FireRedASR2S GitHub](https://github.com/FireRedTeam/FireRedASR2S) · [FireRedASR GitHub](https://github.com/FireRedTeam/FireRedASR)
  - `VibeVoice-ASR`：[HuggingFace (`microsoft/VibeVoice-ASR-HF`)](https://huggingface.co/microsoft/VibeVoice-ASR-HF)
