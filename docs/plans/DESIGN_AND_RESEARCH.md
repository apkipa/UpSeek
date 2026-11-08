# UpSeek 系统设计与技术深度调研文档

> **已被 [`docs/plans/DESIGN_v2.md`](DESIGN_v2.md) 取代（历史调研存档）。** 实现一律以 DESIGN_v2 为准；本文件仅保留选型调研与被否决方案的过程记录，与 v2 冲突之处同样以 v2 为准。

> **文档状态**：Draft v0.15
>
> **版本史**：
>
> - **v0.2**：MMEB-V2/V3 榜单与接口验证；
> - **v0.3**：字幕检索方案定案；
> - **v0.4**：Go 技术栈与分片上传；
> - **v0.5**：归档优先 UX、单索引双轨文档与职责边界；
> - **v0.6**：统一媒体传输与断点续传、空字幕语义与重跑失效规则；
> - **v0.7**：限流与并发互斥分层、UPLOADING 停滞出口、TTL 兜底语义与 `expire_at` 定义、DLQ 接管与队列语义约定；
> - **v0.8**：新增 TBD-09 双推理服务同卡 GPU 争用治理、TBD-10 长音频分段合并待办；ASR 服务契约定档 10 分钟硬上限；
> - **v0.9**：对象存储标准化为 S3——`weed server -filer -s3` 单进程暴露 S3 Gateway，业务模型 `*_fid` 全量迁移为 `*_key` 对象键，分片续传迁移为 S3 Multipart，`?ttl=3d` 迁移为 Bucket Lifecycle `Expiration=3d` + `AbortIncompleteMultipartUpload=1d`（需 SeaweedFS ≥4.x，且 Lifecycle 规则由独立的 `weed admin` 调度器 + `weed worker` 执行器落地，默认每日一轮；确定时序的清理仍由应用层 `AbortMultipartUpload` 兜底）；规则调整为**音视频流一律永久保存**（`upseek-perm` 的 `media/{id}/`，用户上传与平台拉取同等对待），`upseek-tmp` 仅剩可再生中间产物；`checkpoint_json.media` 分片簿记下收为 `upload_id` 句柄，`ListParts` 为服务端权威；
> - **v0.10**：**说话人识别降级**——跨片全局声纹重打标从合并管线硬性环节剥离为可选 TODO，默认行为改为保留 MOSS 原生 `[Sxx]` 并按片加前缀落库（TBD-10④、§一、§六同步）；同期完成 FunASR 级联（SenseVoice/SeACo-Paraformer）三数据集实测对照，**MOSS 实测后仍拍板为主力引擎**，FunASR 存档为备选（§3.2 表末、§5.12.2）；
> - **v0.11**：**存储模型重构**——`video_content` 表删除：字幕大 JSON 迁移 `upseek-perm` 的 `content/{id}/{cc|asr}.{ver}.json`（按产出任务 id 命名的不可变对象，`cc_key`/`asr_key` 指针原子翻牌），`description` 与导读小字段并入 `video_item`；任务执行态从 `video_item` 剥离为 **`video_task` 工单表**（`PENDING|RUNNING|FAILED` + `payload_json` 收编原 `checkpoint_json`，成功即删行），`*_status` 收窄为 `{NONE,READY}` 资产终态——重跑不再把线上 READY 资产打回处理中（§1.5、§4.5、§6.6、§7.1 同步）；
> - **v0.12**：**运行期配置收敛 `sys_config`**——新增第 5 张表 `sys_config(cfg_key, cfg_value JSON)` 承载运营配置：推理 provider 按 kind 分键 `ai.visual.config / ai.llm.config / ai.asr.config`（各含 `active_model` + `models` 产出方条目 map，条目内联 `driver/endpoint/credential/dim` 等参数，key 即产出方标识）、平台凭据 `extractor.{platform}`、限流旋钮 `ratelimit.{scope}`；Embedding provider 选型从 `config.yaml` 静态绑定改为**运行期热切换**（写走 `active_model`、查同空间、`visual_model ≠ active_model` 派生 OUTDATED、条目删除即空间下线），SESSDATA 等凭据从环境变量迁入可热轮换的 DB 键，且登录态弱化为可选增强——CC 轨尽力而为：未配置/疑似失效/本无 CC 均走 `NONE` 终态销单，`SESSDATA_STALE` 仅日志告警不置 `FAILED`；导读产物同步归位 S3——`overall_summary`/`chapters`/`speaker_map` 合成单一 `content/{id}/summary.{ver}.json` 对象（§1.5、§7.4 同步）；**资产指针/状态合并为版本戳**——`cc_key`/`asr_key`/`summary_key` 与五个 `*_status` 列收敛为 `media_ver`/`cc_ver`/`asr_ver`/`visual_ver`/`summary_ver` 五列 `BIGINT`（`>0`=READY 且值即产出工单 id、对象名版本号/向量版本戳，`0`=NONE），指针与状态同列消除"READY 但指针缺失"类不一致；`cover_key` 保留（固定路径覆盖写无版本语义），ASR/CC/视觉空轨一律不落盘以保证 `ver=0` 无歧义（§1.5、§6.2、§7.1、§7.4 同步）。
> - **v0.13**：**工单表升级为派发履历 + 资产表升级为纯事实表**——`video_item.*_ver` 改三值事实语义（`NULL`=未判定/`0`=终态NONE/`>0`=存在且值=产出任务行 `id`，`video_item` 对 `video_task` 零依赖）；`video_task` 行语义改为**一次派发记录**（`status` 扩为 `WAITING|PENDING|RUNNING|FAILED|DONE|CANCELLED` 六态（回退两条：记录重试 `FAILED` 成员按输入定论重落位、`init` 同文件续传 `FAILED→RUNNING`；`CANCELLED`=撤销终态、取消为记录级原子操作；含 `CANCELLED` 成员、或 `FAILED` 成员已被新派发超越的记录均不可重试；输入失败在记录内传染下游 `FAILED`）；建档一次建全管线节点，**重跑=追加新行**、行 `id` 自增天然充当版本戳，`group_id`=组内首行 id 将一次派发聚合为一条任务记录，历史行常驻=派发履历、全终态记录可整体清理，同槽位至多一行非终态）；`PENDING` 恢复严格"就绪待跑"语义，输入就绪由上游收尾事务内 `WAITING→PENDING` 提拔承担；执行侧引入 **`TASK_DONE` 事件 + `CG_GO_ORCH` 编排消费者（master）**——worker 只做 claim→干活→投 done→ACK 零 DB 提交，全部图迁移收敛于 master 收尾事务（翻 `*_ver`+置 `DONE`+提拔+投递，零建行零删行）；调度依赖与数据派生依赖分离，新派发作用域按派生闭包确定、**门禁=作用域内无非终态行（任务冲突不新建、派发不触碰旧行；行 status 不绑派发语义，是不是重跑看 `ver` 事实）**；依赖检查按输入类型读当前行——在跑/在排则等，本记录内输入 `FAILED` 则传染 `FAILED`（缺席≠失败：`ver` 已判定没有的输入照常取用），都有定论动工时按 `ver` 事实取用输入（等待恒为本任务成员，跨任务等待不可达）；重试=`FAILED` 成员同行续跑、重试成功与一次成功同态（断点与"产物即完成证明"靠同 `id` 键），重跑换新行隔离，tmp 产物键统一 `t{task_id}` 前缀隔离派发；双轨 Bleve 建索引从 `ASR` 体内拆为独立 `INDEX` 节点（本管线首个菱形 输入=`[ASR,CC]`，`{ASR,CC}→INDEX`），`SUMMARY` 保持唯一懒建行节点、数据派生但调度不入图（§4.5、§7.1、§500、§845 同步）。
> - **v0.14**：**媒体包合并、`SUMMARY` 入图与重跑语义归位**——`CC` 不再是独立节点，并入媒体包（`FETCH_MEDIA` 一次取回封面/音视频流/字幕，同一行同一成败；建档一次建全 5 行、自动总结开启时 6 行），`INDEX` 降为单输入（`ASR`；`CC` 按 `cc_ver` 事实读）；`SUMMARY` 由建档时的自动总结开关决定是否为入库 DAG 末位节点（边 `{VISUAL,INDEX}→SUMMARY`，手动触发则另建单节点 DAG），任何重跑的派生闭包都不含它；**重跑语义归位到条目面**（对 `video_item` 的产物“再做一份”），任务行只是执行物化、与既有行零结构关联；Bleve 目录改为启动时先删后建（只保留 `subtitles_v{CurrentNormVersion}`），并显式接受“字幕翻牌 → 索引完成”的已知窗口；启动自愈扩为两条触发条件；`TASK_DONE` 载荷加 `result`（`FRAMES` 的 `duration_sec`）、`MEDIA` 负载加行级 `driver`；新增配置键 `summary.auto`（自动总结开关）与 `task.retention`（终态记录 TTL 清理），并补“启动 `RUNNING` 清扫”兜底；聚簇合并阈值定为 `τ = 0.96`；视觉与字幕的时间轴 RRF 融合降为二期 TODO；行号式引用统一改为章节号；本版取代 v0.13 中“`{ASR,CC}→INDEX` 菱形汇合”与“`SUMMARY` 不入图”的表述。
> - **v0.15**：**检索形态与向量换代定案**——检索收敛为「搜台词 / 搜画面」两个入口，底层四种策略（文搜文档 → Bleve；文搜帧 / 图搜帧 / 图文融合搜帧 → Qdrant），图文融合为同一输入项的一次编码；三条指令自定（候选帧 / 图搜帧 / 文搜帧），不逐字沿用官方模板；Qdrant 点改为随机 UUID + `visual_ver` 代次，删除确定性 `point_id` 与 `cluster_idx`，换代固定为“清本代 → 追加 → 翻牌 → 删非当前代”四步，代次过滤放在检索后的 MySQL join；编码长边定为 640、向量定为 2048 维 turbo8；分页以视频为单位、一次检索取回（`search.visual.k` / `search.subtitle.m`），字幕检索废除“第一档 / 第二档”分治及 `tier`/`cov` 字段，改为按空白切分词项 + 极大连续公共子串统一打分（`hit.score` $\in (0, 1]$，视频分取 $\max(\text{hit.score})$），视觉与字幕两条路结构完全同构；
> **项目定位**：视频内容结构化归档、多模态检索与按需 AI 导读系统（核心业务与编排后端采用 **Golang** 实现，位于 `golang/`；无状态模型推理服务采用 **Python** 实现，位于 `python/`；归档工作台前端采用 **Vue 3** 实现，位于 `frontend/`）  
> **信息可信度标记说明**：`[官方文档]` 源自官方模型卡/API/库文档；`[源码核实]` 源自第三方库源码直接查证；`[榜单实测]` 源自公开评测集原始分数；`[社区资料]` 源自社区维护的接口文档（如 `bilibili-API-collect` / `yt-dlp`）；`[待本机验证]` 需在目标机器跑 Benchmark 最终确认。

---

## 1. 系统定义、UX 交互流程与功能边界

### 1.1 系统是什么
**UpSeek** 首先是一个**视频内容结构化归档与索引系统（Video Content Archive & Indexing System）**，多模态检索是建立在归档索引库之上的核心能力之一。

系统不对外托管与分发原视频（媒体流永久存于内网 `upseek-perm` 供内部处理与重跑，见 1.3），而是将各平台创作者的视频（支持 **服务端按链接自动抓取** 与 **用户手动分片上传视频文件并绑定外部链接/创作者** 两种入库方式）转化为结构化的归档资产：
1. **台词与画面双路归档索引（入库流水线自动构建）**：为每期归档视频构建**带热词增强的字符 n-gram 位置倒排索引（Bleve）**与**关键帧视觉向量索引（Qdrant）**；ASR 转写附带的片内说话人标签随字幕落库、尽力展示，跨片全局说话人识别已降级为可选 TODO（TBD-10④）。
2. **按需触发的 AI 结构化导读（On-Demand Summary）**：在归档视频详情页，用户可**按需触发** LLM 生成全片核心摘要、带时间戳的可跳转章节提纲（Chapters），以及多说话人访谈的角色实名映射（如 `[S01] -> UP主(xxx)`、`[S02] -> 嘉宾(yyy)`），避免批量归档时无意义地消耗大模型 Token。
3. **跨库/单视频多模态检索**：支持在全库、指定创作者或单期视频内部，通过**文本**（搜台词，或在「搜画面」里描述画面内容）或**图片**（含鼠标框选局部子图），也可**图文同时给出**（一次融合编码），定位到视频内的具体时间区间 `[start_sec, end_sec]`；已支持的平台可跳转到外部原视频对应秒数，其他平台回退普通源链接。

**工程范围**：本项目是用于面试展示的工程原型，重点展示业务建模、检索算法、Go/Python 职责划分、异构资源流水线与任务记录级重试恢复。默认单个 Go 业务进程持有 Bleve，并连接各中间件；不以多实例高可用、跨存储分布式事务或极端输入的完备处理为一期目标。正常流程和常见失败应可演示，不为低收益边界引入生产级治理体系。

---

### 1.2 用户交互流程与页面规划（UX Flow）

前端（`frontend/`，Vue 3 单页应用）以**“创作者与视频归档库”**为主体工作台，包含三个核心视图：

#### 视图一：归档库主页与视频详情导读视图（Archive Library & Detail UX，默认主视图）
1. **左侧创作者导航栏**：按创作者账号（含平台标识，如 `bilibili`、`youtube`、`douyin`、`other` 等开放标识）浏览已归档的视频列表与各轨索引状态徽标（`CC 字幕` / `ASR 转写` / `台词索引` / `画面索引` / `AI 导读`）。
2. **视频归档详情、补传关联与按需 AI 导读**：点击任意已归档视频进入详情页：
   * **归档头部与流关联管理**：展示视频标题、所属创作者、绑定的外部原视频链接 `source_url`；**支持对已有视频条目补充上传并关联本地音视频文件**（例如自动拉流受阻或仅建了元数据的条目，补传即媒体入口新派发 `{MEDIA,FRAMES,ASR,VISUAL,INDEX}`，冲突 `409`）；音视频流永久保存在 `upseek-perm`，重跑时直接取用（抽帧等中间产物在 `upseek-tmp` `3d` 有效期内复用、过期可从永久媒体重新生成）；
   * **AI 结构化导读区（按需触发）**：若尚未生成导读（`summary_ver IS NULL`），显示 **「生成 AI 章节导读与角色映射」** 按钮；用户点击后将已就绪的 ASR 字幕对象（`asr_ver` 所指，含说话人标签）与 CC 字幕对象（`cc_ver` 所指，若有）一并送入 LLM 互补参考，产物以 `content/{id}/summary.{ver}.json` 对象落库并置 `summary_ver = 该派发任务行 id`，持久化展示全片摘要（`overall_summary`）、说话人实名映射标签（`speaker_map`）以及**可点击跳转原片对应秒数的章节时间轴（`chapters`）**；
   * **单视频内部检索**：支持直接在当前视频内部检索台词（可选 `全部 / 仅 CC / 仅 ASR`）或画面节点。

#### 视图二：新建归档抽屉——支持“链接自动抓取”与“手动上传新建/补传关联”（Ingest UX）
1. **方式 A（链接自动抓取新建，适用于已内置抓取器的站点如 `bilibili` / `youtube`）**：
   * 粘贴单视频链接或创作者主页链接 $\to$ 预览并手动勾选需归档的视频/分 P（限制单次上限 $N$ 个） $\to$ 自动启动双路索引：有 CC 则拉取存入 `upseek-perm` 并置 `cc_ver`（无凭据或平台无字幕接口则不尝试，`cc_ver` 留在 `NULL`）；**有音轨时不因存在 CC 而跳过 ASR**，无音轨或无语音则 ASR 空轨不落盘（`asr_ver=0`）；随后统一构建双轨字幕索引，同时抽帧构建画面向量索引。
2. **方式 B（手动上传本地视频——支持直接新建条目，或关联到已有条目）**：
   * **上传新建**：选择创作者、填写标题与外部链接后，原子创建归档条目并一次建全管线节点（`video_task` 行：`MEDIA` `PENDING` + `FRAMES`/`ASR`/`INDEX`/`VISUAL` `WAITING`）；本地文件通过 `File.slice()` 按 `8MB` 分片断点续传，续传句柄直接记在该工单的 `payload_json`。整文件 SHA-256 校验通过后置 `MEDIA` `DONE` 并置 `media_ver`，自动接续 ASR 与画面索引处理；
   * **对已有条目补传关联**：在拉流失败或待补流的已有视频条目上直接上传本地文件，绑定/覆盖 `upseek-perm` 的 `media/{id}/` 音视频流对象，无缝接续跑完 ASR 与画面索引。
3. **SSE 渐进式状态反馈**：
   * 解析期间通过原生 `EventSource` 实时推送聚合视图：**`video_item` 的资产事实（`*_ver` 三值：`NULL` 在管线未终态时呈现“未定/处理中”、终态后按各轨语义呈现（如 `cc_ver` 显示“无 CC”）；`0` 呈现“确定无”；`>0` 呈现就绪）+ `video_task` 在途/失败工单**（过程细节——`FAILED` 徽标、错误文案、重试按钮属任务事实域，SSE 聚合时一并读出展示，但非 `video_item` 自身语义）；台词轨以 `INDEX` 工单 `DONE`（两轨统一建索引完毕，`asr_ver`/`cc_ver` 均已定论——`cc_ver` 停在 `NULL` 表示从未尝试，同样算定论）、画面轨以 `visual_ver > 0` 为开放对应检索的门径，互不阻塞。

#### 视图三：多模态混合检索视图（Multimodal Search & Crop UX）
1. **检索入口与输入**：
   * **两个入口**：「搜台词」与「搜画面」，用户选择其一；一期不把两类结果混排（时间轴融合见 §4.4 的二期 TODO）；
   * **搜台词**：输入台词、梗、报错码或关键词，支持按 `创作者`、`站点类型`、`发布时间` 与 `字幕轨来源 (ASR / CC / 全部)` 过滤；每条命中保留真实来源标识（`[ASR · S01]` 或 `[CC]`），不做跨轨缝合；
   * **搜画面**：输入可为**文本、图片 / 局部框选、或两者同时**——只给文本走文搜帧，只给图片走图搜帧，两者都给则以**一个查询**完成图文融合检索（底层策略由输入形态自动决定，用户无需选择）；支持按 `创作者`、`站点类型`、`发布时间` 过滤；
   * **局部框选**：在原生 `<canvas>` 上用鼠标拖拽矩形框切出局部子图（如 PPT 角落的小图表、半张表情包）；与文本同时给出时，作为同一查询的视觉约束。
2. **结果卡片与一键跳回原片**：
   * 按命中来源分两种卡片：**台词命中**展示时间窗（如 `02:14 - 02:21`）、`track` 来源、前后 $\le 80$ 字高亮 Snippet；**画面命中**展示代表帧时间窗、相似度分与折叠的其他出现时段（“另有 N 处”）；两者都展示视频封面（来自 `upseek-perm` 的 `cover_key`）；一期不产生 `音画双命中` 徽标；
   * 点击时间窗直接打开由对应平台 `Extractor` 渲染的精确秒数原片跳转链接。

---

### 1.3 系统合规与功能边界（不做什么）
1. **原片永久入对象存储但不对外分发、不提供在线播放**：用户上传与平台拉取的音视频流一律经 S3 Multipart 永久存入 **`upseek-perm`**（`media/{id}/`），保证任意时刻可免外部直链重跑管线；抽帧与向量分片属可再生中间产物，仍入 `upseek-tmp`（Lifecycle `Expiration=3d`）到期自动清理。长期保存元数据（MySQL）、字幕与导读产物对象（S3 `content/{id}/`）、文本倒排索引（Bleve）、视觉向量与区间（Qdrant）。原片仅作内部处理与重跑素材，不提供对外下载与播放接口。
2. **不提供完整逐字稿导出**：搜索接口仅返回命中处 $\le 80$ 字的上下文 Snippet，详情页仅展示 AI 提炼后的摘要与章节提纲，不对外暴露 `upseek-perm` 中 CC / ASR 字幕原文对象的下载。
3. **播放流量归还源站**：支持的平台跳转到原视频对应秒数，未知平台仅打开 `source_url`；未绑定源链接的手动归档仍可检索，但不显示播放跳转按钮，不提供本地播放兜底。

### 1.4 用户鉴权与权限控制（共享归档工作台 + Redis Session）
系统采用轻量的 **共享归档工作台 + 角色权限控制（RBAC）**，所有用户共享同一套底层归档资产与检索索引（避免同一视频被多人重复解析浪费算力）：
1. **认证机制（Redis Session + `Cookie / Bearer` 双通道提取）**：
   * 密码经 `bcrypt` 哈希存储；登录成功后由 `crypto/rand` 生成 32 字节随机 `session_id`，存入 Redis `upseek:sess:{session_id}`（含 `user_id, username, role`，TTL `7d`）；
   * 响应同时通过 JSON 返回 `session_id` 并种下 `HttpOnly; SameSite=Lax` Cookie（使得浏览器原生 `EventSource` SSE 进度流与 `<img src>` 封面请求无需把 Token 拼入 URL 即可自动完成鉴权）；登出或封禁直接 `DEL` Redis Key 即时生效。
2. **角色权限边界（3 级角色）**：
   * **`VIEWER`（只读用户）**：浏览创作者与归档列表、查看视频详情与已生成的 AI 导读、执行多模态检索；
   * **`MEMBER`（普通成员）**：在 `VIEWER` 基础上，可新建归档（`URL_FETCH`）、手动分片上传关联视频（`FILE_UPLOAD`）、按需点击触发 AI 导读（`GENERATE_SUMMARY`）及产物重做（转写/字幕/索引等弹窗入口）；
   * **`ADMIN`（管理员）**：在 `MEMBER` 基础上，可执行归档视频彻底移除与用户管理（系统首次启动若无用户自动按环境变量初始化默认 `ADMIN`）。
3. **请求限流与并发互斥（入口 / 出口 / 单资源三层）**：
   * **入口限流（Gin 中间件 + Redis 固定窗计数）**：统一在 Gin 中间件按 `upseek:ratelimit:{scope}:{id}` 计数（Key 规范见 7.5），超限返回 `429 Too Many Requests`；**限额值存 `sys_config` 的 `ratelimit.{scope}` 键**（`{"limit":N,"window_sec":W}`，短 TTL 缓存读取、热改不重启），演示环境取宽松默认值：
     * `login`：按来源 IP 计数，防密码爆破；
     * `search`：按 `user_id`，保护检索路径上的 Query 向量编码算力（文本/图片搜图每次都需调 Embedding 推理）；
     * `ingest`：按 `user_id`，覆盖 URL 预览（触发平台 `Extractor.Analyze`）、入库提交与上传 `init / complete` 等高消耗写操作；
     * `summary`：按 `user_id`，约束 LLM Token 消耗；
     * 分片 `chunks` 接口不走频率限流，由该条目 `MEDIA` 工单（`video_task`）与文件边界（分片编号、总大小、整文件 hash）约束。
   * **出口限速（进程内 `x/time/rate`）**：每个 `Extractor` 实例持有一个平台级 limiter，元数据请求与 `8MB Range` 拉流共用，主动压低对 B 站/YouTube 的请求频率；LLM 与 Embedding API 客户端各自挂一个 limiter。与 4.5.1 中“收到 `-352`/`429` 后投递 `DeliveryTimestamp` 延迟消息退避”构成 **主动限速 + 被动退避** 两层保护。
   * **单资源并发互斥**：触发 `GENERATE_SUMMARY` 时直接 `INSERT video_task(video_item_id, 'SUMMARY', group_id=id, 'PENDING')`——先锁 `video_item` 行再查同槽位已有非终态行即 `409`（"同槽位至多一行非终态"不变量本身就是单视频同类任务互斥语义，不额外占用 Redis）；同一分 P 的并发建档去重仍由 `upseek:lock:ingest:*` 短期锁（7.5）加 `(creator_id, external_id, part_id)` 唯一键兜底。

---

### 1.5 核心业务逻辑与状态流转规则（Core Business Rules）

1. **归档入库、幂等判重与手动补传关联（`URL_FETCH` vs `FILE_UPLOAD`）**：
   * **同一业务模型、两种媒体来源**：两者都先原子创建 `video_item` 及对应 `video_task` 工单，再为该条目取得媒体，**媒体是否到位只看 `video_item.media_ver`；“在途/排队”看 `video_task` 中 `(video_item_id, task_type='MEDIA')` 的槽位当前行状态**（`status ∈ {PENDING, RUNNING}`）——这是两个既有事实的组合读法，不引入新的判定标志。来源仅由 `ingest_mode = URL_FETCH / FILE_UPLOAD` 区分；分片和断点句柄均属于该条目 `MEDIA` 工单的 `payload_json`，媒体就绪后接入同一套处理流水线，不按来源拆分生命周期。**`video_item` 不再承载过程状态**：五个 `*_ver` 列为**资产存在性的三值事实**——`NULL`=未判定（管线未给出答案，在途/待重试/未触发等一切未定情形统一收敛于此，过程细节零泄漏；`cc_ver` 在条目终态后仍为 `NULL` 表示“从未尝试”，展示为“无 CC”，见 §1.5）、`0`=终态 NONE（该次产出确认无——供消费方当"确定没有"读，不阻重做把它翻成 `>0`）、`>0`=存在（值为产出任务行 `id`，对象键 `content/{id}/{cc|asr|summary}.{ver}.json` 直接派生）。事实自足：**`video_item` 对 `video_task` 零依赖**——读它即可回答每份资产"有/没有/未定"，派发与否是 `video_task` 自己的问题域；重跑只是追加新任务行、翻 `ver`，READY 资产不回落 `NULL`。
   * **TODO：徽标读取路径备选优化**：列表页"处理中/失败可重试"徽标需对 `video_task` 做一次 `video_item_id IN (page_ids)` 批量索引查询（单条查询、表体恒小，READY 条目查回空集）。谓词注意："处理中"=存在非终态行（`WAITING/PENDING/RUNNING`——非终态行恒为槽位最新派发，无需过滤新旧）；"失败可重试"=存在**当前行**（同 `(item,type)` 中 `max(id)`）为 `FAILED`、其所属记录无 `CANCELLED` 成员且该记录全部 `FAILED` 成员均为槽位当前行（含取消成员、或成员已被新派发超越的记录按⑥均不可重试）的槽位；当前行 `CANCELLED` 可另作"已取消"徽标（与上两徽标互斥）。若日后读放大成为瓶颈，可在 `video_item` 加 `inflight_mask` 冗余列、随工单状态迁移同事务维护——**暂不引入**：那是把过程态投影塞回资产表，为省一次小表索引查询换双写漂移风险不值，保留拆分收益。
   * **共用断点续传规则（S3 Multipart Upload）**：按 `8MB` part 上传（S3 协议要求非末段 part ≥5MiB），`CreateMultipartUpload` 取得 `upload_id` 后逐 `UploadPart` 写入，每个 part 成功落盘仅刷新工单 `updated_at`（停滞检测），**不落本地分片映射**——已完成 part 一律以 `ListParts(upload_id)` 服务端权威恢复，只补齐缺失 part，最后 `CompleteMultipartUpload` 合成对象；用户上传由浏览器 `File.slice()` 提供缺失部分，源站拉取由 Go 发起对应 HTTP Range 请求；重新初始化或重投任务不清空同一文件的有效工单负载。
   * **传输停滞判定与出口**：`MEDIA` 工单 `updated_at` 随每次分片落盘自动刷新，即最后传输活动时间。工单 `RUNNING` 且无活动超过阈值（可配置，演示取 `1h`，须小于未完成 Multipart 上传的 `AbortIncompleteMultipartUpload` 回收期 `1d`）视为传输中止，惰性置工单 `FAILED` 并记 `error_msg='UPLOAD_ABORT'`。`FAILED` 工单单行留存即条目可删除；`payload_json` 句柄仍可在重新 `init` / 重投 `FETCH_MEDIA` 时复用续传。浏览器上传路径由此与 `FETCH_MEDIA` 消费失败获得相同的失败出口，不新增字段或后台扫描。
   * **链接抓取新建（`URL_FETCH`）**：
     * 用户输入单视频或创作者主页 URL，先调用预览接口（`Extractor.Analyze` + 拉取列表），手动勾选需归档的分 P（限制单次提交上限 $N$ 个）；
     * 提交时以唯一键 `(creator_id, external_id, part_id)` 判重：已有条目一律不重复建行，失败阶段通过重试入口恢复；
     * 同一事务新建 `video_item`（五个 `*_ver` 初始均为 `NULL`——未判定）并**一次建全管线节点**：`MEDIA` 落 `PENDING`，`FRAMES`/`ASR`/`INDEX`/`VISUAL` 落 `WAITING`（共 5 行 `video_task`，自动总结开启时 6 行——DAG 实例在建档时一次定下来，此后图迁移纯状态推进零建行；`CC` 不是节点，它随媒体包一并产出）；建行时在该 `MEDIA` 负载写入 `driver='fetch'`（启动对账据此区分拉流行与上传行）；提交后投递 `FETCH_MEDIA` 消息。Go 从源站读取分片并经 S3 Multipart 写入 `upseek-perm` Bucket（`media/{id}/`），和用户上传使用相同的工单与断点规则。
   * **手动分片上传新建（`FILE_UPLOAD`）**：
     * 用户选择已有 `creator`（或新建任意 `platform` 的创作者），填写 `title` 与 `source_url`；
     * 在一个 MySQL 事务中创建 `video_item`（`media/asr/visual/summary_ver` 初始 `NULL`、`cc_ver` 直接 `0`——手动上传无平台字幕，存在性建档即判定）并一次建全管线节点：`MEDIA` 落 `PENDING`，`FRAMES`/`ASR`/`INDEX`/`VISUAL` 落 `WAITING`（与 URL 条目同构共 5 行、自动总结开启时 6 行；差别仅 `cc_ver` 初值：URL 为 `NULL` 待拉取、上传直接 `0`），返回 `video_item_id`。创建成功即进入媒体获取阶段，"媒体传入中"由 `media_ver IS NULL` 与 `MEDIA` 工单表达，是合法业务状态；
     * 使用该条目 ID 完成 `init -> chunks -> complete`，以整文件 SHA-256 校验上传内容，并将文件大小、hash 与 `upload_id` 句柄存入 `MEDIA` 工单 `payload_json`（`init` 时工单置 `RUNNING`）；
     * 分片齐备、整文件 hash 校验通过并 `CompleteMultipartUpload` 合成对象后，同事务置 `media_ver = MEDIA 工单行 id`、`MEDIA` 工单 `→DONE`、提拔 `FRAMES`/`ASR` `WAITING→PENDING`，投递 `EXTRACT_FRAMES` 与 `TRANSCRIBE_AUDIO`（上传条目 `ASR` 不等 `FRAMES`——开工时 `audio.m4s` 尚未存在，由 Go 从 `video.m4s` 即时解复用音轨落 `upseek-tmp` 供 `audio_url`，`FRAMES` 剥出的永久 `audio.m4s` 为对称媒体件、非 `ASR` 依赖，见 §4.5.1）。`complete` 不再创建业务条目；原子建档不意味着必须等到文件上传完成后才能有条目。
   * **对拉流失败的已有条目手动补传关联**：
     * 当已有条目拉流失败或待换源时，直接在该条目上初始化上传（旧行常驻作履历）：`upload/init` 即 `MEDIA` 槽位的驱动入口——同文件续传（`file_sha256` 与 `upload_id` 句柄匹配、且该行所属记录无 `CANCELLED` 成员）复用会话：`PENDING`（就绪等传）/`RUNNING` 行直驱 `RUNNING` 幂等返回剩余分片、`FAILED` 行 `FAILED→RUNNING` 由客户端直驱复跑（上传无 worker 认领，状态机第二条回退边仅此一处；已取消记录不复活，同文件落②新派发）；换文件/换源则作 `MEDIA` 入口新派发——范围 `{MEDIA,FRAMES,ASR,VISUAL,INDEX}`（媒体包含 `CC`，重拉即重拉字幕），任一槽位非终态即 `409`（任务冲突不新建，旧任务未收尾先取消其记录）；当前媒体来源 `ingest_mode` 更新为 `FILE_UPLOAD`，仍使用该条目的 ID，不重复建档；不同来源的文件不混用分片，本次上传使用对应文件 hash 的工单负载；
     * 上传及完成校验过程中保留已有外部标识、元数据、`cover_key` 与 `cc_ver` 所指字幕对象。`complete` 成功后经内联 `closeTask` 置 `media_ver`、`MEDIA` →`DONE` 并按 §4.5④ 提拔下游（`FRAMES`/`ASR` →`PENDING` 各投其 stage 消息）；封面由 `FRAMES` 在 `cover_key` 为空时生成（§4.5.1）。

