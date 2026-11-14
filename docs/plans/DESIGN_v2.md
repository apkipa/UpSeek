# UpSeek 系统设计文档（v2）

> **项目定位**：视频内容结构化归档、双路索引（台词字符位置倒排 + 关键帧视觉向量）、多模态检索与按需 AI 导读系统。
> **工程架构**：控制面与状态编排由 **Go Master** 独占（`golang/`）；重 CPU/GPU/网络 I/O 处理由**纯无状态 Go Worker** 执行（仅连 `RocketMQ + S3 单桶`，零数据库/索引句柄依赖）；模型推理服务采用 **Python** 无状态算子实现（`python/upseek_inference/`）；归档工作台前端采用 **Vue 3** 实现（`frontend/`）。

---

## 1. 系统概述与交互流程

### 1.1 核心能力与合规边界

**UpSeek** 将外部平台或本地上传的创作者视频转化为结构化归档资产，核心提供三项能力：

1. **双路归档索引（入库流水线自动构建）**：
   * **台词路**：拉取平台原生 CC 字幕（若有）并运行自建热词增强 ASR 转写（`MOSS-Transcribe-Diarize 0.9B`，附带片内说话人标签 `[S01]` 随字幕落库展示），双轨独立以全局 CAS（`SHA-256`）落盘内网 S3 `blobs/`，由 Master 统一构建内嵌 **Bleve 字符 1/2/3-gram 位置倒排索引**。
   * **画面路**：在单个无状态 `VISUAL` Worker 内，视频流全量解码后经 CPU 灰度像素差静帧折叠，通过 **Go 有界 Channel 背压流水线**直连 `WeMM-Embedding-2B` 批量编码为 2048 维向量，在单视频内做 Medoid-Ball 代表帧聚簇与多时间区间合并，回传 Master 原子提交至 **Qdrant 向量库**。
2. **跨库 / 单视频多模态检索**：
   * 提供 **「搜台词」** 与 **「搜画面」** 两个检索入口，支持在全库、指定创作者/平台/时间范围或**单期视频内部**检索，精确定位到视频内的 `[start_sec, end_sec]` 时间区间并一键跳转源站对应秒数。
3. **按需触发的 AI 结构化导读（On-Demand Summary）**：
   * 在视频详情页按需（或可选随入库管线末位自动）调用 LLM，结合 ASR 与 CC 双轨字幕、视频简介及封面图（Base64 Data URI 推送），一次性生成全片摘要（`overall_summary`）与可跳转章节时间轴（`chapters`）（说话人角色实名映射 `speaker_map` 与跨片说话人识别为 **TODO**）。

**系统合规边界（不做什么）**：
1. **原片永久存入私有内网对象存储，不对外分发或在线播放**：音视频流与封面统一以内容寻址（CAS）存入内网私有 `upseek` 桶供内部处理与免流重跑，桶权限严格 `Private` 不暴露公网端口，亦不提供对外播放或下载接口。
2. **不提供完整逐字稿导出**：检索接口仅返回命中处 $\le 80$ 字的上下文 Snippet，详情页仅展示 AI 摘要与章节提纲，不暴露 S3 中字幕原文对象的下载。
3. **播放流量归还源站**：已支持平台直接渲染带精确秒数的原视频跳转链接；未知平台仅打开 `source_url`；无外链的上传条目仅支持检索，不提供播放兜底。

---

### 1.2 前端三视图交互流程（UX Flow）

前端（`frontend/`，`Vue 3 + TypeScript + Vite + Tailwind CSS 4 + shadcn-vue`）以“创作者与视频归档库”为主体工作台，包含三个核心视图。桌面侧边栏可折叠为 72px 纯图标轨道，折叠状态记忆在浏览器本地；≤760px 时改为顶部横向导航并隐藏折叠按钮。

#### 视图一：归档库主页、创作者详情与视频详情视图（默认主视图）
1. **筛选器抽屉（默认不占版面）**：由页面「筛选」按钮从右侧浮出抽屉集中承载全部条件——创作者（独立按名称/UID 检索、分页、展示创作者头像，并可从每条直接跳到该创作者的站内主页）、平台、状态、排序、发布时间（起止日）与关键词；标签不设独立筛选项，关键词检索同时覆盖标题、分 P 与标签（§5.3）；条目列表显示各轨显式状态徽标（`CC` / `ASR` / `台词索引` / `画面索引` / `AI 导读`）。
2. **创作者详情页**：从创作者筛选列表中的站内主页入口，或视频详情中的创作者名进入（`/{tab}/creator/{id}`）。展示创作者头像（基于 `avatar_hash` 强缓存读取，缺失或失败时回退为名称首字）、平台与 `platform_uid`、`space_url` 外链、归档视频数/总时长/最近归档时间，以及五轨产物覆盖计数（已完成数 / 归档视频数）；下方按发布时间倒序分页列出该创作者的归档视频。返回时保留原视图筛选条件与列表滚动位置。
3. **视频归档详情页**：
   * **归档头部与流关联管理**：展示视频标题、封面（基于 `cover_hash` 强缓存与实时刷新）、创作者、时长 `duration_sec`、外部源链接 `source_url`。**TODO（换文件/补传换源）**：对拉流受阻或待换源的已有条目补充上传本地音视频文件——需求保留，本期不实现。
   * **AI 结构化导读区**：尚未生成导读（`summary_status != 'READY'`）时展示「生成 AI 章节导读」按钮；生成后持久化展示全片摘要 `overall_summary` 及可点击跳转原片秒数的章节列表 `chapters`（字幕重跑更新后若 `cc_hash / asr_hash` 与导读内嵌的 `{src_cc_hash, src_asr_hash}` 真实内容哈希失配，提示“字幕已更新，可重新生成”——仅当字幕真实内容变化时才标记 `stale`）。
   * **单视频内部检索**：直接在当前视频内检索台词（可选 `全部 / 仅 CC / 仅 ASR`）或检索画面节点。

#### 视图二：新建归档页面（Ingest UX，`/new`）
1. **方式 A（链接自动抓取，`URL_FETCH`）**：
   * 粘贴单视频或创作者主页链接 $\to$ 调用预览接口解析（自动回表标记已归档分 P）并手动勾选需归档的视频/分 P（单次提交上限 $20$ 个） $\to$ 自动入库并启动 **`FETCH → {ASR, VISUAL}`** 管线构建双路索引。
2. **方式 B（创作者前置选定 + 纯字节上传通道 + 秒传，`FILE_UPLOAD`）**：
   * **创作者显式前置**：上传前先选定已有创作者，或通过 `POST /api/v1/creators` 显式新建创作者（支持直接粘贴平台主页/视频链接自动解析，或创建独立 `custom_<uuid>` 本地自定义分类；创作者 `(platform, platform_uid)` 创建后不可变）。
   * **无锁乐观并发上传与秒传软确认**：前端先流式计算整文件 `SHA-256` 并调 `POST /api/v1/uploads/init`（只读预检外部唯一键 + 探测 `cas_blob` 秒传；若秒传命中且库内已有同 `video_hash` 归档，返回 `existing_video` 供前端弹窗确认直接跳转或 0 字节秒传另建）；未命中时在 `tmp/uploads/{session_id}/raw` 开启 S3 Multipart，按 `8MB` 分片多路无锁并发上传（支持 `12h` 会话内基于 `ListParts` 的断点续传，中途放弃零数据库残留）；`POST /api/v1/uploads/{session_id}/complete` 经服务端流式复核 `SHA-256` 原子晋升入 `blobs/` 后，单事务创建 `video_item` 与 **`DEMUX → {ASR, VISUAL}`** 算力工单组。
   * **页面常驻传输**：表单落在顶层路由 `/new`，上传进行中切到其他页不打断传输，离开页面后完成的上传按后台完成处理。
