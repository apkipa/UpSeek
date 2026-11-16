# UpSeek 系统设计文档（v2）

> **项目定位**：视频内容结构化归档、双路索引（台词字符倒排 + 关键帧视觉向量）、多模态检索与按需 AI 导读系统。
> **工程架构**：控制面与状态编排由 **Go Master** 独占（`golang/`）；重 CPU/GPU/网络 I/O 由**纯无状态 Go Worker** 执行（仅连 `RocketMQ + S3 单桶`，零数据库/索引句柄依赖）；模型推理由 **Python** 无状态算子承载（`python/upseek_inference/`）；归档工作台采用 **Vue 3** 实现（`frontend/`）。
> **配套文档**：部署与运行手册见 [`docs/DEVELOPMENT.md`](../DEVELOPMENT.md)；架构决策与工程经验见 [`docs/DECISIONS.md`](../DECISIONS.md)。

---

## 1. 系统概述与交互流程

### 1.1 核心能力与合规边界

1. **双路归档索引（入库管线自动构建）**：
   * **台词路**：拉取平台原生 CC 字幕（若有）并运行热词增强 ASR（`MOSS-Transcribe-Diarize 0.9B`，附片内说话人标签 `[S01]`），双轨独立按 `SHA-256` 存入内网 S3 `blobs/`，由 Master 内联构建 **Bleve 字符 1/2/3-gram 倒排索引**。
   * **画面路**：无状态 `VISUAL` Worker 全量解码视频流、CPU 灰度差折叠静帧，经有界 Channel 背压批量调用 `WeMM-Embedding-2B` 编码 2048 维向量，单视频内做 Medoid-Ball 代表帧聚簇与多时间区间合并，由 Master 覆盖写入 **Qdrant**。
2. **统一归档浏览、综合混排与三级多模态检索**：
   * 单一工作台（`/library`）采用**「浏览态 ↔ 搜索结果态」同页原位切换**：无查询词且未附图时展示 **`[视频]` · `[创作者]`**；提交查询后切换为 **`[综合]` · `[视频]` · `[台词]` · `[画面帧]` · `[创作者]`**，文本回车默认落入纯 CPU 字面混排的 **`[综合]`**（零视觉推理开销），`[画面帧]` 严格在附图或显式切入时按需触发向量推理；形成**「全库 → 创作者主页 → 单视频详情」**一致的三级空间检索并一键跳转源站秒数。
3. **按需 AI 结构化导读与时间轴雪碧图预览**：
   * 入库管线独立运行无状态 `SPRITE` 节点，按关键帧跳解生成单包母版雪碧图（`USPR`，供前端时间轴与热力条鼠标悬停缩略图预览）；详情页按需（或随管线自动）调用 LLM，结合双轨字幕、简介及由母版按 `sys_config` 动态重拼的 `4×4` 画面 Contact Sheet（无雪碧图时回退封面）生成全片摘要（`overall_summary`）与章节时间轴（`chapters`）（说话人实名映射 `speaker_map` 与跨片声纹识别为 **TODO**）。

**合规边界（不做什么）**：
1. **私有 CAS 存储，不对外播放或分发**：音视频流与封面仅存入内网 `Private` 桶 `upseek` 供内部处理与重跑，不提供在线播放或原片下载接口。
2. **不导出完整逐字稿**：检索仅返回命中处 $\le 80$ 字 Snippet，详情页仅展示 AI 摘要与章节，不暴露字幕原文下载。
3. **播放流量归还源站**：已支持平台渲染带秒数的源站跳转链接；未知平台仅打开 `source_url`；无外链的本地上传条目仅支持检索。

---

### 1.2 前端核心视图交互（UX Flow）

前端（`Vue 3 + TypeScript + Vite + Tailwind CSS 4 + shadcn-vue`）桌面侧栏支持折叠为 `72px` 纯图标轨道（本地持久化，`≤760px` 自动切换为顶部横向导航）。

1. **统一归档与检索工作台（`/library`）**：
   * **单行通栏搜索框与路由同步**：支持输入标题、分 P、标签、`BV / av / YouTube ID`、源链接、台词、创作者名称/UID 或画面描述，右侧内嵌清空、按图搜帧（支持 `Ctrl+V` 粘贴截图）与提交按钮；附图后在栏下渲染缩略图胶囊（默认整图直搜，点「裁剪」弹出 `<canvas>` 框选局部）；查询条件同步至路由 Query（新检索走 `router.push` 支持浏览器后退回浏览态）。
   * **模式切换与筛选抽屉**：无 `q` 且未附图时仅展示 **`[视频]` · `[创作者]`**；提交文本默认进 **`[综合]`**（单次调 `POST /api/v1/search/all`），附图直达 **`[画面帧]`**。右侧筛选抽屉承载平台、发布起止日及维度专属条件（`[视频]` 任务状态与排序；`[台词]` `全部 / 仅 CC / 仅 ASR`；`[创作者]` 下隐藏）。
   * **结果卡片呈现**：视频类结果卡片统一展示封面、可点击创作者、分 P、发布时间、入库方式与五轨状态徽标；在此壳层上，`[综合]` 混排高相关创作者卡与附前 `3` 条高亮台词窗的视频卡，`[台词]` 展示真实轨标签（`[ASR · S01]` / `[CC]`）与 $\le 80$ 字高亮 Snippet，`[画面帧]` 渲染 `[00:00 ── duration_sec]` **水平时间轴热力条**（按片内相对得分着色，支持悬浮预览、点击跳秒与滑出「命中明细」抽屉）。
2. **创作者空间页（`/library/creator/{id}`）与视频详情页（`/library/video/{id}`）**：
   * **创作者空间页**：展示头像、平台/UID、`space_url`、归档数/总时长/最近归档及五轨覆盖统计；内置创作者范围搜索栏（未搜时分页浏览，提交后原位切换限定 `creator_id` 的 `[综合] · [视频] · [台词] · [画面帧]`），返回工作台保留原筛选与滚动位置。
   * **视频详情页**：展示元数据与源站外链（已有条目补传替换媒体文件为 **TODO**）、支持鼠标移动悬停预览画面的全片时间轴条、带内容血缘校验的 AI 章节导读，以及限定单视频的台词/画面片内检索（热力条同步支持命中点缩略图悬停预览）。