2. **双轨字幕（CC + ASR）统一处理、热词构造与建索引规则**：
   * **`FETCH_MEDIA` 一次取回整个媒体包、不建倒排**：一次派发同时取回封面、音视频流与平台 CC 字幕——**三者是一个产物、同一行 `MEDIA`、同一个成败**。CC 存在则对象落 `content/{id}/cc.{ver}.json`（`ver` = 该 `MEDIA` 行 id）；`media_ver` 与 `cc_ver` 由同一次 `closeTask` 一并翻牌，**三种结果分开记**：① 拉到 CC → `cc_ver = MEDIA 行 id`；② **确认没有**——有凭据、接口正常且明确返回空，或条目结构上不可能有平台字幕（如手动上传）→ `cc_ver = 0`；③ **无法判定**——未配置登录态、平台/抓取器没有字幕接口、或 `need_login_subtitle=true && subtitles=[]` 的疑似失效形态——**未尝试或无法确认，`cc_ver` 保持 `NULL`**（后者另记 `SESSDATA_STALE` 告警）。**登录态只是增强**：缺它不影响媒体与下游，只让 CC 这一路停在“未判定”；媒体包照常 `DONE`。**展示规则**：条目管线终态后，`cc_ver` 的 `NULL`（未尝试）与 `0`（确认没有）一律显示“无 CC”，`NULL` 只在管线未终态时显示“未定”。**CC 接口调用失败（超时/非空错误码）与媒体流失败同权**——整个 `MEDIA` 行置 `FAILED` 记 `error_msg`（当前取舍：字幕取不到即媒体包不完整，宁可整包重试也不产出“静默无字幕”的包；TODO 待评估降级为“失败不阻塞下游”）；重试时媒体分片已在 S3，探测后只补拉 CC 部分。**不在此阶段单独操作 Bleve**；
   * **ASR 热词（Hotwords）构造规则**：仅提取结构化短词——取 **`creator.name`（创作者昵称）+ `video_item.tags_json`（标签数组，过滤长度 $>15$ 的长句）** 传入 Python ASR 接口（严禁将整段自然语言简介 `description` 或长标题塞入 `hotwords`，以免干扰声学解码器先验）；
   * **没有 ASR 就按空结果处理（空产物不落盘）**：无音轨时跳过模型调用，无语音时接受模型返回的空 `segments`——空轨**不写字幕对象**、`asr_ver` 置 `0`（初建由 `NULL` 落定 `0`；重跑置空则清 `0` 并删除旧版本对象，终态 NONE）；缺失的 CC 同样作为空输入参与处理，不因此阻塞画面索引；网络错误或推理异常仍按失败重试（ASR 工单 `FAILED`），不伪装成无语音；
   * **`TRANSCRIBE_AUDIO` 只产 ASR 对象，`BUILD_INDEX` 统一构建双轨 Bleve 索引**：非空 ASR 结果以 `content/{id}/asr.{ver}.json` 落 S3（空结果不落盘），完工投 `TASK_DONE`，编排消费者置 `asr_ver`（非空 = `ASR` 工单行 id，空轨清 `0`）并置 `DONE`。**`INDEX` 节点 输入=`[ASR]`**（媒体包收尾已落定 `cc_ver`，`INDEX` 只按事实读取；`ASR` 失败则索引行同 `FAILED` 传染）：`BUILD_INDEX` 消费者按 `cc_ver`/`asr_ver` 派生键读两轨对象，归一化后在**同一个 `bleve.Batch` 中更新两轨**——非空轨写入 `"{id}:cc"` / `"{id}:asr"`，空轨删除对应旧文档；完工投 `TASK_DONE`，编排消费者置 `norm_version = CurrentNormVersion` 并置 `DONE`，同时同步失效两轨字幕缓存与导读提示（见 1.5）。两轨都为空也正常完成，不创建空文本索引文档。

3. **按需 AI 导读（`GENERATE_SUMMARY`）与 `speaker_map` 业务规则**：
   * **默认态（自动总结关闭时）**：视频入库及 ASR 跑完后，`summary_ver` 保持 `NULL`——导读产物尚未生成（按需触发前属"未判定"非"确定没有"）（ASR 仅能按音色区分出匿名编号 `"S01"`、`"S02"`，无法得知真实人名；且在未启用跨片重打标时编号仅片内一致，落库形态为 `S03@2` 式片前缀局部编号，LLM 映射据此尽力而为）。
   * **两种形态，由建档时的自动总结开关决定**：`SUMMARY` 把 ASR 转写文本与媒体包内的平台字幕合成一份产物（全管线唯一“多源合成为一”的地方；`INDEX` 把两轨各写各的文档、不合成）。**`CC` 不构成独立阶段**，只是媒体包里的一个字段。
     * **自动总结开启**：`SUMMARY` 是**入库 DAG 的末位节点**，建档烘焙时一并 materialize，边 `{VISUAL, INDEX} → SUMMARY`——两个前驱都终态才 `PENDING`，任一 `FAILED` 则按记录内传染规则置 `FAILED`；这就是“整个视频处理完了再总结”。
     * **自动总结关闭（默认）**：入库 DAG 不含该节点；用户手动触发时**另建一个独立的单节点 DAG**（不是往已有 DAG 里加节点），前置谓词 `asr_ver > 0 || cc_ver > 0`，建行即 `PENDING`；门禁照旧，同槽位已有非终态行即 `409`。
     * **重跑永不包含 `SUMMARY`**：它不在任何产物入口的派生闭包里；字幕更新后由产物内 `{src_asr_ver, src_cc_ver}` 快照提示“可重新生成”。重跑期间旧 `summary_ver` 所指导读持续可读。
   * **LLM 输入组装与角色推断**：
     * Go 读取 **`creator.name` + `video_item.title / part_title / description`（视频简介）+ `asr_ver` 所指 ASR 字幕对象（带 `[S01]/[S02]` 的对话文本）+ `cc_ver` 所指 CC 字幕对象（若有，提供准确专有名词写法参照）** 一并送入 LLM；另**可选**附带 `cover_key` 所指封面图（来源是 `MEDIA` 阶段从源站转存的那张，或 `FRAMES` 在缺失时用首帧生成的那张；上传条目通常只有后者）——由 `ai.llm.config` 的 `active_model` 条目决定是否支持图像输入，不支持则自动省略该输入；
     * 通过 `ResponseFormatJSONSchema` 一次性生成单一产物对象 `{"overall_summary": "...", "chapters": [...], "speaker_map": {...}}`：`speaker_map` 若能从简介、片头自我介绍或互相称呼中推断出具体身份，则输出如 `{"S01": "UP主(xxx)", "S02": "嘉宾(yyy)"}`；若上下文无姓名线索，则兜底输出角色描述（如 `{"S01": "主讲人"}`）；若仅有无声纹的 CC 字幕而无 ASR，则输出 `{}`。产物 `PutObject` 至 `content/{id}/summary.{ver}.json`（内嵌 `{src_asr_ver, src_cc_ver}` 输入快照供前端判定"字幕已更新"）后投 `TASK_DONE`；编排消费者同事务置 `summary_ver = SUMMARY 工单行 id` 并置 `SUMMARY` 行 `DONE`。
   * **展示层降级与原始数据不可变性**：ASR 字幕对象内的 `"S01"` / `"S02"` 不被姓名改写；映射仅对当前转写稿有效，不假定重新 ASR 后编号仍对应同一人。`speaker_map` 缺位或为空时展示原始编号，存在映射时仅在展示层替换。
   * **重跑后的失效规则**：重新 ASR 或替换媒体导致字幕内容更新时，必须 invalidate 两轨的 `SubtitleDoc` L1 缓存及相关查询结果缓存；导读对象不删——其内嵌 `{src_asr_ver, src_cc_ver}` 快照与当前 `ver` 失配后由前端提示"可重新生成"，重生成=用户再触发 `SUMMARY`（见 §4.5）。仅从同一份字幕重建 Bleve 不影响导读。

4. **记录级重试（Retry）与 `3d` 过期回退规则**：
   * **媒体尚未传完时恢复**：记录重试把 `FAILED` 的 `MEDIA` 成员重落位 `PENDING` 重投（同文件也可在 `init` 接口续走 `FAILED→RUNNING`），读取其 `payload_json` 中的 `upload_id`，以 `ListParts` 恢复各流已完成 part（服务端权威，不在本地记 part 映射），按前述共用规则补齐缺失分片；不要求对象已合成才能续传，也不因重试从零开始。来源决定是重投 `FETCH_MEDIA` 由 Go 继续拉取，还是由浏览器继续上传。
   * **后续处理阶段失败时恢复**：用户点击重试（该记录全部 `FAILED` 成员按输入定论重落位——有定论的 `PENDING` 重投、没定论的 `WAITING`），Go 检查该工单 `payload_json` 中所需的上游产物（`audio`/`video` 媒体流在 `upseek-perm`，`manifest_key` 等中间产物在 `upseek-tmp`）是否仍存在——**以 S3 `HeadObject` 为权威存在性检查**（`expire_at` 仅为免探测的快速估算，缺失一律按过期处理）：
     * **仍存在（Lifecycle `3d` 有效期内）**：直接复用 `upseek-tmp` 中已有的临时产物，重落位为 `PENDING` 的成员投各自 stage 消息续跑；
     * **tmp 产物已过期/缺失**：成员重跑时 `HeadObject` 探测缺失即从 `upseek-perm` 永久媒体重新生成（§7.1 自愈路径），不需要额外动作；
     * **媒体本身缺失**（对象丢失或未完成会话已被 `AbortIncompleteMultipartUpload` 回收）：`MEDIA` 行已 `DONE` 的不归重试管——`URL_FETCH` 与手动上传均按媒体入口新派发 `{MEDIA,FRAMES,ASR,VISUAL,INDEX}`（前者重拉、后者提示重新上传），不创建新条目；`MEDIA` 行尚 `FAILED` 时 `URL_FETCH` 也可记录重试重投 `FETCH_MEDIA`。
   * **画面分支状态**：画面路"处理中"由 `FRAMES`/`VISUAL` 工单非终态（`WAITING`/`PENDING`/`RUNNING`）状态表达；抽帧失败置 `FRAMES` 工单 `FAILED` 并记 `error_msg`。该记录重试——`manifest_key` 未生成时由 `FRAMES` 成员续跑、已生成则由 `VISUAL` 成员续跑。
   * **重跑不摘牌（资产-工单分离的核心收益）**：对已 `READY` 的资产重跑（如升级 ASR 模型）是在条目上“再做一份”，执行时物化出同槽位的一条新派发行（新 `task_id`，旧行原样留作履历）——**`video_item` 的就绪态全程不变**（`ver` 保持旧值），用户继续消费旧资产；新产物写独立对象（字幕按 `content/{id}/asr.{ver}.json` 命名，`ver`=新派发行 id），索引重建完成后才在同一事务中翻牌 `*_ver` 并置 `DONE`，旧对象随后删除；重跑失败只落在新派发行的 `FAILED`，线上旧资产完好无损。
   * **已知窗口：字幕翻牌到索引完成之间**（显式接受，不设跨存储一致性机制）：`ASR` 收尾即翻 `asr_ver`、媒体包收尾即翻 `cc_ver`，而 `INDEX` 尚未完工时，Bleve 内仍是上一版的位置流，读路径按新 `ver` 取对象解析 `anchors`——该窗口内字幕命中的秒数与说话人可能落到上一版文本的对应位置。窗口时长即一次 `INDEX` 派发的耗时，`INDEX` 收尾后自愈；**不为它引入索引侧版本戳或逐命中一致性判定**（Bleve 为纯派生索引，代价与收益不成比例）。自愈由 §3.1.3 的启动扫描兜底，不依赖用户手动重试。
   * **翻牌序列与崩溃窗口（接受有界孤儿，一期不设专用 GC）**：发布次序恒为 `PutObject(新对象) → 索引/校验就绪 → MySQL 事务提交（翻 `*_ver` + 置 `DONE`）→ `DeleteObject(旧对象)`；末步删除**无法纳入事务**（S3 操作不属于 MySQL 事务），属提交后 best-effort。崩溃仅两类窗口——**提交前崩**：新对象已存在但 `ver` 未翻、成无引用孤儿（重试同行同键幂等覆盖，不产生新孤儿；孤儿主要来自被重跑超越的旧派生产物，由前缀对账清扫）；**提交后崩**：`ver` 已指新、旧对象成孤儿。两类均有界（≤1 件/失败次），且 `content/{id}/` 前缀级删除在条目下架时天然全覆盖回收。**Qdrant 侧同形**：换代删旧点（`task_id < 当前`）也在事务外，崩溃残留的换代点随下次重跑换代或条目删除一并清扫。**接受有界孤儿不做实时 GC**：若日后需要，存活集可由 `*_ver` 精确推导——`content/{id}/` 前缀内凡非 `cc.{cc_ver}`/`asr.{asr_ver}`/`summary.{summary_ver}` 者即孤儿，单条 `ListObjectsV2` 对账可清扫（TODO 留作运维项）。

5. **归档视频下架删除规则**：
   * **删除前置校验**：若条目存在非终态（`WAITING`/`PENDING`/`RUNNING`）工单（媒体传入中或任一处理任务在途/等输入），拒绝删除并返回 `409 Conflict`；`FAILED`/`DONE`/`CANCELLED` 工单不阻塞删除，随行级联清理。
   * **同步幂等清理顺序**：对处于终态的视频，Go 在请求内按 **“先删内嵌 Bleve 文档（`"{id}:asr"` 与 `"{id}:cc"`）$\to$ 再删 Qdrant 向量（按 `ai.visual.config.models` 中每个空间对应 Collection 的 `video_item_id` Filter）$\to$ 再删 S3 对象（`upseek-perm` 的 `covers/{id}.webp`、`media/{id}/` 与 `content/{id}/` 前缀下全部对象，及 `upseek-tmp` 的 `items/{id}/` 前缀下全部残留对象）$\to$ 全部成功后在同一事务中物理删除 `video_task` 与 `video_item` 行”** 的顺序同步执行。因前序删除均幂等，若中途报错 MySQL 记录仍在，再次调用即可删净。

---

## 2. 平台提取器抽象（`Extractor`）与外部平台接口调研

### 2.1 `Extractor` 插件化抽象层（分析 / 拉取 / 渲染）

系统以 `platform`（如 `bilibili`、`youtube`，以及兜底的 `other`）为键值维护 `Extractor` 注册表。特定平台的协议细节（如 B 站 WBI 签名、或 `YouTubeExtractor` 内部调用 `yt-dlp` 解析签名）**完全封装在各自的 `Extractor` 实现内部，不向业务层或数据库表结构泄漏**。

每个 `Extractor` 统一承担以下三类职责：
1. **分析（Analyze）**：识别输入的 URL 是否属于本平台，解析提取 `platform_uid`（创作者标识）、`external_id`（视频标识）与 `part_id`（分 P 标识）。
2. **拉取（Fetch）**：
   * 拉取创作者资料与分页投稿列表；
   * 拉取单视频元数据、分 P 列表、封面图字节流（经 S3 `PutObject` 转存 `upseek-perm` 永久 `cover_key`）及平台原生 CC 字幕；
   * 解析分离后的纯音频流与 360p 纯画面流直链及所需请求头，交由 Go 的 `8MB Range` 分片下载器读取缺失 part；其 `UploadPart` 落盘、检查点记录与 `CompleteMultipartUpload` 合成逻辑与用户上传共用，统一写入 `upseek-perm` 永久保存。
3. **渲染（Render）**：
   * 根据 `video_item`（含 `external_id`、`part_id`、`page_no`、`extractor_meta_json`）与目标秒数 `sec`，统一渲染**精确到秒的原视频跳转链接**（如 B 站 `?p=2&t=134`、YouTube `&t=134s`、`other` 回退 `source_url`）、**创作者主页链接**以及可选的**平台官方 `iframe` 嵌入播放器参数**。

---

### 2.2 Bilibili `Extractor` 核心接口实现细节 `[社区资料]`

| 功能模块 | 接口地址（GET） | 认证与签名要求 | 核心返回数据与工程注意事项 |
| :--- | :--- | :--- | :--- |
| **WBI 签名密钥获取** | `https://api.bilibili.com/x/web-interface/nav` | 无需登录也可调 | 提取返回中的 `wbi_img.img_url` 和 `sub_url`，按 64 位重排映射表生成 32 位 `mixin_key`，用于计算所有 WBI 接口必填的 `wts`（秒级时间戳）与 `w_rid`（MD5 签名）。**在 `BilibiliExtractor` 实例进程内存中带 TTL 缓存并按日刷新（不污染全局 Redis）**。 |
| **UP 主投稿列表** | `https://api.bilibili.com/x/space/wbi/arc/search` | **必须 WBI 签名** + 常规浏览器 `User-Agent` | 旧版 `/x/space/arc/search` 已废弃（返回 `-799`）。请求需携带常规浏览器 UA 与 `buvid3` Cookie 以降低触发 `-352` 风控的概率。 |
| **视频详情与分 P 列表** | `https://api.bilibili.com/x/web-interface/wbi/view` | WBI 签名 | 返回 `aid`、`bvid`、UP主 `owner.mid`、`pic`（封面）、`pages[]`（含每个分 P 的 `cid`、`part` 标题、`duration`）。封面由 Go 下载经 S3 转存 `cover_key`（解决 `hdslb.com` 防盗链）。 |
| **原生 CC 字幕** | `https://api.bilibili.com/x/player/wbi/v2` | **需携带登录态 Cookie (`SESSDATA`，取自 `sys_config` `extractor.bilibili` 键)** + WBI | `[社区资料]` 接口返回包含 `need_login_subtitle: true`——**若未携带有效 `SESSDATA`，`data.subtitle.subtitles` 数组通常为空 `[]`**。拿到 `subtitle_url` 后下载的 JSON 格式为 `{ "body": [{ "from": 1.24, "to": 3.56, "content": "..." }] }`，`PutObject` 入 `upseek-perm` 并置 `cc_ver`。 |
| **音视频分离流获取** | `https://api.bilibili.com/x/player/wbi/playurl` | WBI + `fnval=16` (DASH 格式，低清流可免登录，高清需 `SESSDATA`) | 传 `fnval=16` 返回 DASH 音视频分离流 JSON，其中 `dash.audio[0].baseUrl` 为纯音频 `.m4s` 直链，`dash.video[]` 末尾最低清晰度项的 `baseUrl` 为 360p 纯画面 `.m4s` 直链。拿到 CDN 直链后，由 **Go 原生 `net/http` 客户端**携带 `Referer: https://www.bilibili.com` 与 `Range: bytes=start-end` 按 `8MB` 分片拉取并经 S3 Multipart 写入 `upseek-perm`。 |

### 2.3 YouTube `Extractor` 核心机制（以 `yt-dlp -J` 为内部实现细节） `[社区资料]`

1. **`yt-dlp` 仅作为 `YouTubeExtractor` 内部的直链解析实现细节**：
   * YouTube 的音视频流 URL 带有动态 JS 混淆签名（`signatureCipher` 与 `n` 限速参数）。`YouTubeExtractor` 内部调用 `yt-dlp --dump-single-json --no-playlist --skip-download`（`-J` 模式，**只解析 JSON、不直接下载媒体文件**），提取视频元数据、封面（下载经 S3 转存 `cover_key`，解决国内网络无法直连 `i.ytimg.com` 的问题）、字幕直链以及解密后的 `formats[]` 音视频流直链。
2. **音视频流在 Go 端的统一 `8MB` 分片拉取**：
   * 从 `formats[]` 中选出纯音频流（`vcodec == "none"`）和 360p 纯画面流（`acodec == "none" && height <= 360`），拿到解密后的 `googlevideo.com/videoplayback?...` 直链、`filesize` 及 `http_headers`；
   * Go 先读取 `MEDIA` 工单 `payload_json` 取 `upload_id`、经 `ListParts` 恢复已完成 part，仅对缺失 part 按 `8MB` 窗口发起 HTTP `Range: bytes=start-end`；中断恢复时跳过已完成 part。
3. **原生字幕提取**：
   * 从 `subtitles`（人工 CC 字幕）中提取 `vtt` / `srv3` 直链由 Go 下载解析，`PutObject` 入 `upseek-perm`（`cc_ver` 由 `closeTask` 统一翻，worker 不直写）。

---

## 3. 多模态与语音模型深度调研及选型对比

> **完整评测榜单与 190 个数据集细粒度指标拆解**请参见配套文档：[LEADERBOARD_BENCHMARKS.md](./LEADERBOARD_BENCHMARKS.md)

### 3.1 视觉/跨模态 Embedding 模型对比与设计取舍 `[榜单实测]` `[官方文档]`

#### 3.1.1 全谱系候选模型核心指标横向对比
我们对 Hugging Face `TIGER-Lab/MMEB-Leaderboard` 全部 101 个模型及传统基线进行了重算，涵盖 **新一代 2B 开源 SOTA**、**云端在线 API**、**亚十亿参数（Sub-1B）轻量级模型** 以及 **传统双塔 ViT 模型** 四个梯队：

| 评估维度 | `tencent/WeMM-Embedding-2B`<br>*(2B 开源首选 SOTA)* | `ATH-MaaS/Ovis-VL-Embedding-2B`<br>*(2B 开源并列主力)* | `Qwen3-VL-Embedding-2B` (开源)<br>及百炼 `qwen3-vl-embedding` (API) | `google/embeddinggemma-2`<br>*(0.44B 端侧轻量备选)* | `SigLIP-Base` / `OpenCLIP-L`<br>*(传统独立双塔，已淘汰)* |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **开源协议与底座** | **Apache-2.0**，基于 **`Qwen3.5-2B`** (2.21B) | **Apache-2.0**，基于 **`Qwen3.5-2B`** (2.0B，Gated DeltaNet 混合注意力) | 开源版 **Apache-2.0** (`Qwen3-VL` 2.13B)；百炼/火山引擎提供在线 API | **Apache-2.0**，基于 **Gemma 4**（全量 740M；关闭音频塔后 **440M**） | Apache-2.0 / MIT，独立 ViT + Text 双塔 (203M ~ 428M) |
| **MMEB-V2 总分**<br>*(78 集：图+视频+文档)* | **77.94 分**（开源 2B 第 1，**反超 `Qwen3-VL-8B` 的 77.82**） | **77.46 分**（同系 9B 版以 **81.13 分**居 V2 全榜第 1） | 开源 2B：**73.25 分**（8B 版 77.82 分；豆包 `seed1.6` API 76.97 分） | **59.01 分**（比 2B SOTA 低约 18.9 分） | 未支持完整 V2（MMEB-V1 仅 **34.80 ~ 39.70 分**） |
| **图像检索 (`I-RET`) 与<br>视觉问答 (`I-QA`)** | `I-RET`: **76.45**<br>`I-QA`: **79.23** | `I-RET`: **71.72**<br>`I-QA`: **82.05** | `I-RET`: **69.09**<br>`I-QA`: **74.27** | `I-RET`: 60.77<br>`I-QA`: 41.90 | `I-RET`: 31.60 ~ 52.30<br>`I-QA`: **8.40 ~ 10.90** ⚠️ |
| **裁剪子图搜原图 (`I-VG`)**<br>*(含 `RefCOCO-Matching`)* | **`I-VG`: 94.03**<br>(`RefCOCO-M`: **93.00**) | **`I-VG`: 95.17** (2B 最高)<br>(`RefCOCO-M`: **96.50**) | **`I-VG`: 88.55**<br>(`RefCOCO-M`: 82.50) | `I-VG`: 77.38<br>(`MSCOCO`: 63.20) | `I-VG`: 53.30 ~ 59.50（局部占比 $<15\%$ 时被全局池化稀释） |
| **视频检索 (`V-RET`) 与<br>高光时刻定位 (`V-MRET`)** | `Video`: **70.82**<br>(`YouCook2` 教程: **46.43**，`QVHighlight`: **82.55**) | `Video`: **67.12**<br>(`YouCook2`: 35.45，`QVHighlight`: 79.04) | `Video`: **61.87**<br>(`YouCook2`: 33.56，`QVHighlight`: 76.92) | `Video`: 50.67<br>(`YouCook2`: **17.08** ⚠️，`QVHighlight`: 78.21) | 无原生多帧时序建模与指令感知能力 |
| **画面中文 OCR / PPT 检索**<br>*(`VisDoc` & `SlideVQA`)* | `VisDoc`: **80.75**<br>(`SlideVQA`: **96.41**) | `VisDoc`: **80.47**<br>(`SlideVQA`: **96.24**) | `VisDoc`: **79.22**<br>(`SlideVQA`: **95.59**) | `VisDoc`: 67.84<br>(`ViDoRe_docvqa`: **36.60** ⚠️) | 极弱（对画面内复杂中文文字、代码、公式基本无感知） |
| **输出维度与 MRL 截断** | 原生 2048 维；**MRL 截断至 256 维仍保留 98.7% 性能** | 原生 2048 维（同系 `Ovis-Omni-3B` 支持 1024/512/256/128 降维） | 开源 2B 原生 2048 维；百炼 API 默认 2560 维（支持 `256~2048`） | 原生 768 维；支持 MRL 截断至 `512 / 256 / 128` 维 | 固定 768 / 1152 维，不支持 MRL 弹性截断 |

#### 3.1.2 候选方案的设计取舍与淘汰依据（Design Trade-offs）
1. **为什么彻底淘汰 `SigLIP 2 / OpenCLIP` 等传统双塔模型？**
   * **指标断层**：在 MMEB-V1 图像榜上，`SigLIP-Base`（34.80）和 `OpenCLIP`（39.70）在细粒度图文问答（`I-QA` 仅 8.4~10.9 分）上几乎不可用；且对 B 站/YouTube 视频中高频出现的中文 PPT 课件、代码截图、字幕花字缺乏 OCR 理解能力。
   * **局部截图检索劣势**：传统 ViT 的全局池化（MAP Head）存在“主体背景统治效应”，当用户截取画面角落的小图标或半张表情包搜索时，余弦相似度显著劣于具备非对称指令（Instruction-Aware）能力的 VLM 表征模型（`I-VG` `53~59` vs `94~95`）。
2. **为什么不把 `google/embeddinggemma-2`（0.44B）作为主力方案？**
   * 虽然 `embeddinggemma-2` 支持卸载音频塔将参数压缩至 440M 并提供 ONNX/GGUF 权重，但在 UpSeek 最关键的**教程视频检索（`YouCook2` `17.08` vs `WeMM-2B` `46.43`）**、**复杂文档问答检索（`ViDoRe_docvqa` `36.60` vs `60.22`）**及**局部框定位（`MSCOCO` `63.20` vs `88.60`）**上存在 20~30 分的性能代价。
   * **工程性价比账**：若部署环境有 GPU，直接跑 2B 开源 SOTA（`WeMM-Embedding-2B` / `Ovis-VL-Embedding-2B`）；若开发机无独立显卡（纯 CPU），与其让本地 CPU 满载去跑一个掉点近 19 分的 0.44B 模型，不如直接调用**云端在线 API（百炼 `qwen3-vl-embedding` 或火山引擎 `seed1.6-embedding`）**——本地 CPU 零开销，且直接获得 75+ 分的一线精度。因此 `embeddinggemma-2` 仅保留在调研文档中作为极端离线无网 CPU 环境的理论参照。
3. **2B 开源双雄对比（腾讯微信 `WeMM-Embedding-2B` vs 阿里 ATH-MaaS `Ovis-VL-Embedding-2B`）——为何最终锁定 `WeMM-Embedding-2B`？**
   * 两者均基于 `Qwen3.5-2B` 底座（MMEB-V2 总分 `77.94` vs `77.46`），但 **`tencent/WeMM-Embedding-2B` 在工程与核心指标上全面胜出**：
     1. **原生 MRL 弹性维度截断**：`WeMM-Embedding-2B` 原生支持 `64 / 128 / 256 / 512 / 1024 / 2048` 维直接切片并归一化，**256 维即可保留 98.7% 的性能**（向量内存与计算开销直降 87.5%）；而 `Ovis-VL-Embedding-2B` 仓库仅支持固定 2048 维输出，不支持原生 MRL 切片。
     2. **视频检索 (`V-RET`) 与以文搜图 (`I-RET`) 显著领先**：`WeMM-2B` 在视频总分（`70.82` vs `67.12`）、文本搜视频片段（`63.41` vs `56.87`，其中 `YouCook2` 教程视频 `46.43` vs `35.45`）以及图像检索（`76.45` vs `71.72`）上优势明显；`Ovis-VL-2B` 仅在静态子图定位（`I-VG` `95.17` vs `94.03`）上微弱高出 1.14 分。
     3. **推理生态成熟度**：`WeMM-Embedding-2B` 原生内置 `sentence-transformers` 封装（支持 `encode_query` / `encode_document(truncate_dim=256)`）及官方 `vLLM (--runner pooling)`、`SGLang` 脚本，开箱即用。

#### 3.1.3 异构模型向量空间不兼容性、真实 Embedding API 协议、`visual_model` 失效标记与运行期切换机制 `[官方文档]` `[源码核实]`

1. **为什么不同 Embedding 模型（甚至同系列 `8B` 与 `2B`）的向量绝对不能混用？**
   * **正交旋转不确定性（Orthogonal Rotation Indeterminacy）**：对比学习（InfoNCE Loss）仅约束同一模型内部正负样本对之间的相对余弦夹角 $\cos(u, v) = u^\top v$。对于任意正交矩阵 $R \in O(D)$，旋转后的向量空间 $(Ru)^\top (Rv) = u^\top v$ 损失完全不变。
   * **同系不同尺寸同样不兼容**：经源码核实，哪怕同属 `Qwen3-VL-Embedding` 系列，**`Qwen3-VL-Embedding-8B`（36 层，原生 4096 维）**、**`Qwen3-VL-Embedding-2B`（28 层，原生 2048 维）** 与 **阿里云百炼 `qwen3-vl-embedding`（默认 2560 维）** 均为各自独立训练的模型；即使全部使用 MRL 截断至 `256` 维，其子空间基底方向也完全错位，跨模型计算余弦相似度等同于随机噪声。
2. **本地推理与在线 Serverless API 的统一接口封装（纠偏记录）**：
   * **① 本地 GPU 模型（`tencent/WeMM-Embedding-2B` 与 `Qwen/Qwen3-VL-Embedding-2B`）——底层模板已由模型仓库自带的 `SentenceTransformers / vLLM` 统一封装**：
     * **无需手拼底层 Chat Template**：虽然两模型底层池化细节不同（`WeMM-2B` 池化末尾 `<embedding>` 位置，`Qwen3-VL-2B` 池化 `[EOS]` 位置且默认带系统指令 `"Represent the user's input."`），但两者的 HuggingFace/ModelScope 仓库均已原生内置 `modules.json` 与 `config_sentence_transformers.json` `[源码核实]`。
     * **完全统一的本地调用与服务化接口**：
       * 通过 **`SentenceTransformer(model_id, trust_remote_code=True)`** 加载后，两模型共用完全相同的调用签名：`model.encode(inputs, prompt=instruction, truncate_dim=256, normalize_embeddings=True)`（`inputs` 统一支持字符串、`{"image": ...}`、`{"text": ...}`，以及二者合并的 `{"image": ..., "text": ...}`：**图文项中 `image` 是画面内容、`text` 是查询文本或任务指令，二者共同编码为一个向量**，不是两个查询；定制 `instruction` 建议统一用英文编写。实际渲染示例：`<|im_start|>user\n<|vision_start|><|image_pad|><|vision_end|>Describe the visual content of this video frame.<|im_end|>`）；
       * 或通过 **`vllm serve <model_id> --runner pooling`**（或 `Xinference`）一键启动，对外统一暴露标准的 `POST /v1/embeddings` 接口（注：`WeMM-Embedding-2B` 目前无公有云按量付费 Serverless API，仅支持本地/自建 GPU 部署）。
   * **② 在线 Serverless 方案 A：硅基流动 `Qwen/Qwen3-VL-Embedding-8B`**：
     * 硅基流动已上线满血 `Qwen/Qwen3-VL-Embedding-8B`（MMEB-V2 总分 `77.82`），同样兼容 `POST https://api.siliconflow.cn/v1/embeddings`，支持传入 `input: [{"text": "..."}, {"image": "data:image/webp;base64,..."}]`、`dimensions: 256` 及 `encoding_format: "base64"` `[官方文档]`。
   * **③ 在线 Serverless 方案 B：阿里云百炼 `qwen3-vl-embedding`（三大私有协议限制）**：
     1. **不支持 OpenAI 兼容端点**：必须调用百炼原生 REST 接口 `POST https://dashscope.aliyuncs.com/api/v1/services/embeddings/multimodal-embedding/multimodal-embedding` `[官方文档]`；
     2. **单次 Batch 图片上限为 `10` 张**：`input.contents` 元素总数 $\le 20$ 且**单次图片数量最多 `10` 张**（若传 32 张会直接报 `400 InvalidParameter`）；
     3. **`enable_fusion` 独立/融合模式切换**：入库批量编码关键帧时必须传 `"enable_fusion": false`（每张图返回独立向量）；而在查询端做“裁剪子图 + Task Prompt”联合检索时，必须传 **`"enable_fusion": true`** 将指令与裁剪图融合编码为 1 个查询向量。
3. **模型选型与运行期切换：`sys_config` 驱动 + `visual_model` 空间落戳机制**：
   * **约束是"空间一致性"，不是"禁止运行时切换"**：字幕底稿（`upseek-perm` 中 `cc_ver`/`asr_ver` 所指对象）永久保存在 S3 中，升级 `norm_version` 时可按对象键低成本自动重建 Bleve；视觉向量重建则须全量重跑抽帧编码，代价高——但**换模型本身不等于必须重建**：向量空间不兼容只意味着"新模型编码的 query 打不到旧空间的向量"，约束落在查询路径而非数据。切换改变的是**查询覆盖集**，旧空间向量原地保留、数据无损。真正被否决的是"同一 Collection 无守卫混存 / 空间标签失真"（见 6.2），运行期经配置受控切换是合法操作——写走哪个空间、查哪个空间，是配置决定的路由事实。
   * **`sys_config` 键 `ai.visual.config` 承载 provider 全集（热生效，替代 `config.yaml` 静态绑定）**：
     ```jsonc
     {"active_model": "wemm_2b_2048d",
      "models": {"wemm_2b_2048d":      {"driver": "local_python", "endpoint": "http://gpu:8001", "dim": 2048, "batch_size": 32},
                 "qwen3vl_8b_2048d":   {"driver": "openai_compat", "endpoint": "https://api.siliconflow.cn/v1", "dim": 2048, "batch_size": 10, "credential": "sk-..."},
                 "siglip_so400m_768d":{"driver": "local_python", "endpoint": "http://gpu:8002", "dim": 768, "batch_size": 16}}}
     ```
     * **`models` map 的 key = 产出方标识**：对视觉 provider 即向量空间标识（= Qdrant Collection `visual_frames_{key}` 后缀、`video_item.visual_model` 落戳值；JSON key 天然唯一，一空间一条目）；条目内联 `driver`（`local_python | openai_compat | bailian` 协议分发）、`endpoint`、`dim`、`batch_size`、可选 `credential`（凭据随行，不入 `sys_config` 独立键）；LLM/ASR 的 key 语义相同（产出方标识），只是文本产物不绑空间、不参与兼容性判定；
     * **写走 `active_model`**：`VISUAL` 工单认领时读配置、把 `active_model` 及其条目**快照进 `payload_json`**（防止任务中途切活跃导致批间混入不同空间），产出向量 `Upsert` 到该空间 Collection 并以 key 落戳 `visual_model`；
     * **查同 `active_model`**：检索只用当前激活条目编码 query、只查其空间 Collection——`models` 里其余条目只是"可翻回"的登记位，**不做多空间扇出**；
     * **失效语义（读时派生，零全表更新）**：`visual_ver > 0 && visual_model != active_model` 时对外派生 **`OUTDATED`**（`active_model` 翻回即恢复；条目从 `models` 删除 = 该空间失去编码器，等效派生 OUTDATED）。条目删除只摘编码器，Qdrant collection 数据留孤儿、手工清理，加回条目即恢复；
     * **写一致性守卫**：管理面写 `ai.visual.config` 时强制校验 `active_model ∈ models.keys()`（同文档单写天然原子，无半切态），并逐条目探活端点比对自报模型/维度与声明参数，不符即拒；
     * **`EmbeddingProvider` 退化为协议驱动接口**：按条目 `driver` 分发请求组装与 Prompt 模板，`ModelSpaceID()/Dimensions()/MaxBatchSize()` 的返回值由条目字段供给，接口不再绑定编译期选型。
   * **字幕失效（启动自动自愈，机制不变）**：仅对字幕输入已有定论的条目重建，触发条件二选一——① `norm_version != CurrentNormVersion`（规则/参数变更）；② **`INDEX` 槽位当前行不是 `DONE`（`FAILED` / `CANCELLED` / 无行）且媒体包与 ASR 均已收尾（`MEDIA`、`ASR` 槽位当前行均为 `DONE`；`cc_ver` 停在 `NULL` 表示从未尝试拉取，同样算“已定论”）**（索引落后于对象，含 §1.5 翻牌窗口内进程崩溃的残留）。命中即重跑 `INDEX`（追加单节点新派发行，各输入类型都有定论即 `PENDING`），按 `cc_ver`/`asr_ver` 派生对象键从 `upseek-perm` 读取统一重建两轨；`INDEX` 仍 `WAITING/PENDING/RUNNING` 的新条目继续原流水线，不在启动时抢先发布 CC。索引目录缺失（含 bump 后新建的空目录）时，从上述已完成条目全量重建，不依赖版本差异筛选；重建窗口内未重建条目的字幕轨不出现在检索结果中，语义与目录生命周期见 §7.2。