3. **SSE 渐进式状态反馈**：
   * 浏览器通过 `EventSource` 订阅 `GET /api/v1/videos/{id}/events`（先订阅 Go Master 进程内 `ProgressHub` Channel，再读 `video_item + video_task` 发送初始快照；后续状态变更或 Worker 实时进度事件到来时重读聚合推送）；快照携带轨道状态、`cover_hash`、`duration_sec` 与实时任务进度，确保 `FETCH / DEMUX` 产出封面与时长后详情页立即无感刷新。台词轨在 `norm_version == CurrentNormVersion` 且任一字幕轨已定论（如 `FETCH` 已产出 `CC` 或 `ASR` 已完工）时即开放检索；画面轨在 `visual_status == 'READY'` 时开放检索，两路互不阻塞。

#### 视图三：多模态检索视图（Multimodal Search & Crop UX）
1. **两个检索入口（一期单路返回，不混排）**：
   * **搜台词**：输入台词、梗、报错码或空格分隔的多词组合，支持按 `创作者`、`站点类型`、`发布时间`、`单视频 ID` 与 `字幕轨来源 (ASR / CC / 全部)` 过滤；每条命中展示真实轨来源（`[ASR · S01]` 或 `[CC]`），不做跨轨缝合。
   * **搜画面**：输入可为 **纯文本**（文搜帧）、**纯图片 / `<canvas>` 鼠标框选裁剪子图**（图搜帧）、或 **图片 + 文本同时给出**（图文融合搜帧，底层一次融合编码为单个查询向量）；支持按 `创作者`、`站点类型`、`发布时间`、`单视频 ID` 过滤。
2. **结果卡片与一键跳回原片**：
   * 台词命中卡片展示时间窗、`track` 来源、得分与前后 $\le 80$ 字高亮 Snippet；画面命中卡片展示代表帧时间窗、相似度分与折叠的其余出现时段（“另有 N 处”）；点击时间窗直接打开对应秒数的原片跳转链接。

---

### 1.3 用户鉴权、角色权限与三层限流

1. **认证机制（Redis Session + `Cookie / Bearer` 双通道提取）**：
   * 密码经 `bcrypt` 哈希存储；登录成功后由 `crypto/rand` 生成 32 字节随机 `session_id`，存入 `redis-core` 的 `upseek:sess:{session_id}`（含 `user_id, username, role, issued_at`，TTL `7d`）；
   * 登录响应同时通过 JSON 返回 `session_id` 并种下 `HttpOnly; SameSite=Lax` Cookie（使原生 `EventSource` SSE 与 `<img src>` 封面/头像请求自动携带鉴权）；登出或封禁直接 `DEL` Redis Key 即时生效。
2. **三级角色权限（RBAC）**：
   * **`VIEWER`（只读用户）**：浏览创作者与归档列表、查看视频详情与已生成的 AI 导读、执行多模态检索；
   * **`MEMBER`（普通成员）**：在 `VIEWER` 基础上，可新建归档、分片上传关联视频、触发 AI 导读及发起任务重试/产物重做；
   * **`ADMIN`（管理员）**：在 `MEMBER` 基础上，可执行归档视频彻底移除、用户管理与 `sys_config` 运行期配置修改。
3. **请求限流与并发互斥（入口 / 出口 / 单资源三层）**：
   * **入口限流（Gin 中间件 + Redis 固定窗计数）**：按 `upseek:ratelimit:{scope}:{id}` 计数，限额读取 `sys_config` 的 `ratelimit.{scope}`（`{"limit":N,"window_sec":W}`，短 TTL 缓存热生效），超限返回 `429`（`login` 按 IP，`search / ingest / summary` 按 `user_id`；分片 `chunks` 接口不走频率限流）。
   * **出口限速（进程内 `x/time/rate` + MQ 延迟退避）**：每个平台 `Extractor` 实例、LLM 客户端与 Embedding 客户端各自持有进程内令牌桶 limiter；若仍遇源站 `-352` 或 API `429`，Worker 投递带 `DeliveryTimestamp` 的延迟消息至 `UPSEEK_RETRY_TASK` 退避重试（上限 `maxWorkAttempts = 5`，超限投 `TASK_DONE{error}` 由 Master 置 `FAILED`）。
   * **单资源并发互斥**：同一 `(video_item_id, task_type)` 槽位至多存在一行非终态工单（冲突直接返回 `409 Conflict`）；同一视频分 P 的并发建档由短期锁 `upseek:lock:ingest:{creator_id}:{external_id}:{part_id}` 加 MySQL 唯一键兜底。

---

## 2. 系统架构、Master-Worker 边界与运行期配置

### 2.1 Go Master、Go 无状态 Worker 与 Python 无状态推理拓扑

为了保证 DAG 推进、全局 CAS 引用登记与倒排/向量索引写入的单点强一致，同时让重计算节点可任意水平扩缩容而无需暴露核心数据库，系统严格划分三类进程角色（Go 二进制支持通过 `role: all | master | worker` 单体合跑或物理拆分部署，代码包级强制隔离依赖）：

1. **Go Master（控制面 + DAG 编排 `CG_GO_ORCH` + 增量 Online GC）**：
   * **独占基础设施**：**MySQL 8.4**、**Redis**（`redis-core` 会话/限流/锁/实时进度 + `redis-cache` 向量与检索缓存）、**内嵌 Bleve v2**（本地单写者倒排索引）、**Qdrant**（视觉向量库）、**SeaweedFS S3 单桶 `upseek`**、**RocketMQ**。
   * **核心权责**：承载全部 HTTP API；独占 DAG 状态机迁移与按 `task_id` 的 **Fencing Token** 校验；将 Worker 写入 `tmp/{task_id}/` 的暂存产物原子晋升（`Promote`）至 `blobs/xx/{sha256}`；统一执行 Bleve 字幕建索引与 Qdrant 代表帧向量覆盖写入；运行事件驱动增量 Online GC。