3. **新建归档页（`/new`）与渐进反馈**：
   * `video_item` 每行代表**一次具体的视听流归档快照**。支持**链接自动抓取（`URL_FETCH`）**（粘贴单视频或创作者主页预览勾选，单次上限 `20` 条）与**本地文件上传（`FILE_UPLOAD`）**（前置选定或新建创作者，命中已有内容哈希时弹窗秒传软确认，分片传输落在顶层路由 `/new` 切页不中断）。
   * 浏览器经 `EventSource` 订阅 `GET /api/v1/videos/{id}/events`（详情页单视频快照）与 `GET /api/v1/tasks/events`（任务中心节流变更信号）实时更新轨道状态、阶段进度与日志；台词轨与画面轨各自就绪即独立开放检索，互不阻塞。

---

### 1.3 用户鉴权、角色权限与三层限流

1. **认证（Redis Session + `Cookie / Bearer` 双通道）**：`bcrypt` 存密；登录生成 32 字节随机 `session_id` 写入 `redis-core` `upseek:sess:{id}`（TTL `7d`），同时通过 JSON 返回并种下 `HttpOnly; SameSite=Lax` Cookie（兼容原生 `EventSource` 与 `<img src>`）；登出或封禁直接 `DEL` 即时生效。
2. **角色权限（RBAC）**：`VIEWER`（浏览、详情、检索） $\subset$ `MEMBER`（新建归档、上传、生成导读、重试/重做） $\subset$ `ADMIN`（删除视频、用户管理、`sys_config` 修改）。
3. **限流与并发互斥**：
   * **入口限流**：按 `upseek:ratelimit:{scope}:{id}` 固定窗计数（配置源 `sys_config` `ratelimit.{login,search,ingest,summary}`，超限 `429`；`login` 按 IP，其余按 `user_id`，分片 `chunks` 不限频）。
   * **出口限速**：各平台 `Extractor`、LLM 与 Embedding 客户端持进程内 `x/time/rate` 令牌桶；遇源站 `-352` 或 API `429` 时投递带 `DeliveryTimestamp` 的延迟消息至 `UPSEEK_RETRY_TASK`（上限 `maxWorkAttempts = 5`）。
   * **单资源互斥**：同 `(video_item_id, task_type)` 至多一行非终态工单（冲突返 `409`）；`URL_FETCH` 建档由短期锁 `upseek:lock:ingest:{creator_id}:{source_key}` 加事务内 `creator FOR UPDATE` 串行判重。

---

## 2. 系统架构、提取器与配置模型

### 2.1 Go Master、Go 无状态 Worker 与 Python 无状态推理拓扑

Go 二进制支持通过 `role: all | master | worker` 合跑或物理拆分部署，代码包级强制隔离依赖：

1. **Go Master（控制面 + `CG_GO_ORCH` + Online GC）**：独占 **MySQL 8.4**、**Redis**（`redis-core` / `redis-cache`）、**内嵌 Bleve v2**（单写者文件锁）、**Qdrant**、**SeaweedFS S3 `upseek` 桶**与 **RocketMQ**；承载全部 HTTP API、DAG 状态迁移、`task_id` Fencing 校验、`tmp/ → blobs/` 原子 `Promote`、内联索引写入与增量 Online GC。
2. **Go Worker（`internal/worker` 零 DB / Redis / Bleve / Qdrant 依赖）**：仅持 **RocketMQ + S3 `upseek` + 出站 HTTP**；消费自包含 `WorkMessage`（含输入哈希与模型配置快照），从 `blobs/` 只读拉取输入，重计算产物仅写入独占暂存前缀 `tmp/{task_id}/` 后发 `TASK_DONE`（运行期经 `TASK_EVENT` 报启动与进度，启动前与运行中轮询 `tmp/cancel/{task_id}` 协作停止/终态防重墓碑；超时或取消后的旧 Worker 纵使迟到上报也会在 Master 验牌时被直接丢弃）。
3. **Python 无状态推理服务（`python/upseek_inference/`，FastAPI）**：零中间件连接、零 S3 凭据，输入一律由 Go Worker **主动 Push**（图像 `data:image/webp;base64,...`，音频 `multipart/form-data` 二进制流），与公网 OpenAI 兼容 API / 阿里云百炼完全同构：
   * `POST /v1/embeddings`：`tencent/WeMM-Embedding-2B`（固定 commit SHA 离线加载）；
   * `POST /v1/asr/transcriptions`：`OpenMOSS-Team/MOSS-Transcribe-Diarize`（固定 commit SHA 离线加载）。

### 2.2 平台提取器抽象（`Extractor`）

按 `platform`（`bilibili`、`youtube`、`other`）注册，将平台私有拉流标识（如 B 站 `bvid / aid / cid / p`）封闭在提取器内部：
1. **`Analyze` / `SearchTokens`（纯离线）**：规范化 `source_url`（含 B 站 `BV ↔ av` Base58/XOR 双射换算，0 外网请求），输出离线 `source_key` 与供 `{id}:meta` 索引的外部 ID 词元（如分 P 词元 `BV1...?p=N`、`BV1...`、`av...`、YouTube 11 位 ID）。
2. **`Fetch` / `SourceKey`**：`URL_FETCH` 建档时编码不透明 `source_key`（如 YouTube `<video_id>`、B 站 `<bvid>:<cid>`）及存入 `FETCH.payload_json` 的私有拉流句柄；`FETCH` Worker 流式拉取元数据、640p WebP 封面（失败回退首帧）、256p WebP 头像、CC 字幕及分离后的纯音轨与 360p 视频流。
3. **`Render`（纯函数）**：凭 `source_url` 与 `sec` 渲染精确秒数跳转链接（如 `?p=2&t=134`、`&t=134s`）。