#### 3.1.4 为什么不需要额外部署独立 OCR 模型（如 PaddleOCR）？
在设计视觉检索链路时，我们**明确不引入独立的 OCR 文字识别管线**，原因有三：
1. **新一代 VLM 表征模型已原生具备极强的画面文字阅读能力**：`WeMM-Embedding-2B`（基于 `Qwen3.5-2B`）在 MMEB-V2 视觉文档检索（`VisDoc`）上得分高达 **`80.75`**，其中针对幻灯片课件的 `VisRAG_SlideVQA` 高达 **`96.41`**、图表 `ChartQA` 高达 **`88.02`**。模型在编码视频帧时，已直接将画面内的中文 PPT 标题、代码结构、图表文字编码进了视觉向量中，无需外部 OCR 即可直接“以文搜课件/代码画面”。
2. **避免视频帧全量 OCR 带来的严重噪声污染**：视频画面中充斥着平台水印、“一键三连”贴纸、游戏 HUD 血条数字、IDE 菜单栏以及与音频字幕完全重复的底部硬字幕。若对每张抽帧跑独立 OCR 并塞入全文倒排索引，会严重污染台词索引的信噪比。
3. **降低系统复杂度与算力开销**：省去 `PaddleOCR`（文本检测 + 方向分类 + 文本识别）在数百张视频帧上的额外推理耗时与维护成本。*(注：若未来二期确需针对“UP主未口播的纯画面生僻长报错码”做精确字符匹配，也仅需在画面聚簇完成后，对每个簇挑 1 张代表帧按需触发轻量 OCR，绝不对原始抽帧全量跑 OCR。)*

---

### 3.2 语音转写与说话人分离（ASR + Diarization）模型对比 `[官方文档]` `[榜单实测]`

针对归档视频的语音精转写与多说话人声纹分离需求，对比复旦 OpenMOSS 端到端大模型 `MOSS-Transcribe-Diarize` 与阿里通义非自回归级联管线 `FunASR`：

| 评估维度 | `OpenMOSS/MOSS-Transcribe-Diarize (0.9B)` | `FunASR (SenseVoice-Small / Paraformer-zh + FSMN-VAD + CAM++)` |
| :--- | :--- | :--- |
| **开发团队** | 复旦大学 OpenMOSS 实验室 & 模思智能（Apache-2.0） | 阿里巴巴通义实验室语音团队（Apache-2.0） |
| **架构范式** | **端到端单次生成**（`Whisper-Medium` 编码器 + `4x Merge` + `Qwen3-0.6B` 自回归解码，128K 上下文）`[官方文档]` | **非自回归级联管线**（`FSMN-VAD` 语音端点检测 + `Paraformer/SenseVoice` 非自回归识别 + `CAM++` 声纹聚类）`[官方文档]` |
| **输出格式** | 原生生成 `[start][S01]文本[end]`，官方报告支持最长 90 分钟音频 ⚠️*（issue 区多方实测存在约 16,384 输出 token 的静默早停，可靠上限约 40 分钟且返回 200 无报错——需输出时间戳覆盖率断言，详见 `EXPERIMENTS_ASR.md` §五）* | 直接返回结构化 `sentence_info: [{start, end, spk, text}]`（毫秒级时间戳） |
| **多说话人准确率** | 报告评测 AISHELL-4 `cpCER` `15.83%`、播客 `cpCER` `7.37%`，结合语义上下文与音色，跨长时段说话人一致性极强 `[官方文档]` | 中文单人 CER `7.81%~9.89%` `[官方文档]`，声纹聚类在常规访谈中稳定，但对 `<1s` 极短插话偶有归属漂移 |
| **语种覆盖** | **50+ 语种**（INTERSPEECH 2026 MLC-SLM 挑战赛 14 语第一）`[官方文档]` | SenseVoice-Small 5 语（中粤英日韩）；`paraformer-zh` **仅中文** |
| **热词支持（Hotwords）** | **原生支持**：在 Prompt 末尾追加 `热词提示：热词1, 热词2` | `SenseVoice` **不支持**；`SeACo-Paraformer`（即 `paraformer-zh` 别名）支持 `hotword='热词1 热词2'` |
| **本机实测结论（RTX 5080，`EXPERIMENTS_ASR.md` §5.12）** | **590s 硬切 4 片+四级接缝合并全绿**；优化后 ~23× 实时（高密度段） | SenseVoice `vlog_doc` 36s/16.4×、字差 vs MOSS 18.2%（互搏非胜负）、**日语假名注入**新故障；Paraformer-zh 28s/21×、字差 19.4% **+ VAD 边界削字劣化 + 30 条标点垃圾段**、仅中文 |
| **GPU 推理速度（参考值）** | H100 + SGLang/vLLM 报告 RTF 约 `0.02 ~ 0.06`（约 16x~50x 实时速度）`[官方文档]` `[待本机验证]` | GPU（A100）上 `SenseVoice-Small` 报告 RTF `0.0059`（约 169x 实时速度）`[官方文档]` |
| **纯 CPU 推理速度（参考值）** | **较慢（受限于自回归逐 Token 生成）**：在 20 核 CPU（8 线程）上，PyTorch 参考实现 RTF 为 `1.23`，C++17 `ggml` 移植版 `moss-transcribe.cpp` 实测 RTF 为 `0.55 ~ 0.78`（即 10 分钟音频约需 6~8 分钟），且耗时随音频长度非线性增长 `[社区资料]` `[待本机验证]` | **极快（纯 CPU 友好）**：FunASR 基准测试中 8 线程 CPU 上 `SenseVoice-Small` 约 17.2x 实时速度、`Paraformer` 约 10x~21x 实时速度 `[官方文档]` `[待本机验证]` |
| **工程集成方案** | 1. **禁止外挂外部 VAD 预先切碎音频**（会破坏跨片段的 `[S01]` 全局说话人一致性）`[官方文档]`；<br>2. 长视频需将 `max_new_tokens` 设为 `32768~65536` 防截断；<br>3. 需启用 `sdpa` 或 `flash_attention_2`。 | **统一无状态推理封装**：`FunASR (>=1.4.12)` 已内置 `MOSS-Transcribe-Diarize` Adapter，Python 推理服务在启动时按配置加载选定模型（有 GPU 环境配 `MOSS` 或 `SenseVoice/Paraformer + CAM++`），对外暴露统一的转写接口。 |

**选型结论（v0.10 实测后拍板）**：**MOSS-Transcribe-Diarize 为主力引擎**——50+ 语种（vs paraformer 仅中文）、字准三家无可证优劣、崩溃模式护栏已建成且全绿、接缝合并成本已沉没；FunASR 级联（SenseVoice/Paraformer）降级为**已实测存档的备选引擎**（适用 CPU-only 部署、情绪/事件标签入索引等场景，复跑脚本 `test_sensevoice.py`），完整对照与选型理由见 `EXPERIMENTS_ASR.md` §5.12.2。

---

### 3.3 Python 纯无状态推理服务与容器化分工（`uv` + `Docker Compose`）

为了兼顾本地开发调试效率与职责解耦，系统采用 **“Go 独占业务编排与中间件访问 + Python 仅作 100% 纯粹的无状态模型推理服务（Stateless Inference Server）”** 的架构：
1. **状态、存储与消息队列中间件（`MySQL 8.4` + `Redis` + `Qdrant` + `SeaweedFS` + `RocketMQ 5.x`）**：统一编写在根目录 `docker-compose.yml` 中，**仅由 Go 核心后端连接与读写**。其中：
   * **SeaweedFS**（Apache-2.0，基于 Facebook Haystack 论文的海量小文件合并存储架构）以 `weed server -dir=/data -filer -s3` 单进程部署，对外只暴露 **S3 Gateway（`:8333`）**，Go 经 `aws-sdk-go-v2` 访问：分两个 Bucket——`upseek-perm` 永久保存封面/头像与**全部音视频流**（`covers/`、`avatars/`、`media/{id}/{audio,video}.m4s`，无过期规则、配 `AbortIncompleteMultipartUpload` 回收烂尾上传）与 `upseek-tmp` 各解析阶段可再生中间产物（30~80 张去重关键帧 `.webp`、抽帧清单、Batch 向量分片，Lifecycle `Expiration=3d` + `AbortIncompleteMultipartUpload`，有效期内保留复用，到期自动清理）。Lifecycle 规则由配套的 `weed admin`（调度）+ `weed worker`（执行）运维组件落地；
   * **RocketMQ 5.x**（采用 `namesrv` + `mqbroker --enable-proxy` Local 同进程模式部署）由 **Go 端独占生产与消费**：负责异步入库与总结任务削峰、`SimpleConsumer` 算力背压与按 Batch 动态续期、以及原生定时延迟重试。
2. **Python 纯模型推理服务（FastAPI，零业务与中间件耦合）**：
   * **职责纯粹性**：Python 进程**不连接 RocketMQ、不连接 MySQL、不连接 Redis 或 Qdrant**，仅对外提供无状态的 **多模态 Embedding 接口** 与 **ASR 语音转写接口**（使 Go 调用本地 Python 推理服务与调用云端在线 API 完全同构）。
   * **本地开发期直接使用 `uv`**：使用 `pyproject.toml` + `uv.lock` 管理 Python 3.12 虚拟环境（`uv sync`、`uv run python -m upseek_inference.serve asr --port 8101`），直接复用宿主机显卡与 `~/.cache/huggingface` 权重缓存。
   * **生产/演示交付期（未实现）**：计划在 Python 子目录提供基于官方 `ghcr.io/astral-sh/uv` 镜像的多阶段 `Dockerfile` 与 compose profile 一键拉起；当前仓库中两者都不存在，开发与验证一律在宿主机上 `uv run`。

---

### 3.4 Golang 核心后端第三方库现状深度调研与选型 `[官方文档]` `[源码核实]`

围绕本项目 10 个核心前后端模块，我们对当前（2025/2026）Go 生态主流第三方库的维护活跃度、底层源码实现与工程边界进行了逐一核查：

| 模块职责 | 最终选定库 / 方案 | 被淘汰的同领域的备选库 | 选型依据与源码级避坑要点 |
| :--- | :--- | :--- | :--- |
| **1. 内嵌字幕全文检索**<br>*(对应 4.3 节 1/2/3-gram 位置索引)* | **`github.com/blevesearch/bleve/v2`**<br>*(最新 `v2.6.1`，Apache-2.0，默认 `scorch` 引擎 + `zapx` 段格式)* | • `blugelabs/bluge`（原作者分支项目，近两年提交停滞）<br>• `go-sqlite3` FTS5 `trigram`（不支持 1~2 字符检索，且无法暴露底层位置流算极大公共片段） | 1. **活跃度**：Bleve v2 由 Couchbase 团队及社区持续维护（LFX 健康度 84/100）`[官方文档]`。<br>2. **⚠️ 源码级避坑（极重要）**：查证 `bleve/v2/analysis/token/ngram/ngram.go` 源码发现，其内置 `NgramFilter` 切出的所有子 n-gram 均复用了父 Token 的同一个 `Position = 1` `[源码核实]`，会导致 `PhraseQuery` 位置连续判定失效！**必须自定义一个 20 行的 `RuneNGramTokenizer`（实现 `analysis.Tokenizer` 接口），按 `[]rune` 下标输出 `Position = i + 1`**。<br>3. **底层位置流读取**：通过 `index.Advanced()` 获取 `index.IndexReader` $\rightarrow$ 调用 `TermFieldReader(ctx, term, field, false, false, true)`，即可直接读取 `reader.Count()`（文档频率 DF）并通过 `Next(preAlloced)` 遍历 `TermFieldDoc.Vectors` 中的 `Pos / Start / End` `[源码核实]`，功能与 Java Lucene `PostingsEnum` 完全等价。 |
| **2. 字符归一化与繁转简**<br>*(对应 4.3.2 节)* | **`golang.org/x/text/unicode/norm`**<br>+ `//go:embed` 内嵌 OpenCC **`TSCharacters.txt` 单字表（取首候选，`map[rune]rune`）** | • `liuzl/gocc` / `longbridge/opencc` 默认 `t2s`（含 `TSPhrases.txt` 词组表）<br>• 单字等价类并查集坍缩 | **⚠️ 源码与词表实测核查（三难取舍）**：<br>1. **纯单字首候选**：实测 `發/髮→发`、`後→后`、`乾/幹→干`、`復/複→复`、`裏/裡→里`、`臺/檯/颱→台`、`係/繫→系`、`鐘/鍾→钟`、`匯/彙→汇`、`麵→面` 的首候选已收敛到同一简体字 `[源码核实]`，该转换本身保持逐字上下文无关。完整归一化还包含 NFKC 与排版规则，召回保证以 4.3 的归一化序列为准，不承诺任意原始码点切片都保留子串关系。<br>2. **为何否决“单字等价类坍缩”**：`TSCharacters.txt` 中有 71 个多候选字（含 `畫→画 划`、`像→像 象`、`鍊→炼 链`、`哩→哩 里`）`[源码核实]`，坍缩会导致简体高频字 `画=划`、`像=象`、`链=炼`、`哩=里` 合并而产生误命中。<br>3. **为何否决 `TSPhrases.txt` 词组表**：词组匹配依赖上下文边界，截断词组（如从 `今天反覆測試` 截取 `覆測`，或从 `康乾盛世` 截取 `乾盛`）会使入库与查询转换不一致，影响常见截断查询。<br>4. **边界处理**：`反覆/反复`、`計畫/计划`、`沈沒/沉没` 等用词差异自然由连续子串部分匹配承接（如 `反复测试` 命中 `反`+`测试`，覆盖 3/4），不增加词组规则。 |
| **3. 向量数据库与 Go 客户端**<br>*(Qdrant `v1.20.0`)* | **`Qdrant`** (`Rust` 单二进制容器)<br>+ 官方 Go SDK **`github.com/qdrant/go-client`** (`v1.20.0`，Apache-2.0) | • **`Milvus` (`v2.6.14`)**：标准 Compose 需 `standalone + etcd + minio` 3 容器，必须 `LoadCollection` 驻留内存，且旧 `milvus-sdk-go/v2` 已废弃迁入主仓库 `milvus/client/v2`<br>• **`Weaviate` (`v1.37+`)**：Go SDK `v5.7.3` 仍以 GraphQL 为主（gRPC 搜索仅标为 Experimental）<br>• **`pgvector` (`0.8`)**：需额外部署 PostgreSQL，与现有 MySQL 8.4 双栈割裂<br>• **`Chroma`**：不支持嵌套数组 Metadata 且缺官方 gRPC Go SDK | 1. **轻量零依赖**：Rust 单容器空载内存仅 `~80MB`、空载 CPU `0%`，支持 `mmap` 按需读盘与 `v1.18/v1.19` 的 Scalar/Binary/TurboQuant 4-bit 量化 `[官方文档]`。<br>2. **Filterable HNSW**：将 Payload 倒排索引直接织入 HNSW 图遍历过程，按 `creator_id / platform / pub_ts` 过滤时不掉召回率。<br>3. **原生嵌套 JSON Payload**：直接存储多时间段数组 `intervals: [{start_sec, end_sec}]`，由 Go 端通过官方 Protobuf gRPC SDK 独占读写。 |
| **4. 对象存储客户端**<br>*(SeaweedFS S3 Gateway)* | **`aws-sdk-go-v2`** 走 S3 网关（`seaweedfs:8333`，Filer+S3 由 `weed server -filer -s3` 单进程提供） | • 标准库 `net/http` 直连 Volume/Master 裸 API（`?cm=true` `ChunkManifest` 与 `/dir/assign?count=N` 均为 SeaweedFS 私有协议，无标准化价值且需自造清单簿记） | 1. **标准化**：S3 是唯一被广泛实现的私有对象存储协议——任意 `aws-sdk` / `mc` / `rclone` 可直接读写与排障；Python 推理端取媒体用 **Presigned GET URL**，与调用云端对象存储完全同构。<br>2. **断点续传协议原生内置**：`CreateMultipartUpload → UploadPart(partNumber) → ListParts → CompleteMultipartUpload`——**分片进度由服务端权威记账**，本地 `MEDIA` 工单 `payload_json` 只留 `upload_id` 句柄与文件身份（`total_size`/`file_sha256`），已完成 part 一律以 `ListParts` 恢复、不落本地簿记；烂尾上传由 `AbortIncompleteMultipartUpload` Lifecycle 规则回收（对比：裸 API 的 `?cm=true` 要自己维护 ChunkManifest JSON）。<br>3. **TTL 声明化**：`?ttl=3d` 逐请求传参改为 Bucket 级 `LifecycleConfiguration`（`upseek-tmp` 配 `Expiration=3d` + `AbortIncompleteMultipartUpload`；`upseek-perm` 封面/头像/媒体仅配 `AbortIncompleteMultipartUpload`）。<br>4. **代价接受**：放弃裸 API 的 `/dir/assign` 批量预分配与 fid 直寻址（对象一律 `bucket+key` 寻址，`PutObject` 单次调用成本同等可忽略）。 |
| **5. 关系型数据库访问**<br>*(MySQL 8.4)* | **`gorm.io/gorm`** (`v1.31.2`，可选配 `gorm.io/gen` `v0.3.29`) | • `entgo.io/ent`（图模型代码生成过重）<br>• `sqlc`（处理动态可选搜索过滤条件较繁琐） | 全库共 5 张表（`sys_user`、`creator`、`video_item`、`video_task`、`sys_config`——资产/工单分离：字幕大 JSON 已迁 S3 对象，`video_content` 副表取消；工单行=派发记录常驻（建档一次建全 5 行（自动总结开启时 6 行；URL 与上传同构，CC 随媒体包产出），重跑追加新行，完成置 `DONE` 不删）；`sys_config` 承载运行期 AI provider、平台凭据与限流旋钮）。`GORM` 支持 `AutoMigrate` 与动态条件拼接。 |
| **6. 消息队列与任务编排**<br>*(Go 独占生产与消费)* | **`RocketMQ 5.x`** (`Apache-2.0`)<br>• Go: `github.com/apache/rocketmq-clients/golang/v5` (`v5.1.4`)<br>*(Python 仅作纯 HTTP/gRPC 推理服务，无需接入 MQ)* | • `apache/rocketmq-client-go/v2`（旧 4.x Remoting 协议）<br>• `Kafka`（分区模型不适合作分钟级单条任务流控与任意精度定时延迟重试） | **✅ 已定案（Go 单端闭环编排）**：<br>1. **Go 独占消费与编排**：由 Go 统一拉取 RocketMQ 异步解析任务、按 Batch 调无状态推理接口并直接操作 MySQL/Bleve/Qdrant，省去跨语言 MQ 回执队列。<br>2. **原生任意精度定时/延迟消息**：遇源站 `-352` 或模型 API `429` 限流时一行代码设 `DeliveryTimestamp` 指数退避重试。<br>3. **`SimpleConsumer` 背压与按 Batch 续期**：Go 的视觉/ASR 消费者使用 `Receive(1, invisibleDuration)` 控制对推理端的并发度，每算完一个 Batch 调 `ChangeInvisibleDuration` 动态续期。<br>4. **版本与容器轻量化**：Go 锁定修复了 `Sign` 空指针的 `v5.1.4`；Docker 启用 `sh mqbroker --enable-proxy`（Local 同进程模式）`[官方文档]`。 |
| **7. 进程内 L1 缓存与并发原语** | • L1 缓存：**`github.com/maypok86/otter`**（或 `hashicorp/golang-lru/v2/expirable`）<br>• 并发：**`golang.org/x/sync/errgroup`** + **`singleflight`** + **`x/time/rate`** | **`github.com/dgraph-io/ristretto/v2`** | 实测基准表明 `ristretto` 在混合读写争用下因缓冲通道丢弃写入（drop writes），在小容量缓存（$< 10,000$ 条）上命中率显著退化；`otter`（无锁/低争用 `W-TinyLFU`）或带 TTL 的 `golang-lru/v2/expirable` 在吞吐与命中率上更稳定。并发编排与请求合并直接使用 Go 官方 `x/sync` 原语；`x/time/rate` 用于 `Extractor` 平台级与 LLM/Embedding API 客户端的出口限速（见 1.4）。 |
| **8. Web 框架与 LLM 总结 SDK** | • Web + SSE：**`github.com/gin-gonic/gin`**<br>• LLM SDK：**`github.com/openai/openai-go/v3`** (`v3.79.0`) | `gofiber/fiber`（底层基于 `fasthttp`，不兼容标准库 `net/http` 接口与上下文） | `Gin` 兼容标准 `net/http`，写 SSE 实时进度流极简；`openai-go/v3` 原生兼容 Go 1.27，支持自定义 `BaseURL`（无缝切换通义千问 / DeepSeek API）与 `ResponseFormatJSONSchema` 结构化输出。 |
| **9. 轻量前端技术栈**<br>*(`frontend/` 目录)* | **`Vue 3 + TypeScript + Vite + Tailwind CSS`**<br>*(零重型外设库：手写原生 `<canvas>` 矩形框选裁剪 + 原生 `EventSource` SSE)* | • `Next.js / Nuxt`（SSR 对独立 Go 后端纯属冗余）<br>• `vue-cropper`（已停更 2 年） / `react-easy-crop`（仅限固定视口头像裁剪）<br>• `@microsoft/fetch-event-source`（已冻结停更） | 前端仅承担归档浏览、上传与检索交互，不引入容易过时且增加包体积的第三方裁剪/SSE 封装库，直接用几十行原生 `<canvas>` 鼠标框选切 `Blob` 与浏览器原生 `EventSource` 实现。 |
| **10. 视频流解码与像素预筛**<br>*(Go `EXTRACT_FRAMES`)* | **轻量 Cgo 绑定 `libavformat + libavcodec + libavutil`**<br>+ **`unsafe.Slice` 零拷贝原位访问 `AVFrame->data[0]`** | • `os/exec` 调 `ffmpeg` 子进程（每次 `fork/exec` + 全帧强制 `YUV->RGB` 转换 + 内核管道二次拷贝）<br>• `asticode/go-astiav`（`v0.43.0` 强绑死 FFmpeg `n8.0`，且其 `FrameData.ToImage()` 内部调用 `av_image_copy_to_buffer` 强制深拷贝 `[源码核实]`） | H.264/H.265/AV1 解码出的原生 `AVFrame` 为 `YUV420P` 平面格式，其中 `frame->data[0]` **本身就是现成的全分辨率 8-bit 灰度亮度平面（Luma $Y$）**。Go 用 `unsafe.Slice` 直接原位映射 `data[0]` 计算黑屏方差、64-bit `dHash`（`math/bits.OnesCount64`）与 `32×32` 缩略图 `SSIM`：**对 70%~85% 被过滤的静止废帧实现 0 字节拷贝、0 次 `YUV->RGB` 转换与 0 Go 堆内存分配**；仅对留下的 15%~30% 有效帧在 `av_frame_unref` 前原位包装为 `image.YCbCr` 编码上传。 |

---

## 4. 核心算法与检索流水线设计

### 4.1 视觉流：“Go Cgo `libavcodec` 零拷贝像素预筛 + 向量空间 Medoid 代表帧聚簇”二级压缩

1. **第一级（Go 进程内 `libavcodec` 零拷贝解码、手动上传音轨剥离与 $Y$ 平面像素级预去重）**：
   * **进程内解码与手动上传音轨免重编码剥离（Stream Copy）**：
     * 平台自动抓取（`URL_FETCH`）拿到的天然是分离好的 `media/{id}/audio.m4s` 与 360p `media/{id}/video.m4s`（`EXTRACT_FRAMES` 与 `TRANSCRIBE_AUDIO` 可立即并行启动）；
     * 若为用户手动分片上传的音画合成文件（`.mp4 / .mkv`，初始仅有 `video.m4s`），`EXTRACT_FRAMES` 在解复用循环中将音频包免重编码剥离为独立 `audio.m4s`（入 `upseek-perm` 永久媒体前缀，作对称媒体件）；`TRANSCRIBE_AUDIO` 不等它——`MEDIA` 收尾即提拔，由 Go 从 `video.m4s` 即时解复用音轨落 `upseek-tmp` 供 `audio_url`（见 §4.5.1）。无音轨也进入统一字幕处理，只将 ASR 输入视为空，不要求生成音频文件。
     * 对视频流（`AVMEDIA_TYPE_VIDEO`）配置 `codecCtx->skip_frame = AVDISCARD_NONREF` 跳过非参考 B 帧，解码出原生 `YUV420P` 的 `C.AVFrame`。
   * **原位 $Y$ 平面像素级预筛（砍掉 70%~85% 静止冗余帧，0 字节拷贝、0 次 `YUV->RGB` 转换）**：
     * 在每次调用 `av_frame_unref(frame)` 之前，使用 `unsafe.Slice((*byte)(unsafe.Pointer(frame.data[0])), yStride*h)` 直接原位映射 `YUV420P` 的 **Luma $Y$（灰度亮度）平面**，依次执行三道微秒级 CPU 过滤：
       1. **废帧剔除**：计算 $Y$ 平面采样点亮度标准差，直接丢弃片头片尾纯黑屏、纯白转场帧；
       2. **连续静帧折叠（`64-bit dHash` + `32×32` 亮度块 `SSIM/L1` 差分）**：用 `math/bits.OnesCount64(prevHash ^ currHash)` 计算相邻帧汉明距离；若画面未发生实质变化（如同一页静止 PPT 停留 40 秒），直接将上一张保留帧的结束时间 `end_sec` 向后顺延，当前 `AVFrame` 直接 `unref` 释放（**全程 0 次 Go 堆分配、不转 RGB、不编码图片、不上传 S3**）；
       3. **跨镜头完全重复画面预折**：若当前帧与本视频已保留帧的 `dHash` 完全一致且 `32×32` 亮度块误差低于阈值，直接合并时间段。
     * **有效关键帧零转换编码**：仅对通过预筛的 15%~30% 有效关键帧（一部 30 分钟视频通常仅剩 **30 ~ 80 张**），将 `frame->data[0..2]` 原位包装为 Go 标准库 `image.YCbCr` 结构体直接编码为 `.jpg / .webp`（总共仅 `~1MB`），逐个 `PutObject` 写入 `upseek-tmp`（抽帧产物在 Lifecycle `3d` 有效期内保留供重跑复用，到期自动清理）。
   * **单帧时间跨度（避免单帧簇退化为 0 秒单点）**：第 $i$ 张候选帧代表的时间区间定义为 **$[t_i, \min(t_{i+1}, t_i + \Delta_{\max}))$**（其中 $\Delta_{\max}$ 为最大保底抽帧间隔，如 $5\text{s}$），连续静帧折叠时直接将该区间并入前序保留帧，确保哪怕某个簇仅含 1 张关键帧，也具备非零的有效持续时间段。
2. **第二级（Go 调 `EmbeddingProvider` 批量编码 + Go 内存高阈值 Medoid 代表帧聚簇）**：
   * 对第一级预筛留下的 $n$ 张有效关键帧（静态录屏 30–80；实拍/直播可达 $10^4$），由 Go 按 `active_model` 条目 `batch_size`（本地 GPU 为 `32` 张/批，百炼 API 为 `10` 张/批）调用 `EmbeddingProvider` 计算视觉向量 $\{v_0, v_1, \dots, v_{n-1}\}$（统一按选定 MRL 维度截断并做 L2 归一化，使 $\|v_i\|_2 = 1$）。编码前按**长边上限 640** 等比缩放（只缩不放）；像素级折叠判据为 64×64 灰度、MAD ≤ 3.0、MAX_GAP = 10s。
   * 在 Go 进程内使用**高余弦相似度阈值的近重复聚簇**（余弦相似度阈值 **$\tau = 0.96$**，专门合并“像素略微晃动但语义相同的重复机位或局部小动画 PPT”，避免固定 $K$ 的 K-Means 强行合并不同镜头）：由于第一级已将帧数压缩至数十张，Go 内存中计算 $n \times n$ 余弦点积矩阵仅需不到 `0.1ms`（若遇数小时超长录像导致保留帧 $n > 2000$，则自动切换为增量在线阈值聚簇）。
   * **Medoid（中心代表帧）提取（摒弃算术均值质心 Mean Centroid）**：对每个簇 $C_k$，**不计算算术平均向量**（避免多帧平均造成局部小图表/文字特征被平滑稀释、以及产生现实中不存在的合成向量），而是直接选取**与簇内所有帧平均余弦相似度最高的那一张真实帧 $i^*$（即 Medoid）**：
     $$i^* = \arg\max_{i \in C_k} \sum_{j \in C_k} (v_i \cdot v_j), \qquad \mu_k = v_{i^*}, \qquad \text{rep\_sec}_k = t_{i^*}$$
     由于 $v_{i^*}$ 本身就是单张清晰真实画面的单位归一化向量（$\|v_{i^*}\|_2 = 1$），**既 100% 保留了单帧细粒度局部特征（对局部截图框选检索 `I-VG` 至关重要），又天然处于单位球面上无需二次归一化，还能自动避开镜头切换边缘带动态模糊的过渡帧**。
   * **多时间区间合并**：将该簇内所有帧的时间跨度 $[t_{i, \text{start}}, t_{i, \text{end}})$ 按相邻或间隔 $\le 1\text{s}$ 合并为连续时间段数组（允许一个代表帧挂载多个不连续的时间区间，自然压缩反复出现的机位或 PPT）：
     $$\text{intervals}_k = \big[[t_{\text{start}, 1}, t_{\text{end}, 1}], [t_{\text{start}, 2}, t_{\text{end}, 2}], \dots\big]$$
   * **写入向量库与自动回收**：经 `sys_config` `ai.visual.config` 的 `active_model` 条目调用 provider 编码（工单 `payload_json` 快照该条目，见 3.1.3），将 $(\text{video\_item\_id}, \mu_k, \text{intervals}_k)$ 写入 Qdrant 对应空间 Collection，点 payload 附 **`visual_ver` 代次**（取该次派发行 id）。换代固定四步：**① 按 `Filter(video_item_id ∧ visual_ver == 本代)` 清掉本代残留**（重试幂等）→ **② `Upsert` 新点**（随机 UUID，纯追加，不触碰旧代）→ **③ 投 `TASK_DONE`，编排消费者在 MySQL 事务内翻 `visual_ver = 该派发行 id` 并置 `VISUAL` 行 `DONE`** → **④ 按 `Filter(video_item_id ∧ visual_ver != 当前)` 删除旧代与失败代的点**（后台 GC，失败可重试）。翻牌之前旧代完整可检索、新代不可见；Qdrant 不提供跨点原子替换，这一中间态是设计接受的。`upseek-tmp` 中的暂存对象在 Lifecycle `3d` 有效期内保留供重跑复用，到期自动回收（详见 4.5）。

---

### 4.2 听觉流：CC 字幕与自建 ASR 双轨独立存储、单索引按 `track` 标记与互补导读

1. **为什么不论有无 CC 字幕，默认都跑自建 ASR 并独立存储？**
   * **平台 CC 字幕（`cc_ver` 所指对象）与自建 ASR（`asr_ver` 所指对象）性质不同、高度互补**：
     * **平台 CC 字幕**：若视频存在原生 CC 字幕，在 `FETCH_MEDIA` 阶段即可拉取并以 `content/{id}/cc.{ver}.json` 落 `upseek-perm`（人工校对的词汇准确，但**完全没有说话人声纹标签 `[S01] / [S02]`**，且部分视频的 CC 轨实为 BGM 歌词轨、后期吐槽注释或外语翻译轨）；
     * **自建 ASR（`FunASR / MOSS`）**：**有音频时不因存在 CC 而跳过 ASR**，使用 `creator.name + tags_json` 热词，产出匿名说话人代号与毫秒时间戳，独立落 `content/{id}/asr.{ver}.json` 并置 `asr_ver`；无音轨或无语音时**空轨不落盘**、`asr_ver` 置 `0`（重跑置空删旧对象）。随后在 `BUILD_INDEX` 中将两轨统一更新到 Bleve 并更新 `norm_version`，两份数据不互相覆盖。
2. **单 Bleve 索引内按 `track` 字段标记双轨独立文档（共享全库 IDF 基数，绝不跨轨缝合）**：
   * **单索引双轨独立文档**：ASR 与 CC 字幕对象写入同一个内嵌 Bleve 索引实例 `./data/bleve/subtitles_v{CurrentNormVersion}.bleve`，Document ID 分别为 `"{video_item_id}:asr"` 与 `"{video_item_id}:cc"`，并通过 `track` 字段（`"asr"` 或 `"cc"`）标记轨来源。
   * **为什么同库按 `track` 标记比拆成两个独立目录更合理？**
     1. **统一查询与统计口径**：一份索引即可检索全部字幕或按 `track` 过滤，无需查两份索引后再合并。IDF 统一按**非空字幕轨文档**统计：$N$ 是索引中的字幕文档总数，$\text{DF}$ 是含该片段的文档数，同一视频两轨都命中时计两个文档。增加 CC 不会让每个词的 DF 等比例增长，也不承诺权重与按视频统计完全相同；这是选定的文档级统计口径，不是拆分索引的理由；
     2. **杜绝跨轨张冠李戴**：`:cc` 与 `:asr` 依然是两个完全独立的 Bleve 文档；检索时支持按 `track = all`（不加 `track` 过滤）或 `track = asr | cc`（加 `track` 字段 `TermQuery` 过滤）查询，每条命中原样展示其真实轨来源（`[ASR · S01]` 或 `[CC]`），**绝不按时间戳重叠强行合并两轨或将 ASR 的说话人标签嫁接给 CC 文本**。
   * **空轨与按需 AI 总结**：无 ASR 时按空轨处理（不落盘、`asr_ver=0`），无 CC 时按空输入处理；统一 Batch 仅为非空轨建文档、删除空轨的旧文档。生成导读时，两份字幕明确标注来源，有什么内容就提供什么内容；只有 CC 时 `speaker_map` 输出 `{}`，两轨都为空时不调用 LLM。
