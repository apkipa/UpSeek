# UpSeek 系统设计文档（v2）

> **项目定位**：视频内容结构化归档、双路索引（台词字符倒排 + 关键帧视觉向量）、多模态检索与按需 AI 导读系统。
> **工程架构**：控制面与状态编排支持两套完全协议兼容的实现——**Java 无状态控制面**（`java/`，Spring Boot 3.5 + JDK 21 + Redis Pub/Sub SSE，可水平多开）或 **Go Master**（`golang/`），两者共享同一套 **Elasticsearch 9.5** 倒排索引与 MySQL / Redis / Qdrant / SeaweedFS / RocketMQ；重 CPU/GPU/网络 I/O 统一由**纯无状态 Go Worker** 执行（`UPSEEK_ROLE=worker`，仅连 `RocketMQ + S3 单桶`，零数据库/索引句柄依赖，并向 Java 控制面暴露内网只读外链解析 RPC `:8103`）；模型推理由 **Python** 无状态算子承载（`python/upseek_inference/`）；归档工作台采用 **Vue 3** 实现（`frontend/`）。
> **配套文档**：部署与运行手册见 [`docs/DEVELOPMENT.md`](../DEVELOPMENT.md)；架构决策与工程经验见 [`docs/DECISIONS.md`](../DECISIONS.md)。

---

## 1. 系统概述与交互流程

### 1.1 核心能力与合规边界

1. **双路归档索引（入库管线自动构建）**：
   * **台词路**：拉取平台原生 CC 字幕（若有）并运行热词增强 ASR（`MOSS-Transcribe-Diarize 0.9B`，附片内说话人标签 `[S01]`），双轨独立以带随机版本串的不可变路径直写内网 S3 `videos/{id}/`（`cc_{tok}.json` / `asr_{tok}.json`），由控制面内联构建字符 1/2/3-gram 倒排索引（Java 与 Go 控制面统一写入 **Elasticsearch 9.5** `upseek_video_meta_v{N}` / `upseek_subtitle_track_v{N}`）。
   * **画面路**：无状态 `VISUAL` Worker 全量解码视频流、CPU 灰度差折叠静帧，经有界 Channel 背压批量调用 `WeMM-Embedding-2B`（`encoding_format = "base64"` 小端 `float32`）编码 2048 维向量，单视频内做 Medoid-Ball 代表帧聚簇与多时间区间合并，经紧凑二进制流 `visual.bin` 交由 Master 覆盖写入 **Qdrant**。
2. **统一归档浏览、综合混排与三级多模态检索**：
   * 单一工作台（`/library`）采用**「浏览态 ↔ 搜索结果态」同页原位切换**：无查询词且未附图时展示 **`[视频]` · `[创作者]`**；提交查询后切换为 **`[综合]` · `[视频]` · `[台词]` · `[画面帧]` · `[创作者]`**，文本回车默认落入纯 CPU 字面混排的 **`[综合]`**（零视觉推理开销），`[画面帧]` 严格在附图或显式切入时按需触发向量推理；形成**「全库 → 创作者主页 → 单视频详情」**一致的三级空间检索并一键跳转源站秒数。
3. **按需 AI 结构化导读与时间轴雪碧图预览**：
   * 入库管线独立运行无状态 `SPRITE` 节点，按关键帧跳解生成单包母版雪碧图（`USPR`，供前端时间轴与热力条鼠标悬停缩略图预览）；详情页按需（或随管线自动）调用 LLM，结合双轨字幕、简介及由母版按 `sys_config` 动态重拼的 `4×4` 画面 Contact Sheet（无雪碧图时回退封面）生成全片摘要（`overall_summary`）与章节时间轴（`chapters`）（说话人实名映射 `speaker_map` 与跨片声纹识别为 **TODO**）。

**合规边界（不做什么）**：
1. **私有对象存储，不对外播放或分发**：音视频流与衍生资产仅存入内网 `Private` 桶 `upseek` 供内部处理与重跑，不提供在线播放或原片下载接口。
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
   * **视频详情页**：展示元数据与源站外链（已有条目补传替换媒体文件为 **TODO**）、支持鼠标移动悬停预览画面的全片时间轴条、带源字幕路径血缘校验的 AI 章节导读，以及限定单视频的台词/画面片内检索（热力条同步支持命中点缩略图悬停预览）。
3. **新建归档页（`/new`）与渐进反馈**：
   * `video_item` 每行代表**一次具体的视听流归档快照**。支持**链接自动抓取（`URL_FETCH`）**（粘贴单视频或创作者主页预览勾选，单次上限 `20` 条）与**本地文件上传（`FILE_UPLOAD`）**（前置选定或新建创作者，浏览器预计算 `SHA-256` 并在初始化时执行 `0` 字节唯一指纹判重拦截——命中已有归档直接引导查看，禁止同文件重复建档；分片传输落在顶层队列切页不中断）。
   * 浏览器经 `EventSource` 订阅 `GET /api/v1/videos/{id}/events`（详情页单视频快照）与 `GET /api/v1/tasks/events`（任务中心节流变更信号）实时更新轨道状态、阶段进度与日志；台词轨与画面轨各自就绪即独立开放检索，互不阻塞。

---

### 1.3 用户鉴权、角色权限与三层限流

1. **认证（Redis Session + `Cookie / Bearer` 双通道）**：`bcrypt` 存密；登录生成 32 字节随机 `session_id` 写入 `redis-core` `upseek:sess:{id}`（TTL `7d`），同时通过 JSON 返回并种下 `HttpOnly; SameSite=Lax` Cookie（覆盖全部 `/api` 与原生 `EventSource`；静态媒体读与分片写改走离线 S3 预签名 URL，不带会话 Cookie）；登出或封禁直接 `DEL` 即时生效。
2. **角色权限（RBAC）**：`VIEWER`（浏览、详情、检索） $\subset$ `MEMBER`（新建归档、上传、生成导读、重试/重做） $\subset$ `ADMIN`（删除视频、用户管理、`sys_config` 修改）。
3. **限流与并发互斥**：
   * **入口限流**：按 `upseek:ratelimit:{scope}:{id}` 固定窗计数（配置源 `sys_config` `ratelimit.{login,search,ingest,summary}`，超限 `429`；`login` 按 IP，其余按 `user_id`，分片续签 `/parts` 与直传 S3 不限频）。
   * **出口限速**：各平台 `Extractor`、LLM 与 Embedding 客户端持进程内 `x/time/rate` 令牌桶；遇源站 `-352` 或 API `429` 时停掉后台租约续期并调用 `SimpleConsumer` 原生 `ChangeInvisibleDuration(delay)` 退避重投（不 `Ack`，到期由 Broker POP Revive 转入 `%RETRY%<Group>`，以 `DeliveryAttempt` 计数，上限 `maxWorkAttempts = 5`）。
   * **单资源互斥**：同 `(video_item_id, task_type)` 至多一行非终态工单（冲突返 `409`）；`URL_FETCH` 建档由短期锁 `upseek:lock:ingest:{creator_id}:{source_key}` 加事务内 `creator FOR UPDATE` 串行判重。

---

## 2. 系统架构、提取器与配置模型

### 2.1 控制面（Java / Go Master）、Go 无状态 Worker 与 Python 无状态推理拓扑

集群内任意时刻仅运行一套控制面（Java 控制面集群或 Go Master）与一套 Go 算力 Worker（零职责重叠），代码包级强制隔离依赖：