### 2.3 运行期配置 `sys_config` 与模型空间隔离

`sys_config(cfg_key, cfg_value JSON)` 经 `redis-cache` 30s TTL 缓存，派发工单时将所需配置快照注入 `WorkMessage`：
* **AI Provider**（`ai.{visual,asr,llm}.config`）：结构统一为 `{"active_model": "<key>", "models": {"<key>": {"driver": "...", ...}}}`，各阶段驱动按协议严格隔离（`visual`：`local_python | openai_compat | bailian`；`asr`：`local_python`；`llm`：`openai_compat`），写入时探活校验。`ai.llm.config` 默认 `{"active_model": "", "models": {}}`，`active_model` 为空表示未启用 AI 导读（手动触发或重做导读返回 `409 llm_not_configured`，`summary.auto` 在未启用导读模型时不挂载末位 `SUMMARY` 工单）。其中 `ai.visual.config` 的 `<key>` 即**向量空间 `modelSpaceId`**，对应独立 Qdrant 集合 `visual_frames_{modelSpaceId}`：写入按工单快照空间并落戳 `video_item.visual_model`，检索仅查当前 `active_model` 空间，不一致的已就绪条目在读时派生 `OUTDATED`。
* **平台与系统旋钮**：`extractor.bilibili`（`sessdata`）、`summary.auto`（默认 `false`）、`visual.frames`（视觉锚点抽帧与聚簇：默认 `mad_threshold = 3.0`、`max_gap_sec = 10`、`cluster_tau = 0.96`）、`sprite.master`（母版雪碧图采样：默认 `min_interval_sec = 5`、`max_sheets = 18`，每页固定 `10×10 @ 320×180`）、`summary.sprite`（视觉导读 Contact Sheet 重采样：默认 `min_interval_sec = 5`、`cols = 4`、`rows = 4`、`max_sheets = 18`，`max_sheets = 0` 时仅附封面）、`task.retention`（默认成功 `30d` / 失败 `90d`）、`search.subtitle.candidates`（默认 `300`，范围 `50~5000`）、`search.subtitle.m`（默认 `2000`）、`search.visual.k`（默认 `1000`）、`search.visual.prompts`（画面检索三态查询侧指令：`text / image / image_text`，支持热调与置空对比）、`ratelimit.{login,search,ingest,summary}`。

### 2.4 启动配置 `config.yaml`

进程级接线由 `golang/config.yaml` 承载（内置默认 → YAML → `UPSEEK_*` 环境变量覆盖），包含 `role`（`all | master | worker`）、HTTP 监听与反代信任链、日志格式、MySQL（强制 UTC 会话时区）、双 Redis、单桶 S3、Qdrant、Bleve 目录、RocketMQ 及初始管理员口令；完整键表见 [`docs/DEVELOPMENT.md`](../DEVELOPMENT.md)。

---

## 3. 全局 CAS 存储、增量 Online GC 与算力流水线

### 3.1 单桶全局 CAS 与无计数器增量 Online GC

1. **单一私有桶 `upseek` 布局与防投毒铁律**：
   * **`blobs/{hex[:2]}/{sha256_hex}`**：不可变正式资产区（视频流、纯音轨、封面/头像 WebP、雪碧图 `USPR` 包、CC/ASR/导读 JSON）。**任何对象进入 `blobs/` 前必须经服务端亲自流式验算真实 `SHA-256`**。
   * **`tmp/...`**：上传分片、Worker 产出暂存与取消墓碑。桶级 Lifecycle 挂载两条兜底规则：全局 `AbortIncompleteMultipartUpload = 1d`，`Prefix: "tmp/"` `Expiration = 3d`。
2. **`Promote(tmpKey, expectedSHA256, size)` 协议**：
   服务端核验摘要一致后：① `INSERT INTO cas_blob ... ON DUPLICATE KEY UPDATE` 并同时入队 `cas_gc_queue`（防后续事务回滚残留孤儿）；② `HeadObject("blobs/xx/{sha256}")` 未命中时同桶 `CopyObject`，已命中则直接复用天然去重；③ 立即 `DeleteObject(tmpKey)`。
3. **事件驱动增量 Online GC**：
   * **入队时机**（均在业务 DB 事务内幂等写入 `cas_gc_queue(sha256, review_after)`）：① 新晋升登记；② 重做替换旧非空哈希 `H_old`；③ `DELETE /api/v1/videos/{id}` 删除视频行将其关联哈希批量入队。
   * **回收循环**：Master 扫描 `review_after <= NOW(3)` 批次 $\to$ 短事务 `SELECT sha256 FROM cas_blob WHERE sha256 = ? FOR UPDATE` $\to$ 二级索引 `EXISTS` 检查 `video_item`（7 个 `*_hash` 列）与 `creator.avatar_hash` $\to$ 仍有引用仅删队列行；零引用则幂等 `DeleteObject("blobs/xx/{H}")` 并删 `cas_blob` 与队列行。

### 3.2 资产事实（`video_item`）与算力工单（`video_task`）分离模型

1. **`video_item` 显式状态与哈希指针**：
   * **6 个状态列**：`media_status`（`PENDING | READY`）、`cc_status / asr_status / sprite_status / visual_status / summary_status`（`PENDING | READY | EMPTY`，明确区分未定论与资产缺席）。
   * **7 个 `BINARY(32) NULL` 哈希列**：`video_hash / audio_hash / cover_hash / cc_hash / asr_hash / sprite_hash / summary_hash`。重跑期间线上持续读旧哈希不可变对象，收尾事务原子切换新哈希并将旧哈希送审 GC。