3. **音频流永久保留复用**：
   * 拉取或用户上传剥离出的音频流（`media/{id}/audio.m4s`）写入 `upseek-perm` Bucket 永久保存，任意时刻遇到异常或重跑需求均可直接复用重跑 ASR 而无需重拉/重传音频流。
4. **按分 P 整体建倒排索引 + 内存 L1 缓存时间锚点二分（S3 字幕对象为唯一事实源）**：
   * 每个索引内，单条字幕轨按时间顺序拼成一条归一化码点序列 `norm_seq` 作为 1 个 Bleve 文档（仅对 `g1 / g2 / g3` 建倒排，不在 Bleve 中重复存储原文或二进制锚点）；
   * Go 进程以 `upseek-perm` 中 `cc_ver`/`asr_ver` 所指字幕对象为唯一事实源，按需 `GetObject` 解析并缓存在 `otter` L1 内存中的 `SubtitleDoc{NormSeq, CaseMask, Anchors(含 Spk/StartMs/EndMs), RawSegments}`（单视频仅 `~15KB`）；检索命中码点区间 `[pos_start, pos_end)` 后，直接在 Go 内存中对 `Anchors` 二分查找即可还原毫秒时间戳、说话人标签 `[S01]` 与原文 Snippet。检索方案详见 4.3。

---

### 4.3 字幕检索：不分词的字符 n-gram 位置索引（TBD-02 定案）

#### 4.3.1 设计目标
1. **字面命中必拿满分**：查询词项只要完整、连续出现在所查字幕轨的归一化序列中，必得满分 $1.0$ 并排在所有部分命中之前；与「搜画面」结果是否混排见 4.4（一期不混排）。
2. **整串未出现时统一连续打分**：查询词项只有部分出现（词内拆块、中间插字、多词共现）时，按同一套连续打分公式（片段稀缺度、长度覆盖与间距衰减）排序，不拆分人为档位。
3. **零语言资源维护**：不使用分词词典、词干规则、同义词表；新词新梗无需任何更新即可检索。
4. **中英文同一套规则**：汉字、字母、数字、符号都按字符平等处理；用户输入的空格作为词项（`word1 word2 ...`）切分边界。

#### 4.3.2 索引文档与序列构造
* **文档单位**：在统一的内嵌 Bleve 索引（`subtitles_v{CurrentNormVersion}.bleve`）中，**一个 Bleve 文档 = 一个分 P 的单条字幕轨（`docID = "{video_item_id}:{track}"`，`track` 取 `"asr"` 或 `"cc"`）**。不切时间窗口，"一处命中"的范围由匹配本身决定（见 4.3.4）。
* **字幕来源**：`asr_ver` 所指 ASR 对象写入 `"{video_item_id}:asr"` 文档，`cc_ver` 所指 CC 对象（若有）写入 `"{video_item_id}:cc"` 文档；说话人标签等元数据不进入 `norm_seq` 匹配序列。
* **拼接**：字幕段按时间顺序拼接，段与段之间插入一个空白，再统一执行下面的归一化（中文段之间的空白会被删除，英文单词之间保留一个空格）。
* **查询切分与归一化**：
  1. **查询按空白切分 Word**：用户输入的 query 先按空白字符切分为词项列表 $Q = [w_1, w_2, \dots, w_K]$（如 `"第3大世界未解之谜 科学家"` 切为 `["第3大世界未解之谜", "科学家"]`），词间空白作为独立词项边界保留，每个 $w_k$ 内部再调用与索引相同的归一化函数。
  2. NFKC（统一全角/半角）、大小写折叠、逐字繁转简（仅使用 OpenCC `TSCharacters.txt` 单字表首候选，不用任何词组表；已覆盖 `發/髮→发`、`復/複→复`、`後→后`、`乾/幹→干`、`裏/裡→里`、`臺/檯/颱→台` 等全部多对一繁简字，且严格保持逐字上下文无关与简体零误命中）、弯引号转直引号。
  3. 排版字符：
     * 中文标点（`。、「」《》…` 等），以及紧邻汉字的英文停顿标点（`, . ; : ! ?`、引号、括号），视为空白；
     * 索引侧空白：两侧最近的内容字符都不是汉字/假名时，压缩为一个空格；否则删除；Query 侧已在步骤 1 按空白切分为 $w_k$，$w_k$ 内部空白删除；
     * 其余符号一律是普通字符，原样保留：`C++`、`C#`、`Node.js`、`3.14` 不受影响；
     * 理由：字幕中的停顿标点和空格是字幕作者或 ASR 加上的排版，不是说出来的内容。
  4. 召回保证以归一化后的序列为准，不承诺任意原始 Unicode 码点切片在 NFKC 后仍保留子串关系，不为这一边界另建复杂归一化机制。
* **位置与时间锚点映射（Go 内存 `otter` L1 缓存二分，Bleve 仅作纯倒排索引）**：位置单位为归一化序列 `norm_seq` 的码点下标。拼接各时间段字幕时，**仅对归一化后非空（`seq_end > seq_start`，即过滤掉纯标点或纯空白行）的语段生成时间锚点** `{seq_start, seq_end, seg_idx, start_ms, end_ms, spk}`，从而保证 `anchors` 数组在 `[0, len(norm_seq))` 上严格单调递增且互不重叠。Bleve 仅索引 `g1/g2/g3`，而 `norm_seq`、`case_mask` 与 `anchors` 由 Go 从唯一事实源 `upseek-perm` 字幕对象（`cc_ver`/`asr_ver` 所指）解析后驻留于 `otter` L1 内存缓存（单分 P 仅 `~15KB`），命中位置 `[pos_start, pos_end)` 在 Go 内存中对 `anchors` 做一次二分查找即得精确毫秒区间、说话人 `spk` 与原文 Snippet（$\le 80$ 字）。

#### 4.3.3 索引结构
* `g1` / `g2` / `g3` 三个字段：分别存储序列中每个位置起始的 1/2/3-gram 及其位置（含偏移），不区分字符类型。
* n-gram 只是查找的加速路径，不是语义单位。只存 `g1`（单字 + 位置）在逻辑上已足以判定任意子串；`g2`/`g3` 把相邻关系预先算好，换取更短的倒排表和更有区分度的粗召回。
* **分词器实现（`blevesearch/bleve/v2`）**：
  * 自定义 20 行的 `RuneNGramTokenizer{N: n}`（实现 `analysis.Tokenizer` 接口），将归一化字符串转为 `[]rune`，对每个下标 $i \in [0, L-n]$ 输出 `Position = i + 1` 的 Token，并在字段映射上开启 `IncludeTermVectors = true` `[源码核实]`。（注：**严禁**使用 Bleve 内置的 `single` + `analysis/token/ngram` TokenFilter，因内置 Filter 会将所有子 n-gram 的 `Position` 全部赋为父 Token 的 `1` `[源码核实]`）。

#### 4.3.4 查询与统一打分
设查询按空白切分并归一化后为 $Q = [w_1, w_2, \dots, w_K]$：

1. **粗召回**：提取各 $w_k$ 的 `2/3-gram`（$|w_k|=1$ 时取 `1-gram`）在 Bleve 上做 OR 查询，取前 $C$ 个候选字幕轨文档。
2. **提取极大连续公共子串**：在每个候选字幕文档内，找出各 $w_k$ 与原文之间所有极大连续公共子串 $f$（无法再向左右两侧延长的连续匹配）；当 $|w_k| \ge 2$ 时仅保留长度 $|f| \ge 2$ 的片段（过滤孤立单字巧合噪声），当 $|w_k| = 1$ 时保留单字匹配。
3. **片段权重**：片段 $f$ 的权重定义为长度乘以其稀缺度：
   $$w(f) = |f| \cdot \text{IDF}(f), \qquad \text{IDF}(f) = \max_{g \subseteq f,\ 1 \le |g| \le 3} \text{IDF}(g)$$
   其中 $\text{IDF}(g) = \ln\big(1 + \frac{N}{\text{df}(g) + 1}\big)$ 直接由 Bleve `TermFieldReader.Count()` $O(1)$ 读取（与 4.2 的文档级统计口径一致，不依赖词典）。
4. **聚成"一处命中"**：原文中相邻字符间距 $\le D_{\max}$（默认 $20$ 个字符）的片段归为一处命中，范围由距离决定而非预先切好。同一处命中内每个 Query 位置最多计一次（选一组在 Query 上互不重叠、得分最大的片段集合 $\{f_1, \dots, f_m\}$），防止重复文本（如"哈哈哈哈"）刷分。
5. **统一打分（`hit.score` $\in (0, 1]$）**：
   在一处命中内，取权重最大的主片段 $f^*$，其余片段 $f_i$ 按与 $f^*$ 的原文字符间距 $d_i \ge 0$ 衰减累加，并除以 Query 全词满分权重和归一化：
   $$\text{hit.score} = \frac{w(f^*) + \sum_{i \ne *} w(f_i) \cdot \frac{\alpha_i}{1 + d_i / D_0}}{\sum_{k=1}^{K} w(w_k)} \in (0, 1]$$
   其中：若 $f_i$ 属同一词项 $w_k$ 内部拆出的子块，乘词内断裂折减 $\alpha_i = 0.8$；不同词项 $w_k$ 之间共现时 $\alpha_i = 1.0$。整词连续无间隔命中时得满分 $1.0$；低于阈值 $s_{\min}$ 的弱命中直接丢弃。

**输出**：每条命中给出时间区间（命中起点所在字幕段的 `start_ms` 至终点所在字幕段的 `end_ms`）、`track`、分数 `score` 与原文 Snippet（$\le 80$ 字），按 `score` 降序排列。

**示例**：
* `第3大世界未解之谜 科学家`：切分为 `w1="第3大世界未解之谜"` 与 `w2="科学家"`。两词同句共现得分接近 $1.0$；原文为 `"第三个世界未解之谜困扰了无数科学家"` 时，`w1` 拆出 `"第3"` 与 `"世界未解之谜"` 两个连续子块并与 `w2` 共现，得分次之；仅命中 `"第3大世界未解之谜"` 高于仅命中 `"科学家"`。
* `怎么玩原神` 对 `原神新手到底怎么玩`：拆出 `原神`（稀缺，$\text{IDF}$ 高）与 `怎么玩`（常见），同处共现得分高；对 `你怎么玩得这么菜`：只命中常见子块 `怎么玩`，得分低。
* `configuring` 对原文 `configure`：公共连续片段 `configur` 覆盖 8/11，自动获得词形容错。

#### 4.3.5 实现要点（Go + Bleve v2）
* **分工**：内嵌倒排库（**`bleve/v2`** `scorch` 引擎）负责存储 `g1/g2/g3` 倒排、粗召回，并暴露候选文档内的词项位置流与文档频率 `TermFieldReader.Count()` `[源码核实]`；Go 业务层负责切词与归一化、极大连续公共子串提取、统一打分与位置到时间戳的映射。
* **片段 IDF 读取**：直接取片段内部最稀有 1/2/3-gram 的 IDF（由 `TermFieldReader.Count()` 直接读取 $O(1)$ 元数据，它是精确短语 IDF 的下界），无需对任意长子串执行短语查询。
* **query 限长**：布尔析取子句数受限，需截断过长 query（如上限 64 个码点）。
* **删除与更新**：按 `video_item_id` 删除或整篇替换文档（`bleveIndex.Delete(docID)` / `bleveIndex.Index(docID, doc)`，复用 §7.6 的下架接口）。
* **规则版本**：索引元数据记录归一化与 n-gram 规则的版本号，版本变化时按 `video_item` 的 `cc_ver`/`asr_ver` 派生对象键从 `upseek-perm` 逐个 `GetObject` 流式读取全量重建（对象可并行拉取，与 MySQL 行扫描等价但更省一条宽表 IO）。规则随代码发布变更、频率低，不同于词典需要随新词持续更新。
* **部署与进程内写入约束**：一期由单个 Go 业务进程持有 Bleve 句柄，写入与删除直接在该进程执行。重建遵循 3.1.3 的输入就绪条件，不能仅因 `norm_version = 0` 就给尚未完成字幕处理的新条目建索引；内容更新与删除时失效相关 `SubtitleDoc` 缓存。

#### 4.3.6 待实测参数 `[待本机验证]`
| 参数 | 说明 |
| :--- | :--- |
| n 的上限 | 3 为起点；影响索引体积与粗召回区分度 |
| 粗召回候选数 $C$ | 过小会漏掉部分命中的好结果 |
| 片段权重的统计口径 | 统一按非空字幕轨文档统计 DF；实测其对重复双轨与常见片段权重的影响，不混用按视频统计的计数 |
| 合并间距 $D_{\max}$、衰减尺度 $D_0$、词内断裂系数 $\alpha$、最低分阈值 $s_{\min}$ | 决定部分命中的窗口范围与打分形状 |
| query 长度上限 | 受布尔子句上限与计算量约束 |
| 索引体积与查询延迟 | 每个码点约产生 3 个 token |

#### 4.3.7 验证方法
1. **字面召回属性测试**：以归一化序列中的连续子串作为检索基准；单 word query 归一化后仍是该序列连续子串的，必须召回且 `hit.score = 1.0`。另用常见中英文、跨字幕段与含符号的原文片段验证预期效果，不将任意原始码点切片作为无条件保证。
2. **归一化单元测试**：`原神，启动`、`“原神”启动` 归一化结果一致；`原神 攻略` 切分为 `["原神", "攻略"]` 两个词项；`C++`、`C#`、`Node.js`、`don't` 保持不变；`用 Redis 做` 归一化为 `用redis做`。
3. **排序评测**：人工标注一组 query（多词组合、新梗、半截词、带口水词的自然句、中英混合、英文词形变化），计算 MRR / nDCG@10，并检查跳转时间是否落在正确字幕段。

#### 4.3.8 被抛弃的方案与原因
字幕检索层被否决的 14 项方案（含词典分词、固定时间窗口、中英文分治、camelCase 拆分、MySQL ngram、ES/Meilisearch 等）已统一汇总至 **第 6.5 节**。

#### 4.3.9 不在本层解决的问题
拼写错误（仅连续公共子串提供部分容错）、同义改写、跨语言（`死锁` / `deadlock`）、ASR 同音错字（`元神` / `原神`）、以及两个字在简体中均独立存在的异体用词习惯差异（如港台写 `反覆 / 計畫 / 沈沒` 对大陆写 `反复 / 计划 / 沉没`，跨写法检索时由其余连续子块匹配承接）。

---

### 4.4 多模态检索（四种底层策略，两个用户入口）

系统**仅对画面建向量库、仅对字幕建全文倒排索引（不建字幕向量，不引入重型多模态 Reranker）**。

**用户入口只有两个**：「搜台词」与「搜画面」。底层有四种检索策略，由用户在「搜画面」里给出的输入形态自动决定，用户不需要理解这层：

| UX 入口 | 用户输入 | 底层策略 | 索引 |
|---|---|---|---|
| 搜台词 | 文本 | 4.4.4 文搜文档 | Bleve |
| 搜画面 | 仅文本 | 4.4.2 文搜帧 | Qdrant |
| 搜画面 | 仅图片 / 裁剪子图 | 4.4.1 图搜帧 | Qdrant |
| 搜画面 | 图片 + 文本 | 4.4.3 图文融合搜帧 | Qdrant |

**编码指令**（本项目自定；结构参照 MMEB 的 query / target 双侧指令，非逐字照抄）：

* **候选帧（文档侧）**：`Describe the visual content of this video frame.`
* **图搜帧**：`Find the video frame that contains this cropped region.`
* **文搜帧**：`Find the video frame that matches this description: {text}`
* **图文融合搜帧**：`Find the video frame that contains this cropped region and matches this description: {text}`

#### 4.4.1 图搜帧（以图 / 裁剪子图搜画面）
1. Go 端读取请求体时**流式计算 SHA-256**（若请求体为 base64，先解码为图像字节，再对该字节取哈希；不做图像解码与缩放。前端传入的哈希只作提示，必须服务端重算覆盖），以 `upseek:emb:q:{modelSpaceId}:{digest}` 查缓存；未命中才解码、按长边 640 缩放，再经 `ai.visual.config` 的 `active_model` 条目调用 `EmbeddingProvider`，将图搜帧指令与图片一起编码为查询向量 $q_{\text{img}}$。
2. 在 Qdrant `visual_frames_{active_model}` 中检索 Top-$K$ 视觉代表帧（Medoid）；对每个命中代表帧取其代表时刻所在的区间（其余出现时段即 `intervals` 的其余项，由前端折叠展示为“另有 N 处”），同一视频的命中在归组后按 **Per-Video Cap** 截断；Cap 取值待定，**一期不截断（保留全部）**。

#### 4.4.2 文搜帧

经 `ai.visual.config` 的 `active_model` 条目调用 `EmbeddingProvider`，将「文搜帧指令 + 文本」编码为查询向量 $q_{\text{text}}$（缓存键 `upseek:emb:q:{modelSpaceId}:{digest}`，`digest = SHA-256(trim 后的原始文本（UTF-8 字节）)`；带 L1 `otter` + L2 `Redis` 缓存与 `singleflight` 合并），去 Qdrant 检索 Top-$K$，后处理与 4.4.1 相同（时间区间；Cap 一期不截断）。

#### 4.4.3 图文融合搜帧

图片与文本作为**同一个输入项**一次编码（`{"image": <图>, "text": "<融合指令> {text}"}`），产出**单个查询向量**；不做两路检索、不做分数合并。语义是“视觉相似”与“语义匹配”两个意图的融合。其余同 4.4.2；缓存键同为 `upseek:emb:q:{modelSpaceId}:{digest}`，其中 `digest = SHA-256(图片原始字节 ‖ 文本)`——纯图、纯文、图文三种输入共用一套键，任一变化即 miss。

#### 4.4.4 文搜文档

仅走 Bleve（见 4.3），不进入 Qdrant：文本 Query 按空白切词与归一化后（见 4.3.4）返回 Top-$M$ 个字幕命中（`M` 读 `sys_config` 键 `search.subtitle.m`，默认 2,000）；归组与排序同 4.4.5、分页与缓存同 4.4.6（字幕路无代次过滤：Bleve 索引只含当前 `norm_version` 的文档），每条带时间区间、轨标识 `track`、分数 `score` 与 Snippet，按 `score` 降序排列。

#### 4.4.5 结果组装、归组与代次过滤

* **取回**：三条 Qdrant 策略（4.4.1–4.4.3）均为一次普通检索（`/points/query`），`limit = K`，`K` 读 `sys_config` 键 `search.visual.k`（默认 4,000）；不使用分组检索，也不做多轮扩查。
* **代次过滤**：按去重后的 `video_item_id` 批量查 `video_item`，**只保留 `payload.visual_ver == video_item.visual_ver` 的点**——这是“翻牌前旧代可见、翻牌后只认新代”的唯一落点；缺这一步，重跑窗口内会混入未发布的向量。代次不下推到 Qdrant filter（跨条目各代不同，见 §6.4）。
* **归组与排序**：应用层按 `video_item_id` 归组，组内按 `score` 降序；视频按组内最高分 $\max(\text{hit.score})$ 降序排列；每组保留全部命中片段（Per-Video Cap 一期不截断，取值待定）。
* **结果集**：视觉与字幕相同——最多前 1,000 条视频，不足时以实际数量为准。
* **字幕路**：Bleve 命中按 `video_item_id` 归组，组内按 `score` 降序、视频按组内最高分 $\max(\text{hit.score})$ 降序；无代次过滤（索引只含当前 `norm_version` 文档）。

#### 4.4.6 分页与结果缓存（以视频为单位、一次检索）

分页单位是**视频**：一页 $S_v = 20$ 条，每条视频下挂其命中时间段；页数上限 $P = 50$。

* **分页**：第 $n$ 页取视频区间 $[(n-1)S_v, nS_v)$；$n > 50$ 或已到列表末尾时返回空列表。
* **缓存**：Redis，TTL 5 分钟。视觉模式键为 `upseek:search:visual:{modelSpaceId}:{digest}:{filters_digest}`，字幕模式键为 `upseek:search:subtitle:{digest}:{filters_digest}`（Bleve 无模型空间，键少一段）；`digest` 与 emb 缓存同算法（服务端计算），`filters_digest = SHA-256(canonical_json(filters))`（键排序固定、时间戳为整数、缺省与空值区分）；翻页不再访问 Qdrant，元数据每页按 20 个 `video_item_id` 批量查 MySQL。
* **失效语义**：缓存不做失效校验——翻牌、重跑、删除条目、切换模型或重建索引后，最长 5 分钟内可能返回过期结果；视觉模式的键包含 `modelSpaceId`，切模型不会串空间。
  * 视觉模式：`[{video_item_id, score, hits:[{rep_sec, intervals, score}]}]`——字段与 Qdrant payload 同名同义（`score` 为检索期分数），代表区间与“其余出现时段”由 API 层按 §4.4.1 的规则现算
  * 字幕模式：`[{video_item_id, score, hits:[{track, start_sec, end_sec, score, snippet}]}]`
* 不使用 Qdrant 的 `offset`（数值跳过，数据变动即不稳定）与 `scroll`（按 id 顺序，无相关性排序）。

一期「搜台词」与「搜画面」的结果**不混排**、不产出「音画双命中」；把视觉命中与字幕命中按时间轴合并（原 Unrolled Temporal RRF）保留为二期方案，见本节末 TODO。

#### TODO（二期）：视觉命中与字幕命中的时间轴展开 RRF 融合

一期只返回单路结果，不做下列融合；方案保留备查。

1. **时间轴展开与区间重叠 RRF 融合**：
   * **Step 1（单路基础分与字幕得分加权）**：
     * 视觉代表帧基础分：$S_{\text{vis}}(r_{\text{vis}}) = \frac{1}{k_0 + r_{\text{vis}}} \quad (k_0 = 60)$
     * 字幕命中基础分（按字幕命中分数 `hit.score` 加权，防止低分弱匹配靠虚高名次压过优质视觉结果）：
       $$S_{\text{sub}}(r_{\text{sub}}) = \frac{\text{hit.score}}{k_0 + r_{\text{sub}}}$$
   * **Step 2（同一视频分 P 内的时序碰撞合并）**：对于同一 `video_item_id` 下的视觉代表帧 $C_k$（挂载时间段集合 $\{W_{v,1}, W_{v,2}, \dots\}$）与字幕命中区间 $W_s = [s_s, s_e]$：
     * 若 $C_k$ 中存在某个子时间段 $W_{v,j} = [v_s, v_e]$ 与 $W_s$ 存在时间交集或边界距离 $\le \Delta t$（如 $3\text{s}$），则抽出该子时间段与 $W_s$ 合并为音画共振窗口 $W_{\text{merged}}$（跳转起点优先取字幕精确命中秒数 $s_s$），分数叠加并标记为 `BOTH_MATCH（音画双命中）`：
       $$S_{\text{total}} = S_{\text{vis}}(r_{\text{vis}}) + S_{\text{sub}}(r_{\text{sub}})$$
   * **Step 3（未碰撞代表帧防分裂刷屏与单视频去重）**：
     * **关键防刷屏规则**：若某个视觉代表帧 $C_k$（如整期视频反复出现 30 次的主讲人正机位）未与任何字幕命中发生碰撞，**绝不将其分裂为 30 个并列排名的独立结果**，而是仅保留 1 条代表窗口（挂载其余出现时间点作为折叠标签），得分为 $S_{\text{vis}}(r_{\text{vis}})$；
     * 最终按单视频最多展示前 $N$ 个高分片段（Per-Video Cap，如 $N=3$）进行全局排序，并由对应平台的 `Extractor.RenderJumpURL()` 渲染精确秒数跳转链接。

---

### 4.5 异步解析流水线、RocketMQ 5.x 编排、S3 暂存与进度可视化

长视频解析链路横跨外部平台拉流、FFmpeg 解码抽帧、GPU 批量编码、ASR 转写、Bleve/Qdrant 建索引与 LLM 总结。为防止中途异常（GPU OOM、网络抖动、进程重启）导致任务从头重跑并触发 B 站/YouTube `-352` 风控，系统采用 **“`video_task` 工单驱动的并行分支 + RocketMQ 5.x + S3 永久媒体（`upseek-perm`）与 `upseek-tmp` 暂存 + SSE 实时进度推送”** 架构：**资产事实（`video_item.*_ver` 三值：`NULL`=未判定、`0`=终态NONE、`>0`=存在且值=产出任务行 id）与作业执行态（`video_task` 行的 `WAITING/PENDING/RUNNING/FAILED/DONE/CANCELLED` + `payload_json` 断点负载）彻底分离**，任务跑完置 `DONE` 并原子翻牌资产事实戳：

这里的 **Broker 就是 RocketMQ 服务端的消息存储与投递组件**，不是新增业务服务。MQ 的核心用途是按网络、CPU、GPU/API 资源拆分并发阀门、缓冲阶段间速率差，并提供独立重试边界；不要求每个数据库或索引操作都拆成消息。一期通过阶段幂等、发送失败报错重试及用户手动重试完成演示闭环，不额外引入事务消息或独立 Outbox 系统。

入库或阶段衔接时消息发送失败，将对应 `video_task` 工单置 `FAILED` 并记 `error_msg`——**须按 `task_id` 对仍 `PENDING` 的行条件更新**：发送失败是模糊结果，消息可能实际已到、行已被认领 `RUNNING`，无条件覆盖会误杀在跑任务；已被认领的跳过（消息到了、行自会跑完）。允许用户重试已有条目（该记录 `FAILED` 成员按定论重落位并重投），不重复建档。这里不承诺跨存储 Exactly-Once，任务按可重复执行设计。

**MySQL↔MQ 一致性模型（工单行即事实上的 Outbox）**：次序恒为**先 DB 提交、后投递**——消息绝不会指向不存在的工单，已提交的待跑行不会因回滚蒸发；`PENDING` 工单行 = "就绪待跑、差一次执行"的权威记录，消息只是唤醒提示。**启动对账（规范）**：Go 启动时 `SELECT * FROM video_task WHERE status='PENDING'` 全量重投对应消息——消息 at-least-once 幂等（重复到达由 `status='PENDING'` 条件 CAS 认领跳过），以此覆盖"提交后、投递前"进程崩溃导致的 PENDING 丢消息窗口。**唯一豁免：`driver='upload'` 的 `MEDIA` 行**——它由 `init` HTTP 驱动、本就没有对应 MQ 消息，重投会让 `FETCH_MEDIA` 消费者对着上传条目去拉源站（语义全错）。判定读**行级** `payload_json.driver`（`fetch` / `upload`），不读条目级 `ingest_mode`——后者会被补传改写，历史行会因此被误判。**TODO**：`idx_stall` 判定从 `RUNNING` 扩到 `PENDING`（超阈值重投消息而非置 `FAILED`——就绪行还在只是没人被叫醒；同样豁免 `driver='upload'` 的 `MEDIA`，否则等传行永远"超时"被误投），可再兜住"投递返回成功但 Broker 侧丢失"的更窄窗口。

**启动兜底：`RUNNING` 残留清扫**：对账只扫 `PENDING`，覆盖不到“done 已丢、工作消息已 ACK”的行——典型成因是**消息没人取、到期被静默删除**（master 停摆或未订阅超过 Topic retention），而非崩溃（崩溃会连 ACK 一起丢、工作消息重投，见下）。因此启动时另跑一次清扫：`UPDATE video_task SET status='FAILED', error_msg='stale_running' WHERE status='RUNNING' AND updated_at < NOW() - INTERVAL 24 HOUR`；任何阶段的正常耗时都远小于 24h，不会杀掉在跑任务，置 `FAILED` 后用户可在记录列表重试。**运维约束**：master 停摆时长必须小于 retention（默认 72h），否则只能靠这条兜底显形。

**工单状态机（`video_task.status` 六态，行=一次派发、常驻作履历、终态记录按 `task.retention` TTL 清理）**：状态集 `WAITING | PENDING | RUNNING | FAILED | DONE | CANCELLED`，进度粒度不下放——`status` 只表达"这次派发处于什么位置"，进度全在 `payload_json` 句柄与 S3 服务端状态。**行 id（自增）即该次派发的版本戳**：`*_ver` 存它、终产物键 `asr.{id}.json` 用它、tmp 产物 `t{id}/` 前缀隔离它；**`group_id` = 组内首行（入口行）`id`（首行自指，建行事务内插首行后回填自身）**，同批派发行聚合为一条任务记录。**槽位当前行** = 同 `(video_item_id, task_type)` 中 `max(id)` 的行；不变量：同槽位至多一行非终态（被新派发超越的旧行恒为终态 `DONE`/`FAILED`/`CANCELLED`）。迁移驱动各方、全部由条目行锁串行：① **物化/建行**（执行层；条目行锁事务内追加行——入库建全、重跑落地、`init` 换源、`SUMMARY` 触发共用同一套机制；重跑的语义在条目面，见 §4.5）：入库一次建全——`MEDIA` 落 `PENDING`（无输入），`FRAMES`/`ASR`/`INDEX`/`VISUAL` 落 `WAITING`（共五行，自动总结开启时六行；URL 与上传同构；`CC` 随媒体包产出，不是节点）。建行前先查：**作用域内任一槽位当前行非终态（`WAITING`/`PENDING`/`RUNNING`）→ `409`——任务冲突不新建，派发不触碰旧行**；槽位当前行终态（`DONE`/`FAILED`/`CANCELLED`）或无行（历史已清理）→ 追加新行。旧任务未收尾想放行：先取消其记录再派发——组合在界面层完成，引擎各操作互不相干。新行落位：其全部输入类型都有定论（查法同④）→ `PENDING`，否则 `WAITING`；同批行 `group_id` = 首行 id。`SUMMARY` 有两种来源：自动总结开启时随建档烘焙为入库 DAG 末位节点；关闭时用户触发即单节点新派发（与入库 DAG 无结构关联）。② **认领**（`PENDING→RUNNING`，worker 执行）：纯 CAS 条件更新，**claim 不验依赖**——`PENDING` 的语义即"依赖已清、就绪待跑"；重复消息撞键即弃；MQ 租约过期重投时 `RUNNING` 行视为**接管**（`invisibleDuration` 失效即原持有者已死，接管方按 `payload_json`+产物探测断点续跑）；`upload/init` 为特例——HTTP 路径直置 `RUNNING`。③ **完工上报**（worker→master）：worker 干完投 `TASK_DONE`（载荷 `{video_item_id, task_type, task_id, error?, result?}`——`task_id` 精确指认被认领的那行，`error` 非空即自报失败走⑤，`result` 只承载**非派生**产物数据、见 §7.5）后 ACK；worker 自身零 DB 提交。**ACK 只在 `Send` 返回成功之后**——发送失败既不 ACK 也不上报失败，交给 MQ 租约重投（重投后按产物探测续跑）；这条是“不会出现无人负责的行”的唯一前提。④ **收尾**（`RUNNING→DONE`，master `CG_GO_ORCH` 或 HTTP 路径内联 `closeTask`）：事务内先锁 `video_item` 行（翻 `*_ver` 顺带或显式 `FOR UPDATE`，统一串行化并发收尾）→ 翻 `*_ver`（`NULL→task_id`/`NULL→0`/`旧值→新task_id`）→ 本行 `→DONE` → 对每条出边子节点查它要的每份输入（查**本记录内的输入成员行**；输入类型在本记录无成员则该路输入只读 `ver` 事实、恒有定论）：某输入成员 `WAITING`/`PENDING`/`RUNNING` 即**等**；某输入成员 `FAILED`/`CANCELLED` 即本行 `FAILED`——失败即定论且**本记录内传染**（`CANCELLED` 防御性并入失败分支：被砍的输入同样给不出产物；记录级取消本就原子置全部非终态成员 `CANCELLED`，子行同被砍、此分支正常不可达。它记录的 `FAILED`/`CANCELLED` 行对本文只是终态历史、不传染），产物在残缺输入下算的不算数、不存在"残轨 `DONE`"；输入成员全 `DONE` 即**全有定论** → `WAITING→PENDING` 并投其 stage 消息。**缺席与失败是两回事**：输入类型无成员或 `ver` 判定没有 = "确定没有"照常取用，输入 `FAILED` = "做过但砸了"直接挂。都有定论后按 `ver` 事实取用：`>0` 照用、`0`/`NULL`=没有这路输入。**可推出一个结构性事实：等待中的步骤，它等的"还在做的输入"恒落在本任务内**——某输入类型还没定论 ⟹ 派发它的那条任务里必带着等它的下游步骤（派生闭包同批建行）⟹ 该下游槽位被占，别的任务建不出同类型行；故"等别的任务的活"在可达状态下不存在（实现按类型读当前行即可，行为与"只等本任务上游"等价）；未入组的输入类型执行期读 `ver` 事实。输入全有定论即提拔——无原料可吃的（如 `INDEX` 两轨全空）照常 `DONE` 不建空档，不设"没活可干"特例。**零建行、零删行**；幂等——指定 `task_id` 行已 `DONE` 即跳过，迟到 done 落到非 `RUNNING` 行一并丢弃。⑤ **失败**（`RUNNING→FAILED`；DLQ 另有 `PENDING→FAILED` 断循环边，见 §4.5.1）：四路殊途同归——自报错误（`TASK_DONE` 带 `error` 字段，worker 零 DB 提交只能经事件上报）、`attempt` 超限、`MEDIA` 传输停滞扫描、DLQ 接管，均置 `FAILED`+`error_msg`；置 `FAILED` 后在同一条目行锁事务内按④查子节点——**失败即定论且带传染**：出边子节点里有它做输入的，本行直接 `FAILED`，传染沿出边递归（被标 `FAILED` 的行同样去查它的子节点）。⑥ **重试**（对任务记录触发，记录级动词）：前置——**记录有 `FAILED` 成员、不含 `CANCELLED` 成员，且 `FAILED` 成员仍为各自槽位当前行才可重试**：无 `FAILED` 无活可复；含 `CANCELLED` 即已作废翻篇，重试只复活失败行会造成半截复活（产物出来、被取消的下游永远缺）；成员已被新派发超越则该记录已翻篇、活在新派发那条记录上——重试旧行会让同槽位出现两行非终态、两笔派发赛跑覆盖 `ver`，违反槽位不变量（`409`，操作新记录）；想重来走条目重做建新记录；该记录全部 `FAILED` 成员**先上游后下游**逐个按输入定论重新落位（查法同④）——次序承载语义：先落下游则它查到上游还是 `FAILED` 会跟着留 `FAILED`，先翻回上游为排队中，下游才落 `WAITING` 等它——输入还没定论 → `WAITING`、都有定论 → `PENDING` 重投；同一笔活**同派发同行续跑**（行 id 不变、`ver` 仍是它、`t{id}/` tmp 前缀与终产物探测天然续跑断点），清 `error_msg`、`retry_count++`。**不变量：重试跑完后记录与一次跑成功的记录同态**——输入失败的下游也是 `FAILED`，一起被重落位兜住，天然无残轨（`DONE` 成员恒建立在健康输入上，永不被打回）。要放弃这笔活重派走新派发（见下段）。⑦ **取消**（记录级原子操作，用户/运维对一条任务记录触发）：该记录全部非终态行一次置 `CANCELLED`——`WAITING`/`PENDING` 直置；`RUNNING` 标记后 worker 于分片/段/批断点查行状态见 `CANCELLED` 即停手（协作式早退为省资源优化，基础语义=标记+迟到结果丢弃），`upseek-tmp` 残留交 Lifecycle、`MEDIA` 会话 `AbortMultipartUpload`、迟到 done 被④丢弃；`*_ver` 保持 `NULL`（这份产物从未产出，不写 `0` 谎报）。**无阶段级取消——行只被自己记录的操作触碰（取消/重试/清除）**；等待中的步骤所等的"还在做的输入"在可达状态下恒为本记录成员（见④结构性事实），不存在跨记录等待。`CANCELLED` 终态不适用重试（复活=新派发）、含 `CANCELLED` 成员的记录整体不可重试（见⑥）、不阻塞删除/重跑/触发。⑧ **唤醒**（非状态迁移）：启动对账（PENDING 清扫，TODO）只把 `PENDING` 就绪行重投为消息——`WAITING` 行的唤醒由上游收尾的提拔承担，永不进对账；`FILE_UPLOAD` 的 `MEDIA PENDING` 由 `init` 驱动无消息可投，对账豁免（见 §4.5）。**历史清理（TTL）**：以整条记录为粒度——记录全部成员终态后，按 `sys_config` 的 `task.retention` **到期整体删除**（与"清除"动词同口径）。`DONE`/`CANCELLED` 用 `done_days`、`FAILED` 用 `failed_days`（失败留久一点便于排查），起算点是**记录内最后一行 `updated_at`**；清扫由 **Go 进程内定时器**驱动（启动时一次 + 每 24h 一次，同一函数），按 `group_id` 整组删除，等价于自动执行 `DELETE /tasks/{group_id}`。删除不影响 `*_ver`（`id` 自增不复用，`ver` 只当不透明版本号），也不删产物对象（对象由条目下架时随前缀清理）。不设逐行清理：本记录 `FAILED` 输入成员若先被删，等待行会把"做过但砸了"误读成"没这份输入"而提前动工；整条终态记录里已没有还在读的等待行，它记录的查法又只读本记录成员，删除无影响。