1. **控制面（零字节 API + `CG_GO_ORCH` + 对象异步回收）**：独占 **MySQL 8.4**、**Redis**（`redis-core` / `redis-cache`）、全文倒排引擎、**Qdrant**、**SeaweedFS S3 `upseek` 桶**与 **RocketMQ**；承载全部 HTTP 信令 API、S3 预签名 URL 离线签发（分片直传 `UploadPart` 含 `Content-Length` 签名，封面/头像/雪碧图 `GetObject` 配合 `Cache-Control: private, max-age=86400, immutable` 命中浏览器强缓存，业务进程 `0` 媒体字节转发）、DAG 状态迁移、`(task_id, dispatch_gen, out_keys)` Fencing 校验、对象路径指针（`*_key`）原子切换、内联索引写入与业务表零耦合的异步对象回收（`obj_gc_queue`）。
   * **Java 无状态控制面（`java/`，推荐多实例形态）**：Spring Boot 3.5 + JDK 21 虚拟线程单模块工程，7 包严格单向 DAG 由 ArchUnit 门禁守护（`core ← dal ← {storage, system} ← search ← pipeline ← catalog`，且仅 `storage` 允许删 S3 对象）；倒排外置为 **Elasticsearch 9.5**（内置 `ng1/ng2/ng3` 零插件）、SSE 与 `sys_config` Caffeine L1 失效经 `redis-core` Pub/Sub 跨节点广播、分片上传互斥改用 Redisson Watchdog、周期巡检/启动校准由 ShedLock 防重，外链预览/元数据爬取通过内网只读 RPC（`127.0.0.1:8103`）委托给 Go Worker；详见 [`JAVA_CONTROL_PLANE_PLAN.md`](JAVA_CONTROL_PLANE_PLAN.md)。
   * **Go Master（`golang/`，`role: all | master`）**：标准库 `net/http` 直连共享 **Elasticsearch 9.5**（与 Java 控制面共用双索引与防复活写后复查），SSE 与 `sys_config` L1 失效同步接入 `redis-core` Pub/Sub（`upseek:events:video` / `upseek:cfg:invalidate`，带断线重连自愈），`obj_gc_queue` 走 `FOR UPDATE SKIP LOCKED`，并暴露 Prometheus `GET /metrics`；支持单进程合跑（`role=all`）作为对照基线。
2. **Go Worker（`UPSEEK_ROLE=worker`，`internal/worker` 零 DB / Redis / ES / Qdrant 依赖）**：仅持 **RocketMQ + S3 `upseek` + 出站 HTTP**；消费自包含 `WorkMessage`（含单调递增的派发代次 `dispatch_gen`、输入路径 `*_key`、Master 预分配的目标输出路径及模型配置快照），按路径只读拉取输入，持久化产物一步直写预分配的不可变路径 `videos/{id}/*_{tok}.*`（创作者头像写 `avatars/{creator_id}/avatar_{tok}.webp`；视觉聚簇临时点集写 `tmp/{task_id}/{dispatch_gen}/{attempt}/visual.bin`）后发 `TASK_DONE`（全程 `0` 次 `CopyObject`、`0` 内部文件哈希计算；运行期经 `TASK_EVENT` 报启动与进度，启动前与运行中轮询 `tmp/cancel/{task_id}/{dispatch_gen}` 代次隔离墓碑；超时、重试或取消后的旧 Worker 纵使迟到写出孤儿文件或报错，也会被 Master 按代次验牌拒收并由预埋回收自动清除）。在 `role=worker` 下同时监听 `UPSEEK_EXTRACTOR_ADDR`（默认 `127.0.0.1:8103`）暴露无状态只读 `/internal/extract/{preview,meta,resolve-creator}`，避免外链爬取逻辑在 Java 侧重复实现。
3. **Python 无状态推理服务（`python/upseek_inference/`，FastAPI）**：零中间件连接、零 S3 凭据，输入一律由 Go Worker **主动 Push**（图像 `data:image/webp;base64,...`，音频 `multipart/form-data` 二进制流），与公网 OpenAI 兼容 API / 阿里云百炼完全同构：
   * `POST /v1/embeddings`：`tencent/WeMM-Embedding-2B`（固定 commit SHA 离线加载；支持 OpenAI 标准 `encoding_format: "float" | "base64"`，非百炼驱动默认走小端 `float32` Base64 消除十进制文本转换）；
   * `POST /v1/asr/transcriptions`：`OpenMOSS-Team/MOSS-Transcribe-Diarize`（固定 commit SHA 离线加载）。

### 2.2 平台提取器抽象（`Extractor`）

按 `platform`（`bilibili`、`youtube`、`other`）注册，将平台私有拉流标识（如 B 站 `bvid / aid / cid / p`）封闭在提取器内部：
1. **`Analyze` / `SearchTokens`（纯离线）**：规范化 `source_url`（含 B 站 `BV ↔ av` Base58/XOR 双射换算，0 外网请求），输出离线 `source_key` 与供元信息索引 `upseek_video_meta_v{N}` 检索的外部 ID 词元（如分 P 词元 `BV1...?p=N`、`BV1...`、`av...`、YouTube 11 位 ID）。
2. **`Fetch` / `SourceKey`**：`URL_FETCH` 建档时编码不透明 `source_key`（如 YouTube `<video_id>`、B 站 `<bvid>:<cid>`）及存入 `FETCH.payload_json` 的私有拉流句柄；`FETCH` Worker 流式拉取元数据、640p WebP 封面（失败回退首帧）、256p WebP 头像、CC 字幕及分离后的纯音轨与 360p 视频流。
3. **`Render`（纯函数）**：凭 `source_url` 与 `sec` 渲染精确秒数跳转链接（如 `?p=2&t=134`、`&t=134s`）。

### 2.3 运行期配置 `sys_config` 与模型空间隔离

`sys_config(cfg_key, cfg_value JSON)` 采用双层缓存（进程内 L1 + `redis-cache` L2，TTL `30s`，未配置键共享 JSON `"null"` L2 负缓存，并发回源经进程内单飞合并，写入按「先删 L2 → 驱逐 L1 → 广播 `redis-core` Pub/Sub `upseek:cfg:invalidate`」失效且断线重连后全量清空 L1 自愈），派发工单时将所需配置快照注入 `WorkMessage`：
* **AI Provider**（`ai.{visual,asr,llm}.config`）：结构统一为 `{"active_model": "<key>", "models": {"<key>": {"driver": "...", ...}}}`，各阶段驱动按协议严格隔离（`visual`：`local_python | openai_compat | bailian`；`asr`：`local_python`；`llm`：`openai_compat`），写入时探活校验。`ai.llm.config` 默认 `{"active_model": "", "models": {}}`，`active_model` 为空表示未启用 AI 导读（手动触发或重做导读返回 `409 llm_not_configured`，`summary.auto` 在未启用导读模型时不挂载末位 `SUMMARY` 工单）。其中 `ai.visual.config` 的 `<key>` 即**向量空间 `modelSpaceId`**，对应独立 Qdrant 集合 `visual_frames_{modelSpaceId}`：写入按工单快照空间并落戳 `video_item.visual_model`，检索仅查当前 `active_model` 空间，不一致的已就绪条目在读时派生 `OUTDATED`。
* **平台与系统旋钮**：`extractor.bilibili`（`sessdata`）、`summary.auto`（默认 `false`）、`visual.frames`（视觉锚点抽帧与聚簇：默认 `mad_threshold = 3.0`、`max_gap_sec = 10`、`cluster_tau = 0.96`）、`sprite.master`（母版雪碧图采样：默认 `min_interval_sec = 5`、`max_sheets = 18`，每页固定 `10×10 @ 320×180`）、`summary.sprite`（视觉导读 Contact Sheet 重采样：默认 `min_interval_sec = 5`、`cols = 4`、`rows = 4`、`max_sheets = 18`，`max_sheets = 0` 时仅附封面）、`task.retention`（默认成功 `30d` / 失败 `90d`）、`search.subtitle.candidates`（默认 `300`，范围 `50~5000`）、`search.subtitle.m`（默认 `2000`）、`search.visual.k`（默认 `1000`）、`search.visual.prompts`（画面检索三态查询侧指令：`text / image / image_text`，支持热调与置空对比）、`ratelimit.{login,search,ingest,summary}`。