2. **`video_task` 与对称分支汇流 DAG**：
   * 仅承载 **6 类纯服务端算力节点**（状态 `WAITING | PENDING | RUNNING | FAILED | DONE | CANCELLED`）：
     * `URL_FETCH`：**`FETCH → {ASR, SPRITE, VISUAL}`**（外网控频组 `CG_GO_FETCH`）；
     * `FILE_UPLOAD`：**`DEMUX → {ASR, SPRITE, VISUAL}`**（内网极速解复用组 `CG_GO_DEMUX`）；
     * `summary.auto = true` 时追加末位汇合边 `{ASR, SPRITE} → SUMMARY`（图文导读无需阻塞等待 GPU 视觉向量编码）。
   * **Master `CG_GO_ORCH` Fencing 收尾**：收到 `TASK_DONE` 时在 `video_item FOR UPDATE` 下核对 `video_task.id == task_id` 仍处 `PENDING / RUNNING`，原子完成产物 `Promote`、内联 Bleve / Qdrant 更新与下游节点提拔。

### 3.3 双通道入库契约（`URL_FETCH` 与 `FILE_UPLOAD`）

1. **`URL_FETCH`**：`POST /api/v1/extract/preview` 解析链接候选条目（上限 `20` 条）并附带源站创作者摘要与已归档标记；`POST /api/v1/videos` 支持单条 `source_url` 或批量 `items`（上限 `20` 条，单次请求共享 `1` 次 `ratelimit.ingest` 配额并逐条返回结果）。每条入库在事务内锁定 `creator FOR UPDATE`，按 `(creator_id, source_key)` 判重（同流已存在返 `409 already_exists` 及 `existing_video_id`；源站换源产生新 `source_key` 允许并列建档），插入 `video_item` 与工单组（平台私有拉流参数仅存 `FETCH.payload_json`），提交后更新 Bleve `{id}:meta` 并派发 `FETCH_MEDIA`。
2. **`FILE_UPLOAD`（创作者前置 + 三步无锁字节上传）**：
   * `POST /api/v1/creators`：显式创建平台创作者（填 UID 或粘贴链接解析）或本地分类（`platform = 'other'`，`custom_<uuid>`）。
   * `POST /api/v1/uploads/init`：提交 `creator_id, source_url?, file_sha256, total_size, resume_session_id?`。对可选 `source_url` 仅做纯离线 `Extractor.Analyze` 校验平台与派生 `source_key`（无外链置 `''`，**0 外网请求**，兼容已下架稿件备份；Best-Effort 短链展开与在线元数据补全留作 **TODO**）。若 `cas_blob` 与 S3 对象已存在则签发 `instant = true`（库内已有同 `video_hash` 时附 `existing_video` 供秒传确认）；否则在 `redis-core` 建 `12h` 会话并在 `tmp/uploads/{session_id}/raw` 开启或续传 S3 Multipart。
   * `PUT /api/v1/uploads/{session_id}/chunks/{idx}`：校验会话 `user_id` 后零锁直传 $\le 8\text{MB}$ 分片至 S3（`DELETE /uploads/{session_id}` 中止清理）。
   * `POST /api/v1/uploads/{session_id}/complete`：非秒传会话执行 `CompleteMultipartUpload` + 服务端流式 `SHA-256` 复核 + `Promote`（不一致返 `409 sha256_mismatch`）；未传 `force_duplicate` 且已有同 `video_hash` 条目时返 `409 duplicate_content`；通过后单事务插入 `video_item`（`cc_status = 'EMPTY'`）与 `{DEMUX, ASR, SPRITE, VISUAL[, SUMMARY]}` 工单组，更新 `{id}:meta` 并派发 `DEMUX_MEDIA`。

### 3.4 六类算力节点执行矩阵、重跑依据与重做/下架规则

| 节点 (`task_type`) | MQ Tag / 消费组 | 无状态 Worker 执行逻辑（仅 MQ + S3 `upseek`） | Master (`CG_GO_ORCH`) 验牌收尾与内联动作 |
| :--- | :--- | :--- | :--- |
| **`FETCH`** | `FETCH_MEDIA`<br>(`CG_GO_FETCH`) | 外站流式拉取音视频、640p 封面（首帧兜底）、256p 头像、CC 字幕至 `tmp/{task_id}/{attempt}/` | `Promote` 各产物，回填哈希、`duration_sec` 与轨道状态；若 CC 定论当场更新 Bleve `{id}:cc`；提拔 `ASR`、`SPRITE`、`VISUAL` |
| **`DEMUX`** | `DEMUX_MEDIA`<br>(`CG_GO_DEMUX`) | 读取 `blobs/xx/{video_hash}`，Cgo 探测时长、取首张非黑帧封面、Stream Copy 分离纯音轨至 `tmp/{task_id}/{attempt}/` | `Promote` 音轨与封面，置 `media_status = 'READY'`；提拔 `ASR`、`SPRITE`、`VISUAL` |
| **`ASR`** | `TRANSCRIBE_AUDIO`<br>(`CG_GO_ASR`) | 无音轨直接报空；否则拉纯音轨（`>600s` 按 `540s/10s` 本地切片）以 `multipart/form-data` 调 Python ASR，合并接缝写 `tmp/{task_id}/{attempt}/asr.json` | `Promote` 字幕，置 `asr_status = READY \| EMPTY`；内联更新双轨 Bleve 文档并置 `norm_version = CurrentNormVersion`；按需提拔 `SUMMARY` |
| **`SPRITE`** | `GENERATE_SPRITE`<br>(`CG_GO_SPRITE`) | 拉视频流，按 `sprite.master` 快照做 Cgo 关键帧跳解，生成 `320×180` 等比居中黑边对齐的 `10×10` WebP 分页并打入确定性单包 `tmp/{task_id}/{attempt}/sprite.pack` | `Promote` 雪碧图包，置 `sprite_status = READY \| EMPTY` 与 `sprite_hash`（无头流顺带回填 `duration_sec`）；按需提拔 `SUMMARY` |
| **`VISUAL`** | `EMBED_VISUAL`<br>(`CG_GO_VISUAL`) | 拉视频流，Cgo 解码 + `MAD <= 3.0` 折叠 $\to$ 有界 Channel 背压 $\to$ Base64 批量调 Embedding $\to$ $\tau=0.96$ Medoid 聚簇写 `tmp/{task_id}/{attempt}/visual.json` | 读并删 `visual.json`，对 Qdrant `visual_frames_{space}` 执行 `DeleteByFilter(video_item_id) + Upsert`，置 `visual_status` 与 `visual_model = space` |
| **`SUMMARY`** | `GENERATE_SUMMARY`<br>(`CG_GO_SUMMARY`) | 双轨皆空直接报空；否则读双轨字幕，视觉模型按 `summary.sprite` 从 `sprite_hash` 重拼 `4×4` Contact Sheet（无雪碧图时回退 `cover_hash`），以 SSE 流式调 LLM 并经结构校验后写含血缘哈希的 `tmp/{task_id}/{attempt}/summary.json` | `Promote` 导读，置 `summary_status = READY \| EMPTY` 与 `summary_hash` |