**条目内并发安全（四道机制合成）**：claim CAS 吞重复消息；同槽位至多一行非终态的不变量由派发入口在条目行锁事务内先查后建保证（作用域任一槽位非终态即 `409`）；节点存在性在建档事务一次建全（收尾只做 `DONE`+提拔，无并发建单窗口）；`video_item` 行锁串行化全部收尾/新派发/取消事务（含无 ver 节点，统一先锁后判）。产物侧同形隔离：`MEDIA` 写 `media/{id}/`、`covers/{id}.webp` 与 `content/{id}/cc.*`；`FRAMES`/`VISUAL` 写 `items/{id}/` + Qdrant；`ASR`/`SUMMARY` 写 `content/{id}/`；`INDEX` 写 Bleve——落点零重叠。**已知残窗**：`SUMMARY` 插入与条目 `DELETE` 竞态可产生无父行孤儿工单（全库无 FK，INSERT 不校验 `video_item` 存在）——闭法为触发时校验父行存在或挂"无父行工单"对账清扫（TODO）。

**编排消费者（master，`CG_GO_ORCH`）——图迁移的单点执行者**：worker 干完只投 `TASK_DONE` 事件，**不碰图边、零 DB 提交**；master 消费 done 事件——`error` 非空走 §4.5⑤ 失败路径（同一条目行锁事务内置 `FAILED`+`error_msg`+传染子节点），`error` 空执行 `closeTask(tx, taskRow)`——**幂等**：行非 `RUNNING` 即丢弃（`DONE` 重复、`FAILED`/`CANCELLED` 行迟到 done 一并安全，同 §4.5④）。事务内：先锁 `video_item` 行（翻 `*_ver` 顺带或显式 `FOR UPDATE`——**凡收尾事务一律加行锁**，`FRAMES` 这类无 `ver` 节点同规，否则两个无 ver 上游并发收尾互看未清会丢提拔）→ 翻 `*_ver`（值=该次派发的 `task_id`）→ 本行 `→DONE` → 对每条出边子节点查其**各输入类型都有定论**（查法同 §4.5④；输入按 `ver` 事实取用；历史旧行恒终态不参与检查）则 `WAITING→PENDING` 并投递——因冲突门禁，"还在做的输入"在可达状态下恒为本任务步骤（见 §4.5④ 结构性事实）。`taskGraph` 边表静态声明：`MEDIA→{FRAMES,ASR}`、`FRAMES→VISUAL`、`ASR→INDEX`（`INDEX` 单输入；`CC` 是 `MEDIA` 产物的一部分，按 `cc_ver` 事实读取，不构成调度边）、**`{VISUAL,INDEX}→SUMMARY`**（仅当建档时启用自动总结，见 §1.5）；DAG 实例由建档建行与状态承载，`close` 对"图长什么样"是盲的。**崩溃语义复用现有全套**：worker 干完未及投 done→`RUNNING` 租约过期重投→接管方按产物探测发现终产物已齐→补投 done（产物即完成证明，无需 `done_at`）；master 提交后未及投递→`PENDING` 启动对账（提拔 `WAITING→PENDING` 在同事务，不会遗留"前驱已 DONE 但子仍 WAITING"）；done 消息毒化→`%DLQ%` 同规则接管。**扩缩容零特判**：master 只是普通消费组，N 实例由 Broker 分摊 done 事件，无单例选举；HTTP 路径收尾直连同一 `closeTask`（`upload/complete` 需同步返回就绪态），图权威仍在同一处代码。worker→done→master 仍是"先 DB 提交、后投递"——commit→dispatch 边仅 master 收尾一条。

**重跑语义（条目面）与执行物化**：两类依赖必须分开看。**节点依赖**是 DAG 边（谁等谁），只在**同一次物化**内成立，决定 `WAITING→PENDING` 的提拔次序与失败传染。**输入依赖**是对**条目级持久产物**的依赖（S3 对象、`*_ver` 事实），**与 DAG 无关**——它不指向某一行，也不随某条 DAG 结束而消失。本管线里每条调度边恰好同时是派生边（`MEDIA→{FRAMES,ASR}`、`FRAMES→VISUAL`、`ASR→INDEX`，自动总结开启时另有 `{VISUAL,INDEX}→SUMMARY`），但那只描述“自动管线怎么推进”；一旦重跑，新 DAG 读的是条目**当前**的产物，而不是“上一批任务行的输出”——`VISUAL` 要的是 `items/{id}/frames/t{id}/manifest.json` 这个对象，它由 `FRAMES` 产出；对象没了就得在新 DAG 里再跑一次 `FRAMES`，而不是去连旧行。`SUMMARY` 把 ASR 转写与媒体包内的平台字幕合成一份产物（`INDEX` 双文档各自独立、不算合成）：**自动总结开启时它是入库 DAG 的末位节点**（边 `{VISUAL,INDEX}→SUMMARY`，随建档烘焙）；关闭时只能由手动触发以**独立单节点 DAG** 出现。两种形态都**不在任何重跑的派生闭包内**。**两个平面严格分层**。**条目/产物面**才是重跑的语义所在：对 `video_item` 的某份产物“再做一份”——新产物写新对象，翻牌前旧版持续可读；是不是重跑只看 `ver` 事实（有/没有/未定），**与任务表内容无关，任务表为空也照样成立**。**任务记录面**是执行与运维：重试=`FAILED` 成员按输入定论重落位续跑、取消=记录未完成行全标死、清除=删除整条终态记录——作用于既有行，从不改变产物语义。重跑要被执行，才需要把这次动作**物化**成一组任务行；物化是执行手段，不是重跑的定义。**重跑作用域**：`set = {入口} ∪ 派生闭包(入口)`（沿派生边传递闭包——下游产物以入口产物为原料，入口换代则下游必重做；`SUMMARY` 不在任何闭包内）。**作用域向上补到永久产物为止**：闭包沿派生边向下算完之后，还要把「输入落在临时存储」的上游一并纳入——因为 `upseek-tmp` 只有 `3d` 生命周期，靠它当输入等于依赖一条随时会消失的边。判据是产物落在哪个 Bucket：`upseek-perm` 里的（媒体流、字幕对象、封面）在任何一次物化里都能直接当输入，`upseek-tmp` 里的（关键帧、manifest、向量分片）必须**在同一条 DAG 内现产现用**。因此作用域是静态的、不需要运行时探测：`redo visual` 恒为 `{FRAMES, VISUAL}`（帧在 tmp），而 `redo asr` / `redo index` 不需要带 `MEDIA`（媒体与字幕对象都在 perm）。**每次物化都是独立的**：按产物依赖重新算出节点集与边、写入一批新行，**与既有行零结构关联**（旧行只是履历，不参与本次判定）——建档新条目、重跑已有条目的某个产物，在物化这一步是同一件事。产物级入口集：转写→{ASR,INDEX}、索引→{INDEX}、画面向量→**{FRAMES, VISUAL}**、导读→{SUMMARY}、媒体重拉/重传→{MEDIA,FRAMES,ASR,VISUAL,INDEX}（媒体即含 `CC`，重拉媒体即重拉字幕；`FRAMES` 无 `ver`，不单独作为入口，但作为画面的上游恒随 `visual` 一起纳入作用域）。入口呈现：五个产物级入口收在详情页"重做"弹窗里，不铺常驻按钮。执行：事务内先锁 `video_item` 行（与收尾/取消串行）→ **并发门禁（执行层）：同一产物同时只允许一次生产——查 `set` 内任一槽位是否还有非终态行（`WAITING`/`PENDING`/`RUNNING`），有则 `409`** → 通过则对 `set` 内各类型追加新行（新 `task_id`），新行 `status := 任一输入类型还没定论 → WAITING | PENDING`，同批 `group_id` 聚合（组内首行=入口行），新 `PENDING` 行投消息；级联由 close 的提拔自序推进。`ver` 在物化后、新产物收尾翻牌前保持旧值（旧资产持续可读，不摘牌）。**`SUMMARY` 与失效**：导读对象内嵌 `{src_asr_ver, src_cc_ver}` 快照，前端比快照与当前 `ver` 展示"可重新生成"提示——纯展示级派生，重生成=用户再触发重跑 `SUMMARY`。

#### 4.5.1 RocketMQ 5.x、Go 总控编排与 Python 纯无状态推理服务的职责边界
1. **Go 独占任务消费与存储编排，Python 仅作 100% 纯粹的无状态推理服务（Inference Server）**：
   * **Python 推理端 (`python/`)**：**不连接 RocketMQ、不连接 MySQL / Redis / Bleve / Qdrant**，不包含任何业务状态机逻辑。仅对外暴露无状态的 **Embedding 推理接口**与 **ASR 转写接口**（与云端在线模型 API 完全同构）。
   * **Go 核心后端 (`golang/`)**：作为**唯一的 RocketMQ 生产者与消费者**，独占全部业务编排与持久化存储访问：
     * 消费 `FETCH_MEDIA`：认领该条目 `MEDIA` 一行；调 `Extractor` 拉取封面（`PutObject` 入 `upseek-perm`；创作者 `avatar_key` 为空时一并拉取转存头像；封面/头像键挂本行负载经 `closeTask` 回填 `video_item.cover_key`/`creator.avatar_key`——worker 零 DB 提交不直写）、拉取原生 CC 字幕（登录态读 `sys_config` `extractor.bilibili.sessdata`，**可空**——为空则跳过字幕拉取，`cc_ver` 保持 `NULL`（未判定），属预期形态；CC 是媒体包的一部分，不单独上报）、按 `8MB Range` 逐 part 拉流经 S3 Multipart 写入 `upseek-perm`（`upload_id` 等句柄记 `MEDIA` 单 `payload_json`）；完工投 `TASK_DONE`，编排消费者同事务一并翻 `media_ver` 与 `cc_ver`；
     * 消费 `EXTRACT_FRAMES`：认领 `FRAMES` 工单；Cgo `libavcodec` 零拷贝映射 $Y$ 亮度平面预筛（帧时刻取解码帧的 `best_effort_timestamp × av_q2d(stream.time_base)`，并按容器 `start_time` 归一化到 0 起点；不使用帧序号 / fps），将留下的 30~80 张关键帧 `PutObject` 写入 `upseek-tmp`（`cover_key == ''` 时统一取首张非黑屏关键帧生成永久封面入 `upseek-perm`——含源站封面缺失的兜底；若为手动上传的音画合成文件，另将 `AVMEDIA_TYPE_AUDIO` 音轨包 Stream Copy 剥离为独立的轻量音频流对象）；探测的容器元数据与封面键挂本行负载，由 `closeTask` 回填上传条目建档时为 `0` 的 `duration_sec` 与 `cover_key`（worker 零 DB 提交，不直写 `video_item`）；完工投 `TASK_DONE`，由编排消费者置 `DONE` 并提拔 `VISUAL` 为 `PENDING`（上传条目 `ASR` 等 `MEDIA` 即可动工、与 `FRAMES` 并行——`ASR` 依赖在 `taskGraph` 仅 `MEDIA`：`audio.m4s` 永久件已存在则直接取用，尚未存在（上传条目 `ASR` 先于 `FRAMES` 开工）则由 Go 从 `video.m4s` 即时解复用音轨落 `upseek-tmp` 供 `audio_url`；`FRAMES` 剥出的 `audio.m4s` 属永久媒体件对称产物、非 `ASR` 依赖）；
     * 消费 `TRANSCRIBE_AUDIO`：认领 `ASR` 工单；有音频时提取热词调用 Python ASR（>600s 按 TBD-10 分段，段结果落 `items/{id}/asr/t{task_id}/{idx}.json`），无音轨/无语音则空轨不落盘；非空终稿 `PutObject` 至 `content/{id}/asr.{ver}.json`，完工投 `TASK_DONE`；编排消费者置 `asr_ver` 并置 `DONE`（**本节点只产对象，不碰索引**）；
     * 消费 `BUILD_INDEX`：认领 `INDEX` 工单（输入=`[ASR]`；`CC` 按 `cc_ver` 事实读取，媒体包失败已使 `ASR` 连带 `FAILED`）；按 `cc_ver`/`asr_ver` 派生键读两轨对象，归一化后在一个 `bleve.Batch` 中更新两轨的非空文档、删除空轨旧文档，完工投 `TASK_DONE`；编排消费者置 `norm_version` 并置 `DONE`，同时同步失效两轨字幕缓存与导读提示（见 1.5）；
     * 消费 `EMBED_VISUAL`：认领 `VISUAL` 工单；读 `sys_config` `ai.visual.config` 取 `active_model` 条目并**快照进 `payload_json`**（`{space, driver, endpoint, dim, batch_size}`，防任务中途切活跃导致批间混入不同空间）；Go 按条目 `batch_size`（本地 GPU 为 32 张/批，百炼 API 为 10 张/批）经 `driver` 分发的 `EmbeddingProvider` 拿到向量，在 Go 进程内保存 Batch 分片、调 `ChangeInvisibleDuration` 续期、推 SSE 进度，全部 Batch 完成后**直接在 Go 内存中执行高阈值 Medoid 代表帧折叠与 `intervals` 合并（几十个向量算余弦点积耗时 `< 0.1ms`）**并批量 `Upsert` 到该空间 Collection、按 `task_id` 换代删旧点；完工投 `TASK_DONE`，编排消费者置 `visual_ver = 该派发行 id` 与 `visual_model` 并置 `VISUAL` 行 `DONE`；
     * 消费 `GENERATE_SUMMARY`（认领 `SUMMARY` 工单；自动总结开启时由末位提拔、否则由用户手动建 DAG）：按 `cc_ver`/`asr_ver` 派生对象键从 S3 读取双轨字幕，连同 `creator.name + title + description` 调 `ai.llm.config` 的 `active_model` 条目（driver/endpoint/credential）生成 `{"overall_summary","chapters","speaker_map"}` 单一产物，`PutObject` 至 `content/{id}/summary.{ver}.json` 后投 `TASK_DONE`；编排消费者同事务置 `summary_ver` 并置 `SUMMARY` 单 `DONE`。
   * **同步幂等下架删除（无需绕行 MQ）**：删除归档视频（仅允许删除无非终态工单的条目——`WAITING`/`PENDING`/`RUNNING` 在飞即拒，否则返回 `409 Conflict`）由 Go 在 HTTP 接口内直接同步幂等执行：**先依次删除内嵌 Bleve 索引文档（`"{id}:asr"` 与 `"{id}:cc"`）、Qdrant 向量（按 `ai.visual.config.models` 中每个空间对应 Collection 的 `video_item_id` Filter 删除）及 S3 对象（`covers/{id}.webp`、`media/{id}/`、`content/{id}/` 与 `upseek-tmp` 的 `items/{id}/` 前缀下全部残留对象），全部成功后再同一事务物理删除 `video_task` 与 `video_item` 记录**（因前序删除均幂等，若中途报错 MySQL 记录仍在，再次请求即可完整清理）。
2. **`SimpleConsumer` 算力背压与续期**：Go 的 `EMBED_VISUAL` 和 `TRANSCRIBE_AUDIO` 消费者使用 `SimpleConsumer` 控制并发度；处理期间定期调用 `ChangeInvisibleDuration`，不要求等待一次长 ASR 或视觉 Batch 完成后才续期。阶段产物落盘、`TASK_DONE` 事件发送成功后 ACK；重投时按产物探测复用已完成产物，不重复计算，仅补发完工事件由编排消费者幂等收尾（工单行已销即跳过）。
3. **定时退避与重试上限**：遇到源站 `-352` 或模型 API `429` 时，可投递带 `DeliveryTimestamp` 的延迟消息。应用按 `attempt` 控制重试上限，超限由消费者投 `TASK_DONE{error}` 经 master 置 `FAILED`+`error_msg`（worker 零 DB 提交不变），由用户手动重试或补传；应用新发消息的次数不等于 Broker 原生重投次数，不声称自动进入 DLQ 就会自动修改工单状态。
4. **DLQ 兜底接管**：Go 为各消费组订阅 `%DLQ%` 死信 Topic；对 Broker 重投超限（如消费者反复死在同一条消息处理中途，`attempt` 来不及自增）的死信，按死信消息体 `task_id` 精确定位该行（不经 `stage` 猜型），仍非终态（`PENDING`/`RUNNING`）即置 `FAILED` 并记 `error_msg = 'dead_letter'`——`PENDING` 行同样置 `FAILED`：消息毒化到无法被认领时必须断循环显形，否则该行永远卡在就绪态被对账反复重投（`PENDING→FAILED` 仅此一条 DLQ 边）；行已终态则跳过（`DONE` 行不被死信回头打）。之后走正常手动重试——避免工单永久停在 `RUNNING` 且条目无法删除。**边界**：DLQ 只覆盖“消费者拿到了但处理失败”；“根本没有消费者取、消息到期被删”不会进 DLQ，由启动 `RUNNING` 清扫兜底。
5. **封面与音视频流永久存储（`upseek-perm`）、可再生中间产物 `3d` Lifecycle 保留复用（`upseek-tmp`）**：
   * **封面与音视频流永久保存**：每个归档视频的封面压缩为 `~20KB` `.webp`（记入 `video_item.cover_key`）与 `media/{id}/{audio,video}.m4s` 音视频流均存入 `upseek-perm`（**无过期规则**，Multipart 续传 + `AbortIncompleteMultipartUpload` 回收烂尾会话），用户上传与平台拉取同等对待，任意时刻可免外部直链重跑下游阶段。
   * **可再生中间产物在 `3d` 有效期内保留复用，到期自动清理**：去重关键帧、抽帧清单与 Batch 向量分片写入 `upseek-tmp`（Lifecycle `Expiration=3d`）。当次任务完成后在有效期内保留，方便免重跑直接复用，到期由 Bucket Lifecycle 自动回收——即使过期也可从 `upseek-perm` 永久媒体重新生成，不构成不可恢复损失。有效期定位为泄漏兜底而非业务时限，取值与 `expire_at` 语义见 7.1 `video_task.payload_json` 规范。

#### 4.5.2 归档入库流水线（建档烘焙的节点图）与“按需触发 AI 总结”分离设计

> **关键业务规则**：
> 1. **入库自动构建双路索引**：有音轨默认跑 ASR，不因已有 CC 而跳过；无 ASR 内容按空轨处理。字幕两轨统一建索引，与画面分支并行；
> 2. **AI 结构化总结（`GENERATE_SUMMARY`）默认按需触发，可选开启自动**：默认入库不调 LLM（`summary_ver` 初始为 `NULL`），用户点击「生成 AI 导读」时另建单节点 DAG；开启自动总结时，入库 DAG 末位追加 `SUMMARY` 节点（前驱 `{VISUAL,INDEX}`），整条管线跑完自动生成。

| 任务阶段 Tag | 触发方式与执行主体 | 执行动作 | 落盘与暂存位置 | 异常中断与重跑恢复行为 |
| :--- | :--- | :--- | :--- | :--- |
| **`FETCH_MEDIA`** | **`URL_FETCH` 入库自动触发**<br>Go 消费 | 认领 `MEDIA` 一行；拉取元数据、永久封面、音视频流与 CC 字幕（三者同属媒体包，`PutObject` 入 `upseek-perm`，不建索引），按 `8MB Range` 补齐缺失 part 并 `CompleteMultipartUpload` 合成对象。完成后投 `TASK_DONE`；编排消费者（`CG_GO_ORCH`）同事务置 `media_ver`、按 CC 结果三选一置 `cc_ver`（拉到=该行 id；有凭据且明确为空=`0`；无法判定如无凭据/无字幕接口=保持 `NULL`）、回填 `cover_key`/`avatar_key`、`MEDIA` →`DONE`、提拔 `FRAMES`/`ASR` →`PENDING` 并投递 `EXTRACT_FRAMES` 与 `TRANSCRIBE_AUDIO` | 封面、媒体流与 CC 字幕对象均入 **`upseek-perm` (永久)** | 读取 `MEDIA` 单 `payload_json` 的 `upload_id` 并以 `ListParts` 恢复已完成 part 续传，不因消息重投清空负载；失败置 `MEDIA` 单 `FAILED` 并记 `error_msg`，可续拉或手动补传，保留已有元数据、封面和 CC 对象 |
| **`EXTRACT_FRAMES`** | **`FETCH_MEDIA` 完成后**<br>或已有条目 `complete` 上传校验后<br>Go 消费 | 认领 `FRAMES` 工单；从 `media/{id}/` 视频流解码并以 `dHash/SSIM` 预筛，保存关键帧与 `manifest_key`（记工单 `payload_json`）。手动上传文件同时剥离音轨；`cover_key` 为空时（含源站封面缺失）统一取首帧生成封面。完成后投 `TASK_DONE`；编排消费者同事务置 `FRAMES` →`DONE`、提拔 `VISUAL` →`PENDING` 并投递 `EMBED_VISUAL` | 关键帧、清单及可选音频入 **`upseek-tmp` (Lifecycle `3d`)** | 抽帧失败置 `FRAMES` 单 `FAILED` 并记 `error_msg`；清单未生成时 `FRAMES` 成员续跑，已生成则由 `VISUAL` 成员续跑复用 |
| **`TRANSCRIBE_AUDIO`**<br>*(分支 1：字幕路)* | **`MEDIA` 完工后自动触发**<br>Go 消费 | 认领 `ASR` 工单；按 `ai.asr.config` 的 `active_model` 条目取 Python ASR 端点，`audio.m4s` 已存在直接用、上传条目未剥出时 Go 从 `video.m4s` 即时解复用落 `upseek-tmp` 供 `audio_url`（§4.5.1）；有音频则调用、无音轨或无语音则空轨不落盘（`asr_ver` 置 `0`，重跑置空删旧对象）；非空终稿 `PutObject` 至 `content/{id}/asr.{ver}.json` 后投 `TASK_DONE`；编排消费者同事务置 `asr_ver`、`ASR` →`DONE` 并按依赖提拔 `INDEX`（单输入节点：`ASR` 收尾即 `PENDING`；`CC` 已随媒体包落定） | 字幕对象入 **`upseek-perm`**；单 **Bleve** 索引以 `:cc / :asr` 与 `track` 标识 | 失败置 `ASR` 单 `FAILED` 并记 `error_msg`，记录重试按定论重落位重跑；内容替换后失效缓存与导读提示；仅升级归一化规则时复用对象统一重建，不重跑模型 |
| **`BUILD_INDEX`** | **`ASR` 完成后自动触发**（`CC` 已随媒体包落定，按 `cc_ver` 事实读；`ASR` 失败则索引行同 `FAILED`）<br>Go 消费 | 认领 `INDEX` 工单；按 `cc_ver`/`asr_ver` 派生键读两轨对象，归一化后**一个 `bleve.Batch` 更新两轨**：非空轨建档 `"{id}:cc"`/`"{id}:asr"`、空轨删旧文档；完工投 `TASK_DONE`；编排消费者置 `norm_version` 并置 `DONE`，同步失效字幕缓存与导读提示 | 单 **Bleve** 索引（`:cc`/`:asr` 双轨文档） | 失败置 `INDEX` 单 `FAILED` 并记 `error_msg`，记录重试按定论重落位重跑；`ASR` 重跑经 `derives` 边自动级联到本节点，媒体包重拉（含字幕）同样级联 |
| **`EMBED_VISUAL`**<br>*(分支 2：画面路)* | **`EXTRACT_FRAMES` 完成后自动触发**<br>Go 消费 $\to$ 按 Batch 调 `EmbeddingProvider` | 认领 `VISUAL` 工单；读 `ai.visual.config` 取 `active_model` 条目快照进 `payload_json`（`{space, driver, endpoint, dim, batch_size}`），Go 按条目 `batch_size`（本地 32 张/批，百炼 10 张/批）调 `EmbeddingProvider` 算向量 $\rightarrow$ Go 内存执行高阈值 Medoid 代表帧折叠 $\rightarrow$ 批量 `Upsert` 到该空间 Qdrant Collection（点 payload 带 `visual_ver`=派发行代次；换代四步为"清本代残留 → 追加新点 → MySQL 翻 `visual_ver` → 删非当前代"，翻牌前旧代完整可查，见 4.1） | 每算完 1 批将向量分片 `PutObject` 写回 **`upseek-tmp`**（完成集由 `ListObjectsV2` 前缀枚举恢复，不落工单负载）；入 **Qdrant** 后投 `TASK_DONE`；编排消费者置 `visual_ver = 该派发行 id` 与 `visual_model`、`VISUAL` →`DONE` | 失败置 `VISUAL` 单 `FAILED` 并记 `error_msg`；若长视频算到第 `5/8` 批时限流或超时，重试时 `ListObjectsV2` 检测到前 4 批分片已存在，**直接从第 5 批继续算** |
| **`GENERATE_SUMMARY`**<br>*(多源合成点)* | **自动总结开启时随入库 DAG 触发；关闭时用户手动触发**<br>Go 消费 | 自动：`VISUAL` 与 `INDEX` 都终态后由收尾事务提拔（`FAILED` 按传染规则）；手动：另建单节点 DAG，前置 `asr_ver > 0` 或 `cc_ver > 0`，同槽位已有非终态行即 409。执行：Go 按 `*_ver` 派生对象键从 S3 读取双轨字幕连同 `creator.name + title + description` 互补参考，经 `ai.llm.config` 的 `active_model` 条目调 LLM 一次性生成全文摘要 `overall_summary`、章节时间轴 `chapters` 与角色实名映射 `speaker_map` | 产物合成单一 JSON `PutObject` 入 **`upseek-perm`** `content/{id}/summary.{ver}.json`（未触发前 `summary_ver IS NULL`），完工投 `TASK_DONE`；编排消费者同事务置 `summary_ver = SUMMARY 行 id` 并置 `SUMMARY` →`DONE` | 失败置 `SUMMARY` 单 `FAILED` 并记 `error_msg`，可重新触发；按需单独触发或重新生成，完全不影响归档入库流水线；`speaker_map` 缺位或为空时前端展示原始 `[ASR · S01]` |

---

## 5. 待讨论与待拍板的设计决策（Open Decisions / TBD）