### 2.4 启动配置 `config.yaml`

进程级接线由 `golang/config.yaml` 承载（内置默认 → YAML → `UPSEEK_*` 环境变量覆盖），包含 `role`（`all | master | worker`）、HTTP 监听与反代信任链、日志格式、MySQL（强制 UTC 会话时区）、双 Redis、单桶 S3、Qdrant、Elasticsearch、RocketMQ 及初始管理员口令；完整键表见 [`docs/DEVELOPMENT.md`](../DEVELOPMENT.md)。

---

## 3. 不可变路径直写存储、异步无锁回收与算力流水线

### 3.1 单桶分级目录直写、哈希边界与异步无锁回收（`obj_gc_queue`）

1. **单一私有桶 `upseek` 目录布局与永不原地覆写铁律**（仅依赖跨云最小公分母 `PUT / GET / DELETE / Multipart`，**`0` 次 `CopyObject`**，不依赖厂商私有的 `PutObject If-Match` 条件写头）：
   * **`uploads/{uuid}.{ext}`**：`FILE_UPLOAD` 本地上传原始视频文件。`/uploads/init` 即分配唯一路径直接开启 S3 Multipart 上传，无需等待数据库自增 `video_item.id` 落定，规避 `tmp/ → 正式区` 二次拷贝计费与延迟。
   * **`videos/{video_id}/{video_{tok}.m4s, audio_{tok}.{m4s|mka}, cover_{tok}.webp, sprite_{tok}.pack, cc_{tok}.json, asr_{tok}.json, summary_{tok}.json}`**：单条视频名下独占归拢的媒体与派生资产，保留标准文件扩展名；每次写入均生成全新短随机版本串 `tok`（12 位 hex），**严禁原地覆写同名对象**，从根源上杜绝在途读半截错位（如雪碧图 `Range` 偏移失配）、浏览器/CDN 强缓存脏读及迟到僵尸 Worker 覆盖正式资产。
   * **`avatars/{creator_id}/avatar_{tok}.webp`**：创作者头像，同样采用每次换新随机版本串一步直写。
   * **`tmp/...`**：仅承载无需持久化的临时交接与控制信号——`tmp/{task_id}/{dispatch_gen}/{attempt}/visual.bin`（`UVIS` v1 紧凑二进制代表帧点集，Master 流式读入 Qdrant 后即删）与 `tmp/cancel/{task_id}/{dispatch_gen}`（按派发代次隔离的协作停止与终态防重 `0B` 墓碑）。桶级 Lifecycle 挂载两条兜底规则：全局 `AbortIncompleteMultipartUpload = 1d`，`Prefix: "tmp/"` `Expiration = 3d`。
2. **严格的 `SHA-256` 使用边界**：
   * **唯一计算文件 `SHA-256` 的路径**：`FILE_UPLOAD` 客户端本地上传原片——服务端在 `CompleteMultipartUpload` 后亲自流式复核真实 `SHA-256` 与会话声明值一致（防传输损坏与谎报指纹污染去重库），写入 `video_item.video_hash`（`UNIQUE` 唯一索引）用于 `/uploads/init` 的 `0` 字节前置重复拦截。
   * **外网拉流与全部内部派生对象 `0` 哈希计算**：`URL_FETCH` 音视频流（防重已在建档时由 `(creator_id, source_key)` 拦截）、分离音轨、封面、头像、雪碧图、双轨字幕、AI 导读及 `visual.bin` 均不做跨视频共享，一律走无哈希纯字节流直传。检索层查询条件与查询图片向量缓存键保持 `SHA-256` 不变，防范外部可控输入碰撞引发缓存投毒。
3. **业务表零耦合的异步无锁对象回收（`obj_gc_queue`）**：
   * 全库无跨条目共享对象，回收模块对 `video_item`、`creator`、`video_task` 业务表完全零感知，仅维护通用待删队列 `obj_gc_queue(target VARCHAR(255) PK, is_prefix TINYINT(1), review_after DATETIME(3))`：
     1. **派发/初始化预埋防崩溃孤儿**：Master 在 `/uploads/init`（分配 `uploads/{uuid}.{ext}`）、创建创作者头像及派发算力工单（在 `video_task FOR UPDATE` 事务内原子写入 `dispatch_gen` 与预分配输出路径）前，统一写入 `(out_key, is_prefix=0, NOW()+48h)`（`48h` 严格大于 `24h` 卡死工单巡检上限；续期仅允许 `UPDATE`-only 的 `ExtendStaged`，绝不 `INSERT` 复活已拆弹活键）。
     2. **成功拆弹、换新退旧与失败/取消回收**：建档或收尾事务提交时，**同事务 `DELETE` 新路径预埋行并校验 `RowsAffected > 0`**（与 GC 消费 `FOR UPDATE` 行锁互斥，彻底阻断已回收死链落库）；若有被替换的旧路径 `old_key`，同事务写入 `(old_key, is_prefix=0, NOW()+5m)`（`RetireGrace = 5m` 保护在途读请求）；若任务失败、取消或被重试取代，仅用 `UPDATE`-only `ExpediteAfter` 将尚未拆弹的预埋行收紧至 `NOW()+1h`（`CancelGrace = 1h > 30m` 媒体传输超时，避免在途 Worker 写出孤儿），而 Fencing 拒收或未用到的可选输出键用 `UPDATE`-only `Expedite` 收紧至 `NOW()`（绝不对已拆弹的活键执行 `INSERT`）。
     3. **删除视频**：`DELETE /api/v1/videos/{id}` 在删除 `video_item` 的同一事务内写入 `('videos/{id}/', is_prefix=1, NOW()+5m)`（若 `video_key` 位于 `uploads/` 前缀下，一并写入 `(video_key, is_prefix=0, NOW()+5m)`，保留 `5m` 保护在途读）。
     4. **后台消费**：轮询 `review_after <= NOW(3)` 批次——逐条 `FOR UPDATE SKIP LOCKED` 锁定，先尝试中止残留 Multipart 上传，再按 `is_prefix` 调幂等 `DeleteObject` / `DeletePrefix` 并删队列行；单条失败时仅推迟该条 `review_after`（`+5m` 退避）并继续扫后续条目，杜绝队头阻塞。

### 3.2 资产事实（`video_item`）与算力工单（`video_task`）分离模型