* **无断点幂等重跑实测依据**：实测视觉流吞吐达 **`19 ~ 20× 实时`**（PPT/教程类 `87 ~ 99×`，407.5s 视频合计 `20.5s`，见 [`EXPERIMENTS_VISUAL.md`](EXPERIMENTS_VISUAL.md)），听觉流达 **`23 ~ 85× 实时`**（180s 口播 `7.78s`，见 [`EXPERIMENTS_ASR.md`](EXPERIMENTS_ASR.md)），且 GOP 解码与静帧折叠为顺序状态机，故全部 Worker 失败重试一律从头幂等重跑。
* **重做（`POST /api/v1/videos/{id}/redo`）**：`media` 派发 `{FETCH|DEMUX, ASR, SPRITE, VISUAL}`；`visual / asr / sprite / summary` 派发对应单节点（`sprite` 仅读本地 `video_hash`，零外网请求）；`index` 由 Master 从 `blobs/` 直接同步毫秒级重刷 Bleve。
* **下架删除（`DELETE /api/v1/videos/{id}`）**：无非终态工单时（否则 `409`），同步删 Bleve 文档与 Qdrant 所有已注册空间内 `video_item_id == id` 的点，同事务将关联非空哈希入队 `cas_gc_queue` 并物理删除 `video_task` 与 `video_item`。

---

## 4. 视觉、听觉与 AI 导读核心算法

### 4.1 视觉流：有界背压静帧折叠与 Medoid-Ball 聚簇
1. **静帧折叠（Go Cgo `libavcodec`）**：逐帧解码，`unsafe.Slice` 零拷贝读取 `YUV420P` $Y$ 平面下采样至 `64×64` 灰度图；按 `visual.frames` 快照（默认 `MAD <= 3.0` 且时间差 `<= 10.0s`）原位顺延上一锚点帧 `end_sec`；否则等比缩放长边上限 `640` 编码 WebP 推入容量 `2 × batch_size` 的有界 Channel（内存峰值 ~1.6MB）。
2. **批量编码与聚簇**：按 `batch_size`（本地默认 `32`，百炼上限 `10`）配指令 `"Describe the visual content of this video frame."` 获取 **2048 维** L2 归一化向量（实测依据见 [`visual_query_prompt_and_clustering_2026.md`](../research/visual_query_prompt_and_clustering_2026.md) §4.4）；全片按 `visual.frames.cluster_tau`（默认 $\tau = 0.96$）做单线程 Medoid-Ball 贪婪聚簇（初始单帧堆按 $\ge \tau$ 精确剪枝 + 基线 `SSE2` 分块内积），取中心帧向量与代表时刻 `rep_sec`，相邻间隔 $\le 1\text{s}$ 合并为 `intervals` 数组。

### 4.2 听觉流：长音频分段缝合与内联字符倒排
1. **双轨独立 CAS 与热词增强**：原生 CC 与自建 ASR（注入 `creator.name` 与长度 $\le 15$ 的短标签作为热词）分别按真实内容哈希存入 `blobs/xx/{cc_hash}` 与 `blobs/xx/{asr_hash}`。
2. **长音频（`> 600s`）本地切分与二进制直传**：`≤ 600s` 直接 `multipart/form-data` 流式 POST；`> 600s` 在本地按片长 `540s` + 重叠 `10s` Stream Copy 切分逐片 POST，说话人标片序号（`S01@0`），在 10s 重叠窗按邻近句界 + 保守前后缀 LCS 去重合并。
3. **推理前后置确定性护栏**（实测依据见 [`EXPERIMENTS_ASR.md`](EXPERIMENTS_ASR.md) §5.4、§5.13）：
   * **全片静音短路与尾部静音裁剪**：按 `100ms` 窗统计 16kHz 波形电平，峰值窗 `RMS < 1e-3` 直接免进 GPU 空返回；否则以有声窗参考电平（`max(P95, 第 4 高有声窗)`，兼顾抗单帧爆音与长底噪稀疏语音）的 `1.5%`（钳位 `[5e-4, 5e-3]`）从片尾向前裁去连续静音/残响底噪（最多保留 `100ms` 收尾余量，不动片头、零时间戳偏移），消除尾部静音导致的标记坍缩与伴奏歌曲首步 `<|im_end|>` 误早停。
   * **复读环早停与单趟状态机解析**：CUDAGraph 解码循环每 `256` 步检测周期性 Token 复读与连续空时间戳环并提前截断；输出经 $O(N)$ 字符状态机解析 `[start][Sxx]text[end]`，对漏打 `[Sxx]` 的合法时间窗段默认回退赋 `"S01"`，并丢弃无时间戳幻觉碎文本与空标签段。