| 编号 | 决策项 | 备选方案对比 | 当前倾向 / 待确认点 |
| :--- | :--- | :--- | :--- |
| **TBD-01** | **多模态与语音模型选型** | **视觉 Embedding**：`EmbeddingProvider` 按 `driver` 分发的协议驱动接口，provider 实例参数由 `sys_config` `ai.visual.config`（`active_model` + `models` map）运行期供给（本地 GPU 部署 **`tencent/WeMM-Embedding-2B`**，无本地 GPU 环境可登记硅基流动 **`Qwen/Qwen3-VL-Embedding-8B`** 或百炼 **`qwen3-vl-embedding`** API 条目，写/查均只走 `active_model`，`video_item.visual_model` 落空间戳做失效标记）；**不引入独立 OCR 模型**。<br>**语音 ASR/分离**：不论有无 CC 字幕默认均跑 **`MOSS-Transcribe-Diarize 0.9B`**（三数据集实测主力，§3.2 选型；FunASR 级联 `SenseVoice/SeACo-Paraformer + CAM++` 存档为备选引擎）并与平台 CC 字幕双轨独立存储、按 `track` 独立建档。 | **✅ 已拍板（Decided）** |
| **TBD-02** | **字幕检索（倒排索引）方案** | Go 内嵌 **`blevesearch/bleve/v2`**，自定义 20 行 `RuneNGramTokenizer` 构建字符 1/2/3-gram 位置索引（不分词、不用词典）；单索引 `subtitles_v{CurrentNormVersion}.bleve` 内以 `docID = "{video_item_id}:{track}"` 及 `track` 字段（`cc \| asr`）标记双轨独立文档，共享全库 IDF 基数且绝不跨轨时间重叠缝合。详见 4.3 及第 6.5 节。 | **✅ 已拍板（Decided）**；参数待实测（见 4.3.6） |
| **TBD-03** | **存储与消息队列中间件选型** | **关系库**：`MySQL 8.4` (`GORM v1.31.2`)；**向量库**：`Qdrant` (`qdrant/go-client v1.20.0`)；**对象存储**：`SeaweedFS`（S3 Gateway 统一对外，`upseek-perm` 永久保存封面 `cover_key`、全部音视频流与 CC/ASR 字幕对象 `content/{id}/`，抽帧与向量分片等可再生中间产物入 `upseek-tmp` 按 Lifecycle `3d` 保留复用、到期自动清理）；**消息队列**：`RocketMQ 5.x`（由 Go 端独占生产与消费，Python 仅作无状态推理服务）。MySQL 5 表：`sys_user` / `creator` / `video_item`（纯资产）/ `video_task`（工单）/ `sys_config`（运行期配置 KV）。 | **✅ 已拍板（Decided）** |
| **TBD-04** | **视频归档入库方式与配额** | 支持 **① 外部链接自动抓取**（通过平台 `Extractor` 分析/拉取/渲染，手动勾选上限 N 期）与 **② 用户手动分片上传视频并绑定外部链接/创作者（含新建条目与对已有条目补传关联）** 双模式。 | **✅ 已拍板（Decided）** |
| **TBD-05** | **AI 总结与说话人角色实名推断（按需触发）** | 默认从自动入库流水线剥离，改为**用户在详情页按需触发（On-Demand，另建单节点 DAG）**；可选开启自动总结（入库 DAG 末位追加 `SUMMARY` 节点，前驱 `{VISUAL,INDEX}`）：Go 端按 `asr_ver`/`cc_ver` 派生对象键从 S3 同时读取双轨字幕互补参考，采用 `openai-go/v3` 调 OpenAI 兼容接口一次性生成全文摘要、章节提纲及 `speaker_map`。 | **✅ 已拍板（Decided）** |
| **TBD-06** | **关键帧抽样与聚类超参数** | 1. Cgo `libavcodec` $Y$ 平面 `dHash` 汉明距离与 `SSIM` 静帧折叠阈值；<br>2. Medoid 代表帧聚簇的余弦相似度合并阈值 $\tau = 0.96$。 | **✅ 已定**：`τ = 0.96`。 |
| **TBD-07** | **前端技术栈与核心交互实现** | **`Vue 3 + TypeScript + Vite + Tailwind CSS`**，以“创作者与视频归档库”为主体视图，手写原生 `<canvas>` 鼠标矩形框选裁剪、`File.slice()` `8MB` 分片断点续传及原生 `EventSource` SSE 进度监听（砍掉鸡肋的 `videoshot` 雪碧图预览）。 | **✅ 已拍板（Decided）** |
| **TBD-08** | **是否支持纯音频（无视频流）文件上传** | 若开放：`EXTRACT_FRAMES` 产出 0 帧，空视觉轨不落点、`visual_ver` 保持 `0`（终态 NONE）；无帧可取封面，`cover_key` 留空由前端占位图兜底；仅字幕轨参与索引与检索。 | **⏳ 待讨论**：当前需求仅承诺视频上传；若开放需同步定义空视觉轨语义与封面兜底 |
| **TBD-09** | **双推理服务同卡 GPU 资源争用治理** | ASR 与 Visual 为两个独立进程（设计允许 `TRANSCRIBE_AUDIO` 与 `EMBED_VISUAL` 双分支并行，各服务内部 `Lock` 串行化），当前实测双峰叠加约 `10 GiB / 15.9 GiB`（~63%）。待治理项：① per-process `set_per_process_memory_fraction` 显存硬顶 + `expandable_segments`，把跨进程挤占 OOM 变成本进程明确报错；② ASR `MAX_SEQ` 扩容已随 10 分钟时长契约落地（8192→32768，KV 由 `896 MiB` 增至 `3,584 MiB`，ASR 常驻约 `5.3 GiB`；档位被 flash-decode kernel 的 `NUM_SPLITS` 2 的幂约束钉在 2 的幂阶梯）——双峰包络需在下次双服务压测时对账；③ API 层忙时准入语义（semaphore 排队上限或显式 `503 busy`；**已实装**：客户端断连协作式取消——等锁/解码中检查点放弃并释放锁，http(s) 媒体拉取经共享 `httpx.AsyncClient` + `task.cancel()` 真中断在飞 socket 读；缺口是存活请求的排队深度仍无上限，且 `to_thread` 中的 CPU/GPU 工作只能协作式早退、不能强杀）；④ 若用户查询路径尾延迟被索引批处理拖长，再考虑 MPS / CUDA green context SM 隔离。 | **⏳ 暂缓**：当前有界并行（Go 各消费者 `prefetch=1`）下安全，触发条件为消费者并发放开、`MAX_SEQ` 扩容或第三模型上卡 |
| **TBD-10** | **长音频分段合并（Go 编排侧）** | ASR 服务契约硬上限 **600 秒**（引擎层 `MAX_AUDIO_S` 强制，超出返回 413）。>10 分钟的音视频由 Go 侧分段多次调用并合并。**方案已定（拍板：定长硬切+重叠对齐，不引入 VAD/静音检测依赖）**：<br>① **切分**：定长硬切——片长 `segment_ms≤600s`（工程建议取 **`300~540s` 且为 `30s` 整数倍**，对齐 Whisper 内部 30s 编码窗并减少接缝数；实测 600s 内字准率不随片长衰减，切短反而增加接缝与 `60~120s` 档融合长句，见 `EXPERIMENTS_ASR.md` §5.9），相邻片保留 `overlap_ms` 小重叠（建议 `10~15s`，可配置）；切点不做静音探测，可能落在词中间，由接缝对齐消化；分段是纯确定性函数（`ceil(duration/segment_ms)`），无需持久化切分计划；<br>② **调用**：逐段 `/v1/asr/transcriptions`（串行，`prefetch=1`），各段 `start_ms/end_ms += 段偏移`；<br>③ **接缝**：左片在重叠区 $[S, E]$ 内的核心作用是兜住恰好跨过左切点 $S$ 被物理截断的那一句，越往右越逼近硬切终点 $E$。采用**重叠区尽早切右单点交接（Earliest-Right Handoff Splice）+ 4 级退避**：先将两侧重叠区 cue 拼成字符流做**后缀-前缀半全局对齐**——**L1 句间同步锚点交接（首选，零破句）**：若 $S$ 落在停顿处且右片首句首字即与左片对齐（`pairs[0]==(0,0)`），直接从右片首句全量接管（`u=0, v=0`）；否则在 $(S, E)$ 内取越过 $S$ 处跨界句后满足公共静默区间约束且文本对齐的**最早**同步句界 $(u, v)$ 交接（$L[:u] + R[v:]$）；**L2 单侧超长融合 cue**：一侧为跨满重叠区的超长 cue、另一侧有正常断句时，按对齐锚点切开超长 cue 并**直接借用对侧真实声学句界时间戳**（不做全句插值）；**L3 双侧同时超长 cue**：两侧均无内部句界时，在公共重叠子串中间标点处切开，时间戳严格在重叠窗 $[S, E]$ 内有界映射（$t^* = S + \alpha(E-S)$）；**L4 兜底**：文本完全发散时退避中点保守交接并打审计日志；**这不是 CrispASR 否决的 overlap-save**（commit `21777f4` 否的是"重叠区双份保留"）；<br>④ **说话人（已降级为可选 TODO，不阻塞管线）**：说话人识别**不再是合并管线的硬性环节**。**默认行为**：保留 MOSS 各片原生 `[Sxx]` 并按片加前缀落库（如 `S03@2`），仅承诺片内一致性——跨片编号可能漂移（`S08→S28`）或撞号，展示层与 `speaker_map` 对此尽力而为。**跨片全局重打标（TODO，未实现）**：不影响入库流水线；若日后业务需要全局说话人，按 `EXPERIMENTS_ASR.md` §5.10 存档配方实现（CAM++ 组级拼接嵌入 → `p10≥0.16` 单人否决 → `PCA+GMM/BIC` 锚定 → 全区间 `silhouette` 谱聚类），嵌入模型选型见 §5.11；实现时嵌入与组标签可作副产物随 `asr_ver` 所指对象旁路存储；<br>⑤ **护栏**：n-gram 复读环检测（文本与 token 同步剪）；**坍缩检测**——单片输出全员无 `[Sxx]` 标记即判 issue #61 型坍缩（硬切可能把切点落进长停顿、切出带静音尾的片），命中则微调该片边界重转；<br>⑥ **覆盖率断言**：合并后最后一段 `end_ms` 必须覆盖到音频尾部，否则显式标记"部分转写"——静默截断（200 但只覆盖 28%）是该模型确认故障模式（issue #34）；<br>⑦ 实测结果（vlog_doc 590s×4 片 + talk_show 110.2s×4 片 + 3 类超长台词压测，RTX5080）：vlog_doc 基线 364→合并 367 cues、talk_show 基线 33→合并 35 cues，全部 **0 坍缩、0 时间戳回跳、0 接缝重留或漏句**；独立解码存在全文措辞漂移（语义等价非逐字等价）与 speaker 编号漂移 28→23（重打标必要性实锤）——见 `EXPERIMENTS_ASR.md` §5.8；<br>⑧ **断点存储**：段结果落 `upseek-tmp` 对象 `items/{id}/asr/t{task_id}/{idx}.json`，`ASR` 工单 `payload_json` 只留 `{segment_ms, overlap_ms, total_segments}` 参数级状态（分段确定性可重算，无需计划文件；完成集由 `ListObjectsV2(items/{id}/asr/t{task_id}/)` 枚举本派发恢复）——硬前提：**同一 `video_item` 的 ASR 任务只能被一个消费者串行跑完**，由"同槽位至多一行非终态"不变量强约束（claim CAS 只命中当前派发行）（与 `MEDIA` 续传规则一致：并行只发生在条目之间）；合并终稿写 `content/{id}/asr.{ver}.json` 并原子翻牌 `asr_ver`。
| **TBD-11** | **视觉命中与字幕命中的时间轴融合（时间轴展开 RRF）** | 一期**不做融合**：「搜台词」与「搜画面」两个入口各自返回、互不混排，也不产出「音画双命中」。二期方案已存档于 §4.4 末尾（时间轴展开 + 区间重叠合并 + RRF 分数相加 + Per-Video Cap）。注意它与「图文融合搜帧」不是一回事——后者是同一查询内图与文的一次编码。 | **⏳ 二期 TODO**：单入口检索无法满足“同一段落音画互证”需求时再启用 |

---

## 6. 被否决的方案与设计取舍汇总（Rejected Alternatives & Design Trade-offs）

本节按系统的 6 个技术层次，集中列出所有在调研与推演中被否决（或降级为非主力）的方案及其具体淘汰原因。

### 6.1 外部平台接入与音视频采集层

| 被否方案 | 淘汰原因 | 当前定案 |
| :--- | :--- | :--- |
| 下载完整的高码率音视频合成文件（`.mp4` / `.flv`） | 视频流体积大，而 ASR 只需音频、抽帧只需低清画面；下载完整高清合成流浪费数倍带宽与磁盘 I/O | 各平台 `Extractor` 解析分离流：ASR 只拉纯音频流，抽帧只拉 360p 最低清晰度纯画面流 |
| 在 `creator` 表与 `video_item` 表上同时定义 `platform` 列，或将 `platform` 锁死为 `BILIBILI \| YOUTUBE \| LOCAL` 枚举 | 1. 父表与子表同时存 `platform` 违反第三范式（3NF），极易产生“UP主平台与视频平台不一致”的数据打架；<br>2. 系统不长期存原视频，叫 `LOCAL` 严重误导；且锁死枚举无法支持用户手动上传抖音/播客等任意其它平台的视频归档 | `platform` 作为开放字符串（如 `bilibili` / `youtube` / `other`）**仅挂在 `creator` 账号表上**，`video_item` 通过 `creator_id` 继承所属平台，自身不重复存 `platform` |
| 引入原平台进度条雪碧图（B 站 `videoshot` / YouTube `storyboard`）做命中帧缩略图预览 | 1. 平台雪碧图每隔 5~10 秒才粗略截一帧，与实际命中的 PPT/画面秒数经常错位；<br>2. B 站部分视频无 `videoshot` 且有防盗链，YouTube `storyboard` 携带 `sqp/sigh` 加密签名几小时即 `403` 过期，而手动上传或 `other` 平台视频根本没有雪碧图 | 彻底砍掉 `videoshot / storyboard` 机制；统一由 `Extractor` 下载视频封面（手动上传则取首张非黑屏关键帧）永久存入 `upseek-perm` 的 `cover_key` |
| 只要检测到视频网站有原生 CC/AI 字幕就跳过下载音频流与自建 ASR，或把 CC 字幕与 ASR 塞进同一列互相覆盖 | 1. 平台通用自动字幕未注入领域热词，专有名词同音错字多，且部分 CC 轨实为歌词轨；<br>2. 平台字幕没有说话人标签（说话人识别虽已降级为可选项，ASR 附带的片内标签仍是免费副产物）；<br>3. 若入库完即删音频流，事后根本无法“随时无流重跑 ASR” | **不论有无 CC 字幕，入库时默认一律拉取音频流跑自建 ASR（热词增强）**；CC/ASR 分别落 `upseek-perm` 对象并置 `cc_ver`/`asr_ver`，在 Bleve 索引中以 `:cc` / `:asr` 独立建档 |
| 直接用 HTTP 客户端裸爬 YouTube 页面，或让 `yt-dlp` / `BBDown` 直接黑盒落盘下载音视频文件 | 1. 裸爬 YouTube 极易触发机器人校验与动态 JS `signatureCipher` 失败；而让外部工具直接下载落盘到本地目录则无法接入 Go 统一的 `8MB Range` 分片断点续传与 S3 Multipart 合成；<br>2. 经查证 **`nilaoda/BBDown`**（C# 命令行工具）源码与 `json-api-doc.md`：`BBDown` **不支持**类似 `yt-dlp -J` 的结构化 JSON 直链导出（其 `--only-show-info` 仅打印人类可读的控制台文本，而 `BBDown serve` 模式仅支持将文件黑盒下载到本地磁盘 `WorkDir`，不暴露分 P 列表、字幕 JSON 或 DASH `baseUrl`）；且 B 站 Web 端 WBI 签名本身仅为固定的 64 位重排表 + `MD5`（Go 标准库 35 行代码即可原生实现） | • **YouTube**：将 `yt-dlp --dump-single-json --skip-download` 封装为 `YouTubeExtractor` 内部直链解析器；<br>• **Bilibili**：`BilibiliExtractor` 直接用 Go 标准库 `net/http` + 原生 WBI 签名请求 5 个 JSON 接口；<br>• 两平台拿到解密/签名后的 CDN 直链后，统一交由 Go 按 `8MB Range` 分片拉取经 S3 Multipart 写入 `upseek-perm` |
| 输入 UP 主主页后全量自动抓取其所有历史视频，或在入库时对所有视频自动调用大模型生成总结 | 全量抓取极易触发平台 `-352` 风控封禁；而批量归档时自动调 LLM 总结会白白烧掉海量 Token 并触发 `429` 限流 | 拉取投稿列表后由用户手动勾选指定视频（限制单次上限 $N$ 期）；**入库仅自动建双路索引，AI 总结改为用户在详情页按需点击触发** |

### 6.2 视觉与跨模态表征模型层

| 被否方案 | 淘汰原因 | 当前定案 |
| :--- | :--- | :--- |
| 传统独立双塔模型（`SigLIP 2` / `OpenCLIP` / `CLIP`） | MMEB-V1 细粒度图文问答（`I-QA`）仅 `8.40 ~ 10.90` 分 `[榜单实测]`；缺乏画面中文 PPT/代码/公式的 OCR 理解能力；全局池化存在“背景统治效应”，局部裁剪子图搜全图（`I-VG` `53.3 ~ 59.5`）远逊于指令感知的 VLM 表征模型（`94.03 ~ 95.17`） | 采用基于 `Qwen3.5-2B` 的 VLM 表征模型 **`tencent/WeMM-Embedding-2B`**（MMEB-V2 总分 `77.94`，`I-VG` `94.03`） |
| 端侧亚十亿参数轻量模型（`google/embeddinggemma-2` 0.44B）作为主力 | 在教程视频检索（`YouCook2` `17.08` vs `46.43`）、复杂文档问答（`ViDoRe_docvqa` `36.60` vs `60.22`）和局部框定位（`MSCOCO` `63.20` vs `88.60`）上落后 2B 模型 20~30 分 `[榜单实测]`；无独立 GPU 时调用云端 API 比跑本地 CPU 0.44B 模型精度高且零本地算力开销 | 仅保留为极端离线无网 CPU 环境的理论参照；无 GPU 环境直接切换云端百炼 `qwen3-vl-embedding` API |
| `Ovis-VL-Embedding-2B` 或开源 `Qwen3-VL-Embedding-2B` 作为本地第一主力 | `Ovis-VL-2B` 仅支持固定 2048 维输出、不支持原生 MRL 降维 `[官方文档]`，且视频检索（`V-RET` `56.87` vs `63.41`）低于 `WeMM-2B`；开源 `Qwen3-VL-2B` 在 MMEB-V2 总分（`73.25` vs `77.94`）和子图定位（`RefCOCO-M` `82.50` vs `93.00`）上全面落后 | 锁定原生支持 MRL（`256d` 保留 98.7% 性能）且视频/图文均衡领先的 **`WeMM-Embedding-2B`** |
| 多向量迟交互模型（`ColPali-v1.3`） | 每张视频帧输出数百至上千个 Patch 向量（MaxSim 检索），向量库内存与存储膨胀数十倍；且严重偏科文档截图，在通用图像（MMEB-V2 `Image` `34.89`）与视频（`Video` `28.23`）上得分极低 `[榜单实测]` | 采用单向量稠密表征 + MRL 截断（每簇仅存 1 条 `256/512` 维 Medoid 代表帧向量） |
| 上一代 2B 指令微调表征模型（`VLM2Vec-V2.0-Qwen2VL-2B` / `gme-Qwen2-VL-2B`） | 动态视频检索能力薄弱（MMEB-V2 `Video` 分榜仅 `33.59 ~ 34.67` 分，`YouCook2` 仅 `7.90 ~ 10.63` 分）`[榜单实测]` | 采用新一代 `WeMM-Embedding-2B`（`Video` `70.82`，`YouCook2` `46.43`） |
| 额外部署独立 OCR 管线（如 `PaddleOCR` 对抽帧全量识别并入倒排索引） | 1. `WeMM-Embedding-2B` 已内建极强图文读取能力（`VisDoc` `80.75`，`SlideVQA` `96.41`）；<br>2. 视频帧含大量平台水印、弹幕贴纸、游戏 HUD 数字与底部重复硬字幕，全量 OCR 入库会严重污染台词倒排索引的信噪比；<br>3. 对数百张帧跑检测+识别增加额外推理耗时与维护负担 | 不引入独立 OCR 模型；PPT/课件文字直接通过视觉向量跨模态检索 |
| 不同 Embedding 模型（如 `Qwen3-VL-8B` vs `2B` vs `WeMM-2B`）向量在同一 Collection 无守卫混存，或切换模型时不记录产出空间标签 | 1. 即使同系列 `8B` 与 `2B` 均用 MRL 截断至 256 维，因独立训练存在正交旋转不确定性，向量空间完全不兼容；混存后同一查询会命中异源向量且不可区分，比显式失效更脏；<br>2. 不标空间标签则切模型后无法判断哪些条目还能被查 | `ai.visual.config` 运行期切换本身是合法操作（改 `active_model` 即热生效）：**一空间一 Collection**（`visual_frames_{space}`），写/查只走 `active_model` 条目，`video_item.visual_model` 如实落戳产出空间；切换后旧空间条目派生 `OUTDATED`（读时计算、零全表更新、翻回即恢复），重跑 `VISUAL` 工单即迁入新空间 |
| 盲目假设 `WeMM-Embedding-2B` 有公有云 Serverless API，或用 OpenAI `/v1/embeddings` 格式直接调阿里云百炼多模态向量 | 1. 经查证，`WeMM-Embedding-2B` 目前无公有云按量付费 API，仅支持本地 GPU（`vLLM --runner pooling` / `Xinference`）部署（在线 Serverless 可选硅基流动 `Qwen/Qwen3-VL-Embedding-8B` 或百炼 `qwen3-vl-embedding`）；<br>2. 百炼多模态向量不支持 OpenAI 兼容接口，且单次请求硬限制最多 **10 张图片**（超 10 张直接报 `400`）`[官方文档]` | `batch_size` 作为 `ai.visual.config` 条目字段运行期供给（本地 `vLLM` 条目 `32`，百炼条目 `10`），`EmbeddingProvider` 按条目 `driver` 分发各自协议的原生请求格式与 `Task Prompt` 注入逻辑 |
| 采用 `CC-BY-NC-4.0` 等限制性协议的模型（如 `jina-embeddings-v5-omni`） | 带有非商业限制条款，存在开源合规瑕疵 | 全链路模型统一限定为 **Apache-2.0** 协议 |
| 逐字沿用官方 MMEB 的 query / document 指令模板 | 官方每个数据集一句，其中 `fashion`、`day-to-day`、`news`、`Wikipedia` 等词描述的是该数据集自己的候选域，换到 B 站视频帧语料属于噪声甚至误导；可迁移的只有“关系动词 + 目标域”这一层结构 | 三条指令自定：候选帧 `Describe the visual content of this video frame.`、图搜帧 `Find the video frame that contains this cropped region.`、文搜帧 `Find the video frame that matches this description: {text}`（见 4.4） |

### 6.3 音频表征与语音转写分离层（ASR & Diarization）

| 被否方案 | 淘汰原因 | 当前定案 |
| :--- | :--- | :--- |
| 直接对音频流计算 Audio Embedding 向量（如 `CLAP`、`LCO-Embedding-Omni`、`Ovis-Omni` 音频塔）来检索台词 | 1. MAEB / MMEB-Audio 榜首模型在跨模态音频检索上准确率仅 `30% ~ 50%`，且单次音频上限仅 30 秒 `[榜单实测]`；<br>2. 音频向量无监督聚类几乎失效（MAEB `Clust` 榜首仅 `1.7%`，最高 `CLAP` 仅 `22.7%`），无法做质心压缩；<br>3. 声学特征（BGM、环境音、音色）与精确词汇语义冲突，无法精确定位专有名词与报错码 | 听觉流一律走“平台字幕 / ASR 转写为精确文字 $\rightarrow$ 字符位置倒排索引”，不建音频向量 |
| 传统 `Whisper-Large-v3 + pyannote.audio` 级联方案 | 中文测试集字错率（`CER` `12.15%`）劣于 `SenseVoice-Small`（`7.81%`）与 `Paraformer-zh`（`9.89%`）`[官方文档]`；纯 CPU 推理极慢（RTF `> 1.50`）；且无原生说话人分离，外挂 `pyannote` 在长播客中易发生跨窗口说话人漂移 | 统一通过 `FunASR` 封装双引擎：`SenseVoice/Paraformer + CAM++` 与 `MOSS-Transcribe-Diarize 0.9B` |
| 在 `MOSS-Transcribe-Diarize` 前外挂外部 VAD 将长音频预先切碎 | `MOSS-Transcribe-Diarize` 依赖 128K 上下文结合语义与音色维持全局说话人标签（`[S01]/[S02]`）一致；外部 VAD 切碎音频会破坏跨片段的说话人身份连续性 `[官方文档]` | 调用 `MOSS` 时整段喂入（官方宣称最长 90 分钟，issue 实测可靠上限约 40 分钟且有静默早停——见 `EXPERIMENTS_ASR.md` §五），仅在非自回归 `SenseVoice/Paraformer` 管线中使用 `FSMN-VAD` |
| 在纯 CPU 环境下强跑自回归 `MOSS-Transcribe-Diarize` | 受限于自回归逐 Token 解码，8 线程 CPU 上 PyTorch RTF 为 `1.23`、`ggml` 移植版 RTF 为 `0.55 ~ 0.78`，且耗时随音频长度非线性增长 `[社区资料]` | 纯 CPU 环境部署时直接配置非自回归 `SenseVoice-Small / Paraformer + CAM++`（CPU 10x~21x 实时速度） |

### 6.4 视觉抽帧与向量空间压缩层

| 被否方案 | 淘汰原因 | 当前定案 |
| :--- | :--- | :--- |
| 固定每秒均匀抽帧并逐帧原样写入向量库，或在全部抽帧算完 GPU Embedding 后再去重 | 1. 口播、PPT 教程等视频存在 70%+ 连续静帧，若不加过滤直接送去算 Embedding 会白白浪费 70% 以上的 GPU 算力或 API 额度；<br>2. 通过 `os/exec` 调 `ffmpeg` 子进程每次需 `fork/exec`、强制全帧 `YUV->RGB` 转换与内核管道二次拷贝 | 第一级在 Go 进程内用 **Cgo `libavcodec` + `unsafe.Slice` 零拷贝原位读取 `YUV420P` 的 $Y$ 亮度平面**，通过 `黑屏剔除 + dHash + SSIM` 在算 Embedding 前直接过滤掉 70%~85% 静帧；第二级再对跨镜头重复机位做高阈值 Medoid 折叠 |
| 固定簇数 $K$ 的 K-Means 聚类 | 不同时长（3 分钟 vs 2 小时）与不同类型（单机位口播 vs 高频切换混剪）视频的真实镜头数差异极大，无法预设固定 $K$ | 采用基于高余弦相似度阈值 $\tau \in [0.90, 0.94]$ 的近重复层次聚簇（超长视频切换为增量在线阈值聚簇） |
| 对簇内多帧向量求算术均值质心（Mean Centroid / Mean Pooling）再重归一化作为簇向量 | 1. **局部特征平滑稀释（Feature Dilution）**：当主讲人走动或 PPT 局部弹窗变化时，求算术均值会把角落的小图表、报错代码等局部高频特征稀释模糊掉，严重损害局部裁剪子图检索（`I-VG`）精度；<br>2. **合成幽灵向量**：均值向量不对应任何一帧真实画面，且多个单位向量的算术均值模长严格 $<1$，需额外重归一化 | 采用 **Medoid（中心代表帧选择）**：直接选取簇内与其余帧平均余弦相似度最高的那一张真实帧向量 $v_{i^*}$ 入库（保留 100% 单帧细粒度特征、天然单位长度无需重归一化、自动避开镜头边缘动态模糊帧） |
| 每个视觉代表帧仅记录单一连续时间区间 `[start_sec, end_sec]` | 教程或访谈视频经常在“主讲人机位”与“PPT 画面”之间反复横跳；单区间会把中间穿插的无关画面全部包裹进去，导致跳转时间失真 | 每个代表帧挂载不连续的多时间段数组 `intervals: [[t1, t2], [t3, t4], ...]` |
| 确定性 `point_id = SHA1("{video_item_id}:{cluster_idx}")`，靠重跑覆盖同一点实现换代 | Qdrant 的点不支持原地修改，`upsert` 撞同一 ID 实际是“写新版本 + 旧版本打墓碑”，旧向量在新点写入那一刻即不可检索，与“翻牌前旧代完整可读”互斥；且簇编号在文档中从未定义，确定性依赖一个不存在的规则 | 随机 UUID + 按代清理的四步换代（写前清本代 → 追加 → MySQL 翻 `visual_ver` → 删非当前代，见 4.1 / 7.3） |
| 确定性 ID 带代次 `SHA1("{video_item_id}:{visual_ver}:{cluster_idx}")` | 重试时聚簇重新计算，簇划分可能变化，上次尝试的点不会被覆盖而遗留孤儿；仍需按代清理兜底，反而多一条对簇编号稳定性的依赖 | 同上：写前先按本代 `filter` 删除 |
| payload 中存 `task_id` 作为代次 | `video_task` 行会被 `task.retention` TTL 删除，删除后该值失去可解释对象；`visual_ver` 是 `video_item` 自身的事实列，TTL 之后仍有效 | payload 字段为 `visual_ver`，并为其建 payload 索引 |
| 把代次过滤下推到 Qdrant 查询 filter（`visual_ver == 当前`） | 一次检索跨多个条目，各条目当前代各不相同，单个 filter 无法表达“各取各自当前代”；拼 `should` 的 OR 子句只在条目极少时可行 | 代次过滤放在检索后的 MySQL join（结果组装本就要按 `video_item_id` 批量取条目，零额外查询） |
| 自建锚点帧雪碧图（把锚点帧拼成网格图，用于拖拽预览缩略图或减少 S3 对象数；平台自带的 `videoshot` / `storyboard` 已在 6.1 否决，此处是自建方案） | 1. 实测（160 长边、WebP q80、10×10 网格；10 个视频 787 s、10,669 锚点）：全锚点覆盖 **22.8 MB**，与原视频 `video.m4s` 合计 **23.5 MB** 持平——视频有帧间预测而静图没有，短片可达 3 倍；<br>2. 按显示用途每 5 秒一张仅 **252 KB**、每 10 秒一张 **154 KB**（约为视频的 1%），省的是对象数而非字节；<br>3. 无论哪种密度都替代不了检索跳转所需的 640 长边锚点图 | 不引入雪碧图对象；锚点图仍按 `items/{id}/frames/t{task_id}/{seq}.webp` 单对象落 `upseek-tmp`（3 天可再生）。将来若真要做预览，按 5 秒网格每视频一张 10×10 即可（全库约 250 KB） |

### 6.5 字幕检索与倒排索引层

| 被否方案 | 淘汰原因 | 当前定案 |
| :--- | :--- | :--- |
| `LIKE '%q%'` 全表扫描 | 无索引加速、无相关性排序，且完全不支持整串未出现时的部分命中 | Go 内嵌 Bleve v2 1/2/3-gram 位置索引 + 连续子串统一打分 |
| 词典分词（IK / Jieba / SmartCN）作为索引召回单位 | 入库与查询切分不一致就会漏召回（如 `小黄龙` 被切为 `小 / 黄龙`，搜 `小黄` 即漏）；互联网新梗新词层出不穷，静态词典永远滞后，且每次更新词典都必须把全库历史视频字幕推倒重建索引才生效 | 彻底摒弃分词词典，按归一化码点序列构建无先验的字符 n-gram 位置索引 |
| 词典分词作为额外加分字段 | 其唯一价值（识别多字组合的稀缺度）已由直接从语料统计的片段 IDF（`TermFieldReader.Count()` 最稀有 n-gram）自然取代，保留词典只增加维护负担 | 不维护词典字段；直接用 `TermFieldReader.Count()` 最稀有 n-gram 计算片段 IDF |
| 固定时间窗口作为检索文档（如 20 秒窗口、5 秒重叠） | 字幕属于分 P 整体，人为切窗口会导致长于重叠区的 query 在跨边界处漏召回；窗口重叠还会导致同一处命中重复出现并扭曲 DF 统计 | 一个分 P 的完整字幕作为一个 Bleve 文档；“一处命中”的时间范围由匹配结果本身动态决定 |
| 中英文分治规则（中文“单字+二元组”、英文“整词+三元组”） | 统一的 1/2/3-gram 已完全覆盖；且英文若只建三元组会导致 `Go`、`AI` 等两字母 query 无法检索 | 中英文、数字、符号共用同一套 1/2/3-gram 规则 |
| camelCase 驼峰拆分召回 | 依赖原文大小写书写习惯，若字幕原文为全小写 `completablefuture` 则拆不出 `future`，导致同一个字符序列因大小写不同而漏召回 | 召回层统一靠小写化后的连续子串匹配（100% 召回） |
| 英文词干提取（Stemming） | 属于语言规则先验；极大连续公共子串匹配（如 `configuring` 与 `configure` 共享 8 字符片段 `configur`）已天然提供大部分词形容错 | 不引入词干提取器 |
| 逆序（负位置距离）直接淘汰 | 顺序约束只在单个连续片段内部成立；query 的不同词项或子块在原文中换序极其常见（如搜 `怎么玩原神`，原文为 `原神新手到底怎么玩`） | 片段内部要求连续保序，不同片段之间允许换序 |
| 仅存单字（`g1`）+ 位置 | 逻辑上虽足以判定任意子串（未被原理性否定），但常用单字倒排表过长，粗召回缺乏区分度 | 增加 `g2 / g3` 作为相邻关系的预建加速层（`g3` 是否保留待基准测试最终确认） |
| MySQL `FULLTEXT` + ngram parser | `ngram_token_size` 为只读启动参数，全局只能取固定一个 $n$ `[官方文档]`；且 SQL 层无法读取命中字符位置、无法实现极大公共片段拼接与自定义打分 | 仅以 `upseek-perm` 字幕对象（`cc_ver`/`asr_ver` 所指）存分 P 完整字幕底稿，检索交由内嵌 Bleve v2 |
| 将单期视频字幕拆成上千行存入 MySQL `subtitle_segment` 明细表 | 1000 期视频会产生百万行碎片记录；建索引与 LLM 总结每次都要 `SELECT` 上千行重新拼接；且检索命中时原本可在内存对偏移数组做微秒级二分查找，拆表反而导致多余的 SQL 查询 | 砍掉多行字幕表，每个分 P 的字幕以 `upseek-perm` 中 `content/{id}/{cc|asr}.{ver}.json` 独立对象存储（唯一事实源），由 Go 在内存 `otter` L1 缓存中维护 `anchors` 数组进行微秒级二分定位秒数与说话人 |
| 字幕底稿留 MySQL `MEDIUMTEXT` 大字段（旧 `video_content` 方案） | 1. 底稿是流水线产物而非元数据，与媒体流/封面同性质，S3 才是产物归处；<br>2. `MEDIUMTEXT` 走 InnoDB off-page 存储并不省空间，反而拖宽备份与 binlog，且让 `video_content` 沦为"为大字段而存在的副表"；<br>3. 挪走后小字段可直接并入 `video_item`，冷热分离的拆表理由消失 | 流水线产物 JSON 全部迁移 `upseek-perm` 的 `content/{id}/` 前缀——字幕 `cc|asr.{ver}.json` 与导读 `summary.{ver}.json` 对象按产出任务行 id 命名、不可变，翻牌 `cc_ver`/`asr_ver`/`summary_ver` 版本戳即切换版本（指针与状态同列）；仅 `description` 等源站元数据并入 `video_item`，`video_content` 表删除 |
| Elasticsearch / OpenSearch 独立集群 | 虽然支持 n-gram 与短语查询，但需逐候选文档读取底层词项位置流做极大公共片段聚合，在 ES 中需写自定义插件或跨网络拉回海量位置数据，且额外增加集群运维开销 | 采用 Go 进程内嵌 Bleve v2，直接通过 `TermFieldReader` 读取 `TermFieldDoc.Vectors` |
| Meilisearch | 中文切分底层由 `charabia` 调用 `jieba` 完成 `[官方文档]`，本质仍是词典分词，无法替换为纯字符 n-gram；且其桶式排序规则固定（`words → typo → proximity → …`）`[官方文档]`，无法实现片段 IDF 自定义打分 | 放弃 Meilisearch |
| Qdrant 内置全文索引 | 定位于向量检索时的 Payload 过滤，缺乏暴露底层字符位置流与自定义片段打分的接口 | Qdrant 仅存视觉代表帧向量，不承担字幕倒排检索 |
| 从零手写磁盘倒排索引 | 需要重复造轮子实现跳表压缩、段合并（Segment Merge）、文档删除与崩溃恢复，工程收益低 | 复用 **Bleve v2 (`scorch/zapx`)** 底层存储与位置读取接口，仅自研上层归一化、20 行 `RuneNGramTokenizer` 与连续子串打分器 |
| 直接使用 Bleve 内置 `single` Tokenizer + `analysis/token/ngram` Filter | 查证 Bleve 源码发现内置 `NgramFilter` 切出的所有 n-gram 均共用父 Token 的 `Position = 1` `[源码核实]`，导致短语查询无法判断相邻位置关系 | 自定义实现 `analysis.Tokenizer` 接口的 `RuneNGramTokenizer`，按 `[]rune` 下标赋予 `Position = i + 1` |
| 将 CC 与 ASR 拆成两个独立的 Bleve 索引目录，或按时间戳重叠强行缝合两轨 | 两个目录需要重复维护、查询及跨库结果合并；两轨不同的断句、歌词或翻译内容也不应嫁接说话人标签 | 一个目录、两个独立文档，以 `track` 过滤并统一按字幕文档统计 IDF；不声称加入 CC 后所有词项 DF 等比例变化，不跨轨缝合 |
| 繁转简启用词组表，或做单字等价类坍缩 | 词组转换依赖上下文，截断 query 后可能与全文映射不一致；合并多候选等价类会将 `画/划`、`像/象`、`链/炼` 等不同简体字误合并 | 仅用 `TSCharacters.txt` 首候选做上下文无关的单字转换；完整召回保证以归一化序列为准，用词差异由部分匹配处理 |

### 6.6 多模态融合、存储选型与工程交付层