1. **`video_item` 显式状态、唯一上传指纹与对象路径指针**：
   * **6 个状态列**：`media_status`（`PENDING | READY`）、`cc_status / asr_status / sprite_status / visual_status / summary_status`（`PENDING | READY | EMPTY`，明确区分未定论与资产缺席）。
   * **1 个本地上传唯一指纹列**：`video_hash BINARY(32) NULL`（`UNIQUE KEY uk_video_hash`；`URL_FETCH` 条目恒为 `NULL`）。
   * **7 个无索引对象路径列（`VARCHAR(255) NOT NULL DEFAULT ''`）**：`video_key / audio_key / cover_key / cc_key / asr_key / sprite_key / summary_key`（`creator` 表同构设 `avatar_key`）。重跑期间线上持续读旧 `*_key` 不可变对象，收尾事务原子切换新 `*_key` 并将旧路径送入 `obj_gc_queue` 延迟删除。
2. **`video_task` 与对称分支汇流 DAG**：
   * 仅承载 **6 类纯服务端算力节点**（状态 `WAITING | PENDING | RUNNING | FAILED | DONE | CANCELLED`）：
     * `URL_FETCH`：**`FETCH → {ASR, SPRITE, VISUAL}`**（外网控频组 `CG_GO_FETCH`）；
     * `FILE_UPLOAD`：**`DEMUX → {ASR, SPRITE, VISUAL}`**（内网极速解复用组 `CG_GO_DEMUX`）；
     * `summary.auto = true` 时追加末位汇合边 `{ASR, SPRITE} → SUMMARY`（图文导读无需阻塞等待 GPU 视觉向量编码）。
   * **Master `CG_GO_ORCH` Fencing 收尾**：收到 `TASK_DONE` / `TASK_EVENT` / `%DLQ%` 时在 `video_item FOR UPDATE` 下核对 `(video_task.id, dispatch_gen)` 与当前活跃代次完全一致且工单仍处 `PENDING / RUNNING`，原子完成 `*_key` 指针切换（更新创作者头像时按 `video_item → creator` 严格锁序加 `creator FOR UPDATE`）、旧路径入队回收、内联 Elasticsearch / Qdrant 更新与下游节点提拔（若验牌失败，仅对迟到 Worker 上报的废路径执行 `UPDATE`-only `Expedite` 清理）。
   * **DAG 拓扑演进与版本化边界（TODO）**：当前 6 阶段拓扑静态固化于 `TaskDag` / `tasks.model` 常量表，新增字段默认向后兼容；若未来需要变更拓扑结构或对同名节点做破坏性语义重构，不在 `task_type` 逻辑名上直接拼接版本后缀，亦不落入 `video_item` 业务主表，而是演进为在执行层（`video_task` / 独立 `video_task_group`）引入正交的 **`workflow_version`** 并将其拼入 MQ Tag / 消费组（如 `GENERATE_SUMMARY_V2` / `CG_GO_SUMMARY_V2`、`CG_GO_ORCH_V2`）与兜底扫描索引 `(workflow_version, status, updated_at)`，使新旧版本工作流物理隔离并让在途旧组自然排空下线。

### 3.3 双通道入库契约（`URL_FETCH` 与 `FILE_UPLOAD`）

1. **`URL_FETCH`**：`POST /api/v1/extract/preview` 解析链接候选条目（上限 `20` 条）并附带源站创作者摘要与已归档标记；`POST /api/v1/videos` 支持单条 `source_url` 或批量 `items`（上限 `20` 条，单次请求共享 `1` 次 `ratelimit.ingest` 配额并逐条返回结果）。每条入库在事务内锁定 `creator FOR UPDATE`，按 `(creator_id, source_key)` 判重（同流已存在返 `409 already_exists` 及 `existing_video_id`；源站换源产生新 `source_key` 允许并列建档），插入 `video_item` 与工单组（平台私有拉流参数仅存 `FETCH.payload_json`），提交后更新 Elasticsearch `upseek_video_meta_v{N}` 并派发 `FETCH_MEDIA`。
2. **`FILE_UPLOAD`（创作者前置 + 0 字节唯一判重 + 三步无锁直传）**：
   * `POST /api/v1/creators`：显式创建平台创作者（填 UID 或粘贴链接解析）或本地分类（`platform = 'other'`，`custom_<uuid>`）。
   * `POST /api/v1/uploads/init`：提交 `creator_id, filename?, source_url?, file_sha256, total_size, resume_session_id?`。对可选 `source_url` 仅做纯离线 `Extractor.Analyze` 校验平台与派生 `source_key`（无外链置 `''`，**0 外网请求**，兼容已下架稿件备份；Best-Effort 短链展开与在线元数据补全留作 **TODO**），并前置查 `uk_creator_source`（同创作者同 `source_key` 直接返 `409 already_exists`）与 `uk_video_hash`：**若已存在同 `video_hash` 归档条目，0 字节上传直接返回 `409 already_exists` 及 `existing_video` 引导打开已有视频**（禁止同文件重复入库）；否则在 `redis-core` 建会话（单次空闲 TTL `12h`，总绝对寿命封顶 `20h` 严格短于 S3 `24h` 分片自动中止规则），分配规范化扩展名路径 `uploads/{uuid}.{ext}` 预埋 `obj_gc_queue`（`48h`）并开启（或续传）S3 Multipart，返回缺失分片号及首批（最多 `128` 片）绑定精确 `Content-Length` 的离线预签名 `UploadPart` URL。
   * **浏览器直传分片**：前端并发向预签名 `UploadPart` URL 直接 `PUT` $\le 8\text{MB}$ 分片至 S3（零字节经过 Go Master；滑窗拉取下一批或 403 过期时通过 `POST /api/v1/uploads/{session_id}/parts` 批量续签最多 `128` 片，`DELETE /uploads/{session_id}` 在持锁下中止并清理）。
   * `POST /api/v1/uploads/{session_id}/complete`：持带随机令牌与自动心跳续租的会话互斥锁，单趟 `ListParts` 核验每个分片号与精确字节长度并钉住 `(PartNumber, ETag)` 执行 `CompleteMultipartUpload` + 服务端流式 `SHA-256` 复核（不一致立即 `Expedite` 对象返 `409 sha256_mismatch`，全程不直接调用 `blob.Delete`）；通过后单事务插入 `video_item`（写入 `video_hash`、`video_key = "uploads/{uuid}.{ext}"`、`cc_status = 'EMPTY'`；并发 `1062` 按同对象幂等恢复 / `uk_video_hash` / `uk_creator_source` 精确分流）、`DisarmStaged` 原子拆弹并创建 `{DEMUX, ASR, SPRITE, VISUAL[, SUMMARY]}` 工单组，提交后更新 Elasticsearch `upseek_video_meta_v{N}` 并派发 `DEMUX_MEDIA`。

### 3.4 六类算力节点执行矩阵、重跑依据与重做/下架规则