2. **Go Worker（纯无状态算力节点：`internal/worker` 包零 DB / Redis / Bleve / Qdrant 依赖）**：
   * **持有基础设施**：**仅 RocketMQ + S3 单桶 `upseek` + 出站 HTTP（源站抓取 / AI 推理服务）**。
   * **执行契约**：消费 Master 下发的自包含工作消息（`WorkMessage`，内含任务输入哈希与运行期模型配置快照）$\to$ 从 S3 `blobs/` 读取只读输入媒体 $\to$ 执行重 CPU/GPU/网络计算（流式抓取与首帧探测、音频切片与 ASR、视频解码静帧折叠 + Embedding 编码 + Medoid 聚簇、LLM 导读）$\to$ 将待晋升产物写入独占的 `tmp/{task_id}/...` $\to$ 发送 `TASK_DONE` 事件回 Master（运行期通过 `TASK_EVENT` 上报启动与进度，通过轮询 S3 `tmp/{task_id}/_cancelled` 墓碑支持秒级协作式取消；崩溃重试一律从头幂等重跑，不维护脆弱的中间推理断点）。
   * **为什么天然免疫僵尸 Worker（Zombie Worker）乱序覆盖？** Worker 只写自身 `task_id` 隔离的 `tmp/{task_id}/` 命名空间，绝不直写 `blobs/`、MySQL、Bleve 或 Qdrant；一旦原任务因超时或取消离开非终态，迟到苏醒的旧 Worker 发来的 `TASK_DONE` 在 Master 验牌时因 `task_id` 状态已终结被直接丢弃并清理 `tmp/{task_id}/`。
3. **Python 纯无状态推理服务（`python/upseek_inference/`，FastAPI + `uv`）**：
   * **不连接 RocketMQ / MySQL / Redis / Bleve / Qdrant，不持有 S3 凭据**；所有多模态输入均由 Go Worker **主动 Push**（图像采用 `data:image/webp;base64,...`，音频采用 `multipart/form-data` 二进制流），既免去 S3 临时中转往返，又使本地 Python 与阿里云百炼/公网 OpenAI 兼容 API 100% 同构互通（彻底避免将内网 S3 Presigned URL 发往公网 API 导致拉取失败）：
     1. **视觉与跨模态编码**：`POST /v1/embeddings`（加载 `tencent/WeMM-Embedding-2B`）；
     2. **语音转写与说话人分离**：`POST /v1/asr/transcriptions`（加载 `OpenMOSS-Team/MOSS-Transcribe-Diarize`）。

---

### 2.2 平台提取器抽象（`Extractor`）

系统以 `platform`（`bilibili`、`youtube`、`other`）为键维护 `Extractor` 注册表，统一暴露三类方法：

1. **分析（`Analyze`）**：识别输入 URL，提取 `external_id` 与 `part_id`。`platform_uid` 由 `Fetch` 的视频元数据写入 `creator.platform_uid`；创作者主页预览入口在 `Preview` 中直接解析 `platform_uid`。
2. **拉取（`Fetch`）**：在无状态 `FETCH` Worker 内拉取单视频元数据、封面图（转码 640p WebP；拉取或解码失败明确记录结构化警告日志并回退视频首帧提取）、创作者头像（转码 256p WebP；每次抓取均计算 `SHA-256`，头像未变则 CAS 哈希不变零缓存击穿，换头像则自动更新 `avatar_hash`）、平台原生 CC 字幕，以及分离后的纯音频流与 360p 纯画面流（`8MB Range` 分片边拉取边算 `SHA-256` 经 S3 Multipart 写入 `tmp/{task_id}/`）。
3. **渲染（`Render`）**：根据 `video_item` 与目标秒数 `sec`，渲染精确到秒的原片跳转链接（如 B 站 `?p=2&t=134`、YouTube `&t=134s`、`other` 回退 `source_url`）。

---

### 2.3 运行期配置 `sys_config` 与模型空间隔离

`sys_config(cfg_key, cfg_value JSON)` 表承载全部运行期可热改配置，Master 经 `redis-cache` 短 TTL 缓存读取，派发任务时将所需配置快照注入 `WorkMessage` 下发给无状态 Worker：

1. **AI Provider 配置（`ai.visual.config` / `ai.llm.config` / `ai.asr.config`）**：
   * 统一结构为 `{"active_model": "<key>", "models": {"<key>": {"driver": "local_python | openai_compat | bailian | stub", "endpoint": "...", "credential": "...", ...}}}`；管理面写入时强制校验 `active_model ∈ models.keys()` 并探活端点。
   * **视觉向量空间隔离（一空间一 Collection）**：
     * `ai.visual.config` 中 `models` 的 key 即**向量空间标识 `modelSpaceId`**（如 `wemm_2b_2048d`），对应独立的 Qdrant Collection `visual_frames_{modelSpaceId}`。
     * **写走派发快照**：Master 派发 `VISUAL` 任务时将当前 `active_model` 快照进工单负载与 `WorkMessage`；Master 收尾提交 Qdrant 点集后将 `space` 落戳至 `video_item.visual_model`。
     * **查同 `active_model`**：检索端仅查 `visual_frames_{active_model}`；当 `visual_status == 'READY' && visual_model != active_model` 时，读时对外派生 `OUTDATED` 状态。
2. **平台凭据与系统旋钮**：
   * `extractor.bilibili`：`{"sessdata": "..."}`（可留空；未配置或疑似失效时 `cc_status` 保持 `'PENDING'` 或保留已有 `'READY'` 状态，不报错）；
   * `summary.auto`：`{"enabled": false}`（建档时是否自动将 `SUMMARY` 烘焙为入库 DAG 末位节点）；
   * `task.retention`：`{"done_days": 30, "failed_days": 90}`（全终态历史任务组自动清理周期）；
   * `search.subtitle.m`（默认 `2000`）、`search.visual.k`（默认 `4000`）、`search.visual.min_score`（默认 `0.55`）、`ratelimit.{login,search,ingest,summary}`。

### 2.4 启动配置 `config.yaml`

进程级接线由 **`golang/config.yaml`** 承载（内置默认值 → `config.yaml` → `UPSEEK_*` 环境变量覆盖）：
* `role`（`UPSEEK_ROLE`，默认 `all`：单进程合跑 Master + Worker；可选 `master` 或 `worker`，其中 `worker` 模式仅初始化 S3、Extractor 与 MQ 消费者，不连接 MySQL / Redis / Bleve / Qdrant）
* `http.addr` / `http.cookie_secure` / `http.trusted_proxies`
* `log.level` / `log.format`
* `mysql.dsn`、`redis.core_addr` / `redis.cache_addr`
* `s3.endpoint` / `s3.access_key` / `s3.secret_key` / `s3.region` / **`s3.bucket`**（默认 `upseek`，单一私有内网桶）
* `qdrant.url` / `qdrant.api_key`、`bleve.root`、`ytdlp`
* `mq.endpoint` / `mq.access_key` / `mq.secret_key`、`dispatch.in_process`
* `admin.username` / `admin.password`、`session.ttl`

---

## 3. 全局 CAS 存储、增量 Online GC 与四阶段流水线

### 3.1 单桶全局 CAS 存储模型与防投毒晋升（OCI Push 模型）

1. **单一私有内网桶 `upseek` 前缀布局**：
   * **`blobs/{hex[:2]}/{sha256_hex}`**：全局不可变内容寻址（CAS）正式资产区，统一存放视频流、纯音轨、封面 WebP、头像 WebP、CC 字幕 JSON、ASR 字幕 JSON 与导读 JSON。**铁律：任何对象进入 `blobs/` 前必须经过服务端亲自流式验算真实 `SHA-256`**，严禁盲信客户端自报摘要直写 `blobs/`（防全局 CAS 投毒；废弃非密码学的 `CRC64NVME` 设想，全链路唯一哈希算法为 `SHA-256`）。
   * **`tmp/{task_id}/...`**：未验算分片上传 staging、Worker 产出暂存、Master/Worker 交接载荷（如 `visual.json`）及取消墓碑（`_cancelled`）。
   * **S3 Lifecycle 规则（挂于同一 `upseek` 桶）**：① 全局 `Prefix: ""` -> `AbortIncompleteMultipartUpload: 1d`；② 局部 `Prefix: "tmp/"` -> `Expiration: 3d`。