| 被否方案 | 淘汰原因 | 当前定案 |
| :--- | :--- | :--- |
| 对字幕文本也构建稠密 Embedding 向量库 | 双倍向量编码与内存开销；且用户搜字幕的核心诉求是精确台词、梗、报错码与专有名词，字符位置索引在字面召回与精确时间戳定位上远比稠密向量可靠（同义改写由视觉跨模态路及 AI 摘要补充） | 仅对画面建向量库、仅对字幕建 Bleve 位置倒排索引 |
| 引入重型多模态 Cross-Encoder Reranker 二次重排 | 对召回的数十个视频片段实时抽帧送入多模态大模型做 Cross-Attention 重排，单次查询延迟高达数秒，无法满足实时检索体验 | （二期）采用轻量的“时间轴展开 RRF（Unrolled Temporal RRF）”在毫秒级完成音画双路融合；一期先做路径分离，见 §4.4 TODO |
| 传统文档级（视频级）RRF 融合 | 传统 RRF 仅按 `doc_id`（整期视频）合并名次，会丢失视频内部的时间轴信息，无法区分“画面在 01:20 命中、台词在 45:00 命中”与“01:20 音画同时命中” | （二期）先将视觉代表帧（Medoid）挂载的不连续时间段展开为候选窗口，再与同一 `video_item_id` 下的字幕命中区间按时间重叠（$\le \Delta t$）碰撞合并并叠加 RRF 分数；一期不融合 |
| 向量数据库选用 Milvus Standalone、Weaviate、Chroma 或 PostgreSQL `pgvector` | 1. `Milvus (v2.6)` 标准部署依赖 `etcd + MinIO` 共 3 个容器、要求显式 `LoadCollection` 常驻内存且空载有常驻 CPU 轮询开销，旧版 `milvus-sdk-go/v2` 也已废弃；<br>2. `Weaviate` 的 Go SDK (`v5.7`) 仍以 GraphQL 为主，gRPC 搜索仅处于 Experimental 阶段；<br>3. `Chroma` 不支持嵌套数组型 Metadata（无法存 `intervals`）且无官方 gRPC Go SDK；<br>4. 关系库已选定 MySQL 8.4，若为 `pgvector` 再引入 PostgreSQL 会造成关系库双栈割裂 | 选用 Rust 单二进制容器、支持 `mmap` 按需读盘、Filterable HNSW 与原生嵌套 JSON Payload 的 **`Qdrant` (`v1.20.0` + `qdrant/go-client v1.20.0`)** |
| 提供原片在线播放/下载、抽帧原图永久保存或完整逐字稿导出 | 触碰版权与平台服务条款（ToS）红线 | 原片仅作内部处理素材永久存入 `upseek-perm`（`media/{id}/`，不暴露对外访问接口）；抽帧原图与向量分片属可再生产物入 `upseek-tmp` 按 Lifecycle `3d` 自动清理；字幕接口仅返回 $\le 80$ 字 Snippet，点击直接跳转原视频归还流量 |
| 用裸本地临时目录 `/tmp` 无检查点跑完全链路，或选用 MinIO 作为对象存储 | 裸 `/tmp` 在中途报错或跨机部署时无法断点续传，重跑会反复请求 B 站/YouTube 触发 `-352` 风控，且失败孤儿文件需手写定时任务清理；MinIO 已改为强传染性的 **AGPLv3** 协议且社区版阉割了管理功能 | 选用 **Apache-2.0** 协议的 **SeaweedFS**（Haystack 小文件合并存储 + S3 Gateway 标准协议 + Bucket Lifecycle `3d` 自动过期）配合四步入库流水线与 Batch 级断点续算 |
| 本地开发期将 Python AI 推理服务强行封装在 Docker 容器内运行 | 本地调试需频繁处理宿主机 GPU/CUDA 驱动直通、`FFmpeg`/`yt-dlp` 调用及数 GB 的 HuggingFace/ModelScope 权重缓存挂载，容器内热重载与排障效率低 | 状态与对象存储中间件（MySQL/Redis/Qdrant/SeaweedFS）用 `Docker Compose`；Python 推理在开发期用宿主机 **`uv`** 直接运行，交付期再通过多阶段 `Dockerfile` 打包 |
| 让 Python 推理进程直接消费 RocketMQ 任务并同时引入 `UPSEEK_AI_CALLBACK` 回执队列 | 若让 Python 消费 MQ 却又不让其直连数据库，会导致每个 Batch 都需要在两个 MQ Topic 与临时结果文件之间来回倒手；而若让 Python 直连数据库又会导致表结构与业务状态机在 Go/Python 两端撕裂 | **由 Go 独占 RocketMQ 生产与消费编排**，Python 退化为 100% 纯粹的无状态 HTTP/gRPC 模型推理服务（仅暴露 `Embed` 与 `Transcribe` 算子接口） |
| 断点续跑检查点独立建分片明细表 / 阶段产物表、存 Redis、或存入 SeaweedFS | 1. 分片明细拆表要么 EAV 要么多张表，且单视频产生上百行碎片；<br>2. Redis 违反自身"不双写 MySQL 业务状态"分层，不能充当重启后断点续传的权威进度；<br>3. 检查点整体存入 SeaweedFS 使"关于产物的元数据"依赖产物存储本身形成循环依赖，且每次进度推进多一次远端读写 | 检查点随工单存 **`video_task.payload_json`**（每任务一行，异构形状自然落在各自 JSON 列）；**分片明细与完成集不入检查点**，以 S3 服务端状态为权威（`ListParts` / `ListObjectsV2` / `HeadObject`），负载仅留 `upload_id` 句柄、产物 key 与计划级参数 |
| 在 `video_item` 上以 5 列过程状态机（`PENDING/PROCESSING/READY/FAILED`）+ 单体 `checkpoint_json` 承载执行态（旧方案） | 1. **资产可用性与作业执行态混为一谈**：重跑已 `READY` 的 ASR 必须把状态打回 `PROCESSING`，期间线上可用资产被误标为不可用，重跑失败还会连累旧资产亮 `FAILED`；<br>2. 多条并行分支挤在同一 `checkpoint_json` 列靠 `JSON_SET` 局部更新互避，读改进度与错误要解析整块 JSON；<br>3. "同一 video_item 仅一个同型任务"只能靠纪律约束而非唯一键强制；<br>4. 停滞扫描（`UPLOADING + updated_at`）挂在宽表上 | **`video_item` 收窄为纯事实表**（`*_ver` 三值事实：`NULL`=未判定、`0`=终态NONE、`>0`=存在且值=产出任务行 id；另有 `norm_version`/`visual_model`）；执行态与断点负载剥离为 **`video_task` 派发履历表**（行=一次派发、行 `id` 即版本戳；`payload_json` 收编原 `checkpoint_json` 各分块）；重跑期间旧资产持续可读，新产物按新派发行 id 命名独立对象、完成时原子翻牌 |
| 工单行"成功即删、收尾建行"的运行期建图模型 + worker 侧收尾（v0.12 形态） | 1. **完成证据随删行销毁**：join 前驱只能从"行不存在"推断，与"从未建行"不可分辨，无 `*_ver` 落戳的 markless 节点（`FRAMES`）连旁证都没有；<br>2. **DAG 实例从未建行**："该有哪些节点"靠收尾时逐段推导，重跑中间节点时下游行已删、牵连范围与依赖次序无据可查；<br>3. **`*_ver` 二值语义不闭合**：`0` 同时压了"未定/在途"与"终态无"两种事实，`video_item` 必须 JOIN 工单才能区分，违反资产表自足；<br>4. worker 各自收尾使图迁移分布式散落，join 须"后到者点火"分布式推理；`done_at` 标记+`SKIP LOCKED` 轮询编排属过渡补丁（产物存在性即持久完成证明，标记列冗余；进程内 Go channel 只在单进程内存内有效，worker 与编排组件可能分属不同进程/机器，完工通知必须走 MQ） | **`video_task` 升级为派发履历**（行=一次派发：建档事务一次建全、六态 `WAITING|PENDING|RUNNING|FAILED|DONE|CANCELLED`（回退两处：记录重试 `FAILED` 成员按输入定论重落位、`init` 同文件续传 `FAILED→RUNNING`）、`DONE`/历史行常驻留证、行 `id` 自增天然充当版本戳、新派发追加新行）+ **`CG_GO_ORCH` 编排消费者收 `TASK_DONE` 统一收尾**（翻 `*_ver`+置 `DONE`+`WAITING→PENDING` 提拔，零建行零删行；`video_item` 行锁串行化全部收尾使 join 恰由后到者点火一次）；`PENDING` 恢复严格"就绪待跑"语义，重跑作用域按派生闭包确定 |
| 图 + 文分别检索，再合并两路分数 | 两条路的分数量级不同（实测图搜帧约 `0.78`、文搜帧约 `0.55`），先检索再合并需人为定权；而模型本身支持图文作为同一输入项联合编码 | 图文融合为**一个输入项、一次编码、一个向量、一次检索**（见 4.4.3） |

---

## 7. 全链路持久化存储模型与索引结构规范（DDL & Schemas）

系统中所有会落盘（含临时暂存与消息持久化）的数据分布在 5 个组件中：**MySQL 8.4**、**Bleve v2 倒排索引**、**Qdrant 向量库**、**SeaweedFS 对象存储** 以及 **Redis / RocketMQ 5.x**。以下为完整落盘规范。

---

### 7.1 MySQL 8.4 完整建表 DDL 与索引设计（5 张表，资产/工单分离）

统一使用 `InnoDB` 引擎与 `utf8mb4` 字符集，普通文本默认 `utf8mb4_0900_ai_ci`；**`platform_uid / external_id / part_id` 使用 `utf8mb4_0900_bin` 精确比较**，不能把大小写不同的 YouTube ID 判为同一标识。**全库不声明 `FOREIGN KEY` 约束**：`creator_id / video_item_id / created_by` 均为裸关联列，引用完整性由应用层保证——下架删除时须在同一事务边界内删 `video_item` + `video_task` 行并清理 S3 对象。全库共 **5 张表**：`sys_user`（用户与角色）、`creator`（创作者账号）、`video_item`（**纯事实表**：分 P 元数据 + 资产事实 `*_ver` 三值——`NULL`=未判定、`0`=终态NONE、`>0`=存在且值=产出任务行 id）、`video_task`（**派发履历表**：行=一次派发任务，含断点负载 `payload_json`）、`sys_config`（**运行期配置 KV 表**：AI provider、平台凭据与限流旋钮）：

```sql
-- 0. 系统用户表（配合 Redis Session 实现轻量 RBAC 鉴权）
CREATE TABLE sys_user (
    id            BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '用户主键',
    username      VARCHAR(64)     NOT NULL COMMENT '登录用户名',
    password_hash VARCHAR(255)    NOT NULL COMMENT 'bcrypt 密码哈希',
    role          VARCHAR(16)     NOT NULL DEFAULT 'MEMBER' COMMENT '角色: ADMIN | MEMBER | VIEWER',
    status        VARCHAR(16)     NOT NULL DEFAULT 'ACTIVE' COMMENT '状态: ACTIVE | DISABLED',
    created_at    DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at    DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    UNIQUE KEY uk_username (username)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='系统用户与角色权限表';

-- 1. 创作者账号表（平台属性归属于账号，非锁死枚举）
CREATE TABLE creator (
    id           BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '内部主键',
    platform     VARCHAR(32)     NOT NULL DEFAULT 'other' COMMENT '开放平台标识(非死枚举): bilibili / youtube / douyin / other 等',
    platform_uid VARCHAR(128) COLLATE utf8mb4_0900_bin NOT NULL COMMENT '平台侧账号标识(区分大小写): B站mid / YouTube channel_id / 自定义标识',
    name         VARCHAR(128)    NOT NULL COMMENT '创作者昵称',
    avatar_key   VARCHAR(255)    NOT NULL DEFAULT '' COMMENT 'upseek-perm中的头像对象key(无Lifecycle，解决B站防盗链与YouTube外网不可达;由FETCH_MEDIA经closeTask回填)',
    space_url    VARCHAR(512)    NOT NULL DEFAULT '' COMMENT '主页链接',
    created_at   DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at   DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    UNIQUE KEY uk_platform_uid (platform, platform_uid),
    KEY idx_name (name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='创作者账号主表';

-- 2. 视频与分 P 归档主表（纯资产表：通过 creator_id 继承 platform；过程态/断点在 video_task，本表仅存终态与指针）
CREATE TABLE video_item (
    id              BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT COMMENT '分P内部唯一主键(全局 video_item_id)',
    creator_id      BIGINT UNSIGNED  NOT NULL COMMENT '关联 creator.id (所属平台由 creator.platform 唯一决定)',
    external_id     VARCHAR(128) COLLATE utf8mb4_0900_bin NOT NULL COMMENT '外部视频标识(区分大小写): BV号 / YouTube ID / 上传生成标识',
    part_id         VARCHAR(64) COLLATE utf8mb4_0900_bin NOT NULL COMMENT '平台原生分P标识(区分大小写): B站恒取真实cid(单P=pages[0].cid,CC接口与iframe播放器均消费)；无分P概念的平台(YouTube/无外链上传)取external_id本身(整视频即唯一分P,保证uk非空可判重)',
    page_no         INT UNSIGNED     NOT NULL DEFAULT 1 COMMENT '分P序号(从1开始)',
    ingest_mode     VARCHAR(16)      NOT NULL DEFAULT 'URL_FETCH' COMMENT '当前媒体来源: URL_FETCH(源站拉取) | FILE_UPLOAD(用户上传)，补传时更新',
    created_by      BIGINT UNSIGNED  NOT NULL DEFAULT 0 COMMENT '发起归档的用户 ID (关联 sys_user.id)',
    title           VARCHAR(256)     NOT NULL COMMENT '视频主标题',
    part_title      VARCHAR(256)     NOT NULL DEFAULT '' COMMENT '当前分P子标题',
    description     TEXT             NULL     COMMENT '视频简介原文(详情页展示，GENERATE_SUMMARY时提供给LLM作摘要背景与说话人身份推断依据；由Extractor拉取写入)',
    tags_json       JSON             NULL     COMMENT '视频标签数组，如 ["Redis","分布式锁"]',
    duration_sec        INT UNSIGNED     NOT NULL DEFAULT 0 COMMENT '当前分P时长(秒): URL条目由Extractor建档时填;上传条目初值0(未知)由FRAMES探测经closeTask回填',
    pub_time            DATETIME         NULL     COMMENT '视频发布时间',
    cover_key           VARCHAR(255)     NOT NULL DEFAULT '' COMMENT 'upseek-perm中的封面图对象key(无Lifecycle，由Extractor拉取转存或FRAMES首帧生成,键经closeTask回填)',
    source_url          VARCHAR(512)     NOT NULL DEFAULT '' COMMENT '绑定的外部原视频跳转URL(建档时规范化的既定事实,去追踪参数；url_/other类external_id为单向哈希无法反解,原链仅存于此列;up_无外链为"")',
    extractor_meta_json JSON             NULL     COMMENT '特定平台Extractor私有元数据(供Extractor渲染跳转链接/内嵌播放器)',
    -- 资产事实区(三值事实: ver 指向的任务行可能已被 task.retention 清理,此时仅作不透明版本号; NULL=未判定(管线未给出答案,含在途/待重试/未触发一切未定情形),0=终态NONE(该次产出确认无,供消费方当"确定没有"读,不阻重做翻成>0),>0=存在(值=产出它的任务行 id)。事实自足,video_item 对 video_task 零依赖)
    media_ver           BIGINT UNSIGNED     NULL COMMENT '三值: NULL=未判定;0=终态NONE;>0=READY,值为产出任务行id；媒体路径固定 media/{id}/{audio,video}.m4s 不随派发改名(CompleteMultipartUpload 原子换对象)',
    cc_ver              BIGINT UNSIGNED     NULL COMMENT '三值: NULL=未判定(无凭据/平台无字幕接口，未尝试);0=终态NONE(确认无CC:平台明确为空,或结构上不会有,如上传条目);>0=READY→content/{id}/cc.{ver}.json(ver=该媒体包任务行id，与 media_ver 同源)',
    asr_ver             BIGINT UNSIGNED     NULL COMMENT '三值: NULL=未判定;0=终态NONE(无音轨/无语音合法空轨,空产物不落盘);>0=READY→content/{id}/asr.{ver}.json(ver=产出任务行id)',
    visual_ver          BIGINT UNSIGNED     NULL COMMENT '三值: NULL=未判定;0=终态NONE;>0=READY(值=产出任务行id,Qdrant点payload落此戳)；构建模型空间见 visual_model',
    summary_ver         BIGINT UNSIGNED     NULL COMMENT 'NULL=未生成;>0=READY→content/{id}/summary.{ver}.json(ver=产出任务行id;内含overall_summary/chapters/speaker_map);0 保留未用——导读一旦触发必产出一份产物，不存在“确认没有”的终态',
    norm_version        INT UNSIGNED     NOT NULL DEFAULT 0 COMMENT '当前已建字幕索引的归一化与n-gram规则版本号(未建索引为0，用于字幕索引失效与自愈检查)',
    visual_model        VARCHAR(64)      NOT NULL DEFAULT '' COMMENT '当前已建视觉向量的产出空间标识(ai.visual.config的models key,如 wemm_2b_2048d；与激活条目不一致时对外派生OUTDATED)',
    created_at      DATETIME(3)      NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at      DATETIME(3)      NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    UNIQUE KEY uk_creator_ext_part (creator_id, external_id, part_id),
    KEY idx_creator_pub (creator_id, pub_time DESC),
    KEY idx_created_by (created_by) COMMENT '我的归档按用户过滤'
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='视频分P归档主表(纯资产:元数据+资产版本戳;执行态在video_task)';

-- 3. 任务派发记录表（行=一次派发：建档一次建全管线节点，新派发按作用域追加新行；记录级动词=重试(FAILED 成员按输入定论重落位、同 id 续跑)/取消(全部非终态行原子置 CANCELLED)/清除(删终态记录)；行常驻作履历，终态记录按 `task.retention` TTL 清理；条目下架级联清。行 id 即该次产物的版本戳）
CREATE TABLE video_task (
    id            BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT COMMENT '派发记录主键=产物版本戳(*_ver 存此值,产物键按此命名)',
    video_item_id BIGINT UNSIGNED  NOT NULL COMMENT '关联 video_item.id',
    task_type     VARCHAR(16)      NOT NULL COMMENT '节点类型: MEDIA(上传/拉流，含封面/音视频流/CC字幕整个媒体包) | FRAMES | ASR | INDEX(双轨字幕索引) | VISUAL | SUMMARY(自动总结开启时为入库 DAG 末位节点，前驱 {VISUAL,INDEX})',
    group_id      BIGINT UNSIGNED  NOT NULL COMMENT '派发组标识=组内首行(入口行)id,首行自指(建行事务内插首行后回填);一次派发事件聚合为一条任务记录(后台任务列表=id=group_id的行)',
    status        VARCHAR(16)      NOT NULL COMMENT 'WAITING(等输入定论:建行/重试落位) | PENDING(依赖已清=就绪待跑,对账只读此态) | RUNNING | FAILED | DONE(完成证据留存) | CANCELLED(撤销终态:非失败非完成,记录级原子标死)',
    retry_count   TINYINT UNSIGNED NOT NULL DEFAULT 0 COMMENT '本行内重投次数(对应消息attempt与用户重试;MQ at-least-once 重投不产生新行)',
    error_msg     VARCHAR(1024)    NULL     COMMENT '本行最近失败原因(含 dead_letter / UPLOAD_ABORT 等；详情页展示,重试时清除)',
    payload_json  JSON             NULL     COMMENT '该任务断点句柄与计划参数(见7.1规范): MEDIA={driver: fetch|upload, part_size, audio/video:{upload_id,total_size,state}, file_sha256}; FRAMES={manifest_key,expire_at}; VISUAL={provider快照+batch_size,total_batches,expire_at}; ASR={segment_ms,overlap_ms,total_segments}; INDEX/CC/SUMMARY 无断点负载(建行时NULL,单发操作;SUMMARY 认领后负载=provider快照,同§7.1认领快照规则)',
    created_at    DATETIME(3)      NOT NULL DEFAULT CURRENT_TIMESTAMP(3) COMMENT '派发时刻(后台任务历史按此展示)',
    updated_at    DATETIME(3)      NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3) COMMENT '分片落盘/进度推进时刷新，传输停滞判定依据',
    PRIMARY KEY (id),
    KEY idx_item_type (video_item_id, task_type, id) COMMENT '槽位当前行=max(id)查询;同槽位至多一行非终态(不变量由建行/取消的条目行锁事务保证——被新派发超越的旧行恒终态)',
    KEY idx_group (group_id) COMMENT '组内成员行查询(任务记录展开阶段明细)',
    KEY idx_stall (status, task_type, updated_at) COMMENT '停滞扫描仅MEDIA: RUNNING且updated_at超1h阈值(传输停滞;计算型阶段的“死”分两类——未ACK由MQ租约接管兜,已ACK而done丢失由启动RUNNING清扫兜,本列在计算阶段不刷新不代表卡死)')
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='任务节点表(执行态+断点负载;行=DAG节点常驻作履历,终态记录按 task.retention TTL 清理)';

-- 4. 运行期配置 KV 表（AI provider、平台凭据与限流旋钮；单行原子更新+短TTL缓存热生效，不重启）
CREATE TABLE sys_config (
    cfg_key     VARCHAR(128)     NOT NULL COMMENT '配置键(命名空间规则: {域}单key承载该域全部配置，域内按平台/范围分键取{域}.{限定词})',
    cfg_value   JSON             NOT NULL COMMENT '配置值(JSON文档，形状按key规范见下)',
    updated_at  DATETIME(3)      NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (cfg_key)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='运行期配置KV(热生效;凭据脱敏,禁止明文落日志)';
```

* **`video_task.payload_json` 具体结构规范（每条工单独立持有自己阶段的句柄/参数——原 `video_item.checkpoint_json` 单体分块已按任务行拆散，异构形状各归各列，并行分支不再靠 `JSON_SET` 在同一列上互避）。总原则不变：分片明细与完成集一律不入负载——以 S3 服务端状态为权威（Multipart 的 `ListParts`、按前缀的 `ListObjectsV2`、单对象的 `HeadObject`/`GetObject`），负载只留恢复所需的句柄与计划级参数；错误文案入 `error_msg` 列，不再内嵌 `errors` 映射**：
  * **`MEDIA` 工单（媒体传输共用结构）**：两种来源都记录 `part_size = 8388608`（S3 Multipart 要求非末段 ≥5MiB）与每个流的 `{upload_id, total_size, state}` 三要素——对象 key 按 `media/{video_item_id}/{audio|video}.m4s` 约定式生成不落负载，**已完成 part 不落本地映射**（`ListParts` 为服务端权威）。源站通常是分离音视频流，用户上传最初只有视频文件；这些输入差异不改变续传规则，无需独立 Redis 上传会话。
  * **断点写入与恢复**：`init` 时 `CreateMultipartUpload` 登记 `upload_id`；每个 `UploadPart` 成功仅刷新工单 `updated_at`（停滞检测），不写负载；恢复时以 `ListParts(upload_id)` 恢复已完成 part，仅传输缺失 part。全部 part 齐备、大小核对通过后 `CompleteMultipartUpload` 合成对象并经 `closeTask` 翻 `media_ver`；`upload_id` 已失效（`AbortIncompleteMultipartUpload` 回收）时整体按缺失重建新上传。
  * **Lifecycle 与 `expire_at` 语义**：媒体流永久保存于 `upseek-perm`，`MEDIA` 负载**无 `expire_at`**；唯一时限是未完成 Multipart 上传的 `AbortIncompleteMultipartUpload=1d` 会话回收期（由 `weed admin` 调度器每日驱动 `weed worker` 执行，上传停滞判定 `1h` 阈值须远小于它；此外应用层在停滞/换源/删除时主动 `AbortMultipartUpload` 兜底确定时序）。`FRAMES` 负载的 `expire_at` 取最早关键帧对象落盘时间 + `3d`（`upseek-tmp` 内各帧独立 `PutObject` 独立过期；媒体永久后过期只是再生成本，不再是不可恢复损失）。
  * **Lifecycle 定位为泄漏兜底，不参与业务时限**：系统**不定义端到端处理 deadline**——排队与推理时长本身是弹性的（长视频 CPU 推理可数小时），定死会误杀正常任务；现有时限均为**异常检测**而非业务截止：`1h` 传输停滞判定、MQ `attempt` 重试上限与 `invisibleDuration` 租约。`upseek-tmp` 的 Lifecycle 取值（演示默认 `3d`，可配置）仅是经验参照而非硬约束。各阶段消费上游产物前按 `key` 做 `HeadObject` 存在性校验，`upseek-tmp` 产物缺失一律按过期处理从 `upseek-perm` 永久媒体重新生成；`expire_at` 只是免探测的快速估算。
  * **整文件 hash**：用户上传初始化时另记录 `file_sha256`，续传须匹配同一文件的 hash 与大小，`complete` 时由 Go 校验实际整文件内容；更换文件才重置相应上传负载，不能混用旧分片。
  * **`ASR` 工单（分段检查点）**：仅当音频超过 600s 服务上限、走 TBD-10 分段合并时存在。**分段参数与段结果均不落明细**——定长硬切是确定性函数，负载只记 `{"segment_ms": 600000, "overlap_ms": 10000, "total_segments": N}`（段界由参数现算，无需计划文件；工单 `status` 本身即进度态）；每段完成的转写结果 `PutObject` 至 `items/{id}/asr/t{task_id}/{idx}.json`，恢复时 `ListObjectsV2(items/{id}/asr/t{task_id}/)` 枚举本派发的已完成段，缺失 idx 即待办（**tmp 产物键全部带 `t{task_id}` 前缀**：重试同行同 id 天然续跑已写分片，重跑追加新行即换前缀、枚举为空天然清场，旧派发残留由 `3d` Lifecycle 兜底回收）；全部完成后拉齐段结果合并写入 `content/{id}/asr.{ver}.json` 并投 `TASK_DONE`，编排消费者翻牌 `asr_ver`、置 `DONE`。硬前提：同一 `video_item` 仅一个 ASR 消费者串行推进（同槽位至多一行非终态的不变量保证——claim 只命中当前派发行）。
  * **`VISUAL` 工单（批次进度同理）**：`done_batch_keys` 映射废弃——已完成 batch 由 `ListObjectsV2(items/{id}/vec/t{task_id}/)` 枚举本派发 `{batch}.bin` 存在性恢复（`PutObject` 原子可见，不存在半写对象；task_id 前缀防重跑后误认旧派发 batch 为已完成）；负载只留 `batch_size`/`total_batches` 计划参数、`expire_at` 估算与**认领时的 provider 快照** `{space, driver, endpoint, dim}`（取自 `ai.visual.config` 的 `active_model` 条目，防任务中途切活跃导致批间混入不同空间）。
  * **错误文案**：入工单 `error_msg` 列（含 `dead_letter` / `UPLOAD_ABORT` 标记），**每任务单行天然不存在并发互踩**（原 `errors` 阶段名映射废弃）；行常驻，`error_msg` 留存至下次重试/重跑时清除，`READY` 资产永不携带旧错误文案；列表页只读资产终态徽章，错误文本供详情页展示。
  ```jsonc
  // MEDIA 工单 payload_json（媒体传输续传句柄）
  {"part_size": 8388608,
   "audio": {"upload_id": "2~xKq9m", "total_size": 3145728, "state": "COMPLETED"},
   "video": {"upload_id": "4~vB2nQ", "total_size": 18450200, "state": "UPLOADING"},
   "file_sha256": "b94d27b9..."}
  // FRAMES 工单 payload_json
  {"manifest_key": "items/101/frames/t123/manifest.json", "expire_at": 1730086400}
  // VISUAL 工单 payload_json（provider 为认领时 ai.visual.config active 条目快照）
  {"space": "wemm_2b_2048d", "driver": "local_python", "endpoint": "http://gpu:8001", "dim": 2048,
   "batch_size": 32, "total_batches": 2, "expire_at": 1730086400}
  // ASR 工单 payload_json（仅长音频分段时）
  {"segment_ms": 600000, "overlap_ms": 10000, "total_segments": 3}
  ```

* **`sys_config` 键规范（键边界 = 一致性边界 + 消费边界；Go 侧经 `otter` 短 TTL 缓存读取，写后热生效不重启）**：
  * **`ai.{kind}.config`（`kind ∈ {visual, llm, asr}`，每 kind 一文档）**：统一信封 `{ "active_model": "<key>", "models": { "<key>": {...} } }`——`active_model` 与候选 `models` map 同居一文档保证原子翻牌（写接口强制校验 `active_model ∈ models.keys()`，不符即拒）；`models` key = **产出方标识**（视觉路兼作向量空间标识 = `visual_frames_{key}` Collection 后缀与 `video_item.visual_model` 落戳值；LLM/ASR 产物不绑空间，key 仅标识生产者）。条目字段：`driver`（协议分发：`local_python | openai_compat | bailian`）、`endpoint`、可选 `credential`（凭据随行内联，不另立凭据键）、kind 参数（视觉 `dim`/`batch_size`）。**消费规则**：写/查均只走 `active_model` 条目（不做多条目扇出）；工单认领时把激活条目快照进 `payload_json`（在飞任务不受中途切换影响，可能以旧空间落戳——合法，重跑即纠）；管理面写 `ai.*.config` 时逐条目探活端点比对自报模型/参数，不符即拒；`active_model` 悬空或条目缺失/非法时相关工单 `FAILED` 记 `error_msg`。
  * **`extractor.{platform}`（按平台分键）**：平台提取器私有凭据与开关，如 `extractor.bilibili = {"sessdata": "..."}`——登录态热轮换不重启且**可留空**（匿名抓取，CC 轨相应缺位）；已配置而遇 `need_login_subtitle=true && subtitles=[]` 形态时仅记 `SESSDATA_STALE` 日志告警，不落 `FAILED` 工单（详见 8.2）。
  * **`task.retention`（任务履历清理 TTL）**：`{"done_days": 30, "failed_days": 90}`（**经验值，非实测**）——全终态记录超过对应天数即整组删除；起算点 = 记录内最后一行 `updated_at`；每次清扫都读当前值（走 `otter` 短 TTL 缓存，热生效，最迟下一次清扫应用）。清扫在启动与每 24h 各一次（见 §4.5）。
  * **`summary.auto`（自动总结开关）**：`{"enabled": false}`——默认关。**建档事务内读取当前值**（同样经 `otter` 缓存、热生效）并据此决定本轮 DAG 是否烘焙 `SUMMARY` 末位节点；改开关只影响之后新开始的建档，已烘焙的 DAG 形状不变（要补跑走手动触发）。
  * **`search.subtitle.m`（字幕检索取回命中数）**：`{"m": 2000}`——Bleve 单次返回的命中数上限，归组前的候选量。
* **`search.visual.k`（视觉检索取回点数）**：`{"k": 4000}`——Qdrant 单次检索的 `limit`，即归组前的候选点数；调大能归出更多视频，调小降低延迟与网络传输。
* **`ratelimit.{scope}`（每 scope 一键）**：`{"limit": N, "window_sec": W}`——中间件按 scope 各取所需（`login | search | ingest | summary`，语义见 1.4），Redis 计数器与此限额配置分属状态与参数两层。
  * **边界**：禁止把凭据硬编码或塞环境变量；禁止一坨大 `ai.config`（三 kind 无一致性需求，拆开才能单行原子改）；禁止每 provider 一键（会拆散 `active_model`↔`models` 的原子单元）。条目删除只摘除编码器，对应 Qdrant collection 数据留孤儿、手工清理，加回条目即恢复。

---

### 7.2 Bleve v2 纯派生倒排索引结构（以 S3 字幕对象为唯一事实源）

* **设计准则（Pure Derived Index）**：`upseek-perm` 中 `cc_ver`/`asr_ver` 所指字幕对象是字幕文本的唯一事实源（Single Source of Truth）。Bleve 仅承担 **`g1 / g2 / g3` 词项位置倒排索引与检索过滤**，**不开启任何 `Store: true` 字段**（不在 Bleve 中重复存储 `raw_text`、`norm_seq`、`anchors_bin` 或 `case_mask`）；词边界校验、极大公共片段提取与 `Anchors`（含 `spk`、`start_ms`、`end_ms`）二分查找均由 Go 按对象键 `GetObject` 解析并缓存于 `otter` L1 内存中完成（S3 不可用时退化——L1 未命中的条目无法解析底稿，仅命中已缓存视频，与媒体/封面可用性同命运）。
* **底层存储引擎与索引目录**：`scorch`（基于 `zapx` 不可变段文件 + `boltdb` 元数据），进程只打开**当前版本目录** `./data/bleve/subtitles_v{CurrentNormVersion}.bleve`（双轨文档共存于同一索引以共享全库 IDF 统计基数，通过 `track` 字段过滤）。**目录名恒取 Go 代码级常量 `CurrentNormVersion`，不取条目列 `norm_version`**——列是"该条目上次按哪版规则建"的条目戳，只用于 §3.1.3 的触发条件①筛选，不参与路径命名；若按列命名，各条目将散落不同目录，全库共享 IDF 的前提即失效。
* **启动时先删后建**：删除 `./data/bleve/` 下所有版本号不等于 `CurrentNormVersion` 的 `subtitles_v*.bleve` 目录，再打开当前版本目录（不存在则创建）。常态启动版本号相符，不动目录；`CurrentNormVersion` +1 的首启删旧建新——旧目录的文档按新规则**不可解释**（位置流由旧归一化产出，与新查询的映射不匹配），是垃圾而非备份，无保留价值，也无需"等重建收敛再删"的时序判断；删到一半或重建中途崩溃，下次启动幂等重来。
* **bump 后的全量重建与窗口**：新目录为空，启动扫描按 §3.1.3 触发条件①为每个条目追加 `INDEX` 派发行、逐条重建，重建期间未重建条目的字幕轨不出现在检索结果中（不报错、不混入旧目录结果），画面路与已重建条目不受影响；窗口 ≈ 全库字幕对象读取 + 建索引（每条约 `15KB`，千条量级十几到几十秒）。**不引入双目录并行服务、不保留旧目录供回退**——回退即改回常量、再全量重建一次。破坏性 mapping 变更（`n` 取值、字段或分析器变更）由同一机制天然覆盖：新目录从零建起，不存在新旧 postings 混用。
* **Document ID**：`fmt.Sprintf("%d:%s", videoItemID, track)`（如 `"101:asr"` 或 `"101:cc"`，与 Go 内存 `otter` L1 缓存的 Key 一一对应）。
* **文档结构与字段映射（`IndexMapping`，全部 `Store: false`）**：