| 节点 (`task_type`) | MQ Tag / 消费组 | 无状态 Worker 执行逻辑（仅 MQ + S3 `upseek`） | Master (`CG_GO_ORCH`) 验牌收尾与内联动作 |
| :--- | :--- | :--- | :--- |
| **`FETCH`** | `FETCH_MEDIA`<br>(`CG_GO_FETCH`) | 外站无哈希流式直传音视频（`video_{tok}.m4s`、`audio_{tok}.m4s`）、640p 封面（首帧兜底）、CC 字幕至 `videos/{id}/`，256p 头像至 `avatars/{creator_id}/` | 切换各 `*_key` 并将被替换旧路径入队回收，回填 `duration_sec` 与轨道状态；若 CC 定论当场更新 ES `{id}:cc`；提拔 `ASR`、`SPRITE`、`VISUAL` |
| **`DEMUX`** | `DEMUX_MEDIA`<br>(`CG_GO_DEMUX`) | 读取 `video_key`，Cgo 探测时长、取首张非黑帧封面（`cover_{tok}.webp`）、Stream Copy 分离纯音轨（`audio_{tok}.mka`）直写 `videos/{id}/` | 切换 `audio_key` 与 `cover_key`（旧路径入队回收），置 `media_status = 'READY'`；提拔 `ASR`、`SPRITE`、`VISUAL` |
| **`ASR`** | `TRANSCRIBE_AUDIO`<br>(`CG_GO_ASR`) | 无音轨直接报空；否则拉 `audio_key`（`>600s` 按 `540s/10s` 本地切片）以 `multipart/form-data` 调 Python ASR，合并接缝直写 `videos/{id}/asr_{tok}.json` | 切换 `asr_key`（旧路径入队回收），置 `asr_status = READY \| EMPTY`；内联更新双轨 ES 文档并置 `norm_version = CurrentNormVersion`；按需提拔 `SUMMARY` |
| **`SPRITE`** | `GENERATE_SPRITE`<br>(`CG_GO_SPRITE`) | 拉 `video_key`，按 `sprite.master` 快照做 Cgo 关键帧跳解，生成 `320×180` 等比居中黑边对齐的 `10×10` WebP 分页并打入单包直写 `videos/{id}/sprite_{tok}.pack` | 切换 `sprite_key`（旧路径入队回收），置 `sprite_status = READY \| EMPTY`（无头流顺带回填 `duration_sec`）；按需提拔 `SUMMARY` |
| **`VISUAL`** | `EMBED_VISUAL`<br>(`CG_GO_VISUAL`) | 拉 `video_key`，Cgo 解码 + `MAD <= 3.0` 折叠 $\to$ 有界 Channel 背压 $\to$ 批量调 Embedding $\to$ $\tau=0.96$ Medoid 聚簇写紧凑二进制流 `tmp/{task_id}/{dispatch_gen}/{attempt}/visual.bin` | 流式解码并删除该代次 `visual.bin`，对 Qdrant `visual_frames_{space}` 执行 `DeleteByFilter(video_item_id) + Upsert`，置 `visual_status` 与 `visual_model = space` |
| **`SUMMARY`** | `GENERATE_SUMMARY`<br>(`CG_GO_SUMMARY`) | 若双轨字幕皆空且未满足「视觉 LLM + `sprite_key` 就绪 + `summary.sprite.max_sheets > 0`」则直接报空；否则按需组合双轨字幕与视觉模型重拼的 `4×4` Contact Sheet（有字幕但无雪碧图时回退 `cover_key`；纯视觉无字幕模式禁止降级至单封面或纯文本），以 SSE 流式调 LLM 并经结构与重叠校验（不通过时最多 `1` 轮确定性自修复）后写含血缘路径的 `videos/{id}/summary_{tok}.json` | 切换 `summary_key`（旧路径入队回收），置 `summary_status = READY \| EMPTY` |

* **无断点幂等重跑实测依据**：实测视觉流吞吐达 **`19 ~ 20× 实时`**（PPT/教程类 `87 ~ 99×`，407.5s 视频合计 `20.5s`，见 [`EXPERIMENTS_VISUAL.md`](EXPERIMENTS_VISUAL.md)），听觉流达 **`23 ~ 85× 实时`**（180s 口播 `7.78s`，见 [`EXPERIMENTS_ASR.md`](EXPERIMENTS_ASR.md)），且 GOP 解码与静帧折叠为顺序状态机，故全部 Worker 失败重试一律从头幂等重跑。
* **重做（`POST /api/v1/videos/{id}/redo`）**：`media` 派发 `{FETCH|DEMUX, ASR, SPRITE, VISUAL}`；`visual / asr / sprite / summary` 派发对应单节点（`sprite` 仅读本地 `video_key`，零外网请求）；`index` 由 Master 从 `cc_key / asr_key` 直接同步毫秒级重刷 Elasticsearch。
* **下架删除（`DELETE /api/v1/videos/{id}`）**：无非终态工单时（否则 `409`），单次跨索引 `_bulk` 同步删 Elasticsearch 元信息/字幕文档并删 Qdrant 所有已注册空间内 `video_item_id == id` 的点，同事务将 `'videos/{id}/'` 前缀（及 `uploads/` 下的原片 `video_key`）写入 `obj_gc_queue` 并物理删除 `video_task` 与 `video_item`。

---

## 4. 视觉、听觉与 AI 导读核心算法

### 4.1 视觉流：有界背压静帧折叠与 Medoid-Ball 聚簇
1. **静帧折叠（Go Cgo `libavcodec`）**：逐帧解码，`unsafe.Slice` 零拷贝读取 `YUV420P` $Y$ 平面下采样至 `64×64` 灰度图；按 `visual.frames` 快照（默认 `MAD <= 3.0` 且时间差 `<= 10.0s`）原位顺延上一锚点帧 `end_sec`；否则等比缩放长边上限 `640` 编码 WebP 推入容量 `2 × batch_size` 的有界 Channel（内存峰值 ~1.6MB）。
2. **批量编码与聚簇**：按 `batch_size`（本地默认 `32`，百炼上限 `10`）配指令 `"Describe the visual content of this video frame."` 获取 **2048 维** L2 归一化向量（`local_python` 默认请求 `encoding_format = "base64"` 小端 `float32`，`openai_compat` 优先 `"base64"` 并在 `400/422` 时自动降级 `"float"`，百炼直用 `"float"`，解码端严格校验维度与有限浮点防 `NaN/Inf`；实测依据见 [`visual_query_prompt_and_clustering_2026.md`](../research/visual_query_prompt_and_clustering_2026.md) §4.4）；全片按 `visual.frames.cluster_tau`（默认 $\tau = 0.96$）做单线程 Medoid-Ball 贪婪聚簇（初始单帧堆按 $\ge \tau$ 精确剪枝 + 基线 `SSE2` 分块内积；针对超长高动录播突破 $O(n^2)$ 矩阵内存墙的**两级「分段精确 Medoid-Ball → 全局代表回并」**留作 **TODO**），取中心帧向量与代表时刻 `rep_sec`，相邻间隔 $\le 1\text{s}$ 合并为 `intervals` 数组，封装为 **`UVIS` v1 定长二进制流**（`16B` 文件头 `"UVIS" + uint16(ver=1) + uint16(flags=0) + uint32(count) + uint32(dim)`，后接每点 `rep_sec(f64) + frame_count(u32) + interval_count(u32) + intervals + dim×4B` 小端 `float32` 连续块）经无哈希分片流上载至 `tmp/{task_id}/{dispatch_gen}/{attempt}/visual.bin`（实测 `#5` 4,065 点 4K MV 暂存体积约 `31.9 MiB`，详参 [`DECISIONS.md`](../DECISIONS.md)）。