2. **`Promote(tmpKey, expectedSHA256, size)` 零浪费晋升协议**：
   * Master 核对服务端算出的摘要与预期一致后：
     1. 在 DB 登记 `INSERT INTO cas_blob(sha256, size_bytes) VALUES (?, ?) ON DUPLICATE KEY UPDATE created_at = NOW(3)`，同时写入 `cas_gc_queue` 延迟审查兜底（防晋升后事务回滚沦为永久未挂接孤儿）；
     2. `HeadObject("blobs/xx/{sha256}")`：若尚不存在，执行同桶服务端 `CopyObject("tmp/...", "blobs/xx/{sha256}")`；若已存在（如 B 站多 P 合集共用同一张封面、重复上传同源媒体），直接跳过拷贝天然去重；
     3. **立即执行 `DeleteObject("tmp/...")`**，长期空间浪费严格为 0。
3. **无引用计数器、零竞态的事件驱动增量 Online GC**：
   * **不维护脆弱的 `ref_count` 整数列**（避免跨 S3 与 DB 崩溃导致计数永久漂移），仅以 `cas_blob` 主键行锁作为并发串行化锚点，配合 `cas_gc_queue(sha256, review_after)` 增量待审队列实现 $O(\text{变更量})$ 回收（不做全表扫描）：
   * **入队时机（仅 3 处，均在各自 DB 事务内幂等 `INSERT ... ON DUPLICATE KEY UPDATE`）**：① `cas_blob` 新晋升登记时；② 业务行重做将旧非空哈希 `H_old` 替换为不同哈希时；③ `DELETE /api/v1/videos/{id}` 删除视频行时将关联的非空哈希批量入队（当场不调 S3 删除，HTTP 毫秒级返回）。
   * **Master 定时 GC 循环**：按索引取 `review_after <= NOW(3)` 到期批次 $\to$ 开启短事务执行 `SELECT sha256 FROM cas_blob WHERE sha256 = ? FOR UPDATE`（与并发秒传/晋升严格互斥） $\to$ 走二级索引执行 `EXISTS` 检查 `video_item`（6 个 `*_hash` 列）与 `creator`（`avatar_hash` 列）是否仍引用该哈希 $\to$ 若仍有引用则仅删队列行提交；若确认零引用则调用幂等 `s3.DeleteObject("blobs/xx/{H}")`（忽略 `404`）并删除 `cas_blob` 与 `cas_gc_queue` 行提交。

---

### 3.2 资产事实（`video_item`）与工单执行态（`video_task`）分离模型

1. **显式轨道状态 + 内容哈希指针（取代旧版一列四用的 `*_ver = task_id`）**：
   * 彻底移除旧版将 `video_task.id` 同时当作三态枚举、S3 文件名、Qdrant 过滤键与前端缓存键的 `*_ver` 机制，解耦 `video_item` 与历史任务行的隐式外键绑定：
     * **五个显式状态列（`media_status / cc_status / asr_status / visual_status / summary_status`）**：取值 `'PENDING'`（未定论） / `'READY'`（产物就绪） / `'EMPTY'`（确认无该项资产，缺席 $\ne$ 失败）。
     * **六个 `BINARY(32) NULL` 内容哈希列**：`video_hash`、`audio_hash`、`cover_hash`、`cc_hash`、`asr_hash`、`summary_hash`。重跑阶段期间线上持续读取旧哈希指向的不可变 `blobs/` 对象；Master 收尾事务原子切换为新哈希并将被替换的旧哈希送入 `cas_gc_queue`。
2. **纯算力工单表 `video_task` 与 Y 字型汇流 DAG 拓扑（舱壁隔离）**：
   * **5 个纯服务端异步算力类型**：`FETCH`、`DEMUX`、`ASR`、`VISUAL`、`SUMMARY`（客户端分片上传已剥离为独立 `uploads` 会话通道，`video_task` 100% 仅承载可脱离客户端独立调度的服务端任务；原 `FRAMES` 已流式并入 `VISUAL`，原 `INDEX` 已收口为 Master 收尾内联毫秒级更新）。
   * **Y 字型汇流 DAG 边**：
     * `URL_FETCH` 入口：**`FETCH → {ASR, VISUAL}`**（独立外网控频消费组 `CG_GO_FETCH`）；
     * `FILE_UPLOAD` 入口：**`DEMUX → {ASR, VISUAL}`**（独立内网极速解复用消费组 `CG_GO_DEMUX`，免受外网爬虫限速队头阻塞）；
     * 当 `summary.auto = true` 时追加末位汇合边 `{ASR, VISUAL} → SUMMARY`（缺席成员计为已定论）。
   * **六种状态**：`WAITING | PENDING | RUNNING | FAILED | DONE | CANCELLED`；同 `(video_item_id, task_type)` 槽位任意时刻至多一行非终态。
   * **Fencing 与内联索引收尾（Master `CG_GO_ORCH`）**：
     1. Master 收到 `TASK_START{task_id}` 将 `PENDING` 行置为 `RUNNING` 并推送 SSE；
     2. Master 收到 `TASK_DONE{task_id, error?, outputs}` 时，在 `video_item FOR UPDATE` 行锁保护下核对 `video_task.id == task_id` 仍处于可收尾态（`PENDING / RUNNING`，天然拦截取消或过期后的僵尸 Worker）：
        * `FETCH` / `DEMUX` 完工：晋升视频、纯音轨、封面、头像、CC 字幕入 `blobs/`，回填 `duration_sec` 与 `creator.space_url`；**若 CC 已定论，当场同步更新 Bleve `"{id}:cc"` 文档并失效 `upseek:subdoc:{id}:cc`**（即使无 GPU 导致 `ASR` 失败，原生 CC 字幕依然立即可搜）；提拔 `ASR` 与 `VISUAL`。
        * `ASR` 完工：晋升 `asr.json` 入 `blobs/`（空轨置 `asr_status = 'EMPTY'`），**在同一收尾流程内同步更新 Bleve 双轨文档、失效 Redis `SubtitleDoc` 缓存并置 `norm_version = CurrentNormVersion`**，彻底消除字幕落盘与倒排索引之间的错位窗口。
        * `VISUAL` 完工：读取 `tmp/{task_id}/visual.json` 代表帧点集并立即删除该临时对象，对 Qdrant `visual_frames_{space}` 执行 `EnsureCollection` + **`DeleteByFilter(video_item_id == id)` + `Upsert(points)`**（单视频仅数十~百余点，耗时 ~20ms，Qdrant 库内永无旧代孤儿点，检索热路径无需回表过滤代次），更新 `visual_status` 与 `visual_model = space`。
        * `SUMMARY` 完工：无可用字幕时置 `summary_status = 'EMPTY'`；否则晋升 `summary.json` 入 `blobs/`，置 `summary_status = 'READY'`。

---