4. **归一化序列与内联 Bleve 索引**：
   * `BuildDoc` 按 `StartMs` 稳定排序；相邻段静音 `dt > 2000ms` 时写入 `min(gapMax+1, max(1, dt/250ms))` 个 `\x00` 虚拟间距符（`> 5s` 自动超出 `gapMax=20` 断窗）；说话人切换写入单字节 `\x00`；同人且 `dt <= 2.0s` 时 CJK 无缝贴合、拉丁/数字插单空格。
   * 字幕文档 `"{id}:cc"` / `"{id}:asr"` 写入 `./data/bleve/subtitles_v{CurrentNormVersion}.bleve`（`ScoringModel = "bm25"`；字幕 `g1/g2/g3` 关闭 `IncludeTermVectors`，仅 `{id}:meta` 额外写带位置向量的 `mg2/mg3`）。`redis-cache` 中 `upseek:subseq:v{N}:{sha256_hex}`（纯 UTF-8 归一化串）与 `upseek:subdoc:v{N}:{sha256_hex}` 按版本与内容哈希不可变寻址，天然免失效；启动时 `SyncSubtitles` / `SyncMeta` 自动补齐旧版本条目。

### 4.3 两级雪碧图（`USPR`）与按需多模态 AI 导读
1. **母版雪碧图生成与 `USPR` 单包格式**（主流平台采样实测依据见 [`docs/research/sprite_sheet_sampling.md`](../research/sprite_sheet_sampling.md)）：
   * `SPRITE` Worker 按 `sprite.master` 快照（默认最小步长 $\Delta t_{\min} = 5\text{s}$、最大页数 $P_{\max} = 18$、每页 `10×10 = 100` 格、上限 `1,800` 帧）以连续单调公式 $\Delta t = \max(\Delta t_{\min},\ T / (100 \cdot P_{\max}))$ 计算目标采样点：通过 Cgo `av_seek_frame(..., AVSEEK_FLAG_BACKWARD)` 优先直取 GOP 关键帧（遇稀疏长 GOP 落回上一已取帧时自动顺序前向解码至目标时刻，避免重复帧），每帧等比缩放居中嵌入 **`320×180`** 画布（竖屏/4:3 两侧留深灰黑边防拉伸变形），尾页按实际格数紧缩行列后编码有损 WebP（`q=75`）。
   * 为以单一 `sprite_hash BINARY(32)` 接入无计数器 CAS Online GC 并同时支持按页零解包流式读取，所有分页封装进确定性二进制容器 **`USPR`**：`4B` 魔数 `"USPR"` + `4B` 大端 JSON 清单长度 $L$ + UTF-8 清单（`version, tile_w, tile_h, cols, rows, timestamps[], pages[{offset, size, width, height, cols, rows, count}]`）+ 紧接的各页 WebP 裸字节流。
2. **多模态 Contact Sheet 重采样与流式结构化导读**：
   * `SUMMARY` Worker 组合非空双轨字幕（显式标注 CC / ASR 来源并附时间码前缀 `[MM:SS-MM:SS]` 或 `[HH:MM:SS-HH:MM:SS]`，超长轨按全片时间轴均匀抽样防截断尾部）与简介。当激活 LLM 设 `vision: true` 时：若 `sprite_hash` 已就绪且 `summary.sprite.max_sheets > 0`（默认 `cols=4, rows=4, max_sheets=18, min_interval_sec=5`），按 $\Delta t = \max(s_{\min},\ T / (C \cdot R \cdot S_{\max}))$ 从母版等距挑格零缩放贴成 **`4×4` 零遮挡 Contact Sheet**（每格 `320×180` 原画完整保留，正下方外接 `18px` 独立黑底时间码条 `MM:SS` / `HH:MM:SS` 并留 `2px` 格间分隔线，`4×4` 整图 `1286×798`），配合提示词宫格时间码清单、按体裁自适应切章与 ASR 谐音抗噪约束，以多图 `data:image/webp;base64,...` 传入（`sprite_hash` 缺席或 `max_sheets = 0` 时自动回退单张 `cover_hash`；远端网关或模型若以 `400 / 413 / 422` 拒收多图或图像输入，按「多图 Contact Sheet $\to$ 单张封面 $\to$ 纯文本」依次自动降级重试）。
   * 在系统提示词内嵌目标 JSON 结构契约（章节起止采用与预训练分布一致的 `"start" / "end"` `"MM:SS"` / `"HH:MM:SS"` 字符串，服务端双向兼容解析并统一折算为秒数），通过 OpenAI 兼容 `/chat/completions` **SSE 流式协议**（`stream: true` + 单块空闲超时 `90s`，配合通用 `response_format: {"type": "json_object"}` 及不支持时的无参回退，实测依据见 [`DECISIONS.md`](../DECISIONS.md)）获取并校验非空 `{"overall_summary": "...", "chapters": [{"start_sec", "end_sec", "title", "summary"}], "src_asr_hash": "...", "src_cc_hash": "..."}` 后晋升入 `blobs/`；详情页比对当前 `video_item` 的 `asr_hash / cc_hash` 与内嵌血缘哈希，变化时返回 `stale: true`。

---

## 5. 多模态检索与打分机制

### 5.1 字幕检索：按词分组 BM25 粗召回 + 线性扫描 DP 精排
* 查询串按空白切词并经 NFKC、小写、OpenCC 单字繁转简与标点归一化后，在 Bleve `g1 / g2 / g3` 执行按查询词分组归一化的 BM25 粗召回（每词由高权 `g3` 交集与低权 `g2` 并集构成并按子句数归一权重），取 Top-`C` 候选轨（`C = search.subtitle.candidates`，默认 `300`）。
* 算分阶段单次 `MGet` 不可变 `NormSeq`，以查询首双字哈希索引单趟线性扫描提取极大连续公共子串；在 `gapMax = 20` 时间窗内对主锚点与次片段统一施加断裂系数 `splitAlpha = 0.8`，片段数 $\le 64$ 时枚举全部锚点配合加权区间调度算得 `hit.score` $\in (0, 1]$；截断 Top-`M`（`search.subtitle.m`，默认 `2000`）后再按需 `MGet` `SubtitleDoc` 二分还原 `[start_sec, end_sec]` 与 $\le 80$ 字高亮 `snippet`。