| 字段名 | Bleve 字段类型 | `Index` | `Store` | `IncludeTermVectors` | 分词器 (`Analyzer`) | 用途说明 |
| :--- | :--- | :---: | :---: | :---: | :--- | :--- |
| `track` | `KeywordField` | ✅ | ❌ | ❌ | `keyword` | 标识字幕轨来源（`"asr"` 或 `"cc"`），支持 `track = all \| asr \| cc` 过滤 |
| `creator_id` | `NumericField` | ✅ | ❌ | ❌ | — | 搜索时按创作者过滤 |
| `platform` | `KeywordField` | ✅ | ❌ | ❌ | `keyword` | 搜索时按创作者所属平台过滤（建索引时从关联的 `creator.platform` 注入） |
| `pub_ts` | `NumericField` | ✅ | ❌ | ❌ | — | 搜索时按发布时间戳范围过滤 |
| `g1` | `TextField` | ✅ | ❌ | ✅ | `rune_1gram` | 1-gram 倒排 + 码点位置 `Pos`（单字词项查询、DF 读取与位置对齐） |
| `g2` | `TextField` | ✅ | ❌ | ✅ | `rune_2gram` | 2-gram 倒排 + 码点位置 `Pos`（双字词项查询、DF 读取与粗召回） |
| `g3` | `TextField` | ✅ | ❌ | ✅ | `rune_3gram` | 3-gram 倒排 + 码点位置 `Pos`（长度 $\ge 3$ 的短语/粗召回与 DF 读取） |

---

### 7.3 Qdrant 向量数据库落盘结构

* **Collection 名称**：`visual_frames_{modelSpaceId}`（`modelSpaceId` = `ai.visual.config` 的 `models` key，如 `visual_frames_wemm_2b_2048d`，按模型空间物理隔离）。
* **Vector 参数**：`size = 2048`、`datatype = turbo8`（1 字节/维，2 KB/点）、`distance = Cosine`，开启磁盘 WAL 与 HNSW 索引。不叠加 `quantization_config`：turbo8 已是最终存储、无原向量可 rescore。
* **Payload JSON 结构**：
  ```json
  {
    "video_item_id": 101,
    "visual_ver": 23,
    "creator_id": 12,
    "platform": "bilibili",
    "pub_ts": 1728000000,
    "frame_count": 18,
    "rep_sec": 14.5,
    "intervals": [
      {"start_sec": 12.0, "end_sec": 18.5},
      {"start_sec": 140.0, "end_sec": 152.0}
    ]
  }
  ```
* **必须创建的 5 个 Qdrant Payload Index（过滤加速索引）**：
  1. `video_item_id` (`Integer`)：用于换代删除或视频下架时按 `Filter(video_item_id == X)` 毫秒级删除该视频全部代表帧向量；
  2. `visual_ver` (`Integer`)：与 `video_item_id` 组合用于换代删除（`== 本代` 清残留、`!= 当前` 清旧代）；
  3. `creator_id` (`Integer`)：按创作者过滤；
  4. `platform` (`Keyword`)：按创作者所属平台过滤；
  5. `pub_ts` (`Integer`)：按发布时间区间过滤。

---

### 7.4 S3 对象结构规范（`upseek-perm` 永久 vs `upseek-tmp` Lifecycle `3d` 临时产物）

**Bucket 划分**（SeaweedFS S3 Gateway，`weed server -filer -s3`，经 `aws-sdk-go-v2` 访问）：

| Bucket | Lifecycle 规则 | 装什么 |
| :--- | :--- | :--- |
| **`upseek-perm`** | 无过期规则 + `AbortIncompleteMultipartUpload=1d`（回收烂尾上传会话） | 归档视频封面（`covers/{video_item_id}.webp`）、创作者头像（`avatars/{creator_id}.webp`）、**全部音视频流**（`media/{video_item_id}/{audio|video}.m4s`——用户上传与平台拉取同等永久保存）、**字幕底稿对象**（`content/{video_item_id}/{cc|asr}.{ver}.json`——按产出任务行 id 命名的不可变对象，`cc_ver`/`asr_ver` 版本戳翻牌即版本切换，旧对象翻牌后删除） |
| **`upseek-tmp`** | `Expiration=3d`（按对象 mtime）+ `AbortIncompleteMultipartUpload=1d`（按 upload 创建时间） | 可再生中间产物，key 前缀统一为 `items/{video_item_id}/`，各阶段产物再按派发任务 `t{task_id}` 分前缀（重试同行续跑、重跑新行隔离）：`frames/t{task_id}/{seq}.webp` + `frames/t{task_id}/manifest.json` / `vec/t{task_id}/{batch}.bin` / `asr/t{task_id}/{idx}.json` |

| 对象类型 | 生命周期策略 | 存储格式与内容规范 |
| :--- | :--- | :--- |
| **归档视频封面 (`cover_key` = `covers/{id}.webp`)** | `PutObject` 入 `upseek-perm` **永久保存** $\to$ 仅在彻底移除视频时主动 `DeleteObject` | 经 `Extractor` 拉取转存的 `.webp/.jpg` 缩略图（单张 `~20KB`）；凡 `cover_key` 为空（手动上传无平台封面、或源站封面缺失）由 `EXTRACT_FRAMES` 取首张非黑屏关键帧兜底生成 |
| **原始音视频流 (`media/{id}/audio.m4s` / `media/{id}/video.m4s`)** | `FETCH_MEDIA`（或用户手动分片上传关联）按 `8MB` part 经 **S3 Multipart**（`CreateMultipartUpload → UploadPart → ListParts → CompleteMultipartUpload`）写入 **`upseek-perm` 永久保存**（仅在彻底移除视频时主动级联 `DeleteObject`）；烂尾未完成上传由 `AbortIncompleteMultipartUpload` 回收 | 单一大对象（不再是分片+清单组合）：Multipart complete 后即完整对象，`HeadObject`/`GetObject` 直接寻址；手动上传条目的剥离音轨 `audio.m4s` 由 `EXTRACT_FRAMES` Stream Copy 生成，同样入 `upseek-perm` |
| **像素预筛后的有效关键帧 (`frame_keys` = `items/{id}/frames/t{task_id}/{seq}.webp`)** | `EXTRACT_FRAMES` (Go) 逐帧 `PutObject` 入 `upseek-tmp` $\to$ 在 `3d` 有效期内保留，到期自动清理 | 经 `libavcodec` $Y$ 平面 `dHash+SSIM` 过滤掉 70%+ 静帧后留下的 30~80 张 `360p` `.webp/.jpg` 图片（共 `~1MB`），各帧独立对象独立过期 |
| **抽帧清单 (`manifest_key` = `items/{id}/frames/t{task_id}/manifest.json`)** | `EXTRACT_FRAMES` (Go) `PutObject` 入 `upseek-tmp` $\to$ 在 `3d` 有效期内保留，到期自动清理 | JSON 文件：`{"video_item_id": 101, "task_id": 9, "frames": [{"seq": 0, "start_sec": 0.0, "end_sec": 18.4, "key": "items/101/frames/t9/0.webp"}, ...]}` |
| **字幕底稿对象 (`cc_ver`/`asr_ver` 所指 = `content/{id}/{cc|asr}.{ver}.json`)** | 由各产出工单 `PutObject` 入 `upseek-perm` **永久保存**（CC 随媒体包在同一个 `MEDIA` 任务内产出、与 `media_ver` 同源；ASR 终稿在 `TRANSCRIBE_AUDIO`）$\to$ 仅在彻底移除视频或翻牌后清理旧版对象（崩溃孤儿语义与有界 GC 对账见 1.5 翻牌序列） | 单视频整篇字幕 JSON：CC 形如 `[{"start_ms":1240,"end_ms":3560,"text":"..."}]`、ASR 形如 `[{"start_ms":1240,"end_ms":3560,"spk":"S01","text":"..."}]`（`spk` 为片前缀局部编号 `S03@2`）；对象按产出任务行 id 命名天然版本化——重跑写新对象、索引就绪后原子翻牌 `*_ver`、删旧对象，**重跑期间旧版本持续可读** |
| **AI 导读产物对象 (`summary_ver` 所指 = `content/{id}/summary.{ver}.json`)** | `GENERATE_SUMMARY` 工单 `PutObject` 入 `upseek-perm`（默认仅手动触发后产生；开启自动总结时由入库 DAG 末位节点产出）$\to$ 字幕更新后不删——对象内嵌 `{src_asr_ver, src_cc_ver}` 快照失配由前端提示重新生成（§4.5）、彻底移除视频时随 `content/{id}/` 前缀清理 | 单一产物 JSON `{"overall_summary": "...", "chapters": [{"start_sec":0,"end_sec":120,"title":"...","summary":"..."}], "speaker_map": {"S01":"UP主(xxx)"}}`（`speaker_map` 可缺省或为 `{}`）；同样按 `task_id` 版本化——重新生成写新对象、翻牌 `summary_ver`、删旧对象 |
| **视觉编码分片 (`items/{id}/vec/t{task_id}/{batch}.bin`)** | `EMBED_VISUAL` (Go 调 `EmbeddingProvider` 后 `PutObject` 入 `upseek-tmp`) $\to$ 在 `3d` 有效期内保留，到期自动清理 | 标准二进制 Float32 矩阵文件，记录该 Batch 内各帧的 L2 归一化向量；**完成集由 `ListObjectsV2` 前缀枚举恢复，不入工单负载** |
| **ASR 分段结果 (`items/{id}/asr/t{task_id}/{idx}.json`)** | `TRANSCRIBE_AUDIO` 每段完成即 `PutObject` 入 `upseek-tmp`（仅 >600s 长音频产生，段界由 `ASR` 工单 `payload_json` 的 `segment_ms/overlap_ms` 确定性现算，无需计划文件）$\to$ `3d` 到期清理 | 该段原始转写响应 JSON；**已完成段由 `ListObjectsV2` 前缀枚举恢复**，全部齐备后 Go 拉齐合并写入 `content/{id}/asr.{ver}.json` 并翻牌 `asr_ver` |
| **即时解复用音轨 (`items/{id}/audio/t{task_id}/audio.m4s`)** | `TRANSCRIBE_AUDIO` 认领时由 Go 从 `media/{id}/video.m4s` 即时解复用 Stream Copy 落入 `upseek-tmp`（仅手动上传条目——`audio.m4s` 永久件尚未由 `EXTRACT_FRAMES` 剥出时供 `audio_url`，见 §4.5.1）$\to$ `3d` 到期清理，缺失重新解复用 | Stream Copy 剥离的轻量单音轨容器；可再生中间产物，与 `FRAMES` 剥出的永久 `audio.m4s` 内容等价、用途不同（本对象为 ASR 输入桥接） |

---

### 7.5 Redis Key 规范与 RocketMQ 5.x Topic / 消息契约

#### 1. Redis Key 清单（登录会话、缓存与短期互斥锁，不双写 MySQL 业务状态）
| Key 模式 | 类型 | TTL | 存储内容与用途 |
| :--- | :--- | :---: | :--- |
| `upseek:sess:{session_id}` | `HASH` / `JSON` | `7d` | 用户登录会话信息（`user_id`, `username`, `role`, `issued_at`），配合浏览器 `HttpOnly; SameSite=Lax` Cookie 实现原生 `EventSource` (SSE) 与接口统一鉴权及主动注销 |
| `upseek:ratelimit:{scope}:{id}` | `STRING` | `60s` | Gin 中间件入口固定窗计数（限额值读 `sys_config` `ratelimit.{scope}`，分层规则见 1.4）：`scope ∈ {login(按IP), search, ingest, summary(按user_id)}`，超限返回 `429` |
| `upseek:emb:q:{modelSpaceId}:{digest}` | `STRING` (Bytes) | `24h` | Query 编码后的 Little-Endian `float32[]` 向量缓存（2048 维，请求较小 `dimensions` 时截断返回）。`digest`：文本 = `SHA-256(trim 后的原始文本（UTF-8 字节）)`；图片 = `SHA-256(原始字节)`；图文 = `SHA-256(图片字节 ‖ 文本)`；服务端计算，`dimensions` 不进键。**指令或图像预处理变更时，部署流程须清空 `upseek:emb:q:*` 前缀**（或直接重建 `redis-cache`），否则会命中按旧指令编出的向量 |
| 视觉 `upseek:search:visual:{modelSpaceId}:{digest}:{filters_digest}`；字幕 `upseek:search:subtitle:{digest}:{filters_digest}` | `STRING`（JSON） | `5m` | 检索结果缓存：按视频归组的 `video_item_id`、排序分与命中片段；字幕路走 Bleve、无模型空间段；翻页只读缓存 |
| `upseek:lock:ingest:{creator_id}:{external_id}:{part_id}` | `STRING` | `30s` | 防止同一分 P 被并发重复提交解析的短期互斥锁 |

> *注：特定平台的私有协议状态（如 B 站的 WBI `mixin_key`）严禁混入全局 Redis Key 规范，一律由对应的 `Extractor` 在进程内内存中自管理。*
>
> *部署形态：Redis 拆为两个实例按"可淘汰性"分池——`redis-core`（`sess/ratelimit/lock`，`noeviction`，写满报错也不淘汰，保留 RDB 持久化）与 `redis-cache`（`emb` 向量缓存，`allkeys-lru`，`--save ""` 不持久化、重启即冷缓存）。Go 侧持有两个 client，按 Key 前缀路由；Python 不连任何 Redis。*

#### 2. RocketMQ 5.x Topic 与消息体契约（Go 端独占生产与消费）
* **Topic 1：`UPSEEK_INGEST_TASK`（解析与总结任务队列，全部由 Go 进程消费编排）**
  * **队列数与顺序语义**：Topic 队列数为 Broker 部署参数 `defaultTopicQueueNums`（发行版默认 8，可按需显式配置；**队列属于 Topic 存储分片，与消费组数量无关**——全部消费组共享同一组队列）；**不依赖队列顺序与 FIFO**——阶段先后由 `video_task` 节点状态机与产物依赖保证（上游 `DONE` 收尾时同事务提拔下游 `WAITING→PENDING`）；`SimpleConsumer`（POP 模型）无队列绑定，消费者实例数与队列数解耦。
  * **Tag 与消费组划分**：
    * `FETCH_MEDIA`（`CG_GO_MEDIA`）：调 `Extractor` 拉取封面、CC 字幕及 `8MB Range` 音视频流；
    * `EXTRACT_FRAMES`（`CG_GO_MEDIA`）：Cgo `libavcodec` 零拷贝抽帧与 $Y$ 平面预筛；
    * `TRANSCRIBE_AUDIO`（`CG_GO_ASR`，`SimpleConsumer` 控流）：有音频时调用 Python ASR，无音轨/无语音则空轨不落盘；终稿写 `content/{id}/asr.{ver}.json` 后投 `TASK_DONE`（本节点不碰索引）；
    * `EMBED_VISUAL`（`CG_GO_VISUAL`，`SimpleConsumer` `maxMessageNum=1` + 按 Batch 调 `ChangeInvisibleDuration`）：Go 按 Batch 调用 `EmbeddingProvider` 接口，执行 Medoid 折叠并写入 Qdrant；
    * `GENERATE_SUMMARY`（`CG_GO_SUMMARY`）：把可用字幕文本合成一份导图（自动总结开启时由入库 DAG 末位节点触发，否则由用户手动建单节点 DAG）——Go 读取 `asr_ver`/`cc_ver` 所指对象（有哪份读哪份）调 LLM 生成摘要、章节与角色映射；
    * `BUILD_INDEX`（`CG_GO_INDEX`）：双轨字幕索引构建，认领 `INDEX` 工单（`ASR` 收尾时提拔 `PENDING`；`CC` 已随媒体包落定，按 `cc_ver` 事实读；`ASR` 失败则同 `FAILED`）；统一 Batch 更新两轨的非空文档、删除空轨旧文档，完工投 `TASK_DONE` 由编排消费者置 `norm_version`；
    * `TASK_DONE`（`CG_GO_ORCH`，编排消费者）：阶段完工事件——载荷 `{video_item_id, task_type, task_id, error?, result?}`。`task_id` 精确指认被认领的派发行；`result` 只放**无法从产物键推导**的数据——目前唯一使用者是 `FRAMES` 的 `{"duration_sec": 1234}`（上传条目建档时未知、解码后才知道，由 master 在收尾事务里写回 `video_item.duration_sec`）；`media_ver`/`cc_ver`/`cover_key`/`avatar_key` 一律靠**推导 + `HeadObject` 探测**，不进载荷。`error` 字段即 §4.5⑤ **自报错误通道**——worker 零 DB 提交，失败只能随事件上报：master 按 `task_id` 定位工单，`error` 空→`closeTask` 收尾事务（翻 `*_ver`+置 `DONE`+提拔后继+投递），`error` 非空→置 `FAILED`+`error_msg` 并按⑤传染子节点，见 4.5 编排消费者段。
  * **Message Key**：`fmt.Sprintf("%d:%s", videoItemID, stageTag)`。
  * **Message Body JSON**（`stage` 即 Tag 值；`stage→task_type` 映射为 `FETCH_MEDIA→MEDIA`（媒体包，含 CC）、`EXTRACT_FRAMES→FRAMES`、`TRANSCRIBE_AUDIO→ASR`、`BUILD_INDEX→INDEX`、`EMBED_VISUAL→VISUAL`、`GENERATE_SUMMARY→SUMMARY`（`TASK_DONE` 载荷直接带 `task_type`+`task_id` 不经映射），`attempt` 与工单 `retry_count` 同步）：
    ```json
    {
      "trace_id": "c4f1a2...",
      "video_item_id": 101,
      "task_type": "VISUAL",
      "task_id": 23,
      "creator_id": 12,
      "external_id": "BV1xx411c7mD",
      "part_id": "12345678",
      "stage": "EMBED_VISUAL",
      "attempt": 1
    }
    ```
    `task_type`+`task_id` 由投递方（建行/收尾提拔）随消息写入，worker 据此 CAS 认领该行（同槽位非终态行至多一行，重复消息自然撞 `status='PENDING'` 条件被吞）。
* **下架删除同步幂等执行（不走 MQ 消息）**
  * **删除前置边界**：若目标 `video_item` 存在非终态工单（`WAITING`/`PENDING`/`RUNNING`——管线在飞，含等输入的节点），直接拒绝删除请求并返回 `409 Conflict`；终态（`FAILED`/`DONE`/`CANCELLED`）工单随行删除（历史派发行一并级联清）。
  * 对处于终态的视频发起 `DELETE /api/v1/videos/{id}` 时，由持有内嵌 Bleve 句柄的 Go 进程直接在请求内同步幂等清理：**先删内嵌 Bleve 索引文档 (`"{id}:asr"` / `"{id}:cc"`) + Qdrant 向量（按 `ai.visual.config.models` 中每个空间对应 Collection 的 `video_item_id` Filter）+ S3 对象（`upseek-perm` 的 `covers/{id}.webp`、`media/{id}/` 与 `content/{id}/` 前缀下全部对象、`upseek-tmp` 的 `items/{id}/` 前缀下全部残留对象，经 `ListObjectsV2`+`DeleteObjects` 幂等清理，另 `AbortMultipartUpload` 未完成的上传），全部成功后再同一事务物理删除 `video_task` 与 `video_item` 记录**。

---

### 7.6 核心内部与外部接口边界规范（Upload / SSE / Python Inference）

1. **媒体分片传入与断点续传（两种来源共用检查点，用户上传经 Go 代理）**：
   * **共用处理**：Go 源站下载器与用户上传接口均先读取 `MEDIA` 工单 `payload_json` 取 `upload_id`，再通过相同的 `UploadPart` 落盘、`ListParts` 恢复与 `CompleteMultipartUpload` 合成逻辑写入 `upseek-perm`。差别只是前者用 HTTP Range 取得缺失字节，后者由浏览器按返回的缺失范围发送文件分片；浏览器不直连内网 S3。
   * **先建档，后传文件**：上传新建由建档接口在一个 MySQL 事务中创建 `video_item + video_task` 全套管线节点（`MEDIA` `PENDING` + 下游 `WAITING`），返回条目 ID；给已有条目补传直接复用其 ID（重跑 `MEDIA` 追加新派发行并按派生闭包连带追加下游新行）。以下上传接口由两种场景共用。
   * `POST /api/v1/videos/{id}/upload/init`：校验 `MEMBER/ADMIN` 权限。`init` 是 `MEDIA` 槽位的驱动入口，按文件身份分流：① **同文件续传**（`file_sha256`+大小与负载匹配、且该行所属记录无 `CANCELLED` 成员——已取消记录不复活，同文件落②新派发）——`PENDING`（就绪等传）/`RUNNING` 行直驱 `RUNNING` 幂等返回剩余 `partNumber[]`、`FAILED` 行 `FAILED→RUNNING` 由客户端直驱复跑（`upload_id` 续用）；② **换文件/换源**——按 `MEDIA` 入口走新派发：范围 `{MEDIA,FRAMES,ASR,VISUAL,INDEX}`，任一槽位当前行非终态即 `409`（任务冲突不新建，旧任务未收尾先取消其记录；`CC`/`SUMMARY` 在飞不涉作用域不阻塞），通过则追加新行组、`AbortMultipartUpload` 旧会话并重置上传负载。接收整文件 `file_sha256` 与大小；首次建行时在负载写 `driver='upload'`，随后 `CreateMultipartUpload`（`upseek-perm` 的 `media/{id}/video.m4s`）登记 `upload_id` 入负载，记录文件信息并以 `ListParts` 返回仍需上传的 `partNumber[]`；`ingest_mode` 更新为 `FILE_UPLOAD`，保留归档元数据、封面与 `cc_ver` 所指字幕对象。
   * `PUT /api/v1/videos/{id}/upload/chunks/{idx}`：浏览器用 `File.slice()` 只发送未完成分片；Go 接收 $\le 8\text{MB}$ 分片，`UploadPart` 写入 `upseek-perm` 成功后仅刷新工单 `updated_at`（已完成 part 由 `ListParts` 权威记账，不落负载）。
   * `POST /api/v1/videos/{id}/upload/complete`：确认分片齐备，按顺序流式计算整文件 SHA-256 并核对大小，不匹配则拒绝完成。前置要求本 `MEDIA` 行已 `RUNNING`（`init`① 已翻；`PENDING`/`FAILED`/`CANCELLED` 行一律先走 `init` 分流，不由 `complete` 越级驱动）。通过后合成视频流对象，经内联 `closeTask` 同事务置 `media_ver`、`MEDIA` →`DONE` 并按 §4.5④ 提拔下游（`FRAMES`/`ASR` →`PENDING` 各投其 stage 消息）；不新建条目，同一上传的重复完成按幂等方式处理（`closeTask` 行非 `RUNNING` 即丢弃）。
   * **手动上传 `external_id` 生成规则**：新建条目时，已知平台从 `Extractor.Analyze()` 提取真实标识，并校验所属平台与选定创作者一致；未知平台非空 URL 使用 `"url_" + sha256(source_url)[:16]`；无 URL 时使用 `"up_" + uuid_v4()`。标识在建档时入库，给已有条目补传不改变其外部标识。
2. **SSE 进度流（MySQL 权威初始态 + Go 进程内 `ProgressHub` 实时广播）**：
   * `GET /api/v1/videos/{id}/events`：先订阅 Go 进程内 `ProgressHub` 的 Channel，再读 `video_item`（`*_ver` 版本戳）+ `video_task`（在途/失败工单）聚合成快照发送；后续通知到来时重读两表聚合发送，断线重连重新发送快照。不引入持久事件日志，不双写 Redis 状态。
   * **任务记录与产物重做接口（REST，均 `MEMBER/ADMIN`）**：
     * `GET /api/v1/tasks`：任务记录列表——记录=同 `group_id` 行组（状态取**成员聚合态**：有非终态成员=处理中、有 `FAILED`=失败可重试、全终态=完成/取消；入口行只用于展示“这次操作的目标”，不充当状态，成员明细随行展开），含徽标、`error_msg` 与各动作可用性（谓词见 §4.5⑥⑦）；
     * `POST /api/v1/tasks/{group_id}/retry`：记录重试——前置"有 `FAILED` 成员、无 `CANCELLED` 成员且 `FAILED` 成员仍为槽位当前行（未被新派发超越）"，不满足 `409`；通过则 `FAILED` 成员按 §4.5④ 重落位；
     * `POST /api/v1/tasks/{group_id}/cancel`：记录取消——全部非终态成员原子置 `CANCELLED`；记录已全终态即 `409`（无活可取消）；
     * `DELETE /api/v1/tasks/{group_id}`：清除——记录全部成员终态才可删，含非终态成员即 `409`；与 §4.5 的 TTL 自动清扫等价，只是手动立即执行；
     * `POST /api/v1/videos/{id}/redo`：产物级重做——body `{target: "asr"|"index"|"visual"|"summary"|"media"}`（无独立“cc”入口：字幕属于媒体包，重拉字幕即 `media` 重拉——探测到音视频对象已完整则跳过下载、只补拉 CC），语义作用在条目上（产出新版本、翻 `ver`）；执行时按 §4.5 的派生闭包物化新行——闭包含**向上补到临时产物边界**（如 `redo visual` 恒为 `{FRAMES, VISUAL}`），同一产物已有非终态生产则 `409`；
     * `POST /api/v1/videos/{id}/summary`：导读触发（手动）——新建独立单节点 `SUMMARY` DAG，前置 `asr_ver>0` 或 `cc_ver>0`（§1.5），同槽位已有非终态行即 `409`。
3. **Go $\leftrightarrow$ Python 无状态推理服务 HTTP 契约**：
   * **视觉 Embedding**：遵循标准 `POST /v1/embeddings`（见 3.1.3 节）；
   * **语音转写与分离（ASR）**：`POST /v1/asr/transcriptions`（服务地址经 `ai.asr.config` 的 `active_model` 条目供给），请求体为 `{"audio_url": "<Presigned GET URL：upseek-perm/media/{id}/audio.m4s（上传条目且 audio.m4s 尚未剥出时，为 Go 从 video.m4s 即时解复用落 upseek-tmp 的音轨对象，见 §4.5.1）>", "hotwords": ["..."]}`，返回结构化分句 `{"segments": [{"start_ms": 1240, "end_ms": 3560, "spk": "S01", "text": "..."}]}`；无语音返回 `{"segments":[]}`。Go 以 `aws-sdk-go-v2` Presign 生成短时效 URL 传入，Python 侧不持有 S3 凭据、保持无状态；无音轨由 Go 直接使用空结果，不向 Python 发送无效 URL。

---

### 7.7 本地 Benchmark 验证计划（写代码前先用小脚本验证）
在正式固化模型与参数前，通过轻量测试脚本验证以下几项：
1. **Embedding 延迟与显存/内存实测**：测试单张 360P 视频帧与单条文本/裁剪图 Query 在运行本地 `WeMM-Embedding-2B`（或在线 `Qwen3-VL-Embedding-8B` / 百炼 `qwen3-vl-embedding`）时的耗时。
2. **MRL 截断、像素预筛与 Medoid 聚簇阈值验证**：在 1 期含 PPT/代码的教程视频上对比 Cgo $Y$ 平面 `dHash+SSIM` 的静帧过滤比例（目标过滤 70%+ 静帧），以及 `256` 维与 `512` 维下“局部裁剪图搜原图（带 Task Prompt）”的 Top-3 召回率。
3. **B 站 / YouTube `Extractor` 连通性验证**：验证 WBI 签名、带/不带 `SESSDATA` 两种形态下的 CC 字幕获取（未配置登录态则 `cc_ver` 保持 `NULL` 并照常置 `DONE`；`need_login_subtitle` 静默空值同样留 `NULL` 并记 `SESSDATA_STALE` 告警）及 `8MB Range` 分片下载与 S3 Multipart 合成后的 `GetObject` 读取。
4. **字幕检索验证**：字面召回属性测试、归一化单元测试与排序评测，见 4.3.7。
5. **核心业务演示验证**：覆盖链接入库、原子建档后媒体传入中（`MEDIA` 工单 `RUNNING`）上传并校验整文件 hash、拉流失败后在原条目补传、仅 CC/空 ASR 与双空字幕、**ASR 重跑期间旧字幕对象持续可读**（新对象按 `task_id` 命名翻牌后才切换）及翻牌后的缓存失效与导读快照失配提示、记录重试（`FAILED` 成员按定论重落位，输入失败的下游同为 `FAILED` 一并复活）、任务取消（记录级原子标死：等待/排队/在跑一并置 `CANCELLED`，在跑协作早退+迟到结果丢弃）；以这些可复现流程作为一期验收，不扩展为生产级混沌测试。
6. **断点续传演示验证**：分别在源站拉取和浏览器上传完成部分 part 后中断，再恢复同一条目；确认经 `ListParts` 恢复后已完成 part 被复用，仅缺失 part 重新传输，`CompleteMultipartUpload` 后对象大小正确，用户上传的整文件 hash 校验通过。两种来源传输期间 `MEDIA` 工单存活（前端显示"传入中"），媒体就绪后经 `closeTask`（编排消费者/上传 `complete` 内联）置 `DONE` 并翻 `media_ver` 接续处理。
7. **TODO：Lifecycle 执行链路端到端验证**：已验证配置面（`PutBucketLifecycleConfiguration`/`Get` 回显 `Expiration=3d`+`AbortIncompleteMultipartUpload=1d`，`weed admin` 调度器 `daily_run` 实际执行），**未验证到期动作**——需用短周期规则建测试桶（或对既有桶耐心观察 3d）确认 ① 对象到点真被删（`HeadObject` 404）、② 烂尾 Multipart 会话到点被 abort。注意已知不对称：Multipart 写路径会按 Lifecycle 推导 needle TTL（落 `ttl=3d` 卷类），普通 PUT 落 `ttl=0` 卷类，后者完全依赖 worker 删除。

---

## 8. 合规、安全与风险边界说明

1. **知识产权与平台服务条款（ToS）边界**：
   * 本项目定位为**个人技术研究与校招演示原型（Toy / Demo Project）**，非商业运营产品。
   * 即使采用“原视频流仅存内网 S3 不对外分发 + 仅展示短字幕 Snippet + 跳转回原视频”的最小化设计，抓取外部平台音视频流本身仍可能触及平台服务条款（ToS）限制。因此系统仅支持对用户主动提交的少量示例视频进行按需索引，严禁全站自动化爬虫或公开提供原片/完整字幕下载；且预留按 `video_item_id` 一键清理全部索引、向量与媒体对象的下架接口。
2. **敏感凭据安全（`SESSDATA` 与 API Key）**：
   * Bilibili 的 `SESSDATA` 属于高敏感登录态凭据，严禁硬编码或提交至 Git 仓库。**平台登录态与第三方 API Key 存 `sys_config` 键而非环境变量**——`extractor.bilibili = {"sessdata": "..."}`、provider 凭据内联于 `ai.*.config` 的 `models` 条目 `credential` 字段：凭据会过期（B 站会话约月粒度失效），DB 存储支持**热轮换不重启**且管理面可对凭据做失效标记与脱敏展示（`sk-***`），日志拦截器同步对 Cookie 与 Authorization 头做掩码。
   * **登录态为可选增强而非门槛**：`extractor.bilibili.sessdata` 可留空——空时跳过字幕拉取（`cc_ver` 保持 `NULL`，展示为无 CC），不视为故障；已配置而遇 `need_login_subtitle=true && subtitles=[]` 形态（接口对无效登录态不报错、只回空列表）时按疑似失效处理——媒体包照常 `DONE`，`cc_ver` 保持 `NULL`（无法判定），仅以 `SESSDATA_STALE` 日志告警提示运维更新凭据，不置 `FAILED` 骚扰用户。
   * 严格遵守请求限流（Rate Limiting），防止测试账号因高频请求触发平台封禁。
   * **TODO：开发期中间件凭据同为明文入库**（`docker-compose.yml` 头部有完整清单）：`deploy/seaweedfs/s3.json` S3 密钥、MySQL root、weed admin 密码；且 S3/管理端口当前绑 `0.0.0.0` 对 LAN 开放。仅可接受为一次性 dev 值，上线前必须按 compose 头部 TODO 完成端口绑定收紧、身份拆分与凭据外置。
3. **模型开源许可证合规**：
   * 候选模型中 `WeMM-Embedding-2B`、`Ovis-VL-Embedding-2B`、`Qwen3-VL-Embedding-2B`、`MOSS-Transcribe-Diarize` 及 `FunASR` 均为 **Apache-2.0** 协议；注意避开 `CC-BY-NC-4.0` 等限制性协议的模型（如 `jina-embeddings-v5-omni`）。

---

## 9. 参考资料与官方出处链接

* **多模态评测榜单与模型**：
  * MMEB Leaderboard (V1 / V2 / V3): `https://huggingface.co/spaces/TIGER-Lab/MMEB-Leaderboard`
  * Tencent `WeMM-Embedding-2B` (Apache-2.0): `https://huggingface.co/tencent/WeMM-Embedding-2B` | GitHub: `https://github.com/Tencent/WeMM-Embedding`
  * AIDC `Ovis-VL-Embedding-2B` & `Ovis-Omni-Embedding-3B` (Apache-2.0): `https://huggingface.co/ATH-MaaS/Ovis-VL-Embedding-2B` | `https://huggingface.co/ATH-MaaS/Ovis-Omni-Embedding-3B`
  * Alibaba `Qwen3-VL-Embedding-2B` (Apache-2.0): `https://huggingface.co/Qwen/Qwen3-VL-Embedding-2B` | Tech Report: `https://arxiv.org/abs/2601.04720`
  * 阿里云百炼多模态向量 API 文档：`https://help.aliyun.com/zh/model-studio/multimodal-embedding-api-reference`
* **语音转写与说话人分离**：
  * OpenMOSS `MOSS-Transcribe-Diarize`: `https://github.com/OpenMOSS/MOSS-Transcribe-Diarize` | Tech Report: `https://arxiv.org/pdf/2601.01554`
  * `moss-transcribe.cpp` (CPU C++17 ggml 移植与测试): `https://github.com/localai-org/moss-transcribe.cpp`
  * FunASR 模型选型与 MOSS 集成文档：`https://www.funasr.com/en/docs/model-selection.html` | `https://www.funasr.com/en/docs/moss-transcribe-diarize.html`
* **字幕检索**：
  * Lucene `NGramTokenizer`（码点切分、位置增量）：`https://lucene.apache.org/core/9_0_0/analysis/common/org/apache/lucene/analysis/ngram/NGramTokenizer.html`
  * MySQL ngram Full-Text Parser（`ngram_token_size` 为只读启动参数）：`https://dev.mysql.com/doc/refman/8.0/en/fulltext-search-ngram.html`
  * Meilisearch `charabia`（中文切分使用 jieba）：`https://github.com/meilisearch/charabia` | 排序规则：`https://www.meilisearch.com/docs/learn/relevancy/ranking_rules`
* **外部平台协议参考（社区维护）**：
  * `bilibili-API-collect`（WBI 签名、播放器字幕、Videoshot 雪碧图、AI 总结）：`https://github.com/SocialSisterYi/bilibili-api-collect`
  * `yt-dlp` 源码与字幕/Storyboard 提取：`https://github.com/yt-dlp/yt-dlp`