### 3.3 媒体获取、创作者前置与纯字节上传通道（`URL_FETCH` 与 `FILE_UPLOAD`）

1. **链接自动抓取（`URL_FETCH`）**：
   * 建档事务自动同步平台 `creator`、创建 `video_item` 与 `{FETCH, ASR, VISUAL[, SUMMARY]}` 工单组（提交成功后更新 Bleve 标题文档），投递 `FETCH_MEDIA` 至 `CG_GO_FETCH`。
   * 无状态 `FETCH` Worker 拉取分离纯音频流与 360p 视频流（边流式写入 `tmp/{task_id}/{audio,video}` 边内存计算 `SHA-256`），下载转码封面（失败自动回退视频首张非黑关键帧）与创作者头像，拉取 CC 字幕写入 `tmp/{task_id}/cc.json`，汇总各暂存对象哈希与时长上报 `TASK_DONE`。
2. **创作者前置与无锁乐观并发上传（`FILE_UPLOAD`）**：
   * **创作者管理（`POST /api/v1/creators`）**：支持显式新建平台创作者（填平台与 UID，或粘贴链接由 `Extractor` 自动解析昵称与 UID）或本地自定义分类（`platform = 'other'`，后端分配唯一 `custom_<uuid>`）；`(platform, platform_uid)` 创建后不可变，本地上传强制关联已存在的 `creator_id`。
   * **三步纯字节上传通道（未完成传输零 `video_item` / `video_task` 残留）**：
     1. `POST /api/v1/uploads/init`：提交 `creator_id`、可选 `source_url / part_id / page_no`、`file_sha256`、`total_size` 及可选续传 `resume_session_id`。
        * **只读防重预检**：若携带平台链接则校验 `creator.platform` 一致性并查 `video_item` 的 `uk_creator_ext_part`，已存在则 0 字节返回 `409 already_exists`（附 `existing_video_id`）；
        * **全局秒传与软确认**：查 `cas_blob` 命中且 S3 `blobs/xx/{file_sha256}` 存在时，签发 `instant = true` 会话，同时若 `video_item` 已有同 `video_hash` 条目则附带 `existing_video` 供前端弹窗确认（一键查看已有条目或确认 0 字节秒传新建）；
        * **常规初始化 / 断点续传**：未命中时在 `redis-core` 维护 `12h` TTL 会话（绑定当前 `user_id` 归属），在 `tmp/uploads/{session_id}/raw` 创建或复用 S3 Multipart 并通过 `ListParts` 返回 `missing_parts`。
     2. `PUT /api/v1/uploads/{session_id}/chunks/{idx}`：校验会话 `user_id` 归属后，**零数据库交互、零分布式锁**，直接将 $\le 8\text{MB}$ 分片转发至 S3 `UploadPart("tmp/uploads/{session_id}/raw")`，支持多路并发与任意时长断网恢复（取消上传调 `DELETE /api/v1/uploads/{session_id}` 清理 Multipart 与会话）。
     3. `POST /api/v1/uploads/{session_id}/complete`：提交业务表单（`creator_id, title, part_title, description, tags, source_url, force_duplicate`）。
        * 凭会话幂等状态防止客户端超时重试重复建档；
        * 若非秒传：调 `CompleteMultipartUpload` 在 `tmp/uploads/{session_id}/raw` 合成完整对象，**对 S3 实际落盘对象做唯一真源流式 `SHA-256` 校验**后调用 `Promote` 晋升至 `blobs/xx/{file_sha256}`（失败则删临时对象并返回 `409 sha256_mismatch`）；
        * 若 `!force_duplicate` 且入库前库内已有同 `video_hash` 记录，返回 `409 duplicate_content`（附 `existing_video`）衔接前端秒传确认框；
        * 单事务原子插入 `video_item`（写入 `video_hash`，`cc_status = 'EMPTY'`，由 `uk_creator_ext_part` 做并发终极裁决）与 `{DEMUX, ASR, VISUAL[, SUMMARY]}` 工单组，事务提交后更新 Bleve 标题文档并向 `CG_GO_DEMUX` 投递 `DEMUX_MEDIA`（无状态 Worker 从 `blobs/xx/{video_hash}` 探测 `duration_sec`、Stream Copy 分离纯音轨 `audio_hash` 及解码首张非黑帧生成封面 `cover_hash`）。

---

### 3.4 五类算力节点执行规范、幂等重试、重做与下架规则

| 阶段节点 (`task_type`) | MQ Tag / 消费组 | 无状态 Worker 执行逻辑（仅依赖 MQ + S3 `upseek`） | Master (`CG_GO_ORCH`) 验牌收尾与内联动作 |
| :--- | :--- | :--- | :--- |
| **`FETCH`** | `FETCH_MEDIA`<br>(`CG_GO_FETCH`) | 外站源流式拉取音视频、封面（含首帧兜底）、头像、CC 字幕至 `tmp/{task_id}/` | `Promote` 各产物入 `blobs/`，更新 `video_hash / audio_hash / cover_hash / avatar_hash / cc_hash / duration_sec` 与 `media_status / cc_status`；内联更新 CC 的 Bleve 索引；提拔 **`ASR`**、**`VISUAL`** |
| **`DEMUX`** | `DEMUX_MEDIA`<br>(`CG_GO_DEMUX`) | 内网读取已验算 `blobs/xx/{video_hash}`，Cgo 探测时长、提取首张非黑帧 640p WebP 封面、Stream Copy 无损分离纯音轨至 `tmp/{task_id}/` | `Promote` 音轨与封面入 `blobs/`，更新 `audio_hash / cover_hash / duration_sec` 与 `media_status = 'READY'`；提拔 **`ASR`**、**`VISUAL`** |
| **`ASR`** | `TRANSCRIBE_AUDIO`<br>(`CG_GO_ASR`) | 若无音轨（`audio_hash` 为空）直接上报空轨；否则下载纯音轨 `blobs/xx/{audio_hash}`，$\le 600\text{s}$ 单次、$> 600\text{s}$ 按 9min/10s 重叠本地切片，以 **`multipart/form-data` 二进制流直接 POST Python ASR**，合并接缝后写 `tmp/{task_id}/asr.json` | `Promote` 字幕入 `blobs/`，置 `asr_status = READY \| EMPTY`；**当场内联重建该视频双轨 Bleve 文档、失效 Redis `SubtitleDoc` 缓存、置 `norm_version = CurrentNormVersion`**；若自动导读开启且 `VISUAL` 已 `DONE`，提拔 **`SUMMARY`** |
| **`VISUAL`** | `EMBED_VISUAL`<br>(`CG_GO_VISUAL`) | 下载 `blobs/xx/{video_hash}`，Cgo `libavcodec` 全量解码 + `MAD <= 3.0` 静帧折叠 $\to$ **Go 有界 Channel 背压** $\to$ 攒批以 `data:image/webp;base64,...` 调 `EmbeddingProvider` $\to$ $\tau=0.96$ Medoid-Ball 聚簇，代表帧点集写 `tmp/{task_id}/visual.json` | 读取并删 `tmp/{task_id}/visual.json`，对 Qdrant `visual_frames_{space}` 执行 **`DeleteByFilter(video_item_id) + Upsert`**，置 `visual_status = READY \| EMPTY` 与 `visual_model = space`；若自动导读开启且 `ASR` 已 `DONE`，提拔 **`SUMMARY`** |
| **`SUMMARY`** | `GENERATE_SUMMARY`<br>(`CG_GO_SUMMARY`) | 若双轨字幕皆空则直接上报空导读；否则从 `blobs/` 读取双轨字幕与 `cover_hash`（视觉模型开启时编码为 `data:image/webp;base64,...`），调 LLM 生成含 `src_cc_hash / src_asr_hash` 的导读 JSON 写 `tmp/{task_id}/summary.json` | `Promote` 导读入 `blobs/`，置 `summary_status = READY \| EMPTY` 与 `summary_hash` |