### 5.2 画面检索：无绝对阈值 Top-K 召回与时间轴热力归组
* 支持三态查询输入并将查询向量缓存于 `upseek:emb:q:{ver}:{space}:{digest}`（配合 `singleflight`）：指令由 `sys_config` `search.visual.prompts`（`text`、`image`、`image_text`，留空表示该模态不附加指令）热读，默认值为纯文本 `"Find the video frame that matches this description:"` + 空格 + query、纯图与局部裁剪统一配与入库同构的对称指令 `"Describe the visual content of this video frame."`（消除跨子空间偏转导致的分差压扁与 `turbo8` 量化抖动，实测依据见 [`visual_query_prompt_and_clustering_2026.md`](../research/visual_query_prompt_and_clustering_2026.md) §4.4）、图文融合 `"Select the video frame that aligns with the given text and image:"` + 空格 + query（对齐官方 `momentseeker_dataset.py` 模板，避免整图叠加文字时的原图自吸附）；`{ver}` 按当前生效三条指令动态计算哈希，热改后自动隔离查询与结果缓存。
* **不下推 `score_threshold`、不设全局 `min_score`**（跨模态与场景纹理导致余弦分布显著漂移，实测依据见 [`EXPERIMENTS_VISUAL.md`](EXPERIMENTS_VISUAL.md)）；Qdrant `/points/query` 下推 `video_item_id / creator_id / platform / pub_ts` 过滤取 Top-`K`（`search.visual.k`，默认 `1000`），按 `video_item_id` 原样归组全部命中簇供前端热力条呈现峰谷对比，当前页 `20` 条查一次 MySQL 补齐卡片展示元数据。

### 5.3 结果归组、`{id}:meta` 召回与「综合」异构混排计分
* 台词、画面帧与综合检索缓存（TTL `5m`）均将当前生效的 `candidates / m / k` 编入缓存键；台词与画面按 `video.score = max(hit.score)` 降序归组，每页 `20` 条。
* `{video_item_id}:meta` 共享 `g1/g2/g3` 词典并在 `mg2/mg3` 上做精确短语召回，索引标题、分 P、标签及 `Extractor.SearchTokens(source_url)`（仅在无提取器词元时回退索引原始 `source_url`，不索引 `creator.name`）；`[视频]` 带 `q` 且未指定时间/标题排序时默认按元数据相关性降序。
* **「综合」异构混排（`POST /api/v1/search/all`）**：
  * **平滑 IDF 与短字段覆盖分**：$\text{IDF}(g) = \ln(1 + \frac{N + 1}{\text{df}(g) + 1})$；标题、标签与创作者名复用 `FindFragments` 与字符区间不重叠 DP 计算覆盖分 $S \in [0, 1]$（`\x00` 仅作多值集合边界隔离，不设断窗或次要词折扣）。
  * **单一通道线性权重（零分档特判）**：
    * **创作者项**（未限定 `creator_id / video_item_id` 时准入）：以查询覆盖度 $R_q$ 与非空白码点占比 $P_e$ 的调和平均 $F_1(R_q, P_e) \in [0, 1]$ 计算 $S_{\text{creator}} = 1.40 \cdot \max(F_1(\text{name}), F_1(\text{uid}))$。
    * **视频项**：以 $C_{\text{id}} = 1.50 \cdot \mathbb{I}_{\text{id}}$、$C_{\text{title}} = 1.15 \cdot S_{\text{title}}$、$C_{\text{sub}} = 1.00 \cdot (S_{\text{sub}} + \min(0.06, 0.02 \ln N_{\text{hits}}))$、$C_{\text{tags}} = 0.85 \cdot S_{\text{tags}}$ 经 $S_{\text{video}} = \max_c C_c + 0.20 \sum_{c \neq c^*} C_c$ 合成，附前 `3` 条高亮台词时间窗。
  * 结果集缓存上限 `1,000` 项，每页 `20` 项，同步返回 `{videos, subtitles, creators}` 细分命中总数。

---

## 6. 存储模型与接口契约规范

### 6.1 MySQL 8.4 七表模式契约

统一 `InnoDB` + `utf8mb4_0900_ai_ci`，CAS 摘要统一 `BINARY(32)`；可执行迁移 DDL 以 [`0001_init.sql`](../../golang/internal/db/migrations/0001_init.sql) 与 [`0002_sprite.sql`](../../golang/internal/db/migrations/0002_sprite.sql) 为准：

| 表名 | 核心列与类型契约 | 主键与二级索引契约 |
| :--- | :--- | :--- |
| **`sys_user`** | `id BIGINT PK`、`username VARCHAR(64)`、`password_hash VARCHAR(255)`、`role` (`ADMIN\|MEMBER\|VIEWER`)、`status` (`ACTIVE\|DISABLED`)、`created_at/updated_at DATETIME(3)` | `uk_username (username)` |
| **`cas_blob`** | `sha256 BINARY(32)`、`size_bytes BIGINT UNSIGNED`、`created_at DATETIME(3)` | `PRIMARY KEY (sha256)`（并发晋升与 Online GC `FOR UPDATE` 行锁锚点） |
| **`cas_gc_queue`** | `sha256 BINARY(32)`、`review_after DATETIME(3)` | `PRIMARY KEY (sha256)`、`idx_review_after (review_after)` |
| **`creator`** | `id BIGINT PK`、`platform VARCHAR(32)`、`platform_uid VARCHAR(128) BIN`、`name VARCHAR(128)`、`avatar_hash BINARY(32) NULL`、`space_url VARCHAR(512)`、`created_at/updated_at` | `uk_platform_uid (platform, platform_uid)`、`idx_avatar_hash` |
| **`video_item`** | `id BIGINT PK`、`creator_id`、`source_key VARCHAR(128) BIN`（可重复软关联键，无源置 `''`）、`ingest_mode` (`URL_FETCH\|FILE_UPLOAD`)、`created_by`、`title`、`part_title`、`description TEXT`、`tags_json JSON`、`duration_sec`、`pub_time`、`source_url`；6 个状态列 `media_status / cc_status / asr_status / sprite_status / visual_status / summary_status`；7 个 `BINARY(32) NULL` 列 `video_hash / audio_hash / cover_hash / cc_hash / asr_hash / sprite_hash / summary_hash`；`norm_version`、`visual_model`、`created_at/updated_at` | `idx_source_key (source_key, creator_id)`、`idx_creator_pub (creator_id, pub_time DESC, id DESC)`、`idx_pub_time (pub_time DESC, id DESC)`、以及全部 7 个 `idx_{video,audio,cover,cc,asr,sprite,summary}_hash`（供 Online GC `EXISTS` 判活） |
| **`video_task`** | `id BIGINT PK`（兼 Fencing Token）、`video_item_id`、`task_type` (`FETCH\|DEMUX\|ASR\|SPRITE\|VISUAL\|SUMMARY`)、`group_id`、`status` (`WAITING\|PENDING\|RUNNING\|FAILED\|DONE\|CANCELLED`)、`retry_count`、`error_msg`、`payload_json JSON`、`created_at/updated_at` | `idx_item_type (video_item_id, task_type, id)`、`idx_group (group_id, task_type)`、`idx_stall (status, updated_at)` |
| **`sys_config`** | `cfg_key VARCHAR(128)`、`cfg_value JSON`、`updated_at DATETIME(3)` | `PRIMARY KEY (cfg_key)` |