### 4.2 听觉流：长音频分段缝合与内联字符倒排
1. **双轨独立不可变路径与热词增强**：原生 CC 与自建 ASR（注入 `creator.name` 与长度 $\le 15$ 的短标签作为热词）分别按带随机版本串的不可变路径存入 `videos/{id}/cc_{tok}.json` 与 `videos/{id}/asr_{tok}.json`。
2. **长音频（`> 600s`）本地切分与二进制直传**：`≤ 600s` 直接 `multipart/form-data` 流式 POST；`> 600s` 在本地按片长 `540s` + 重叠 `10s` Stream Copy 切分逐片 POST，说话人标片序号（`S01@0`），在 10s 重叠窗按邻近句界 + 保守前后缀 LCS 去重合并。
3. **推理前后置确定性护栏**（实测依据见 [`EXPERIMENTS_ASR.md`](EXPERIMENTS_ASR.md) §5.4、§5.13）：
   * **全片静音短路与尾部静音裁剪**：按 `100ms` 窗统计 16kHz 波形电平，峰值窗 `RMS < 1e-3` 直接免进 GPU 空返回；否则以有声窗参考电平（`max(P95, 第 4 高有声窗)`，兼顾抗单帧爆音与长底噪稀疏语音）的 `1.5%`（钳位 `[5e-4, 5e-3]`）从片尾向前裁去连续静音/残响底噪（最多保留 `100ms` 收尾余量，不动片头、零时间戳偏移），消除尾部静音导致的标记坍缩与伴奏歌曲首步 `<|im_end|>` 误早停。
   * **复读环早停与单趟状态机解析**：CUDAGraph 解码循环每 `256` 步检测周期性 Token 复读与连续空时间戳环并提前截断；输出经 $O(N)$ 字符状态机解析 `[start][Sxx]text[end]`，对漏打 `[Sxx]` 的合法时间窗段默认回退赋 `"S01"`，并丢弃无时间戳幻觉碎文本与空标签段。
4. **归一化序列与内联 Elasticsearch 索引**：
   * `BuildDoc` 按 `StartMs` 稳定排序；相邻段静音 `dt > 2000ms` 时写入 `min(gapMax+1, max(1, dt/250ms))` 个 `\x00` 虚拟间距符（`> 5s` 自动超出 `gapMax=20` 断窗）；说话人切换写入单字节 `\x00`；同人且 `dt <= 2.0s` 时 CJK 无缝贴合、拉丁/数字插单空格。
   * 字幕文档 `"{id}:cc"` / `"{id}:asr"` 写入 `upseek_subtitle_track_v{CurrentNormVersion}`（`norm_seq.{g1,g2,g3}` 显式设 `index_options: freqs` 关闭位置索引），元信息文档 `"{id}"` 写入 `upseek_video_meta_v{CurrentNormVersion}`（`parts.{g1,mg2,mg3}` 保留位置与 `position_increment_gap=100` 供 `match_phrase`）；写入后统一执行 MySQL 主键存在性复查防并发删除复活。`redis-cache` 中 `upseek:subseq:v{N}:{sub_key}`（纯 UTF-8 归一化串）与 `upseek:subdoc:v{N}:{sub_key}` 直接以不可变对象路径 `sub_key` 寻址，重做换新路径即自动切换新缓存键，天然免主动失效；启动时 `SyncSubtitles` / `SyncMeta` 自动补齐旧版本条目并清理幽灵文档。

### 4.3 两级雪碧图（`USPR`）与按需多模态 AI 导读
1. **母版雪碧图生成与 `USPR` 单包格式**（主流平台采样实测依据见 [`docs/research/sprite_sheet_sampling.md`](../research/sprite_sheet_sampling.md)）：
   * `SPRITE` Worker 按 `sprite.master` 快照（默认最小步长 $\Delta t_{\min} = 5\text{s}$、最大页数 $P_{\max} = 18$、每页 `10×10 = 100` 格、上限 `1,800` 帧）以连续单调公式 $\Delta t = \max(\Delta t_{\min},\ T / (100 \cdot P_{\max}))$ 计算目标采样点：通过 Cgo `av_seek_frame(..., AVSEEK_FLAG_BACKWARD)` 优先直取 GOP 关键帧（遇稀疏长 GOP 落回上一已取帧时自动顺序前向解码至目标时刻，避免重复帧），每帧等比缩放居中嵌入 **`320×180`** 画布（竖屏/4:3 两侧留深灰黑边防拉伸变形），尾页按实际格数紧缩行列后编码有损 WebP（`q=75`）。
   * 为避免单视频产生多达 `19` 个小对象造成的 `PUT/DELETE` IOPS 放大并支持按页零解包流式读取，所有分页封装进单包二进制容器 **`USPR`**（直写 `videos/{id}/sprite_{tok}.pack`，`0` 哈希计算）：`4B` 魔数 `"USPR"` + `4B` 大端 JSON 清单长度 $L$ + UTF-8 清单（`version, tile_w, tile_h, cols, rows, timestamps[], pages[{offset, size, width, height, cols, rows, count}]`）+ 紧接的各页 WebP 裸字节流。
2. **多模态 Contact Sheet 重采样、纯视觉无字幕支持与流式结构化导读**：
   * **准入与防幻觉边界**：控制面手动触发 / 重做 `SUMMARY` 与 Worker 侧统一采用收窄门禁——满足「`cc_status = READY || asr_status = READY`」**或**「激活 LLM 设 `vision: true` 且 `sprite_status = READY` 且 `summary.sprite.max_sheets > 0`」即可生成；双轨字幕皆空且不满足视觉雪碧图条件时，控制面仍拒返 `409 no_subtitles`、Worker 按 `EMPTY` 收尾，杜绝无素材仅凭标题编造导读。
   * `SUMMARY` Worker 按需组合非空双轨字幕（显式标注 CC / ASR 来源并附时间码前缀 `[MM:SS-MM:SS]` 或 `[HH:MM:SS-HH:MM:SS]`，超长轨按全片时间轴均匀抽样防截断尾部）与简介。当激活 LLM 设 `vision: true` 时：若 `sprite_key` 已就绪且 `summary.sprite.max_sheets > 0`（默认 `cols=4, rows=4, max_sheets=18, min_interval_sec=5`），按 $\Delta t = \max(s_{\min},\ T / (C \cdot R \cdot S_{\max}))$ 从母版等距挑格零缩放贴成 **`4×4` 零遮挡 Contact Sheet**（每格 `320×180` 原画完整保留，正下方外接 `18px` 独立黑底时间码条 `MM:SS` / `HH:MM:SS` 并留 `2px` 格间分隔线，`4×4` 整图 `1286×798`），配合提示词宫格时间码清单、按体裁自适应切章与 ASR 谐音抗噪约束，以多图 `data:image/webp;base64,...` 传入（有字幕时若 `sprite_key` 缺席、`max_sheets = 0` 或网关以 `400 / 413 / 422` 拒收图像，按「多图 Contact Sheet $\to$ 单张封面 $\to$ 纯文本」依次自动降级重试；**纯视觉无字幕模式下若雪碧图读取/重拼失败或被网关拒收则直接失败，禁止降级为单封面或纯文本以防标题幻觉**）。
   * **有界 Harness 护栏**：在系统提示词内嵌目标 JSON 结构契约（章节起止采用与预训练分布一致的 `"start" / "end"` `"MM:SS"` / `"HH:MM:SS"` 字符串，服务端双向兼容解析并统一折算为秒数），通过 OpenAI 兼容 `/chat/completions` **SSE 流式协议**（`stream: true` + 单块空闲超时 `90s`，配合通用 `response_format: {"type": "json_object"}` 及不支持时的无参回退，实测依据见 [`DECISIONS.md`](../DECISIONS.md)）请求模型；`HTTP 429 / 502 / 503 / 504` 与流空闲超时（`ErrStreamIdle`）统一经 `retry.After` 交由 RocketMQ 原生 POP `ChangeInvisibleDuration` 退避重投。响应经确定性校验（非空摘要/章节、时间码合法且 `< duration`、严禁同起点或嵌套吞并章节，仅对 $\le 10\text{s}$ 的相邻边界微小交叠做钳位对齐）；仅当 JSON 提取或结构/时间轴校验失败时，触发**最多 `1` 轮**确定性自修复请求（回传原始响应与具体校验错误，不重复上传宫格图，正常路径零额外开销），校验通过后直写含血缘路径 `src_asr_key / src_cc_key / src_sprite_key` 的 `videos/{id}/summary_{tok}.json`；详情页比对当前 `video_item` 对应路径，变化时返回 `stale: true`。