**无断点幂等重跑实测依据**：
* 视频解码受 GOP 帧间预测约束且静帧折叠（`media.Fold`）为有状态顺序状态机，无法跳帧恢复；
* 实测视觉流（见 `docs/plans/EXPERIMENTS_VISUAL.md`）端到端吞吐达 **`19 ~ 20× 实时`**（PPT/教程类达 `87 ~ 99× 实时`，407.5s 视频解码折叠 `4.6s` + Embedding `16s` 合计仅 `20.5s`）；听觉流（见 `docs/plans/EXPERIMENTS_ASR.md`）端到端吞吐达 **`23 ~ 85× 实时`**（180s 高密度口播仅 `7.78s`）。
* 因此全部 Worker 均不维护中间批次/分段断点缓存，任务中断重试一律从头幂等重跑，彻底消除断点序号错位与切模型后的脏缓存风险。

**重做、运维与毫秒级下架**：
1. **重做（`POST /api/v1/videos/{id}/redo`）**：
   * `target = "media"` $\to$ 按 `video_item.ingest_mode` 派发 `{FETCH, ASR, VISUAL}`（`URL_FETCH`）或 `{DEMUX, ASR, VISUAL}`（`FILE_UPLOAD`）；
   * `target = "visual"` $\to$ 派发 `{VISUAL}`；
   * `target = "asr"` $\to$ 派发 `{ASR}`（收尾自动重刷 Bleve）；
   * `target = "summary"` $\to$ 派发 `{SUMMARY}`；
   * `target = "index"` $\to$ Master 直接从 `blobs/` 的 `cc_hash / asr_hash` **同步毫秒级重刷 Bleve 与缓存**，无需建异步工单。
2. **视频下架删除（`DELETE /api/v1/videos/{id}`）**：无非终态工单时（否则 `409`），同步删除 Bleve 文档与 `SubtitleDoc` 缓存、删除 Qdrant 所有注册空间中 `video_item_id == id` 的点，随后在同一 MySQL 事务内将该视频关联的非空 `*_hash` 写入 `cas_gc_queue` 并物理删除 `video_task` 与 `video_item` 行（S3 物理对象由后台增量 Online GC 安全验证零引用后回收，彻底保护多视频共享的 CAS 对象）。

---

## 4. 视觉、听觉与 AI 导读核心算法

### 4.1 视觉流：内存有界背压流水线与两级压缩

1. **第一级：全量解码 + `64×64` 灰度 `MAD <= 3.0` 静帧折叠（Go Cgo `libavcodec`）**：
   * 逐帧顺序解码（`STEP = 1`），通过 `unsafe.Slice` 零拷贝读取 `YUV420P` 的 $Y$ 亮度平面下采样至 `64×64` 灰度图，计算与上一存活锚点帧的平均绝对像素差 `MAD`：当 `MAD <= 3.0` 且距上一存活锚点时间间隔 `<= 10.0s` 时原位顺延 `end_sec` 并释放帧；否则按长边上限 `640` 等比缩放编码为 ~25KB WebP 推入**有界内存 Channel**（容量 `2 × batch_size`，内存峰值仅 ~1.6MB，解码速度过快时自动阻塞背压）。
2. **第二级：Base64 批量编码 + 全视频 Medoid-Ball 代表帧聚簇（$\tau = 0.96$）**：
   * 消费协程从有界 Channel 攒够 `batch_size`（本地默认 `32`，百炼上限 `10`）张帧，封装为 `data:image/webp;base64,...` 调用 `EmbeddingProvider`（候选帧指令 `"Describe the visual content of this video frame."`）获取 **2048 维** L2 归一化向量。
   * 全片编码完成后，在内存做全视频范围 $\tau = 0.96$ Medoid-Ball 贪婪聚簇，每个簇取真实中心帧向量 $\mu_k = v_{m_k}$ 与代表时刻 $\text{rep\_sec}_k = t_{m_k}$，成员时间跨度按相邻间隔 $\le 1\text{s}$ 合并为 `intervals` 数组，序列化至 `tmp/{task_id}/visual.json` 交由 Master 覆盖写入 Qdrant。

---

### 4.2 听觉流：双轨独立 CAS 存储、流式分段合并与内联倒排

1. **CC 与自建 ASR 双轨独立 CAS 存储**：
   * 原生 CC 与自建热词增强 ASR（注入 `creator.name` + 长度 $\le 15$ 的短标签）分别以真实内容哈希存入 `blobs/xx/{cc_hash}` 与 `blobs/xx/{asr_hash}`。
2. **长音频（`> 600s`）本地切分与 `multipart/form-data` 二进制直传**：
   * 音频 `≤ 600s` 直接将纯音轨文件以 `multipart/form-data` 流式 POST 至 `/v1/asr/transcriptions`；
   * 音频 `> 600s` 时，按固定片长 `540s`（9 分钟）+ 重叠 `10s` 在 Worker 本地临时目录无损 Stream Copy 切分（毫秒级完成），逐片直接 HTTP POST 二进制音频流至推理端，说话人标签加片序号前缀（`S01@0`），在 10 秒重叠窗内按最邻近句界 + 保守前后缀 LCS 去重合并。
3. **Master 内联 Bleve 索引与 `SubtitleDoc` 锚点缓存**：
   * Master 在 `FETCH`（CC 变化）与 `ASR` 收尾时，直接读取 `blobs/` 字幕 JSON 构建 `"{video_item_id}:cc"` / `"{video_item_id}:asr"` 位置倒排文档写入 `./data/bleve/subtitles_v{CurrentNormVersion}.bleve`，并删除 `redis-cache` 中的 `upseek:subdoc:{video_item_id}:{track}`。进程启动时由 Master 后台协程 `SyncSubtitles` 静默补齐任何 `norm_version != CurrentNormVersion` 的历史条目。

---

### 4.3 按需 AI 结构化导读（`GENERATE_SUMMARY`）

1. **输入组装**：无状态 `SUMMARY` Worker 从 `blobs/` 读取非空的 CC / ASR 字幕与封面图（若激活 LLM 开启 `vision: true` 且存在 `cover_hash`，将封面编码为 `data:image/webp;base64,...` 随请求推送，兼容本地与公网多模态云 API）。
2. **结构化输出与内容血缘校验**：生成单一 JSON 对象晋升入 `blobs/xx/{summary_hash}`：
   ```json
   {
     "overall_summary": "全片核心内容摘要...",
     "chapters": [
       {"start_sec": 0, "end_sec": 145, "title": "章节标题", "summary": "本节要点..."}
     ],
     "src_asr_hash": "e3b0c442...",
     "src_cc_hash": ""
   }
   ```
   详情页读取导读时，比对当前 `video_item` 的 `asr_hash / cc_hash` hex 与导读内嵌的 `src_asr_hash / src_cc_hash`，仅当真实字幕内容发生变化时返回 `stale: true`。