### 6.2 Qdrant 向量集合（`visual_frames_{modelSpaceId}`）
* **向量参数**：`size = 2048`、`datatype = turbo8`、`distance = Cosine`。
* **Payload 与索引**：含 `video_item_id` (`Integer` 索引)、`creator_id` (`Integer` 索引)、`platform` (`Keyword` 索引)、`pub_ts` (`Integer` 索引)、`frame_count`、`rep_sec`、`intervals: [{"start_sec", "end_sec"}]`。

### 6.3 S3 `upseek` 单桶前缀与 RocketMQ 消息契约
1. **S3 路径**：
   * `blobs/{hex[:2]}/{sha256_hex}`：不可变 CAS 资产；
   * `tmp/uploads/{session_id}/raw`：分片上传暂存；
   * `tmp/{task_id}/{attempt}/{video,audio,cover.webp,avatar.webp,cc.json,asr.json,sprite.pack,summary.json,visual.json}`：按尝试轮次隔离的 Worker 产出与代表帧点集交接（Master 收尾后立即整前缀删除）；
   * `tmp/cancel/{task_id}`：协作式取消与终态防重墓碑（独立于 `tmp/{task_id}/` 产物前缀；用户取消或 Master 终态收尾时写入、重试派发前清理，使 MQ 至少一次重投直接快速跳过）。
2. **RocketMQ 5.x**（`UPSEEK_INGEST_TASK` + 延迟退避 `UPSEEK_RETRY_TASK`）：
   * 消费组：`CG_GO_{FETCH,DEMUX,ASR,SPRITE,VISUAL,SUMMARY}` + Master `CG_GO_ORCH`（订阅 `TASK_DONE || TASK_EVENT`） + `CG_GO_DLQ`（订阅七个 `%DLQ%CG_GO_*` 并将超限死信工单置 `FAILED(dead_letter)`）；
   * `WorkMessage` 携带 `task_id, group_id, video_item_id, task_type`、输入哈希、热词/元数据与模型配置快照；`TASK_EVENT` 上报 `start / retry / progress / log`；`TASK_DONE` 上报 `task_id, error` 与产出 `{tmp_key, sha256, size}` 清单。

### 6.4 核心 HTTP 与推理接口契约
1. **读取与多模态检索（`VIEWER`）**：
   * `GET /api/v1/videos/{id}/cover?h={cover_hash}`、`GET /api/v1/creators/{id}/avatar?h={avatar_hash}`：回表校验哈希并流式转发 `blobs/` WebP；`h` 与当前哈希一致时返回 `Cache-Control: private, max-age=31536000, immutable`（否则 `private, no-cache`）；
   * `GET /api/v1/videos/{id}/sprite?h={sprite_hash}`、`GET /api/v1/videos/{id}/sprite/{page}?h={sprite_hash}`：经 S3 `Range` 读取 `USPR` 包头清单或直出指定页 WebP，遵循同款 `?h=` 强不可变缓存策略；
   * `POST /api/v1/search/all`、`POST /api/v1/search/subtitle`、`POST /api/v1/search/visual`（共享 `ratelimit.search`）。
2. **入库、上传与任务运维（`MEMBER / ADMIN`）**：
   * `POST /api/v1/extract/preview`、`POST /api/v1/videos`、`POST /api/v1/creators`；
   * `POST /api/v1/uploads/init`、`PUT /api/v1/uploads/{session_id}/chunks/{idx}`、`DELETE /api/v1/uploads/{session_id}`、`POST /api/v1/uploads/{session_id}/complete`；
   * `GET /api/v1/tasks`（附分组全局状态汇总 `summary`）、`GET /api/v1/tasks/events`（SSE 节流推送全局或单视频任务变更信号）、`POST /api/v1/tasks/{group_id}/{retry|cancel}`、`DELETE /api/v1/tasks/{group_id}`、`POST /api/v1/tasks/retry-failed`（批量重排可重试失败组）、`POST /api/v1/tasks/cleanup`（`scope = "done" | "all"` 批量清理已完成或全部终态任务组记录及 Redis 进度/日志缓存）。
3. **Python 无状态推理**：
   * `POST /v1/embeddings`：`input` 接收 `data:image/webp;base64,...` 图像、文本或图文融合项（OpenAI/SiliconFlow 超集，`dimensions = 2048`）；
   * `POST /v1/asr/transcriptions`：主契约为 `multipart/form-data`（`file` 二进制音频流 + `hotwords` JSON 数组，上限 `600s`；兼容 JSON `audio_url` 供本地实验脚本调试）。