---

## 5. 多模态检索与打分机制

### 5.1 字幕检索：按词分组 BM25 粗召回 + 线性扫描 DP 精排
* 查询串按空白切词并经 NFKC、小写、OpenCC 单字繁转简与标点归一化后，在 Elasticsearch `norm_seq.{g1,g2,g3}` 执行按查询词分组归一化的 BM25 粗召回（每词由高权 `g3` 交集与低权 `g2` 并集构成并按子句数归一权重），取 Top-`C` 候选轨（`C = search.subtitle.candidates`，默认 `300`），并经单次 `filters` 聚合批量取回各 n-gram 文档频次计算平滑 IDF。
* 算分阶段单次 `MGet` 不可变 `NormSeq`，以查询首双字哈希索引单趟线性扫描提取极大连续公共子串；在 `gapMax = 20` 时间窗内对主锚点与次片段统一施加断裂系数 `splitAlpha = 0.8`，片段数 $\le 64$ 时枚举全部锚点配合加权区间调度算得 `hit.score` $\in (0, 1]$；截断 Top-`M`（`search.subtitle.m`，默认 `2000`）后再按需 `MGet` `SubtitleDoc` 二分还原 `[start_sec, end_sec]` 与 $\le 80$ 字高亮 `snippet`。

### 5.2 画面检索：无绝对阈值 Top-K 召回与时间轴热力归组
* 支持三态查询输入并将查询向量缓存于 `upseek:emb:q:{ver}:{space}:{digest}`（配合 `singleflight`）：指令由 `sys_config` `search.visual.prompts`（`text`、`image`、`image_text`，留空表示该模态不附加指令）热读，默认值为纯文本 `"Find the video frame that matches this description:"` + 空格 + query、纯图与局部裁剪统一配与入库同构的对称指令 `"Describe the visual content of this video frame."`（消除跨子空间偏转导致的分差压扁与 `turbo8` 量化抖动，实测依据见 [`visual_query_prompt_and_clustering_2026.md`](../research/visual_query_prompt_and_clustering_2026.md) §4.4）、图文融合 `"Select the video frame that aligns with the given text and image:"` + 空格 + query（对齐官方 `momentseeker_dataset.py` 模板，避免整图叠加文字时的原图自吸附）；`{ver}` 按当前生效三条指令动态计算哈希，热改后自动隔离查询与结果缓存。
* **不下推 `score_threshold`、不设全局 `min_score`**（跨模态与场景纹理导致余弦分布显著漂移，实测依据见 [`EXPERIMENTS_VISUAL.md`](EXPERIMENTS_VISUAL.md)）；Qdrant `/points/query` 下推 `video_item_id / creator_id / platform / pub_ts` 过滤取 Top-`K`（`search.visual.k`，默认 `1000`），按 `video_item_id` 原样归组全部命中簇供前端热力条呈现峰谷对比，当前页 `20` 条查一次 MySQL 补齐卡片展示元数据。

### 5.3 结果归组、元信息索引召回与「综合」异构混排计分
* 台词、画面帧与综合检索缓存（TTL `5m`）均将当前生效的 `candidates / m / k` 编入缓存键；台词与画面按 `video.score = max(hit.score)` 降序归组，每页 `20` 条。
* 独立元信息索引 `upseek_video_meta_v{N}`（文档 ID `{video_item_id}`，与字幕索引 `upseek_subtitle_track_v{N}` 物理隔离，不共享 DF / `avgdl`）在 `parts.{g1,mg2,mg3}` 上做精确短语召回，索引标题、分 P、标签及 `Extractor.SearchTokens(source_url)`（仅在无提取器词元时回退索引原始 `source_url`，不索引 `creator.name`）；`[视频]` 带 `q` 且未指定时间/标题排序时默认按元数据相关性降序。
* **「综合」异构混排（`POST /api/v1/search/all`）**：
  * **平滑 IDF 与短字段覆盖分**：$\text{IDF}(g) = \ln(1 + \frac{N + 1}{\text{df}(g) + 1})$；标题、标签与创作者名复用 `FindFragments` 与字符区间不重叠 DP 计算覆盖分 $S \in [0, 1]$（`\x00` 仅作多值集合边界隔离，不设断窗或次要词折扣）。
  * **单一通道线性权重（零分档特判）**：
    * **创作者项**（未限定 `creator_id / video_item_id` 时准入）：以查询覆盖度 $R_q$ 与非空白码点占比 $P_e$ 的调和平均 $F_1(R_q, P_e) \in [0, 1]$ 计算 $S_{\text{creator}} = 1.40 \cdot \max(F_1(\text{name}), F_1(\text{uid}))$。
    * **视频项**：以 $C_{\text{id}} = 1.50 \cdot \mathbb{I}_{\text{id}}$、$C_{\text{title}} = 1.15 \cdot S_{\text{title}}$、$C_{\text{sub}} = 1.00 \cdot (S_{\text{sub}} + \min(0.06, 0.02 \ln N_{\text{hits}}))$、$C_{\text{tags}} = 0.85 \cdot S_{\text{tags}}$ 经 $S_{\text{video}} = \max_c C_c + 0.20 \sum_{c \neq c^*} C_c$ 合成，附前 `3` 条高亮台词时间窗。
  * 结果集缓存上限 `1,000` 项，每页 `20` 项，同步返回 `{videos, subtitles, creators}` 细分命中总数。

---

## 6. 存储模型与接口契约规范

### 6.1 MySQL 8.4 六表模式契约

统一 `InnoDB` + `utf8mb4_0900_ai_ci`，本地上传防重指纹为 `BINARY(32)`，对象路径统一为无二级索引的 `VARCHAR(255)`；可执行迁移 DDL 以 `golang/internal/db/migrations/` 为准：