---

## 5. 多模态检索与打分机制

### 5.1 字幕检索：字符 n-gram 位置索引与连续子串统一打分
* 查询串按空白切分为词项 $Q = [w_1, \dots, w_K]$，经 NFKC、小写折叠、OpenCC 单字繁转简与标点归一化后，在 Bleve `g1 / g2 / g3`（自定义 `RuneNGramTokenizer` 保留精确码点 `Position`）粗召回候选字幕轨文档；
* 在 `SubtitleDoc.NormSeq` 中提取极大连续公共子串，按稀有度权重 $w(f) = |f| \cdot \text{IDF}(f)$ 与窗口内间距衰减公式计算 `hit.score` $\in (0, 1]$，经 `Anchors` 二分还原 `[start_sec, end_sec]` 与 $\le 80$ 字高亮 `snippet`。

### 5.2 画面检索：无代次过滤负担的直接向量召回
* 支持纯文本、纯图/裁剪子图、图文融合三种输入形态，查询向量缓存在 `redis-cache`（`upseek:emb:q:{ver}:{space}:{digest}`，配合 `singleflight`）；
* 调用 Qdrant `/points/query`（下推 `video_item_id / creator_id / platform / pub_ts` 过滤与 `score_threshold`）；**由于 Master 在收尾与下架时严格保证 Qdrant 内每个视频仅有唯一当前有效点集，检索端无需再回表 MySQL 核对版本代次**，直接按 `video_item_id` 归组排序并缓存至 `redis-cache`（仅对当前分页的 20 条视频查一次 MySQL 补齐标题与 `cover_hash` 元数据）。

### 5.3 结果归组、分页与 `meta` 关键词召回
* 「搜台词」与「搜画面」均按 `video.score = max(hit.score)` 降序归组缓存前 `1,000` 条视频（TTL `5m`），每页 `20` 条切片分页；
* 归档库列表 `q` 参数复用 Bleve `{video_item_id}:meta` 多值 `g1/g2/g3` 文档统一召回标题、分 P 与标签。

---

## 6. 存储模型与接口契约规范（DDL & API Contracts）

### 6.1 MySQL 8.4 完整建表 DDL（7 张表）

统一使用 `InnoDB` 与 `utf8mb4`，全局 CAS 哈希统一采用 **`BINARY(32)`** 存储原始 32 字节 SHA-256：

```sql
-- 1. 系统用户表
CREATE TABLE sys_user (
    id            BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    username      VARCHAR(64)     NOT NULL,
    password_hash VARCHAR(255)    NOT NULL,
    role          VARCHAR(16)     NOT NULL DEFAULT 'MEMBER' COMMENT 'ADMIN | MEMBER | VIEWER',
    status        VARCHAR(16)     NOT NULL DEFAULT 'ACTIVE' COMMENT 'ACTIVE | DISABLED',
    created_at    DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at    DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    UNIQUE KEY uk_username (username)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- 2. 全局 CAS 对象登记表（真理源与并发 GC 行锁锚点）
CREATE TABLE cas_blob (
    sha256     BINARY(32)      NOT NULL COMMENT 'SHA-256 原始32字节摘要',
    size_bytes BIGINT UNSIGNED NOT NULL COMMENT '对象字节数',
    created_at DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    PRIMARY KEY (sha256)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- 3. 事件驱动增量 GC 待审队列
CREATE TABLE cas_gc_queue (
    sha256       BINARY(32)  NOT NULL,
    review_after DATETIME(3) NOT NULL,
    PRIMARY KEY (sha256),
    KEY idx_review_after (review_after)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- 4. 创作者账号表
CREATE TABLE creator (
    id           BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    platform     VARCHAR(32)     NOT NULL DEFAULT 'other',
    platform_uid VARCHAR(128) COLLATE utf8mb4_0900_bin NOT NULL,
    name         VARCHAR(128)    NOT NULL,
    avatar_hash  BINARY(32)      NULL     COMMENT 'CAS 头像 SHA-256 -> blobs/xx/{hex}',
    space_url    VARCHAR(512)    NOT NULL DEFAULT '',
    created_at   DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at   DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    UNIQUE KEY uk_platform_uid (platform, platform_uid),
    KEY idx_name (name),
    KEY idx_avatar_hash (avatar_hash)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- 5. 视频与分 P 归档主表（显式轨道状态 + CAS 内容哈希指针）
CREATE TABLE video_item (
    id             BIGINT UNSIGNED NOT NULL AUTO_INCREMENT,
    creator_id     BIGINT UNSIGNED NOT NULL,
    external_id    VARCHAR(128) COLLATE utf8mb4_0900_bin NOT NULL,
    part_id        VARCHAR(64)  COLLATE utf8mb4_0900_bin NOT NULL,
    page_no        INT UNSIGNED    NOT NULL DEFAULT 1,
    ingest_mode    VARCHAR(16)     NOT NULL DEFAULT 'URL_FETCH' COMMENT 'URL_FETCH | FILE_UPLOAD',
    created_by     BIGINT UNSIGNED NOT NULL DEFAULT 0,
    title          VARCHAR(256)    NOT NULL,
    part_title     VARCHAR(256)    NOT NULL DEFAULT '',
    description    TEXT            NULL,
    tags_json      JSON            NULL,
    duration_sec   INT UNSIGNED    NOT NULL DEFAULT 0,
    pub_time       DATETIME        NULL,
    source_url     VARCHAR(512)    NOT NULL DEFAULT '',
    media_status   VARCHAR(16)     NOT NULL DEFAULT 'PENDING' COMMENT 'PENDING | READY',
    cc_status      VARCHAR(16)     NOT NULL DEFAULT 'PENDING' COMMENT 'PENDING | READY | EMPTY',
    asr_status     VARCHAR(16)     NOT NULL DEFAULT 'PENDING' COMMENT 'PENDING | READY | EMPTY',
    visual_status  VARCHAR(16)     NOT NULL DEFAULT 'PENDING' COMMENT 'PENDING | READY | EMPTY',
    summary_status VARCHAR(16)     NOT NULL DEFAULT 'PENDING' COMMENT 'PENDING | READY | EMPTY',
    video_hash     BINARY(32)      NULL,
    audio_hash     BINARY(32)      NULL,
    cover_hash     BINARY(32)      NULL,
    cc_hash        BINARY(32)      NULL,
    asr_hash       BINARY(32)      NULL,
    summary_hash   BINARY(32)      NULL,
    norm_version   INT UNSIGNED    NOT NULL DEFAULT 0,
    visual_model   VARCHAR(64)     NOT NULL DEFAULT '',
    created_at     DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at     DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    UNIQUE KEY uk_creator_ext_part (creator_id, external_id, part_id),
    KEY idx_creator_pub (creator_id, pub_time DESC),
    KEY idx_created_by (created_by),
    KEY idx_video_hash (video_hash),
    KEY idx_audio_hash (audio_hash),
    KEY idx_cover_hash (cover_hash),
    KEY idx_cc_hash (cc_hash),
    KEY idx_asr_hash (asr_hash),
    KEY idx_summary_hash (summary_hash)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- 6. 异步算力任务表（仅承载 FETCH | DEMUX | ASR | VISUAL | SUMMARY 五类纯服务端无状态算力节点）
CREATE TABLE video_task (
    id            BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT COMMENT '工单主键(兼作 Master 收尾 Fencing Token)',
    video_item_id BIGINT UNSIGNED  NOT NULL,
    task_type     VARCHAR(16)      NOT NULL COMMENT 'FETCH | DEMUX | ASR | VISUAL | SUMMARY',
    group_id      BIGINT UNSIGNED  NOT NULL COMMENT '同批派发组标识(=组内首行 id)',
    status        VARCHAR(16)      NOT NULL COMMENT 'WAITING | PENDING | RUNNING | FAILED | DONE | CANCELLED',
    retry_count   TINYINT UNSIGNED NOT NULL DEFAULT 0,
    error_msg     VARCHAR(1024)    NULL,
    payload_json  JSON             NULL     COMMENT '派发参数与运行时模型配置快照',
    created_at    DATETIME(3)      NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at    DATETIME(3)      NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    KEY idx_item_type (video_item_id, task_type, id),
    KEY idx_group (group_id),
    KEY idx_stall (status, task_type, updated_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- 7. 运行期配置 KV 表
CREATE TABLE sys_config (
    cfg_key    VARCHAR(128) NOT NULL,
    cfg_value  JSON         NOT NULL,
    updated_at DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (cfg_key)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;
```

---

### 6.2 Qdrant 向量库 Payload 结构（Collection：`visual_frames_{modelSpaceId}`）
* **向量配置**：`size = 2048`、`datatype = turbo8`、`distance = Cosine`。
* **Payload 结构与 4 个必建 Payload Index**（无 `visual_ver` 代次字段）：
  ```json
  {
    "video_item_id": 101,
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
  *Payload Index*：`video_item_id` (`Integer`)、`creator_id` (`Integer`)、`platform` (`Keyword`)、`pub_ts` (`Integer`)。

---

### 6.3 SeaweedFS 单桶路径与 RocketMQ 无状态编排契约

#### 1. S3 单桶 `upseek` 对象布局
* **`blobs/{hex[:2]}/{sha256_hex}`**（永久不可变 CAS 对象，由 `cas_gc_queue` 增量回收）：
  * 视频流（`.m4s/.mp4`）、纯音轨（`.m4s/.mp4`）、视频封面（640p `.webp`）、创作者头像（256p `.webp`）、`cc/asr` 字幕 JSON 数组、`summary` 导读 JSON 对象。
* **`tmp/...`**（`Expiration = 3d` + 全局 `AbortIncompleteMultipartUpload = 1d`）：
  * `tmp/uploads/{session_id}/raw`：本地分片上传独立沙箱对象（验算晋升后立即删除）；
  * `tmp/{task_id}/{video,audio,cover.webp,avatar.webp,cc.json,asr.json,summary.json}`：Worker 产出暂存对象（Master `Promote` 后立即删除）；
  * `tmp/{task_id}/visual.json`：`VISUAL` Worker 聚簇出的代表帧点集交接文件（Master 写入 Qdrant 后立即删除）；
  * `tmp/cancel/{task_id}`：Master 取消任务时写入的 0 字节协作式取消墓碑（独立于 `tmp/{task_id}/` 产物前缀，避免收尾清理由误删墓碑）。

#### 2. RocketMQ 5.x 消息契约（Topics：`UPSEEK_INGEST_TASK` + `UPSEEK_RETRY_TASK`）
* **消费组**：5 个无状态 Worker 消费组（`CG_GO_FETCH`、`CG_GO_DEMUX`、`CG_GO_ASR`、`CG_GO_VISUAL`、`CG_GO_SUMMARY`） + Master 编排组 `CG_GO_ORCH`（订阅 `TASK_DONE || TASK_EVENT`） + 死信组 `CG_GO_DLQ`。
* **自包含工作消息 `WorkMessage`**（Master 构建下发，Worker 无需访问数据库）：携带 `task_id`、`group_id`、`video_item_id`、`task_type`、输入 `*_hash` 列表、热词/标题简介元数据及模型配置快照。
* **过程事件 `TASK_EVENT`**：Worker 上报 `start`（推进 `PENDING -> RUNNING`）、`retry`（更新 `retry_count` 与最近重试原因，保持 `RUNNING` 以免 Master 重启重复派发延迟重试消息）、`progress` 与 `log`（由 Master 写入 `tasklive` Redis 并触发 SSE 推送）。
* **完工事件 `TASK_DONE`**：携带 `task_id`、`error` 及 `tmp/{task_id}/` 产出对象的 `{tmp_key, sha256, size}` 摘要清单与 `duration_sec / cc_state / owner_space / visual_tmp_key`。

---

### 6.4 核心 HTTP 与推理接口契约

1. **封面与头像 `immutable` 流式接口（`VIEWER`）**：
   * `GET /api/v1/videos/{id}/cover?h={cover_hash}`、`GET /api/v1/creators/{id}/avatar?h={avatar_hash}`：
   * 服务端按资源 ID 回表读取当前 `cover_hash` / `avatar_hash` 并从 `upseek` 桶 `blobs/{h[:2]}/{h}` **流式转发（`io.Copy`）** `image/webp`；当查询参数 `h` 与当前哈希一致时，响应头固定为 **`Cache-Control: private, max-age=31536000, immutable`**（否则降级为 `private, no-cache`，彻底废除拼查询参数的伪造 `ETag` 逻辑；内容不变 URL 恒定零重验证，内容改变哈希必变立即穿透缓存）。
2. **创作者创建与纯字节分片上传接口（`MEMBER / ADMIN`）**：
   * `POST /api/v1/creators`：创建平台创作者（或粘贴主页/视频链接自动解析）与本地自定义创作者；
   * `POST /api/v1/uploads/init`：请求 `{"creator_id", "source_url?", "part_id?", "page_no?", "file_sha256", "total_size", "resume_session_id?"}` -> 响应 `{"session_id", "part_size", "total_parts", "missing_parts": [...], "instant": bool, "existing_video?": {...}}`；
   * `PUT /api/v1/uploads/{session_id}/chunks/{idx}`：校验 `user_id` 归属后无锁并发上传分片（`DELETE /api/v1/uploads/{session_id}` 取消并释放分片）；
   * `POST /api/v1/uploads/{session_id}/complete`：完成校验与 CAS 晋升，单事务原子创建 `video_item` 并触发后台 `DEMUX` 提取时长/音轨/首帧封面。
3. **Go Worker $\leftrightarrow$ Python 无状态推理契约**：
   * `POST /v1/embeddings`：`input` 传 `data:image/webp;base64,...` 图像与文本指令，单批默认 `32` 帧；
   * `POST /v1/asr/transcriptions`：主契约采用 **`multipart/form-data`**（字段 `file` 为音频二进制流，字段 `hotwords` 为 JSON 字符串数组；同时保留 `application/json` 的 `audio_url` 分支仅供本地实验脚本调试），单次音频上限 `600s`。