| 表名 | 核心列与类型契约 | 主键与二级索引契约 |
| :--- | :--- | :--- |
| **`sys_user`** | `id BIGINT PK`、`username VARCHAR(64)`、`password_hash VARCHAR(255)`、`role` (`ADMIN\|MEMBER\|VIEWER`)、`status` (`ACTIVE\|DISABLED`)、`created_at/updated_at DATETIME(3)` | `uk_username (username)` |
| **`obj_gc_queue`** | `target VARCHAR(255)`（对象 Key 或目录前缀）、`is_prefix TINYINT(1)`、`review_after DATETIME(3)` | `PRIMARY KEY (target)`、`idx_review_after (review_after)` |
| **`creator`** | `id BIGINT PK`、`platform VARCHAR(32)`、`platform_uid VARCHAR(128) BIN`、`name VARCHAR(128)`、`avatar_key VARCHAR(255) NOT NULL DEFAULT ''`、`space_url VARCHAR(512)`、`created_at/updated_at` | `uk_platform_uid (platform, platform_uid)` |
| **`video_item`** | `id BIGINT PK`、`creator_id`、`source_key VARCHAR(128) BIN`（可重复软关联键，无源置 `''`）、`ingest_mode` (`URL_FETCH\|FILE_UPLOAD`)、`created_by`、`title`、`part_title`、`description TEXT`、`tags_json JSON`、`duration_sec`、`pub_time`、`source_url`；6 个状态列 `media_status / cc_status / asr_status / sprite_status / visual_status / summary_status`；`video_hash BINARY(32) NULL`（仅 `FILE_UPLOAD` 非空）；7 个路径列 `video_key / audio_key / cover_key / cc_key / asr_key / sprite_key / summary_key VARCHAR(255) NOT NULL DEFAULT ''`；`norm_version`、`visual_model`、`created_at/updated_at` | `uk_video_hash (video_hash)`、`idx_source_key (source_key, creator_id)`、`idx_creator_pub (creator_id, pub_time DESC, id DESC)`、`idx_pub_time (pub_time DESC, id DESC)`（`*_key` 列零二级索引） |
| **`video_task`** | `id BIGINT PK`（兼 Fencing Token）、`video_item_id`、`task_type` (`FETCH\|DEMUX\|ASR\|SPRITE\|VISUAL\|SUMMARY`)、`group_id`、`status` (`WAITING\|PENDING\|RUNNING\|FAILED\|DONE\|CANCELLED`)、`retry_count`、`error_msg`、`payload_json JSON`、`created_at/updated_at` | `idx_item_type (video_item_id, task_type, id)`、`idx_group (group_id, task_type)`、`idx_stall (status, updated_at)` |
| **`sys_config`** | `cfg_key VARCHAR(128)`、`cfg_value JSON`、`updated_at DATETIME(3)` | `PRIMARY KEY (cfg_key)` |

### 6.2 Qdrant 向量集合（`visual_frames_{modelSpaceId}`）
* **向量参数**：`size = 2048`、`datatype = turbo8`、`distance = Cosine`。
* **Payload 与索引**：含 `video_item_id` (`Integer` 索引)、`creator_id` (`Integer` 索引)、`platform` (`Keyword` 索引)、`pub_ts` (`Integer` 索引)、`frame_count`、`rep_sec`、`intervals: [{"start_sec", "end_sec"}]`。

### 6.3 S3 `upseek` 单桶前缀与 RocketMQ 消息契约
1. **S3 路径**：
   * `uploads/{uuid}.{ext}`：本地分片上传原片直落区；
   * `videos/{video_id}/{video_{tok}.m4s,audio_{tok}.{m4s|mka},cover_{tok}.webp,sprite_{tok}.pack,cc_{tok}.json,asr_{tok}.json,summary_{tok}.json}`：按视频归拢的不可变版本化资产；
   * `avatars/{creator_id}/avatar_{tok}.webp`：创作者头像；
   * `tmp/{task_id}/{attempt}/visual.bin`：按尝试轮次隔离的 `UVIS` v1 二进制代表帧点集交接（Master 流式读入 Qdrant 后立即删除）；
   * `tmp/cancel/{task_id}`：协作式取消与终态防重墓碑（独立于 `tmp/{task_id}/` 前缀；用户取消或 Master 终态收尾时写入、重试派发前清理，使 MQ 至少一次重投直接快速跳过）。
2. **RocketMQ 5.x**（单业务 Topic `UPSEEK_INGEST_TASK` + 原生 POP `ChangeInvisibleDuration` 退避重投）：
   * 消费组：`CG_GO_{FETCH,DEMUX,ASR,SPRITE,VISUAL,SUMMARY}` + Master `CG_GO_ORCH`（订阅 `TASK_DONE || TASK_EVENT`） + `CG_GO_DLQ`（订阅七个 `%DLQ%CG_GO_*` 并将超限死信工单置 `FAILED(dead_letter)`）；
   * `WorkMessage` 携带 `task_id, group_id, video_item_id, creator_id, task_type`、输入对象路径 `*_key`、热词/元数据与模型配置快照；`TASK_EVENT` 上报 `start / retry / progress / log`；`TASK_DONE` 上报 `task_id, error` 与直写完成的输出路径清单（无需上报 `sha256`）。

### 6.4 核心 HTTP 与推理接口契约
1. **读取、S3 预签名直连与多模态检索（`VIEWER`）**：
   * **媒体资产预签名直连（零 Master 流量）**：后端基于 `s3.public_endpoint`（支持指向同源反代 `/upseek` 透传免 CORS 预检，或独立对象存储/CDN 域名配 Bucket CORS）将 `cover_key`、`avatar_key`、`sprite_key` 离线签发为按 UTC 天对齐（`Truncate(24h)`，有效期 `48h`，确保日内 URL 恒定命中浏览器本地缓存）的 S3 Presigned `GetObject` URL（`cover_url / avatar_url / sprite_url`）随列表、详情与检索 JSON 一并返回；前端 `<img src>` 直拉封面与头像，时间轴预览直接对 `sprite_url` 发 HTTP `Range` 请求读取 `USPR` 包头与指定页 WebP；
   * `POST /api/v1/search/all`、`POST /api/v1/search/subtitle`、`POST /api/v1/search/visual`（共享 `ratelimit.search`）。
2. **入库、上传与任务运维（`MEMBER / ADMIN`）**：
   * `POST /api/v1/extract/preview`、`POST /api/v1/videos`、`POST /api/v1/creators`；
   * `POST /api/v1/uploads/init`、`POST /api/v1/uploads/{session_id}/parts`（分片预签名 URL 续签）、`DELETE /api/v1/uploads/{session_id}`、`POST /api/v1/uploads/{session_id}/complete`；
   * `GET /api/v1/tasks`（附分组全局状态汇总 `summary`）、`GET /api/v1/tasks/events`（SSE 节流推送全局或单视频任务变更信号）、`POST /api/v1/tasks/{group_id}/{retry|cancel}`、`DELETE /api/v1/tasks/{group_id}`、`POST /api/v1/tasks/retry-failed`（批量重排可重试失败组）、`POST /api/v1/tasks/cleanup`（`scope = "done" | "all"` 批量清理已完成或全部终态任务组记录及 Redis 进度/日志缓存）。
3. **Python 无状态推理**：
   * `POST /v1/embeddings`：`input` 接收 `data:image/webp;base64,...` 图像、文本或图文融合项（OpenAI/SiliconFlow 超集，`dimensions = 2048`，`encoding_format = "float" | "base64"`）；
   * `POST /v1/asr/transcriptions`：主契约为 `multipart/form-data`（`file` 二进制音频流 + `hotwords` JSON 数组，上限 `600s`；兼容 JSON `audio_url` 供本地实验脚本调试）。
