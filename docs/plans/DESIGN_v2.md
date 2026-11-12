# UpSeek 系统设计文档（v2）

> **项目定位**：视频内容结构化归档、双路索引（台词字符位置倒排 + 关键帧视觉向量）、多模态检索与按需 AI 导读系统。
> **工程架构**：核心业务与编排后端采用 **Golang** 实现（`golang/`）；纯无状态模型推理服务采用 **Python** 实现（`python/upseek_inference/`）；归档工作台前端采用 **Vue 3** 实现（`frontend/`）。

---

## 1. 系统概述与交互流程

### 1.1 核心能力与合规边界

**UpSeek** 将外部平台或本地上传的创作者视频转化为结构化归档资产，核心提供三项能力：

1. **双路归档索引（入库流水线自动构建）**：
   * **台词路**：拉取平台原生 CC 字幕（若有）并运行自建热词增强 ASR 转写（`MOSS-Transcribe-Diarize 0.9B`，附带片内说话人标签 `[S01]` 随字幕落库展示），双轨独立落盘 S3，统一构建内嵌 **Bleve 字符 1/2/3-gram 位置倒排索引**。
   * **画面路**：视频流全量解码后经 CPU 灰度像素差静帧折叠，由 `WeMM-Embedding-2B` 批量编码为 2048 维向量，在单视频内做 Medoid-Ball 代表帧聚簇与多时间区间合并，写入 **Qdrant 向量库**。
2. **跨库 / 单视频多模态检索**：
   * 提供 **「搜台词」** 与 **「搜画面」** 两个检索入口，支持在全库、指定创作者/平台/时间范围或**单期视频内部**检索，精确定位到视频内的 `[start_sec, end_sec]` 时间区间并一键跳转源站对应秒数。
3. **按需触发的 AI 结构化导读（On-Demand Summary）**：
   * 在视频详情页按需（或可选随入库管线末位自动）调用 LLM，结合 ASR 与 CC 双轨字幕及视频简介，一次性生成全片摘要（`overall_summary`）与可跳转章节时间轴（`chapters`）（说话人角色实名映射 `speaker_map` 与跨片说话人识别为 **TODO**）。

**系统合规边界（不做什么）**：
1. **原片永久存入内网对象存储，但不对外分发或在线播放**：音视频流与封面永久存入内网 `upseek-perm` 桶供内部处理与免流重跑，不提供对外播放或下载接口。
2. **不提供完整逐字稿导出**：检索接口仅返回命中处 $\le 80$ 字的上下文 Snippet，详情页仅展示 AI 摘要与章节提纲，不暴露 S3 中字幕原文对象的下载。
3. **播放流量归还源站**：已支持平台直接渲染带精确秒数的原视频跳转链接；未知平台仅打开 `source_url`；无外链的上传条目仅支持检索，不提供播放兜底。

---

### 1.2 前端三视图交互流程（UX Flow）

前端（`frontend/`，`Vue 3 + TypeScript + Vite`；Tailwind CSS 与 shadcn-vue（shadcn 的 Vue 生态实现）为可选项，不强制）以“创作者与视频归档库”为主体工作台，包含三个核心视图。桌面侧边栏可折叠为 72px 纯图标轨道，折叠状态记忆在浏览器本地；≤760px 时改为顶部横向导航并隐藏折叠按钮。

#### 视图一：归档库主页、创作者详情与视频详情视图（默认主视图）
1. **筛选器抽屉（默认不占版面）**：归档库不再常驻左侧创作者栏，改由页面「筛选」按钮从右侧浮出抽屉集中承载全部条件（浮层，不挤压列表宽度；高度满屏，便于容纳分页的创作者列表）——创作者（按名称检索、分页，并可从每条直接跳到该创作者的站内主页）、平台、状态、排序、发布时间（起止日）与关键词；标签不设独立筛选项，关键词检索同时覆盖标题、分 P 与标签（§5.4）；条目列表仍显示各轨状态徽标（`CC 字幕` / `ASR 转写` / `台词索引` / `画面索引` / `AI 导读`）。
2. **创作者详情页**：从左侧创作者导航选中后的「创作者详情」入口，或视频详情中的创作者名进入（`#creator={id}`）。展示创作者头像（缺失或读取失败时回退为名称首字）、平台与 `platform_uid`、`space_url` 外链、归档视频数/总时长/最近归档时间，以及五轨产物覆盖计数（已完成数 / 归档视频数）；下方按发布时间倒序分页列出该创作者的归档视频，点击进入视频详情。返回归档库时保留原筛选条件与列表滚动位置。
3. **视频归档详情页**：
   * **归档头部与流关联管理**：展示视频标题、创作者、外部源链接 `source_url`。**TODO（换文件/补传换源）**：对拉流受阻或待换源的已有条目补充上传本地音视频文件（复用条目 ID 发起媒体入口新派发）——需求保留、语义未定，本期不实现，开放问题见 §3.2 末。
   * **AI 结构化导读区**：尚未生成导读（`summary_ver IS NULL`）时展示「生成 AI 章节导读」按钮；生成后持久化展示全片摘要 `overall_summary` 及可点击跳转原片秒数的章节列表 `chapters`（字幕重跑更新后若与导读内嵌的 `{src_asr_ver, src_cc_ver}` 快照失配，提示“字幕已更新，可重新生成”；说话人角色映射 `speaker_map` 为 **TODO**）。
   * **单视频内部检索**：直接在当前视频内检索台词（可选 `全部 / 仅 CC / 仅 ASR`）或检索画面节点。

#### 视图二：新建归档页面（Ingest UX，`/new`）
1. **方式 A（链接自动抓取，`URL_FETCH`）**：
   * 粘贴单视频或创作者主页链接 $\to$ 调用预览接口解析并手动勾选需归档的视频/分 P（限制单次提交上限 $N$ 个） $\to$ 自动入库并启动媒体拉取、双路索引构建。
2. **方式 B（手动分片上传，`FILE_UPLOAD`）**：
   * **上传新建**：选择或新建创作者、填写标题与外部链接，原子创建归档条目与管线工单；前端通过 `File.slice()` 按 `8MB` 分片断点续传，整文件 SHA-256 校验通过后合成媒体对象并自动接续 ASR 与画面索引。
   * **页面而非抽屉**：表单落在顶层路由 `/new`，侧边栏「新建归档」进入、页内「返回归档库」离开；上传进行中切到其他页不打断传输（组件常驻、底部进度条可回到该页），离开页面后完成的上传按后台完成处理（不抢跳转，只刷列表）。
   * **已有条目补传关联**：**TODO（本期不实现，见 §3.2 末）**——在拉流失败或待换源的条目上直接上传本地文件，覆盖 `upseek-perm` 的 `media/{id}/` 媒体流并重跑下游管线。
3. **SSE 渐进式状态反馈**：
   * 通过浏览器原生 `EventSource` 订阅 `GET /api/v1/videos/{id}/events`（先订阅 Go 进程内 `ProgressHub` Channel，再读 `video_item + video_task` 发送初始快照；后续状态变更通知到来时重读两表聚合推送，不双写 Redis 状态）；台词轨以 `INDEX` 工单 `DONE`（`norm_version == CurrentNormVersion` 且 `asr_ver / cc_ver` 均已定论）、画面轨以 `visual_ver > 0` 为开放对应检索的条件，两路互不阻塞。

#### 视图三：多模态检索视图（Multimodal Search & Crop UX）
1. **两个检索入口（一期单路返回，不混排）**：
   * **搜台词**：输入台词、梗、报错码或空格分隔的多词组合，支持按 `创作者`、`站点类型`、`发布时间`、`单视频 ID` 与 `字幕轨来源 (ASR / CC / 全部)` 过滤；每条命中展示真实轨来源（`[ASR · S01]` 或 `[CC]`），不做跨轨缝合。
   * **搜画面**：输入可为 **纯文本**（文搜帧）、**纯图片 / `<canvas>` 鼠标框选裁剪子图**（图搜帧）、或 **图片 + 文本同时给出**（图文融合搜帧，底层一次融合编码为单个查询向量）；支持按 `创作者`、`站点类型`、`发布时间`、`单视频 ID` 过滤。
2. **结果卡片与一键跳回原片**：
   * 台词命中卡片展示时间窗（如 `02:14 - 02:21`）、`track` 来源、得分与前后 $\le 80$ 字高亮 Snippet；画面命中卡片展示代表帧时间窗、相似度分与折叠的其余出现时段（“另有 N 处”）；点击时间窗直接打开对应秒数的原片跳转链接。

---

### 1.3 用户鉴权、角色权限与三层限流

1. **认证机制（Redis Session + `Cookie / Bearer` 双通道提取）**：
   * 密码经 `bcrypt` 哈希存储；登录成功后由 `crypto/rand` 生成 32 字节随机 `session_id`，存入 `redis-core` 的 `upseek:sess:{session_id}`（含 `user_id, username, role, issued_at`，TTL `7d`）；
   * 登录响应同时通过 JSON 返回 `session_id` 并种下 `HttpOnly; SameSite=Lax` Cookie（使原生 `EventSource` SSE 与 `<img src>` 封面请求自动携带鉴权）；登出或封禁直接 `DEL` Redis Key 即时生效。
2. **三级角色权限（RBAC）**：
   * **`VIEWER`（只读用户）**：浏览创作者与归档列表、查看视频详情与已生成的 AI 导读、执行多模态检索；
   * **`MEMBER`（普通成员）**：在 `VIEWER` 基础上，可新建归档、分片上传关联视频、触发 AI 导读及发起任务重试/产物重做；
   * **`ADMIN`（管理员）**：在 `MEMBER` 基础上，可执行归档视频彻底移除、用户管理与 `sys_config` 运行期配置修改（系统首次启动若无用户，按 `config.yaml` 的 `admin.*` 或环境变量覆盖初始化默认 `ADMIN`）。
3. **请求限流与并发互斥（入口 / 出口 / 单资源三层）**：
   * **入口限流（Gin 中间件 + Redis 固定窗计数）**：按 `upseek:ratelimit:{scope}:{id}` 计数，限额读取 `sys_config` 的 `ratelimit.{scope}`（`{"limit":N,"window_sec":W}`，短 TTL 缓存热生效），超限返回 `429`：
     * `login`：按来源 IP 计数，防密码爆破；
     * `search` / `ingest` / `summary`：按 `user_id` 计数，保护推理算力、外部抓取与 LLM Token 消耗（分片 `chunks` 接口不走频率限流，由 `MEDIA` 工单状态与文件分片边界约束）。
   * **出口限速（进程内 `x/time/rate` + MQ 延迟退避）**：每个平台 `Extractor` 实例、LLM 客户端与 Embedding 客户端各自持有进程内令牌桶 limiter；若仍遇源站 `-352` 或 API `429`，消费者投递带 `DeliveryTimestamp` 的 RocketMQ 延迟消息退避重试（按消息体 `attempt` 同步 `retry_count` 控制应用级重试上限，独立于 Broker 原生重投次数；超限由消费者投 `TASK_DONE{error}` 经 `CG_GO_ORCH` 置 `FAILED`）。
   * **单资源并发互斥**：同一 `(video_item_id, task_type)` 槽位至多存在一行非终态工单（任务冲突直接返回 `409 Conflict`）；同一视频分 P 的并发建档由短期锁 `upseek:lock:ingest:{creator_id}:{external_id}:{part_id}` 加 MySQL 唯一键兜底。

---

## 2. 系统架构、平台提取器与运行期配置

### 2.1 Go 核心后端、Python 无状态推理端与中间件拓扑

系统采用 **“Go 独占业务编排与中间件访问 + Python 纯无状态模型推理服务”** 架构：

1. **Go 核心后端与编排集群（`golang/`）**：
   * 作为唯一的业务服务与唯一的 RocketMQ 生产者/消费者，独占访问 **MySQL 8.4**（业务与工单表）、**Redis**（`redis-core` 会话/限流/锁 + `redis-cache` 向量与检索缓存）、**SeaweedFS S3 Gateway**（`:8333`，`upseek-perm` 永久桶 + `upseek-tmp` 3d 临时桶）、**Qdrant**（视觉向量库）以及进程内嵌的 **Bleve v2**（字幕倒排索引）。
   * **进程与扩缩容边界**：各阶段 Worker 与编排消费者（`CG_GO_ORCH`）通过 RocketMQ（工作消息与 `TASK_DONE` 事件）及 S3 对象存储解耦，支持分属不同进程或机器部署；`CG_GO_ORCH` 作为普通消费组可多实例水平分摊事件、无单例选举；一期仅内嵌 Bleve 索引句柄由单个 Go 业务进程持有。
2. **Python 纯无状态推理服务（`python/upseek_inference/`，FastAPI + `uv`）**：
   * **不连接 RocketMQ、不连接 MySQL / Redis / Bleve / Qdrant、不持有 S3 凭据**，不包含任何业务状态机逻辑。
   * 仅对外暴露两个与云端 API 同构的无状态算子接口（内部 GPU 推理经 `threading.Lock` 串行化，支持客户端断连协作式取消）：
     1. **视觉与跨模态编码**：`POST /v1/embeddings`（加载 `tencent/WeMM-Embedding-2B`）；
     2. **语音转写与说话人分离**：`POST /v1/asr/transcriptions`（加载 `OpenMOSS-Team/MOSS-Transcribe-Diarize`）。

---

### 2.2 平台提取器抽象（`Extractor`）

系统以 `platform`（`bilibili`、`youtube`、`other`）为键维护 `Extractor` 注册表，平台私有协议完全封装在各自实现内部，统一暴露三类方法：

1. **分析（`Analyze`）**：识别输入 URL，解析提取 `external_id`（视频标识）与 `part_id`（分 P 标识）。`platform_uid`（创作者标识）**不由视频 URL 携带**（B 站 `BV...` 与 YouTube `watch?v=` 均不含创作者 ID），由 `Fetch` 的视频元数据（`owner.mid` / `channel_id`）写入 `creator.platform_uid`；仅创作者主页预览入口在 `Preview` 中直接解析 `platform_uid`。
2. **拉取（`Fetch`）**：拉取创作者资料与分页投稿列表；拉取单视频元数据、分 P 列表、封面图（转存 `upseek-perm` 的 `covers/{id}.webp`）及平台原生 CC 字幕；解析分离后的纯音频流与 360p 纯画面流直链及请求头，交由 Go 的 `8MB Range` 分片下载器经 S3 Multipart 写入 `upseek-perm`。
3. **渲染（`Render`）**：根据 `video_item` 与目标秒数 `sec`，渲染精确到秒的原片跳转链接（如 B 站 `?p=2&t=134`、YouTube `&t=134s`、`other` 回退 `source_url`）；创作者主页链接由 `Fetch` 落 `creator.space_url` 并在 `videoView` / `creatorView` 暴露，不由 `Render` 重复计算。

**各平台核心实现机制**：
* **`BilibiliExtractor`（Go 原生 `net/http` + WBI 签名）**：
  * 从 `/x/web-interface/nav` 提取 `wbi_img` 生成 32 位 `mixin_key`（在 `BilibiliExtractor` 实例内存中带 TTL 缓存按日刷新，不写入全局 Redis），计算 `wts` 与 `w_rid` MD5 签名；
  * 投稿列表调 `/x/space/wbi/arc/search`（携带常规浏览器 UA 与 `buvid3`）；视频详情与分 P 列表调 `/x/web-interface/wbi/view`；
  * 原生 CC 字幕调 `/x/player/wbi/v2`（携带 `sys_config` 中的 `extractor.bilibili.sessdata` Cookie，下载字幕 JSON 存入 `upseek-perm`）；
  * 音视频分离流调 `/x/player/wbi/playurl?fnval=16` 获取 DASH 流，取 `dash.audio[0].baseUrl` 纯音频流与 `dash.video[]` 最低清晰度（360p，优先 `avc1` H.264）纯画面流，携带 `Referer` 按 `8MB Range` 分片拉取。
* **`YouTubeExtractor`（内部封装 `yt-dlp -J` 直链解析）**：
  * 内部调用 `yt-dlp --dump-single-json --no-playlist --skip-download` 解析视频元数据、封面、人工 CC 字幕（`subtitles` 中的 `vtt/srv3` 直链）及解密后的 `formats[]` 直链；
  * 选出纯音频流（`vcodec == "none"`）与 $\le 360\text{p}$ 纯画面流（`acodec == "none" && height <= 360`），由 Go 按 `8MB Range` 分片拉取并经 S3 Multipart 写入 `upseek-perm`。

---

### 2.3 运行期配置 `sys_config` 与模型空间隔离

`sys_config(cfg_key, cfg_value JSON)` 表承载全部运行期可热改配置，Go 侧经 `redis-cache` 短 TTL 缓存读取，更新后无需重启进程（进程内 `otter` L1 缓存为 **TODO**）：

1. **AI Provider 配置（`ai.visual.config` / `ai.llm.config` / `ai.asr.config`）**：
   * 统一结构为 `{"active_model": "<key>", "models": {"<key>": {"driver": "local_python | openai_compat | bailian", "endpoint": "...", "credential": "...", ...}}}`；管理面写入时强制校验 `active_model ∈ models.keys()` 并探活端点（`/readyz` 或在线 API）核对自报模型/维度与声明参数；敏感凭据（`credential` / `sessdata`）管理面读取脱敏展示（如 `sk-***`），日志拦截器对 Cookie 与 Authorization 头统一掩码。
   * **视觉向量空间隔离（一空间一 Collection）**：
     * 不同 Embedding 模型（甚至同系不同尺寸）因正交旋转不确定性，向量空间互不兼容，严禁混存于同一 Collection。
     * `ai.visual.config` 中 `models` 的 key 即**向量空间标识 `modelSpaceId`**（如 `wemm_2b_2048d`），对应独立的 Qdrant Collection `visual_frames_{modelSpaceId}`。
     * **写走 `active_model`**：`VISUAL` 工单认领时将当前 `active_model` 条目快照进工单 `payload_json`（防任务中途切换模型导致批间串空间），编码写入对应 Collection 并在收尾时将 key 落戳至 `video_item.visual_model`。
     * **查同 `active_model`**：检索端仅用当前 `active_model` 编码 Query 并只查 `visual_frames_{active_model}`；当已归档条目的 `visual_ver > 0 && visual_model != active_model`（或该空间条目从 `models` 删除失去编码器）时，读时对外派生 `OUTDATED` 状态（翻回原模型或加回条目即恢复，对应 Qdrant Collection 数据留孤儿不自动删除；或重跑 `VISUAL` 迁入新空间）。
2. **平台凭据与系统旋钮**：
   * `extractor.bilibili`：`{"sessdata": "..."}`（可留空；未配置或遇 `need_login_subtitle=true && subtitles=[]` 疑似失效时，CC 轨置 `NULL` 不报错，后者仅记 `SESSDATA_STALE` 日志告警）；
   * `summary.auto`：`{"enabled": false}`（建档时决定是否自动将 `SUMMARY` 烘焙为入库 DAG 末位节点）；
   * `task.retention`：`{"done_days": 30, "failed_days": 90}`（全终态历史任务记录的自动清理周期）；
   * `search.subtitle.m`：`{"m": 2000}`（字幕检索单次返回的命中数上限，即归组前的候选命中量）；
   * `search.visual.k`：`{"k": 4000}`（视觉检索 Qdrant 单次取回代表帧点数上限，即归组前的候选点数）；
   * `search.visual.min_score`：`{"min_score": 0.55}`（画面检索的帧级相似度阈值；低于该值的帧在按视频归组前丢弃，`0` 表示不过滤；换模型或查询形态后需重新校准）；
   * `ratelimit.{scope}`：`{"limit": N, "window_sec": W}`（`scope ∈ {login, search, ingest, summary}`）；`limit = 0` 是关闭该作用域的正式语义（`Limiter.Allow` 直接放行、不计数），不是缺省值的占位。
3. **管理面读写（`GET` / `PATCH /api/v1/config/sys`）**：
   * `GET` 返回全部受管键的 `value`（代码默认值叠加已存行）、`defaultValue`、`isOverridden`、`updatedAt` 与字段边界 `fields`：一次请求渲染整页，不再用逐键 404 探测“未配置”。
   * `PATCH` 只提交变更集：`upserts` 的每个键必须是完整对象（缺字段直接拒绝——否则缺失的兄弟字段会静默回落到默认值），`resets` 删除整行让该键回退到代码默认；两者在同一事务内提交，**提交之后**才刷新 Redis 与进程内缓存（复位必须 `DEL` 两层，否则 `Get` 会继续返回旧值直到 TTL 到期）。
   * 字段的默认值直接引用运行期回退常量（`search.DefaultMaxHits` / `DefaultVisualK` / `DefaultVisualMinScore`、`ratelimit.Defaults`、`retention.DefaultDoneDays` / `DefaultFailedDays`），页面展示的默认值与消费端实际回退值因此不可能漂移。
   * 行存在但值等于默认值时报 `isOverridden = false`：两者在运行期等价，免得“恢复默认”出现在没有效果的地方。
   * `extractor.bilibili` 仍守住 `***` 读写边界：读出脱敏；写回 `***` 表示复用旧值（旧值缺失或已清空返回 `409 stale_config`），清除即 `resets` 删行。AI 三键（`ai.*.config`）继续走带端点探活的独立接口，不在批量接口范围内。

### 2.4 启动配置 `config.yaml`

进程级接线（HTTP 监听与代理/Cookie 策略、进程日志、MySQL、Redis、S3、Qdrant、Bleve、yt-dlp、RocketMQ、初始管理员、会话 TTL）由 **`golang/config.yaml`** 承载（经 `knadh/koanf/v2` 多源合并加载）；`sys_config`（§2.3）只承载运行期可热改参数，二者不重叠。

* **读取顺序与环境变量映射**：内置默认值 → `config.yaml` → 环境变量覆盖。`UPSEEK_CONFIG` 可指定其他文件路径；未设置时读取工作目录下的 `config.yaml`（后端按 `cd golang && ./upseek` 启动，即仓库内的 `golang/config.yaml`）。环境变量名与 YAML 路径严格按 `UPSEEK_` + 首段 `_` 切分为 `.` 对齐（如 `redis.core_addr` ↔ `UPSEEK_REDIS_CORE_ADDR`、`dispatch.in_process` ↔ `UPSEEK_DISPATCH_IN_PROCESS`、`ytdlp` ↔ `UPSEEK_YTDLP`），并按 `os.LookupEnv` 区分“未设置”与“显式设空”。
* **配置结构**：
  * `http.addr` / `http.cookie_secure` / `http.trusted_proxies`
  * `log.level` / `log.format`
  * `mysql.dsn`（打开前强制校验并补齐 `parseTime=true`、`loc=UTC` 与 `time_zone='+00:00'` 会话时区约束）
  * `redis.core_addr` / `redis.cache_addr`（接受裸 `host:port` 或带认证/TLS/DB 的 `redis://` / `rediss://` URL）
  * `s3.endpoint` / `s3.access_key` / `s3.secret_key` / `s3.region` / `s3.perm_bucket` / `s3.tmp_bucket`
  * `qdrant.url` / `qdrant.api_key`、`bleve.root`、`ytdlp`
  * `mq.endpoint` / `mq.access_key` / `mq.secret_key`
  * `dispatch.in_process`
  * `admin.username` / `admin.password`
  * `session.ttl`（Go duration 或正整数秒，如 `168h`）
* **校验与失败语义**：未知字段、非法 duration/boolean、显式配置的 `admin.password` 少于 8 位、显式 `UPSEEK_CONFIG` 指向的文件不存在均使启动失败；默认 `config.yaml` 缺失时回退内置默认值 + 环境变量并打印日志提示。
* **初始管理员与凭据边界**：代码内置默认 `admin.password` 为空——首次空库启动若未显式提供口令，`BootstrapAdmin` 用 `crypto/rand` 生成一次性高熵随机口令入库并在启动日志告警提示登录后改密；仓库内 `golang/config.yaml` 仅提供本地开发固定口令（`admin1234`），生产部署用 `UPSEEK_CONFIG` 指向仓库外文件或用环境变量注入凭据，禁止把真实密钥提交进仓库。
* **队列**：`dispatch.in_process` 为 `true` 时强制走单进程轮询（忽略 `mq.endpoint`，仅用于单进程调试，不构成部署形态，见 §6.3）；为 `false` 时 `mq.endpoint` 必填，为空则拒绝启动。

---

## 3. 归档入库与异步处理流水线

### 3.1 资产事实（`video_item`）与工单执行态（`video_task`）分离模型

系统将**条目的资产可用性事实**与**后台任务的执行过程态**彻底分离在两张表中：

1. **纯资产事实表 `video_item`（三值版本戳语义）**：
   * 包含 `media_ver`、`cc_ver`、`asr_ver`、`visual_ver`、`summary_ver` 五个 `BIGINT UNSIGNED NULL` 版本戳列：
     * **`NULL`（未判定）**：管线尚未给出定论（在途、排队、未触发，或无登录态未尝试拉取 CC）；
     * **`0`（终态 NONE）**：已确认该项资产不存在（如手动上传视频无平台 CC、视频无音轨或无语音导致 ASR 为空；空轨一律不落盘）；
     * **`> 0`（就绪 READY）**：资产已就绪，**其数值即产出该资产的 `video_task.id`**。S3 不可变对象键（`content/{id}/{cc|asr|summary}.{ver}.json`）与 Qdrant 向量代次（Payload `visual_ver`）均直接由该版本号派生。
   * **重跑不摘牌与翻牌序列**：对已 `READY` 的条目重跑任何阶段时，`video_item` 上的旧 `*_ver` 全程保持不变，线上持续消费旧版本对象/向量；新产物写入新 `task_id` 命名的独立对象/代次，在收尾事务提交（原子翻牌 `*_ver = 新 task_id` + 置 `DONE`）后，于事务外 best-effort 清理旧对象/旧代向量（崩溃残留的有界孤儿 `<= 1 件/失败次` 在下次重跑或条目下架 `content/{id}/` 前缀删除时全覆盖回收）。
   * **字幕翻牌到索引完成的已知窗口**：`MEDIA` 收尾即翻 `cc_ver`、`ASR` 收尾即翻 `asr_ver`，下游 `INDEX` 完工前短暂存在新字幕 `Anchors` 与旧 Bleve 位置流的窗口（显式接受，不设跨存储事务或独立 `index_ver`），`INDEX` 收尾后收敛。
2. **派发履历与工单表 `video_task`（六态 DAG 状态机）**：
   * **行语义**：每一行代表某个阶段节点的一次派发，自增主键 `id` 即本次产物的版本号；同批派发创建的节点共享 `group_id = 组内首行（入口行）id`（首行建行事务内插后自指回填），聚合成一条任务记录。
   * **六种状态**：
     * `WAITING`：等待上游输入节点定论；
     * `PENDING`：上游依赖已齐备，就绪待消费执行；
     * `RUNNING`：已被消费者（或上传会话）认领执行中；
     * `FAILED`：执行失败（含上游失败在同记录内向下游传染的 `FAILED`），`error_msg` 记录原因；
     * `DONE`：执行完成且资产版本戳已翻牌；
     * `CANCELLED`：用户对整条记录发起原子取消后的撤销终态。
   * **同槽位互斥不变量**：同一 `(video_item_id, task_type)` 槽位中，`max(id)` 的行为**槽位当前行**；任意时刻同槽位**至多一行处于非终态（`WAITING / PENDING / RUNNING`）**。新派发（入库、重做）在 `video_item` 行锁事务内先查作用域槽位，任一槽位当前行非终态即返回 `409 Conflict`。
3. **建档烘焙 DAG、八步工单状态机与 `CG_GO_ORCH` 统一收尾**：
   * **静态图边定义**：`MEDIA → {FRAMES, ASR}`、`FRAMES → VISUAL`、`ASR → INDEX`；当建档时 `summary.auto = true`，追加末位边 `{VISUAL, INDEX} → SUMMARY`（默认 `summary.auto = false` 时入库建 5 行，手动触发导读另建单节点 `SUMMARY`）。`CC` 随 `MEDIA` 媒体包一并产出，不单独作为调度节点。
   * **状态迁移与编排规则（全部收尾/新派发/取消事务均由 `video_item` 行锁串行化）**：
     1. **① 物化/建行**：在 `video_item` 行锁事务内先查作用域槽位，任一槽位当前行非终态即返回 `409`；通过则追加新行（全部输入类型均有定论落 `PENDING`，否则落 `WAITING`），同批行 `group_id = 首行 id`。
     2. **② 认领、动态续期与租约接管（`PENDING → RUNNING`）**：Worker 通过条件 CAS（`WHERE id = ? AND status = 'PENDING'`）认领，不重复检验依赖（`upload/init` 为 HTTP 路径直驱置 `RUNNING` 特例）；`EMBED_VISUAL` 与 `TRANSCRIBE_AUDIO` 消费者采用 `SimpleConsumer`（`maxMessageNum = 1`）控流，每完成一个 Batch 或音频分段定期调用 `ChangeInvisibleDuration` 动态续期租约；当 MQ `invisibleDuration` 租约过期重投时，`RUNNING` 行视为原持有者已死，由接管方按 `payload_json` 与 S3 服务端产物探测从断点续跑（若探测阶段终产物已落盘，则跳过重复计算、直接补投 `TASK_DONE` 由编排消费者幂等收尾）。
     3. **③ 完工上报与 ACK 次序（Worker 零资产事实提交）**：Worker **不提交** `video_task` 状态、`video_item.*_ver` 或其他翻牌事实；唯一例外是断点续跑所需的 `payload_json` 句柄（§6.1 的 `segment_ms / overlap_ms / total_segments`、视觉模型快照与向量批次数、`manifest_key / expire_at`、MEDIA 的 `cc_state`），且必须以 `UPDATE video_task SET payload_json = ? WHERE id = ? AND status = 'RUNNING'` 的 CAS 写入——收尾或取消后迟到的批次不得覆盖已定论负载。Worker 完成对象/索引写入后投递 `TASK_DONE{video_item_id, task_type, task_id, error?, result?}`（`result` 仅放无法从产物键推导的数据，唯一使用者为 `FRAMES` 的 `{"duration_sec": 1234}`）；**ACK 严格在 `TASK_DONE` 发送返回成功之后执行**——发送失败既不 ACK 也不上报失败，交由 MQ 租约过期重投（保证不出现无人负责的孤儿行）。
     4. **④ 收尾与提拔（`RUNNING → DONE`，`CG_GO_ORCH` 或 HTTP `upload/complete` 内联 `closeTask`）**：事务内先锁 `video_item` 行（含 `FRAMES` 等无 `ver` 节点一律加 `FOR UPDATE` 行锁）$\to$ 按节点类型更新资产事实（`MEDIA / ASR / SUMMARY` 按约定产物键做 S3 `HeadObject` 存在性探测并翻牌对应 `*_ver`，对象存在置 `task_id`、确定无对象置 `0`、未尝试/无法确认留 `NULL`，并回填 `cover_key / avatar_key`；`FRAMES` 回填 `TASK_DONE.result.duration_sec` 与兜底 `cover_key`；`VISUAL` 置 `visual_ver = task_id`（0 帧置 `0`）并从 `payload_json.space` 落戳 `visual_model`，事务提交后异步删 Qdrant 非当前代点；`INDEX` 置 `norm_version = CurrentNormVersion` 并失效该视频两轨 `SubtitleDoc` 缓存）$\to$ 置本行 `DONE`（行非 `RUNNING` 则幂等丢弃）$\to$ 检查每条出边子节点在本记录内的输入成员行（未入组的输入类型只读 `*_ver` 事实，恒有定论）：
        * **缺席 $\ne$ 失败**：某输入无成员或 `ver` 为 `0 / NULL` 属于“确定没有”，照常提拔执行（如 `INDEX` 两轨全空也照常执行并置 `DONE`）；若本记录内某输入成员为 `FAILED / CANCELLED`，则该子节点直接置 `FAILED`（失败即定论且本记录内传染）；
        * 若输入成员尚在 `WAITING / PENDING / RUNNING` 则继续等待（因冲突门禁，等待中的步骤所等的“还在做的输入”在可达状态下恒为本记录成员）；全部输入成员 `DONE` 即提拔 `WAITING → PENDING` 并在提交后投递下游阶段消息。
     5. **⑤ 失败与记录内传染（`RUNNING → FAILED`）**：Worker 自报 `TASK_DONE{error}`、`attempt` 超限、`MEDIA` 传输停滞扫描、或 `%DLQ%` 死信接管（含毒化消息 `PENDING → FAILED` 断循环边）均在 `video_item` 行锁事务内置本行 `FAILED` + `error_msg`，并沿出边递归将同记录内以它为输入的下游子节点一并传染置为 `FAILED`。
     6. **⑥ 记录级重试**：前置条件为**记录含 `FAILED` 成员、不含 `CANCELLED` 成员、且所有 `FAILED` 成员仍为各自槽位当前行**（未被新派发超越，否则 `409`）。重试在同派发同行续跑（`id` 不变，清 `error_msg`、`retry_count++`），按**先上游后下游**次序逐个按输入定论重落位（输入未定论 $\to$ `WAITING`、已有定论 $\to$ `PENDING` 重投）。
     7. **⑦ 记录级取消**：原子将整条记录全部非终态成员置为 `CANCELLED`；`RUNNING` 行的 Worker 在分片/段/批边界查状态见 `CANCELLED` 即协作式早退，`MEDIA` 会话调 `AbortMultipartUpload`，迟到 `TASK_DONE` 被 `closeTask` 丢弃，`*_ver` 保持 `NULL`（不写 `0`）。含 `CANCELLED` 成员的记录不可重试。
     8. **⑧ 历史记录 TTL 清理（`task.retention`）**：以 `group_id` 整条终态记录为粒度，按记录内**最后一行 `updated_at`** 起算（`DONE / CANCELLED` 用 `done_days`，`FAILED` 用 `failed_days`），由 Go 进程内定时器（启动时一次 + 每 24h 一次）整组删除。
4. **MySQL ↔ MQ 一致性与异常兜底**：
   * 恒定遵循**先提交 DB 事务、后投递 MQ 消息**：`PENDING` 行即权威 Outbox；入库或阶段衔接投递 MQ 消息返回失败时，必须按 **`WHERE id = ? AND status = 'PENDING'`** 条件更新为 `FAILED` + `error_msg`（发送失败属模糊结果，若消息实际已到且已被认领为 `RUNNING` 则跳过，防误杀在跑任务）。
   * **启动对账、死信与 `CurrentNormVersion` 升级重建**：① 启动时扫描全部 `status = 'PENDING'` 的工单（唯一豁免行级 `payload_json.driver == 'upload'` 的 `MEDIA` 行，因其由客户端 HTTP 上传驱动）重投 MQ 消息；② 启动时将 `status = 'RUNNING' AND updated_at < NOW() - INTERVAL 24 HOUR` 的残留行置为 `FAILED('stale_running')`；③ 订阅 `%DLQ%` 死信队列，按死信消息体 `task_id` 将仍非终态（`PENDING / RUNNING`）的工单置为 `FAILED('dead_letter')`；local mode 部署必须预建六个 `%DLQ%CG_GO_*` topic（`rocketmq-init` 完成），否则 `CG_GO_DLQ` 一次订阅缺任一路由就无法接入；④ **`CurrentNormVersion` 规则版本升级重建**：当 `CurrentNormVersion` 升级或当前版本 Bleve 目录新建为空时，对字幕输入已有定论且无非终态在途工单、而 `norm_version > 0 && norm_version != CurrentNormVersion`（目录新建时为 `norm_version > 0`）的条目追加单节点 `INDEX` 派发行（`PENDING`），从 `upseek-perm` 字幕对象重建双轨索引。

---

### 3.2 媒体获取与断点续传（`URL_FETCH` 与 `FILE_UPLOAD`）

两种入库方式创建完全同构的 `video_item` 与 `video_task` DAG，并共用同一套基于 **S3 Multipart Upload（`8MB` 分片）** 的断点续传机制：

1. **共用断点续传规则**：
   * 固定分片大小 `part_size = 8MB`（`8,388,608` 字节）；`CreateMultipartUpload` 取得 `upload_id` 记入 `MEDIA` 工单 `payload_json`；
   * 每次 `UploadPart` 成功仅刷新工单 `updated_at`（用于 1 小时传输停滞检测），**不在本地数据库维护已完成分片列表**；
   * 中断恢复时，一律调用 S3 服务端权威接口 `ListParts(upload_id)` 获取已落盘分片（若 `upload_id` 已被 `AbortIncompleteMultipartUpload(1d)` 回收失效，则整体按缺失重新 `CreateMultipartUpload`），仅补齐缺失分片，最后调用 `CompleteMultipartUpload` 合成完整对象写入 `upseek-perm` 的 `media/{id}/{audio,video}.m4s`。
2. **链接自动抓取（`URL_FETCH`）**：
   * 提交时以 `(creator_id, external_id, part_id)` 唯一键判重（已有条目一律不重复建行，失败阶段通过重试入口恢复）；同一事务创建 `video_item`（五个 `*_ver` 初始均为 `NULL`）及 5 行（或 6 行）`video_task`（`MEDIA` 为 `PENDING` 且 `payload_json.driver = 'fetch'`，其余为 `WAITING`），事务提交后投递 `FETCH_MEDIA` 消息。
3. **手动分片上传新建（`FILE_UPLOAD`）**（已有条目补传为 **TODO**，见本节末）：
   * **上传新建与 `external_id` 生成规则**：
     * 已知平台 URL 从 `Extractor.Analyze()` 提取真实 `external_id` 与 `part_id`（校验平台与所选创作者一致）；未知平台非空 `source_url` 取 `"url_" + sha256(source_url)[:16]`；无外链上传取 `"up_" + uuid_v4()`；无分 P 概念时 `part_id = external_id`。
     * 同一事务创建 `video_item`（`cc_ver = 0` 确认无平台字幕，其余 `*_ver` 为 `NULL`）与全套 `video_task`（`MEDIA` 为 `PENDING` 且 `driver = 'upload'`），返回 `video_item_id`。
   * **三步上传协议**：
     1. `POST /api/v1/videos/{id}/upload/init`：接收 `file_sha256` 与 `total_size`。① **同文件续传**（与当前 `MEDIA` 行负载一致且所属记录无 `CANCELLED` 成员）：`PENDING / RUNNING` 行直驱 `RUNNING`、`FAILED` 行 `FAILED → RUNNING`（状态机除记录重试外的第二条回退边），首次初始化调用 `CreateMultipartUpload` 登记 `upload_id` 入负载，已有 `upload_id` 则经 `ListParts` 返回剩余 `partNumber[]`；② **换文件/补传换源**：**TODO，本期不实现**——`init` 收到与当前 `MEDIA` 行负载不一致的 `file_sha256`（含对已有条目补传）时返回 `409`。需求保留（对拉流受阻或待换源的已有条目补传本地文件、复用条目 ID 重派 `{MEDIA, FRAMES, ASR, VISUAL, INDEX}`），但语义未定，开放问题见本节末。
     2. `PUT /api/v1/videos/{id}/upload/chunks/{idx}`：接收浏览器 `File.slice()` 切出的 $\le 8\text{MB}$ 分片，转调 S3 `UploadPart` 并刷新 `updated_at`。
     3. `POST /api/v1/videos/{id}/upload/complete`：前置要求当前 `MEDIA` 行已处于 `RUNNING`（`PENDING / FAILED / CANCELLED` 行须先经 `init` 分流）；核对总大小并流式计算整文件 SHA-256。**顺序且哈希状态完整的路径**在 `CompleteMultipartUpload` 前用运行态 SHA-256 预校验；**乱序/续传路径**因 S3 multipart 的部件在合成前不可读、无法重算整文件摘要，必须先 `CompleteMultipartUpload` 到 `upseek-tmp` 的 `items/{id}/upload.m4s` staging，流式 SHA-256 复核通过后再 `CopyObject` 到 `upseek-perm` 的 `media/{id}/video.m4s`（永久桶永不接收未校验对象）；校验失败删除 staging 并置 `MEDIA` `FAILED`。合成完成后内联执行 `closeTask` 翻牌 `media_ver`、置 `MEDIA` 为 `DONE`、提拔 `FRAMES` 与 `ASR` 为 `PENDING` 并投递对应消息（重复 `complete` 由 `closeTask` 行非 `RUNNING` 幂等丢弃；若该行已 `DONE` 但 `video_item.media_ver` 已被后续重做超越，则返回 `409 superseded`，不把旧行重新翻牌）。
   * **传输停滞出口**：`RUNNING` 状态的上传 `MEDIA` 工单若 `updated_at` 超过 `1h` 无活动，惰性置为 `FAILED('UPLOAD_ABORT')`，释放删除与重试门禁。
   * **TODO（换文件/补传换源）**：需求成立但设计未完成，以下六点必须在动工前定论，不得按 ① 的续传逻辑顺推：
     1. **新 `MEDIA` 行的状态推进**：`upload/complete` 要求该行已 `RUNNING`，而建行按 §3.1 落 `PENDING`，启动对账又豁免 `driver = 'upload'` 的行——当前没有任何环节把它推进 `RUNNING`。
     2. **旧 `audio.m4s` 的处置**：补传只产出 `video.m4s`，而 `ASR` 优先读取 `upseek-perm` 的 `media/{id}/audio.m4s`、仅在该对象不存在时才从 `video.m4s` 即时解复用落 `upseek-tmp`；半程拉取（audio 已合成、video 失败）会留下旧 `audio.m4s`，补传换源时须明确清理旧 `media/{id}/audio.m4s`，否则 `ASR` 会误读旧源音轨。
     3. **`cc_ver` 是否保留**：换成本地文件后 CC 仍属原平台时间轴；保留则字幕命中跳到另一个文件的秒数，不保留则等于宣告 CC 作废。
     4. **补传后的 `redo media`**：`ingest_mode = FILE_UPLOAD` 之后新 `MEDIA` 行走 `fetch` 还是 `upload` 未定——走 `fetch` 会去拉已知失效的源，走 `upload` 又没有客户端会话。
     5. **负载形状与校验基准**：`MEDIA` 负载现只有 `driver: fetch` 的 audio/video 双会话，上传驱动的 `upload_id` / `file_sha256` / `total_size` 落点未定义，`complete` 的校验没有基准。
     6. **旧记录与版本戳**：补传后旧 record 全终态，`DELETE /api/v1/tasks/{group_id}` 可整组物理删除，而删除条件不校验这些行是否正是 `video_item.*_ver` 指向的行，会留下悬空版本戳。
   * **TODO（后续迁移）：全链路 CRC64NVME（FULL_OBJECT）**：把整文件 SHA-256 校验换成 S3 的 CRC64NVME 全对象校验和——`CreateMultipartUpload` 声明 `x-amz-checksum-algorithm: CRC64NVME`，浏览器按 8 MiB 分片逐片计算并随 `UploadPart` 带 `x-amz-checksum-crc64nvme`，`CompleteMultipartUpload` 带整对象值；存储端逐片校验并合成为 `FULL_OBJECT` 值，**与分片边界无关**（同一文件换任何切法结果相同）。已实测（2026-11-11，SeaweedFS 4.48 + aws-cli 2.38.5）：正确整对象值通过并回显 `ChecksumType: FULL_OBJECT`，错误值 `BadDigest`；浏览器纯 JS 实现（`@aws-sdk/crc64-nvme` 的 `Crc64NvmeJs`）约 490 MB/s，`123456789` 的 check 值 `ae8b14860a799888` 正确，`hash-wasm` 的 `crc64` 是 XZ 变体不可用。前提：`blob/s3.go` 当前不发任何 checksum（手搓 `aws.Config`、`RequireChecksum=false`），需显式设置 `UploadPartInput.ChecksumCRC64NVME` 与 `CompleteMultipartUploadInput.ChecksumCRC64NVME`；`payload_json.file_sha256` 的字段语义（改名或并行加字段）与旧值不可比的问题须在迁移时一并定。取舍：CRC64 是校验和不是密码学哈希，只承诺传输/存储完整性；迁移后 `upload_hash.go` 的运行态与 `ObjectSHA256` 兜底可删。

---

### 3.3 流水线 6 阶段执行规范与重试 / 重做 / 下架规则

| 阶段节点 (`task_type`) | MQ Tag / 消费组 | 核心执行逻辑与产物落点 | 收尾翻牌与下游提拔 |
| :--- | :--- | :--- | :--- |
| **`MEDIA`** | `FETCH_MEDIA`<br>(`CG_GO_MEDIA`)<br>或 HTTP `upload/*` | 拉取源站封面（入 `upseek-perm` `covers/{id}.webp`）、创作者头像（仅当 `creator.avatar_key` 为空时拉取转存 `avatars/{cid}.webp`）、原生 CC 字幕（若有则写 `content/{id}/cc.{task_id}.json`；CC 接口调用超时/错误码与媒体流失败同权置 `MEDIA` `FAILED`，重试或 `redo media` 时探测音视频对象已存在则跳过流下载、仅补拉 CC）及音视频分离流（`8MB Range` Multipart 写 `media/{id}/{audio,video}.m4s`） | 翻 `media_ver = task_id`；CC 拉到置 `cc_ver = task_id`、有凭据且平台明确为空置 `0`、未配凭据/无接口/疑似失效在首次判定留 `NULL`，已有 READY 的 `cc_ver` 重跑时保留旧值（管线终态后 `NULL` 与 `0` 前端均显示“无 CC”）；回填 `cover_key/avatar_key`；提拔 **`FRAMES`**、**`ASR`** |
| **`FRAMES`** | `EXTRACT_FRAMES`<br>(`CG_GO_MEDIA`) | Cgo `libavcodec` 全量解码 `video.m4s`，$Y$ 平面 `64×64` 灰度 `MAD <= 3.0`（`MAX_GAP = 10s`）折叠静帧，存活关键帧与 `manifest.json` 写 `upseek-tmp` `items/{id}/frames/t{task_id}/`；`cover_key` 为空时取首张非黑屏帧生成封面（不处理音轨） | 回填上传条目的 `duration_sec` 与兜底 `cover_key`；提拔 **`VISUAL`** |
| **`ASR`** | `TRANSCRIBE_AUDIO`<br>(`CG_GO_ASR`) | 取 `creator.name + video_item.tags_json` 短热词；优先读取 `upseek-perm` 的 `media/{id}/audio.m4s`（分离流抓取产物），上传条目无永久纯音轨时由 `ASR` 独占从 `video.m4s` Stream Copy 解复用音轨落 `upseek-tmp` `items/{id}/audio/t{task_id}/audio.m4s`（`3d` TTL，重试复用、过期或 `redo asr` 重新从 `video.m4s` 派生）；$\le 600\text{s}$ 单次调 Python ASR，`> 600\text{s}$ 按 §4.2 定长重叠切分、逐段转写并交接合并；非空终稿写 `upseek-perm` `content/{id}/asr.{task_id}.json`，无音轨/无语音不落盘 | 非空置 `asr_ver = task_id`，空轨置 `asr_ver = 0`（删旧对象）；提拔 **`INDEX`** |
| **`INDEX`** | `BUILD_INDEX`<br>(`CG_GO_INDEX`) | 按当前 `cc_ver` 与 `asr_ver` 读取 S3 字幕对象，字符归一化后在同一个 `bleve.Batch` 中写入非空轨文档（`"{id}:cc"` / `"{id}:asr"`）、删除空轨旧文档 | 置 `norm_version = CurrentNormVersion`，失效该视频 `SubtitleDoc` 缓存；若自动总结开启且 `VISUAL` 已 `DONE`，提拔 **`SUMMARY`** |
| **`VISUAL`** | `EMBED_VISUAL`<br>(`CG_GO_VISUAL`) | 快照 `ai.visual.config` 激活条目入 `payload_json`；按 `batch_size` 调 `EmbeddingProvider` 编码存活帧（每批向量存 `upseek-tmp` `items/{id}/vec/t{task_id}/{batch}.bin`）；全批完成后在内存做 $\tau=0.96$ Medoid-Ball 聚簇与区间合并，执行 Qdrant 四步换代写入 `visual_frames_{space}` | 置 `visual_ver = task_id` 与 `visual_model = space`，后台删除 Qdrant 中 `visual_ver != 当前` 的旧代点；若自动总结开启且 `INDEX` 已 `DONE`，提拔 **`SUMMARY`** |
| **`SUMMARY`** | `GENERATE_SUMMARY`<br>(`CG_GO_SUMMARY`) | 读取 `asr_ver` / `cc_ver` 字幕对象与视频标题/简介，调用 `ai.llm.config` 激活模型生成 `{"overall_summary", "chapters", "src_asr_ver", "src_cc_ver"}` 写入 `upseek-perm` `content/{id}/summary.{task_id}.json`（`speaker_map` 为 TODO） | 置 `summary_ver = task_id` |

**重跑语义分层、任务运维与视频下架规则**：
1. **重跑语义分层与静态作用域推导（`POST /api/v1/videos/{id}/redo`）**：
   * **双平面分离**：**条目/产物面**是对 `video_item` 的某份产物“再做一份”（是不是重跑只看 `ver` 事实，与任务表内容无关，翻牌前旧版持续可读）；**任务记录面**是执行与运维（重试/取消/清除作用于既有行，不改变产物语义）。
   * **作用域向上补齐到永久产物边界**：重跑作用域 `set = {入口} ∪ 派生闭包(入口)`，并向上将输入落在 `upseek-tmp`（`3d` 生命周期，必须在同一条 DAG 内现产现用）的上游一并纳入。因此各产物入口的作用域静态固定、无需运行时探测：`media` $\to$ `{MEDIA, FRAMES, ASR, VISUAL, INDEX}`（含重拉 CC），`visual` $\to$ `{FRAMES, VISUAL}`，`asr` $\to$ `{ASR, INDEX}`，`index` $\to$ `{INDEX}`，`summary` $\to$ `{SUMMARY}`（`SUMMARY` 不在任何其他入口的重跑闭包内）。执行时在 `video_item` 行锁事务内校验 `set` 槽位无非终态行（否则 `409`），追加新派发行组。
2. **记录重试 / 取消 / 清除（`/api/v1/tasks/{group_id}/*`）**：
   * **重试（`retry`）**：按 §3.1.3⑥ 校验门禁后，将同组 `FAILED` 成员按先上游后下游次序重落位（`PENDING` 或 `WAITING`），复用原 `task_id` 经 `ListParts` 或 `ListObjectsV2(t{task_id}/)` 从断点续跑（若 `upseek-tmp` 产物已过期，由 `HeadObject` 探测缺失后从 `upseek-perm` 永久媒体重新生成；若 `MEDIA` 已 `DONE` 而永久媒体对象本身丢失，不归记录重试管，一律走 `MEDIA` 入口新派发 `{MEDIA, FRAMES, ASR, VISUAL, INDEX}`）。
   * **取消（`cancel`）与清除（`DELETE`）**：取消按 §3.1.3⑦ 将非终态成员原子置 `CANCELLED`（全终态记录返回 `409`）；清除仅允许对全终态记录整组物理删除（含非终态成员返回 `409`）。
3. **同步幂等下架删除（`DELETE /api/v1/videos/{id}`）**：若条目存在任何非终态工单，拒绝并返回 `409`；否则在 HTTP 请求内同步依次执行：**① 删 Bleve 文档（`"{id}:asr"` / `"{id}:cc"`）并失效该视频两轨 `SubtitleDoc` 缓存 $\to$ ② 删 Qdrant 所有注册空间 Collection 中 `video_item_id == id` 的点 $\to$ ③ 删 S3 `upseek-perm`（`covers/{id}.webp`、`media/{id}/`、`content/{id}/`）与 `upseek-tmp`（`items/{id}/`）下全部对象及未完成 Multipart $\to$ ④ 在同一 MySQL 事务中物理删除 `video_task` 与 `video_item` 行**。

---

## 4. 视觉、听觉与 AI 导读核心算法

### 4.1 视觉流：两级压缩与 Qdrant 四步换代

#### 1. 第一级：全量解码 + `64×64` 灰度 `MAD <= 3.0` 静帧折叠（Go Cgo `libavcodec`）
* **全量顺序解码（`STEP = 1`）**：逐帧解码 `video.m4s`（不跳帧，确保不漏检闪现画面），帧时刻取解码帧的 `best_effort_timestamp × av_q2d(stream.time_base)` 并按容器 `start_time` 归一化到 0 起点。
* **原位 $Y$ 平面灰度 `MAD` 判定**：
  * 像素层无法判断语义等价（如终端新增一行命令仅改变全屏 1%~2% 像素，宽松哈希会把不同文字页面误折丢失）。因此第一级**只折叠像素级近乎全同的静止帧**，跨镜头同场景合并全部交由第二级向量聚簇完成。
  * 在 `av_frame_unref` 前，通过 `unsafe.Slice` 零拷贝读取 `YUV420P` 的 $Y$ 亮度平面，下采样至 `64×64` 灰度图（`4 KiB`），计算与当前存活锚点帧的平均绝对像素差 `MAD`：
    $$\text{MAD} = \frac{1}{4096} \sum_{p=1}^{4096} |Y_{\text{curr}}(p) - Y_{\text{anchor}}(p)|$$
  * **折叠判据**：当且仅当 **`MAD <= 3.0` 且距上一存活锚点帧的时间间隔 `<= MAX_GAP (10.0s)`** 时，判定为静帧折叠，直接将上一存活帧的结束时间 `end_sec` 顺延至当前帧时刻并释放 `AVFrame`（0 次 RGB 转换、0 次堆分配）；否则将当前帧立为新存活锚点帧，初始时间跨度设为 $[t_i, \min(t_{i+1}, t_i + \Delta_{\max}))$（$\Delta_{\max} = 5\text{s}$），按长边上限 `640` 等比缩放（只缩不放）编码写入 `upseek-tmp` 并登记至 `manifest.json`。

#### 2. 第二级：`WeMM-Embedding-2B` 批量编码 + 全视频 Medoid-Ball 代表帧聚簇
* **批量向量编码**：Go 按激活模型条目 `driver`（`local_python | openai_compat | bailian`）与 `batch_size`（本地 GPU 默认 `32`，百炼 API 硬上限 `10`；百炼 `bailian` 驱动在入库批量编码候选帧时传 `"enable_fusion": false`，在查询端图文联合编码时传 `"enable_fusion": true`）调用 `EmbeddingProvider`，使用候选帧指令 `"Describe the visual content of this video frame."` 将存活帧编码为 **2048 维** L2 归一化向量 $\{v_0, \dots, v_{n-1}\}$（$\|v_i\|_2 = 1$）。每算完一批将向量写入 `upseek-tmp` 的 `items/{id}/vec/t{task_id}/{batch}.bin`（重试时经 `ListObjectsV2` 跳过已完成批次）。
* **全视频范围 Medoid-Ball 聚簇（$\tau = 0.96$）**：
  * 对单视频全部 $n$ 张存活帧向量计算余弦相似度矩阵 $S = V V^\top$，在全视频范围（不限相邻帧）按簇间中心余弦相似度从高到低贪婪合并，硬性约束合并后的簇 $C_k$ 满足 **Medoid-Ball 不变式**：
    $$m_k = \arg\max_{i \in C_k} \sum_{j \in C_k} (v_i \cdot v_j), \qquad \forall j \in C_k,\ \cos(v_j, v_{m_k}) \ge \tau \quad (\tau = 0.96)$$
  * **TODO**：当超长或高动态视频导致存活帧数 $n$ 过大（如 $n > 2000$）时，自动切换为增量在线阈值聚簇方案待定。
  * **代表帧与多时间区间合并**：每个簇 $C_k$ 直接取真实中心帧向量 $\mu_k = v_{m_k}$（天然单位长度、100% 保留单帧局部图表/文字细节，摒弃会稀释局部特征的算术均值质心）与代表时刻 $\text{rep\_sec}_k = t_{m_k}$；将该簇内所有成员帧的时间跨度按相邻间隔 $\le 1\text{s}$ 合并为不连续时间区间数组：
    $$\text{intervals}_k = \big[[t_{\text{start}, 1}, t_{\text{end}, 1}], [t_{\text{start}, 2}, t_{\text{end}, 2}], \dots\big]$$
* **Qdrant 四步原子感换代**：
  1. **清本代残留**：按 `Filter(video_item_id == id ∧ visual_ver == task_id)` 删除本代可能存在的重试残留点；
  2. **追加新点**：以随机 UUID 批量 `Upsert` 新代表帧点（Payload 携带 `visual_ver = task_id`），不触碰线上旧代点；
  3. **MySQL 翻牌**：投 `TASK_DONE`，由编排消费者在事务内更新 `video_item.visual_ver = task_id` 与 `visual_model = space`；
  4. **清理非当前代**：异步删除除本轮 `task_id` 与仍在 `WAITING / PENDING / RUNNING` 的 VISUAL 代之外的所有代向量点。保留在途代是必要的：并发重做可能已写入更高代，按字面 `visual_ver != task_id` 删除会误删新代；失败/取消代仍会被清理，不改变“只有当前代可见”的检索语义。

---

### 4.2 听觉流：双轨字幕独立存储、长音频分段合并与锚点缓存

1. **CC 与自建 ASR 双轨独立存储（不因有 CC 而跳过 ASR）**：
   * 平台原生 CC 字幕无说话人标签且可能为歌词/注释轨；自建 ASR（`MOSS-Transcribe-Diarize 0.9B`）支持注入热词（取 `creator.name` + `video_item.tags_json` 中长度 $\le 15$ 的短标签，严禁塞入长简介）并产出说话人编号 `[S01]` 与毫秒级时间戳。
   * 两轨分别以不可变对象 `content/{id}/cc.{cc_ver}.json` 和 `content/{id}/asr.{asr_ver}.json` 存入 `upseek-perm`；无内容时置对应 `ver = 0`，空轨不落盘。
2. **长音频（`> 600s`）定长重叠切分与接缝合并**：
   * **服务契约上限**：Python `/v1/asr/transcriptions` 接口单次音频时长上限为 **600 秒（10 分钟）**，超出返回 HTTP `413`。
   * **定长切分与逐段转写**：
     * 音频 `≤ 600s` 直接单次转写；
     * 音频 `> 600s` 时，按固定片长 `segment_ms = 540000`（9 分钟，对齐 Whisper 30s 编码窗整数倍）+ 重叠 `overlap_ms = 10000`（10 秒）静态切分（第 $k$ 片范围为 $[k \cdot 530\text{s},\ \min(k \cdot 530\text{s} + 540\text{s}, \text{duration})]$），分段音频写入 `upseek-tmp` `items/{id}/asr/t{task_id}/seg_{idx}.m4s`；
     * 逐段调 `/v1/asr/transcriptions`（同一 `video_item` 仅单消费者串行推进），将返回的 `start_ms / end_ms` 加上该片起点偏移，片内说话人标签保留模型原生 `[Sxx]` 并**按片加序号前缀（如 `S01@0`、`S03@2`，仅承诺片内一致性；跨片全局声纹聚类重打标与 `speaker_map` 为 TODO）**，落盘 `items/{id}/asr/t{task_id}/{idx}.json`（重试时经 `ListObjectsV2` 枚举已完成 `*.json` 段跳过）。
   * **重叠区 `[S, E]` 交接合并**：
     * 左片 $L$ 保留 `< S` 的全部段，右片 $R$ 保留 `> E` 的全部段；
     * 在 10 秒重叠窗 $[S, E]$ 内（围绕中点 $M = \frac{S+E}{2}$），取左片句末 `L[i].end_ms` 与右片句首 `R[j].start_ms` 时间最接近的句界直接交接（`L[:i+1] + R[j:]`）；若交接处上下两句存在跨切点的重复文字（或单句跨满重叠区），用最长公共子串（LCS）对齐去重。实现取保守锚定：只有匹配覆盖左片末尾或右片开头时才裁剪，避免把片内合法的重复口头语误删。
3. **单 Bleve 索引双轨建档与 `SubtitleDoc` 锚点缓存**：
   * 单条字幕轨按时间顺序拼接并归一化为一条码点序列 `norm_seq`，作为一个独立的 Bleve 文档写入 `./data/bleve/subtitles_v{CurrentNormVersion}.bleve`，Document ID 为 `"{video_item_id}:asr"` 或 `"{video_item_id}:cc"`，以 `track` 字段区分来源。
   * Bleve 仅存储 `g1 / g2 / g3` 位置倒排（全部字段 `Store: false`）；Go 以 S3 字幕对象为唯一事实源，按需加载并缓存在 `redis-cache`（Key：`upseek:subdoc:{video_item_id}:{track}`；进程内 `otter` L1 缓存为 **TODO**）的 `SubtitleDoc{NormSeq, CaseMask, Anchors, RawSegments}`（单分 P 约 `15KB`）。其中 `Anchors` **仅对归一化后非空（`seq_end > seq_start`，即过滤纯标点或纯空白行）的语段生成时间锚点** `{seq_start, seq_end, seg_idx, start_ms, end_ms, spk}`，保证在 `[0, len(norm_seq))` 上严格单调递增且互不重叠；检索命中码点位置后对 `Anchors` 做一次二分查找即还原毫秒时间戳、说话人与原文 Snippet。

---

### 4.3 按需 AI 结构化导读（`GENERATE_SUMMARY`）

1. **输入组装**：Go 按 `asr_ver` 与 `cc_ver` 从 `upseek-perm` 读取可用的双轨字幕（两轨皆空则拒绝触发），连同 `creator.name`、`title`、`part_title`、`description`（以及当 `ai.llm.config` 激活模型支持视觉输入时附带 `cover_key` 封面图）一并送入 LLM。
2. **结构化输出**：通过 `openai-go/v3` 的 `ResponseFormatJSONSchema` 一次性生成单一 JSON 对象写入 `content/{id}/summary.{task_id}.json`：
   ```json
   {
     "overall_summary": "全片核心内容摘要...",
     "chapters": [
       {"start_sec": 0, "end_sec": 145, "title": "章节标题", "summary": "本节要点..."}
     ],
     "src_asr_ver": 18,
     "src_cc_ver": 15
   }
   ```
3. **TODO**：多说话人角色实名映射（`speaker_map`）与跨片说话人身份对齐暂不实现，前端直接展示字幕对象中的原始说话人标签（如 `[ASR · S01]` 或 `[ASR · S01@0]`）。

---

## 5. 多模态检索与打分机制

### 5.1 字幕检索：字符 n-gram 位置索引与连续子串统一打分

#### 1. 序列拼接、查询切分与字符归一化
1. **字幕段拼接**：单条字幕轨的各时间段按时间顺序拼接，段与段之间插入一个空白，再统一执行下面的字符归一化（中文语段之间的空白会被删除，英文单词之间保留一个空格）；说话人标签等元数据不进入 `norm_seq` 匹配序列。
2. **查询按空白切分 Word**：用户输入的查询串先按空白字符切分为独立的词项列表 $Q = [w_1, w_2, \dots, w_K]$（如 `"第3大世界未解之谜 科学家"` 切为 `["第3大世界未解之谜", "科学家"]`），每个 $w_k$ 内部执行与索引端完全一致的字符归一化。
3. **字符归一化规则**：
   * 执行 Unicode NFKC 标准化（统一全角/半角）、英文大小写折叠、弯引号转直引号；
   * 逐字繁转简：内嵌 OpenCC `TSCharacters.txt` 单字映射表取首候选（上下文无关，不启用词组表、不做单字等价类坍缩）；
   * 排版标点与空白：中文标点及紧邻汉字的英文停顿标点（`, . ; : ! ?`、引号、括号）视为空白；索引侧相邻语段间空白在两侧均非汉字/假名时压缩为单个空格，否则删除；Query 侧已在切词步按空白切开，$w_k$ 内部空白删除；其余符号（如 `C++`、`C#`、`Node.js`、`3.14`）原样保留。

#### 2. 索引结构（Bleve v2 `RuneNGramTokenizer`）
* 包含 `g1`、`g2`、`g3` 三个文本倒排字段，分别存储归一化序列 `norm_seq` 中每个码点位置起始的 1/2/3-gram。
* 自定义 20 行 `RuneNGramTokenizer{N: n}`（实现 `analysis.Tokenizer` 接口），将归一化文本转为 `[]rune`，对每个下标 $i \in [0, L-n]$ 输出 `Position = i + 1` 的 Token，并开启 `IncludeTermVectors = true`（不使用 Bleve 内置 `NgramFilter`，因其会将所有子 n-gram 的 `Position` 固定赋为 `1`）。

#### 3. 召回、片段提取与统一打分公式（`hit.score` $\in (0, 1]$）
设查询切分并归一化后为 $Q = [w_1, w_2, \dots, w_K]$：

1. **粗召回候选字幕轨文档**：对查询串做长度截断（如上限 64 个码点，防布尔析取子句过多），提取各 $w_k$ 的 `2/3-gram`（当 $|w_k| = 1$ 时取 `1-gram`），附加过滤条件在 Bleve 上做布尔 `OR` 查询，取前 $C$ 个候选字幕轨文档（若指定了单视频过滤 `video_item_id`，直接按 `DocIDQuery("{id}:asr", "{id}:cc")` 定位）。
2. **提取极大连续公共子串**：在每个候选字幕轨的 `norm_seq` 中，找出各 $w_k$ 与原文的所有极大连续公共子串 $f$（无法再向左右两侧延长的连续匹配块）：
   * 当 $|w_k| \ge 2$ 时，**仅保留长度 $|f| \ge 2$ 的连续片段**（过滤孤立单字巧合噪声）；
   * 当 $|w_k| = 1$ 时，保留 $|f| = 1$ 的单字匹配。
3. **计算片段权重 $w(f)$**：片段权重定义为片段长度乘以其内部最稀有 n-gram 的逆文档频率：
   $$w(f) = |f| \cdot \text{IDF}(f), \qquad \text{IDF}(f) = \max_{g \subseteq f,\ 1 \le |g| \le 3} \text{IDF}(g), \qquad \text{IDF}(g) = \ln\left(1 + \frac{N}{\text{df}(g) + 1}\right)$$
   其中 $N$ 为索引内非空字幕轨文档总数，$\text{df}(g)$ 由 Bleve `TermFieldReader.Count()` 直接 $O(1)$ 读取。因 $f$ 的子块 $f_1, f_2 \subset f$ 恒满足 $|f_1| + |f_2| \le |f|$ 且 $\text{IDF}(f_r) \le \text{IDF}(f)$，拆块权重和数学上永不反超整词权重 $w(w_k)$。
4. **聚合成“一处命中”**：原文中相邻字符间距 $\le D_{\max}$（默认 $20$ 个字符）的匹配片段归入同一处命中窗口；同一窗口内每个 Query 字符位置最多计一次（选取在 Query 上互不重叠、得分最大的一组片段 $\{f_1, \dots, f_m\}$）。
5. **计算单处命中得分 `hit.score`**：
   取窗口内权重最大的片段为主片段 $f^*$，其余片段 $f_i$ 按其与 $f^*$ 在原文中的字符间距 $d_i \ge 0$ 衰减累加，并除以全部查询词项的满分总权重归一化：
   $$\text{hit.score} = \frac{w(f^*) + \sum_{i \ne *} w(f_i) \cdot \frac{\alpha_i}{1 + d_i / D_0}}{\sum_{k=1}^{K} w(w_k)} \in (0, 1]$$
   * 若 $f_i$ 属于某个词项 $w_k$ 内部拆出的子块，乘词内断裂折减系数 $\alpha_i = 0.8$；
   * 若 $f_i$ 来自不同空格分隔词项之间的共现，则 $\alpha_i = 1.0$；
   * 整词连续无间隔命中时得满分 $1.0$；低于阈值 $s_{\min}$ 的弱命中直接丢弃（粗召回候选文档数 $C$、合并间距 $D_{\max}$、衰减尺度 $D_0$、断裂系数 $\alpha$ 与最低分阈值 $s_{\min}$ 为待本机基准实测参数）。
6. **还原时间戳、Snippet 与 Top-$M$ 截取**：对每个保留命中的起止码点 `[pos_start, pos_end)` 在 `SubtitleDoc.Anchors` 上二分查找，取起点所在字幕段的 `start_ms` 至终点所在字幕段的 `end_ms` 转为秒数 `[start_sec, end_sec]`，截取前后 $\le 80$ 字原文作为 `snippet`；按 `score` 降序返回归组前最多 Top-$M$ 个字幕命中（$M$ 读 `sys_config` 键 `search.subtitle.m`，默认 `2000`）。

---

### 5.2 画面检索：三种输入形态、双侧指令与向量检索

用户在「搜画面」入口无需选择策略，系统根据输入形态自动路由，统一编码为**单个 2048 维查询向量**在 Qdrant `visual_frames_{active_model}` 中检索：

| 输入形态 | 底层策略 | 编码指令（Prompt）与输入构造 |
| :--- | :--- | :--- |
| **仅图片 / 裁剪子图** | 图搜帧 | `{"image": <图>, "text": "Find the video frame that contains this cropped region."}` |
| **仅文本** | 文搜帧 | `{"text": "Find the video frame that matches this description: {text}"}` |
| **图片 + 文本** | 图文融合搜帧 | `{"image": <图>, "text": "Find the video frame that contains this cropped region and matches this description: {text}"}` |
| *(入库候选帧)* | 文档侧编码 | `{"image": <帧>, "text": "Describe the visual content of this video frame."}` |

**执行流程**：
1. **查询向量缓存与编码**：
   * 服务端按原始输入计算摘要 `digest`（纯文本取 `SHA-256(trim(text))`；纯图片先解码 base64 取原始图片字节的 `SHA-256(img_bytes)`；图文取 `SHA-256(img_bytes ‖ trim(text))`，服务端重算覆盖），查询 `redis-cache` 的 `upseek:emb:q:{modelSpaceId}:{digest}`（配合 `singleflight` 合并并发相同查询；编码指令或图像预处理变更时部署流程须清空 `upseek:emb:q:*`；进程内 `otter` L1 缓存为 **TODO**）；
   * 未命中缓存时，若含图片则解码并按长边上限 `640` 等比缩放，调用 `ai.visual.config` 的 `active_model` 条目编码为 2048 维向量并写入缓存（TTL `24h`）。
2. **Qdrant 检索**：
   * 携带过滤条件（`video_item_id`、`creator_id`、`platform`、`pub_ts`）调用 Qdrant `/points/query`，取 `limit = K`（`search.visual.k`，默认 `4000`）。
   * 当 `search.visual.min_score > 0` 时，同一请求携带 `score_threshold` 下推到 Qdrant，避免低分点及其 payload 回传；`0` 表示关闭阈值，省略该字段（不能把 0 当作 Qdrant 阈值，否则会过滤负余弦分）。
3. **代次过滤、帧级阈值与区间展开**：
   * 按命中点去重后的 `video_item_id` 批量查 MySQL `video_item`，**仅保留 `payload.visual_ver == video_item.visual_ver` 的点**（确保重跑换代窗口内未翻牌的新代向量或残留旧代向量不可见）；
   * 按 `hit.score >= search.visual.min_score`（默认 `0.55`）过滤弱帧，再按视频归组；没有任何保留帧的视频不返回，`video.score` 取保留帧的最大值（Qdrant 已下推阈值，Go 侧保留复核以兼容不支持该参数的向量后端）；
   * 每个命中点输出 `{rep_sec, intervals, score}`，其中 `rep_sec` 所在区间作为主展示时间窗，`intervals` 其余项由前端折叠展示为“另有 N 处”。
   * **TODO**：单视频命中截断（`Per-Video Cap`）取值待定，一期不截断（保留全部命中片段）。

---

### 5.3 结果归组、视频级排序、分页与缓存

「搜台词」与「搜画面」共用完全同构的归组、排序与分页机制：

1. **按视频归组与排序**：
   * 将所有有效命中按 `video_item_id` 归组；
   * **组内排序**：同一视频内的 `hits` 按 `hit.score` 降序排列；
   * **视频得分与视频间排序**：每个视频的得分定义为其组内最高单处命中分：
     $$\text{video.score} = \max_{h \in \text{hits}} \big(\text{hit.score}(h)\big)$$
     不同视频之间按 `video.score` 降序排列，最多保留前 `1,000` 条视频。
2. **结果缓存与分页（以视频为单位）**：
   * 完整归组列表（最多 1,000 条视频）序列化为 JSON 写入 `redis-cache`（TTL `5m`，其中 `filters_digest = SHA-256(canonical_json(filters))`；缓存不做主动失效校验，翻牌/重跑/删除后最长 5 分钟自然过期，视觉键含 `modelSpaceId` 切模型不串空间）：
     * 视觉键：`upseek:search:visual:{modelSpaceId}:{digest}:{filters_digest}:{min_score}`（阈值参与键，调整 `search.visual.min_score` 后自然失效）
       结构：`[{video_item_id, score, hits: [{rep_sec, intervals, score}]}]`
     * 字幕键：`upseek:search:subtitle:{digest}:{filters_digest}`
       结构：`[{video_item_id, score, hits: [{track, start_sec, end_sec, score, snippet}]}]`
   * **分页读取**：每页固定 $S_v = 20$ 条视频，页数上限 $P = 50$（$n > 50$ 或越界返回空列表）；翻页直接切片读取 Redis 结果缓存中的第 $[(n-1)S_v, nS_v)$ 条视频，再按这 20 个 `video_item_id` 批量查 MySQL 补齐视频标题、封面、创作者与跳转链接元数据。

### 5.4 关键词召回：每视频一篇 meta 文档

列表页的 `q` 既不扫描 `video_item`，也不再按标签查表：它复用 §5.1 的字符 n-gram 映射，按视频写一篇只用于召回的文档。

* **文档与字段**：DocID 为 `{video_item_id}:meta`，`track = meta`（keyword，不建 term vector）；`g1 / g2 / g3` 与字幕文档同构，值是**多值数组**——标题、分 P、每个标签各占一个值，逐个归一化后写入。值之间不产生跨值 n-gram，短语因此拼不出“标题结尾 + 标签开头”的假命中。
* **召回**：查询按 §5.1 切词与归一化后，单字取 `g1` 整词、双字取 `g2`、三字及以上取 `g3` 的 3-gram 短语，与 `track = meta` 取合取；只返回 `video_item_id`（上限 `20000` 条），再由 MySQL 补齐列表字段。标签不设独立筛选项，`q` 对标题 / 分 P / 标签是同一条路径。
* **与字幕检索隔离**：字幕侧（§5.1 第 3 步）的布尔查询同样带 `track ∈ {cc, asr}` 合取，meta 文档不会被当成一条字幕命中参与片段摘取与打分。
* **写入与失效**：与条目创建同事务、先写文档后提交（未提交的孤儿文档没有对应 MySQL 行，无害；提交了却没有文档才不可检索）；删除条目时按同一 DocID 删除；启动时 `SyncMeta` 对全表重建。

---

## 6. 存储模型与接口契约规范（DDL & API Contracts）

### 6.1 MySQL 8.4 完整建表 DDL（5 张表）

统一使用 `InnoDB` 与 `utf8mb4`（外部标识列使用 `utf8mb4_0900_bin` 区分大小写），不声明外键约束，引用完整性由应用层保证。5 张表：`sys_user`、`creator`、`video_item`、`video_task`、`sys_config`（标签不建字典表，随条目存于 `video_item.tags_json`，检索走 §5.4 的 meta 文档）：

```sql
-- 1. 系统用户表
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
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- 2. 创作者账号表
CREATE TABLE creator (
    id           BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '内部主键',
    platform     VARCHAR(32)     NOT NULL DEFAULT 'other' COMMENT '开放平台标识: bilibili / youtube / douyin / other',
    platform_uid VARCHAR(128) COLLATE utf8mb4_0900_bin NOT NULL COMMENT '平台侧账号标识(区分大小写)',
    name         VARCHAR(128)    NOT NULL COMMENT '创作者昵称',
    avatar_key   VARCHAR(255)    NOT NULL DEFAULT '' COMMENT 'upseek-perm 头像对象 key',
    space_url    VARCHAR(512)    NOT NULL DEFAULT '' COMMENT '主页链接',
    created_at   DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at   DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    UNIQUE KEY uk_platform_uid (platform, platform_uid),
    KEY idx_name (name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- 3. 视频与分 P 归档主表（纯资产事实表）
CREATE TABLE video_item (
    id                  BIGINT UNSIGNED NOT NULL AUTO_INCREMENT COMMENT '分P唯一主键(video_item_id)',
    creator_id          BIGINT UNSIGNED NOT NULL COMMENT '关联 creator.id',
    external_id         VARCHAR(128) COLLATE utf8mb4_0900_bin NOT NULL COMMENT '外部视频标识: BV号 / YouTube ID / 上传生成标识',
    part_id             VARCHAR(64)  COLLATE utf8mb4_0900_bin NOT NULL COMMENT '分P标识: B站取 cid，无分P平台取 external_id',
    page_no             INT UNSIGNED    NOT NULL DEFAULT 1 COMMENT '分P序号(从1开始)',
    ingest_mode         VARCHAR(16)     NOT NULL DEFAULT 'URL_FETCH' COMMENT '媒体来源: URL_FETCH | FILE_UPLOAD',
    created_by          BIGINT UNSIGNED NOT NULL DEFAULT 0 COMMENT '创建用户 ID',
    title               VARCHAR(256)    NOT NULL COMMENT '视频主标题',
    part_title          VARCHAR(256)    NOT NULL DEFAULT '' COMMENT '当前分P子标题',
    description         TEXT            NULL     COMMENT '视频简介原文',
    tags_json           JSON            NULL     COMMENT '视频标签数组，如 ["Redis","分布式锁"]',
    duration_sec        INT UNSIGNED    NOT NULL DEFAULT 0 COMMENT '分P时长(秒)',
    pub_time            DATETIME        NULL     COMMENT '视频发布时间',
    cover_key           VARCHAR(255)    NOT NULL DEFAULT '' COMMENT 'upseek-perm 封面对象 key',
    source_url          VARCHAR(512)    NOT NULL DEFAULT '' COMMENT '外部原视频跳转 URL',
    -- 资产版本戳三值事实: NULL=未判定, 0=终态NONE(确认无), >0=就绪且值等于产出该资产的 video_task.id
    media_ver           BIGINT UNSIGNED NULL     COMMENT '媒体流版本戳 -> media/{id}/{audio,video}.m4s',
    cc_ver              BIGINT UNSIGNED NULL     COMMENT 'CC字幕版本戳 -> content/{id}/cc.{ver}.json',
    asr_ver             BIGINT UNSIGNED NULL     COMMENT 'ASR字幕版本戳 -> content/{id}/asr.{ver}.json',
    visual_ver          BIGINT UNSIGNED NULL     COMMENT '视觉向量代次戳(与 Qdrant payload.visual_ver 对齐)',
    summary_ver         BIGINT UNSIGNED NULL     COMMENT 'AI导读版本戳 -> content/{id}/summary.{ver}.json',
    norm_version        INT UNSIGNED    NOT NULL DEFAULT 0 COMMENT '已建字幕索引的归一化规则版本号',
    visual_model        VARCHAR(64)     NOT NULL DEFAULT '' COMMENT '已建视觉向量的模型空间标识',
    created_at          DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at          DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    UNIQUE KEY uk_creator_ext_part (creator_id, external_id, part_id),
    KEY idx_creator_pub (creator_id, pub_time DESC),
    KEY idx_created_by (created_by)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- 4. 任务派发记录表（行=一次节点派发，id 即产物版本戳）
CREATE TABLE video_task (
    id            BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT COMMENT '派发记录主键(即 *_ver 版本戳)',
    video_item_id BIGINT UNSIGNED  NOT NULL COMMENT '关联 video_item.id',
    task_type     VARCHAR(16)      NOT NULL COMMENT 'MEDIA | FRAMES | ASR | INDEX | VISUAL | SUMMARY',
    group_id      BIGINT UNSIGNED  NOT NULL COMMENT '同批派发组标识(=组内首行 id)',
    status        VARCHAR(16)      NOT NULL COMMENT 'WAITING | PENDING | RUNNING | FAILED | DONE | CANCELLED',
    retry_count   TINYINT UNSIGNED NOT NULL DEFAULT 0 COMMENT '本行重试次数',
    error_msg     VARCHAR(1024)    NULL     COMMENT '最近失败原因',
    payload_json  JSON             NULL     COMMENT '阶段断点句柄与执行参数快照',
    created_at    DATETIME(3)      NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at    DATETIME(3)      NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    KEY idx_item_type (video_item_id, task_type, id),
    KEY idx_group (group_id),
    KEY idx_stall (status, task_type, updated_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

-- 5. 运行期配置 KV 表
CREATE TABLE sys_config (
    cfg_key    VARCHAR(128) NOT NULL COMMENT '配置键',
    cfg_value  JSON         NOT NULL COMMENT '配置 JSON 值',
    updated_at DATETIME(3)  NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (cfg_key)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci;

```

**`video_task.payload_json` 阶段结构规范**（分片明细与完成集一律不入负载，以 S3 `ListParts / ListObjectsV2 / HeadObject` 为服务端权威；`FRAMES / VISUAL` 中的 `expire_at` 取最早临时产物落盘时间 + `3d`，仅作免探测快速估算，缺失一律按过期从 `upseek-perm` 永久媒体重新生成；系统不定义端到端处理 deadline）：
```jsonc
// MEDIA 工单
{"driver": "fetch", "part_size": 8388608, "owner_space": "https://space.bilibili.com/123",
 "audio": {"upload_id": "2~xKq9m", "total_size": 3145728, "state": "COMPLETED"},
 "video": {"upload_id": "4~vB2nQ", "total_size": 18450200, "state": "UPLOADING"},
 "cc_state": "found|absent|unknown", "file_sha256": "b94d27b9..."}
// FRAMES 工单
{"manifest_key": "items/101/frames/t123/manifest.json", "expire_at": 1730086400}
// VISUAL 工单（含认领时快照的 active_model 条目）
{"space": "wemm_2b_2048d", "driver": "local_python", "endpoint": "http://localhost:8102",
 "dim": 2048, "batch_size": 32, "total_batches": 4, "expire_at": 1730086400}
// ASR 工单（仅 >600s 分段时）
{"segment_ms": 540000, "overlap_ms": 10000, "total_segments": 3}
// INDEX 工单：无断点负载（NULL，单发 Batch 操作）
// SUMMARY 工单：建行时为 NULL，认领后记录 ai.llm.config 的 active_model 快照
```

MEDIA 的 `cc_state` 是拉取时对“平台是否提供 CC”的观测结论（`found / absent / unknown`）：`found` 必须伴有 `content/{id}/cc.{task_id}.json`，`absent` 才允许收尾写 `cc_ver = 0`；`unknown` 只对首次判定保持 `NULL`，若该条目已有 READY 的 `cc_ver` 则必须保留旧值（重跑不摘牌）；播放器返回空字幕 body 也归为 `absent`，不能归为 `found`。

上述断点字段由 Worker 对自身 `RUNNING` 行以 `WHERE id = ? AND status = 'RUNNING'` CAS 写入（§3.1③ 的唯一 DB 写例外），不构成资产事实翻牌；收尾或取消后迟到的批次不得覆盖。

---

### 6.2 Bleve 索引与 Qdrant 向量库结构

#### 1. Bleve v2 倒排索引（`./data/bleve/subtitles_v{CurrentNormVersion}.bleve`）
* **目录与版本生命周期**：目录名恒取 Go 代码常量 `CurrentNormVersion`（不取条目列 `norm_version`，确保全库双轨文档共存于同一目录共享 IDF 统计基数）。进程启动时先删除 `./data/bleve/` 下所有版本号不等于 `CurrentNormVersion` 的旧 `subtitles_v*.bleve` 目录，再打开当前版本目录（不存在则创建）；`CurrentNormVersion` 升级或目录新建后，由 §3.1.4④ 对已建索引条目自动追加 `INDEX` 派发行，从 `upseek-perm` 字幕对象逐条重建并更新 `video_item.norm_version = CurrentNormVersion`。
* **Document ID**：`"{video_item_id}:{track}"`（如 `"101:asr"`、`"101:cc"`）。
* **字段映射（全部 `Store: false`）**：

| 字段名 | 类型 | `Index` | `IncludeTermVectors` | 分词器 | 用途说明 |
| :--- | :--- | :---: | :---: | :--- | :--- |
| `track` | `KeywordField` | ✅ | ❌ | `keyword` | `"asr"` 或 `"cc"`，按字幕轨过滤 |
| `creator_id` | `NumericField` | ✅ | ❌ | — | 按创作者过滤 |
| `platform` | `KeywordField` | ✅ | ❌ | `keyword` | 按平台过滤 |
| `pub_ts` | `NumericField` | ✅ | ❌ | — | 按发布时间戳范围过滤 |
| `g1` / `g2` / `g3` | `TextField` | ✅ | ✅ | `rune_1/2/3gram` | 1/2/3-gram 倒排与码点位置 `Pos`（粗召回、位置对齐与 DF 读取） |

#### 2. Qdrant 向量库（Collection：`visual_frames_{modelSpaceId}`）
* **向量配置**：`size = 2048`、`datatype = turbo8`（2 KB/点）、`distance = Cosine`，开启磁盘 WAL 与 HNSW。
* **Payload 结构与 5 个必建 Payload Index**：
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
  *Payload Index*：`video_item_id` (`Integer`)、`visual_ver` (`Integer`)、`creator_id` (`Integer`)、`platform` (`Keyword`)、`pub_ts` (`Integer`)。

---

### 6.3 SeaweedFS S3 对象路径、Redis Key 与 RocketMQ 消息契约

#### 1. S3 双桶对象路径与内容格式规范
* **`upseek-perm`（永久保存，配 `AbortIncompleteMultipartUpload = 1d`）**：
  * 视频封面：`covers/{video_item_id}.webp`（`~20KB` `.webp` 缩略图）
  * 创作者头像：`avatars/{creator_id}.webp`
  * 音视频流：`media/{video_item_id}/video.m4s` 及分离流抓取的 `media/{video_item_id}/audio.m4s`（Multipart 合成的完整单对象；本地上传条目仅存 `video.m4s`，音轨按需派入 `upseek-tmp`）
  * 字幕底稿（不可变对象）：
    * `content/{video_item_id}/cc.{cc_ver}.json`：`[{"start_ms": 1240, "end_ms": 3560, "text": "..."}]`
    * `content/{video_item_id}/asr.{asr_ver}.json`：`[{"start_ms": 1240, "end_ms": 3560, "spk": "S01@0", "text": "..."}]`（`≤600s` 为 `"S01"`，`>600s` 为片前缀局部编号 `"S01@0"`）
  * AI 导读底稿：`content/{video_item_id}/summary.{summary_ver}.json`：`{"overall_summary": "...", "chapters": [{"start_sec": 0, "end_sec": 120, "title": "...", "summary": "..."}], "src_asr_ver": 18, "src_cc_ver": 15}`（`speaker_map` 为 TODO）
* **`upseek-tmp`（可再生中间产物，配 `Expiration = 3d` + `AbortIncompleteMultipartUpload = 1d`）**：
  * 关键帧图片：`items/{id}/frames/t{task_id}/{seq}.webp`
  * 抽帧清单：`items/{id}/frames/t{task_id}/manifest.json`：`{"video_item_id": 101, "task_id": 9, "frames": [{"seq": 0, "start_sec": 0.0, "end_sec": 18.4, "key": "items/101/frames/t9/0.webp"}, ...]}`
  * 视觉编码批次向量：`items/{id}/vec/t{task_id}/{batch}.bin`（标准二进制 Little-Endian `float32` 矩阵文件，记录该 Batch 内各帧 L2 归一化向量）
  * 长音频分段音频与分段转写结果：`items/{id}/asr/t{task_id}/seg_{idx}.m4s`、`items/{id}/asr/t{task_id}/{idx}.json`
  * 上传条目即时解复用音轨：`items/{id}/audio/t{task_id}/audio.m4s`

#### 2. Redis Key 清单（双实例分池：Go 持双 Client 按前缀路由，Python 不连 Redis）
* **`redis-core`（`:6380`，`noeviction`，开启 RDB 持久化）** vs **`redis-cache`（`:6381`，`allkeys-lru`，`--save "" --appendonly no` 纯内存冷缓存）**：

| 实例 | Key 模式 | TTL | 用途 |
| :--- | :--- | :---: | :--- |
| `redis-core` (`noeviction`) | `upseek:sess:{session_id}` | `7d` | 登录会话（`user_id, username, role, issued_at`） |
| `redis-core` (`noeviction`) | `upseek:ratelimit:{scope}:{id}` | `60s` | 入口固定窗限流计数器 |
| `redis-core` (`noeviction`) | `upseek:lock:ingest:{creator_id}:{external_id}:{part_id}` | `30s` | 同一分 P 并发建档短期互斥锁 |
| `redis-core` (`noeviction`) | `upseek:task:progress:{task_id}` | `7d` | 任务实时进度（hash：`pct/text/ts`，`pct` 0..100；执行阶段 best-effort 刷新，每次刷新续期） |
| `redis-core` (`noeviction`) | `upseek:task:log:{group_id}` | `7d` | 任务组阶段日志（list，最多保留 200 条；按任务组聚合避免每成员一次请求，每次追加续期） |
| `redis-cache` (`allkeys-lru`) | `upseek:subdoc:{video_item_id}:{track}` | `24h` | 解析后的 `SubtitleDoc`（`NormSeq` + `Anchors` + `RawSegments`）缓存（`INDEX` 完工或下架时 `DEL` 失效） |
| `redis-cache` (`allkeys-lru`) | `upseek:emb:q:{modelSpaceId}:{digest}` | `24h` | 查询向量编码缓存（Little-Endian `float32[2048]`） |
| `redis-cache` (`allkeys-lru`) | `upseek:search:visual:{modelSpaceId}:{digest}:{filters_digest}:{min_score}` | `5m` | 视觉检索归组排序结果缓存（阈值参与键，配置变更后自然失效） |
| `redis-cache` (`allkeys-lru`) | `upseek:search:subtitle:{digest}:{filters_digest}` | `5m` | 字幕检索归组排序结果缓存 |

任务状态（`video_task.status`）仍以 MySQL 为唯一事实源；`upseek:task:progress:*` 与 `upseek:task:log:*` 只是运行过程态的 UI 观测数据，丢失或 Redis 不可用都不影响状态机推进，也不参与收尾/重试判定。

#### 3. RocketMQ 5.x 消息契约（Topic：`UPSEEK_INGEST_TASK`）
* **延迟重试管线**：出口限流退避（§1.3）使用独立 Topic UPSEEK_RETRY_TASK（message.type=DELAY），与 UPSEEK_INGEST_TASK 共用同一批订阅组；RocketMQ 5.5 local mode 的普通 topic 拒绝定时消息（实测）。
* **队列与消费语义**：采用 `namesrv` + `mqbroker --enable-proxy` Local 同进程模式部署；Topic 队列为存储分片，与消费组数量无关（全部消费组共享同一组队列）；`SimpleConsumer`（POP 模型）无队列绑定、不依赖队列 FIFO，阶段先后由 `video_task` DAG 状态机与产物依赖保证。生产/多进程部署必须在 `config.yaml` 的 `mq.endpoint`（或环境变量 `UPSEEK_MQ_ENDPOINT`）配置 RocketMQ gRPC 端点；单进程调试可通过 `dispatch.in_process`（或 `UPSEEK_DISPATCH_IN_PROCESS=1`）显式启用进程内轮询，该模式没有延迟重试 Topic、DLQ 接管与跨进程租约，不属于部署形态。
* **工作消息（Tag：`FETCH_MEDIA | EXTRACT_FRAMES | TRANSCRIBE_AUDIO | BUILD_INDEX | EMBED_VISUAL | GENERATE_SUMMARY`，Message Key：`"{video_item_id}:{stage}"`，`attempt` 与工单 `retry_count` 同步）**：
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
* **收尾事件消息（Tag：`TASK_DONE`，由 `CG_GO_ORCH` 消费；`result` 仅放无法从产物键推导的字段，唯一使用者为 `FRAMES` 的 `duration_sec`）**：
  ```json
  {
    "video_item_id": 101,
    "task_type": "FRAMES",
    "task_id": 20,
    "error": "",
    "result": {"duration_sec": 1234}
  }
  ```

---

### 6.4 核心内部与外部接口边界规范

#### 1. 前端 $\leftrightarrow$ Go 已明确定义的边界接口（上传 / SSE / 任务运维 / 重做 / 下架）
* **分片上传三步接口**（`MEMBER / ADMIN`，本期仅服务新建条目；已有条目补传为 TODO）：
  * `POST /api/v1/videos/{id}/upload/init`：接收 `file_sha256` 与 `total_size`，按同文件续传（`PENDING/RUNNING/FAILED → RUNNING`）；非同一文件（含对已有条目补传）返回 `409`（**TODO**，见 §3.2 末），返回未完成 `partNumber[]`；
  * `PUT /api/v1/videos/{id}/upload/chunks/{idx}`：上传 $\le 8\text{MB}$ 分片，刷新工单 `updated_at`；
  * `POST /api/v1/videos/{id}/upload/complete`：前置要求 `MEDIA` 行已 `RUNNING`，流式校验整文件 SHA-256 与总大小后合成 `media/{id}/video.m4s`，内联执行 `closeTask`。
* **SSE 实时进度流**：
  * `GET /api/v1/videos/{id}/events`：先订阅 Go 进程内 `ProgressHub` Channel，再读 `video_item`（`*_ver` 版本戳）+ `video_task`（在途/失败工单）发送初始聚合快照；后续状态变更通知到来时重读两表聚合发送。
  * `GET /api/v1/videos/{id}/snapshot`：返回与 SSE 初始快照同构的 REST 快照（版本戳、当前每类工单、当前组与失败组；工单携带 Redis 实时进度 `progress/progress_text`），供 `EventSource` 被代理拦截/休眠恢复时一次性补齐状态；只读当前槽位与失败组，不遍历任务历史分页。
* **封面读取（`VIEWER`）**：
  * `GET /api/v1/videos/{id}/cover?v={media_ver}`：按 `video_item.cover_key` 从 `upseek-perm` 读取 `image/webp`；响应带 `ETag` 与 `Cache-Control: private, max-age=300`，`If-None-Match` 命中返回 `304`；对象不存在返回 `404`，存储故障返回 `502`。`v` 只是客户端缓存键，不参与对象定位。
* **归档库创作者列表与详情（`VIEWER`）**：
  * `GET /api/v1/creators?page=&size=&q=`：按创作者聚合已归档视频数，**分页在服务端进行**（`page` 从 1 开始、越界夹到末页；`size` 1..100、默认 20；`q` 匹配名称或平台账号）；响应含 `items/total/page/size`，并附全局 `video_total` 与可选平台集合 `platforms`，供左侧导航展示总数与平台筛选，避免前端先拉全量再切片。
  * `GET /api/v1/creators/{id}`：返回创作者基础字段并附加 `created_at/updated_at/last_archived_at` 与聚合 `stats`（`duration_sec` 与 CC/ASR/台词索引/画面索引/AI 导读五项 ready 计数）；创作者不存在返回 `404 creator_not_found`，非法 ID 返回 `400 bad_creator_id`。详情页的视频列表复用 `GET /api/v1/videos?creator_id=&page=&size=&sort=published`（`pub_time` 倒序，缺失发布时间的本地上传排在最后）。
  * `GET /api/v1/creators/{id}/avatar?v={updated_at}`：按 `creator.avatar_key` 从 `upseek-perm` 读取 `image/webp`；未归档头像或对象不存在返回 `404`，存储故障返回 `502`。`v` 只作客户端缓存键；前端读取失败时回退名称首字。
  * `GET /api/v1/videos` 的筛选参数：`creator_id`、`status`、`platform`、`sort`、`from_unix` / `to_unix`（发布时间，unix 秒、两端闭区间，`v.pub_time` 为 NULL 的本地上传在设了区间后不出现）与 `q`；**没有 `tag` 参数**。标签不是独立的精确匹配维度：`q` 只做一次 Bleve meta 文档召回（标题、分 P 与标签同为 `g1/g2/g3` 多值字段，见 §5.4），命中后只取 `id` 再由 MySQL 补齐元数据，因此「按标签精确筛选」与「关键词顺带命中标签」合并成同一条路径。标签随条目存在 `video_item.tags_json`：`GET /api/v1/videos/{id}` 返回 `tags: string[]`（数组原样顺序），列表接口不返回该字段，避免每行解析一次 JSON。
* **任务记录与产物重做 / 导读 / 下架接口（`MEMBER / ADMIN`，下架仅 `ADMIN`）**：
  * `GET /api/v1/tasks?page=&size=&video_item_id=`：按 `group_id` 聚合任务记录列表，**分页在服务端按 `group_id` 进行**（`page` 从 1 开始，`size` 1..100、默认 20；响应含 `items/total/page/size`），分页边界不得拆分任务组；记录状态取**成员聚合态**（有非终态成员=处理中、有 `FAILED` 且可重试=失败可重试、全终态=完成/取消；入口行仅标识操作目标，成员明细随行展开，并携带 Redis 实时进度 `progress/progress_text`）；
  * `GET /api/v1/tasks/{group_id}/logs?limit=`：读取任务组的执行阶段日志（Redis list，按时间正序返回；`limit` 默认 100、上限 200），用于任务中心展开日志面板；任务进度与日志均为运行过程态，不写入 MySQL 任务行；
  * `POST /api/v1/tasks/{group_id}/retry`：校验有 `FAILED` 成员、无 `CANCELLED` 成员且 `FAILED` 成员仍为槽位当前行（否则 `409`），按先上游后下游次序重落位；
  * `POST /api/v1/tasks/{group_id}/cancel`：将记录全部非终态成员原子置 `CANCELLED`（全终态记录返回 `409`）；
  * `DELETE /api/v1/tasks/{group_id}`：物理删除全终态任务记录（含非终态成员返回 `409`）；
  * `POST /api/v1/videos/{id}/redo`：请求体 `{"target": "asr" | "index" | "visual" | "summary" | "media"}`，按静态派生闭包物化追加新行组（冲突返回 `409`）；
  * `POST /api/v1/videos/{id}/summary`：手动新建独立单节点 `SUMMARY` 工单（前置 `asr_ver > 0 || cc_ver > 0`，同槽位有非终态行返回 `409`）；
  * `DELETE /api/v1/videos/{id}`：无非终态工单时（否则 `409`），同步幂等清理 Bleve 文档与 `SubtitleDoc` 缓存、Qdrant 向量、S3 双桶对象，最后同事务删除 `video_task` 与 `video_item` 行。

#### 2. Go $\leftrightarrow$ Python 无状态推理服务 HTTP 契约
* **通用探活与就绪检查（两服务均暴露）**：
  * `GET /healthz`：返回 `{"status": "ok"}`；
  * `GET /readyz`：模型加载中返回 `503`，就绪后返回 `200` 及模型标识、维度/序列上限与显存统计（供 Go 管理面写 `sys_config` 时探活核对参数）。
* **视觉与跨模态编码（`POST /v1/embeddings`，对齐 OpenAI / SiliconFlow 超集）**：
  * 请求：`{"model": "tencent/WeMM-Embedding-2B", "input": "<string>" | {"image"?, "text"?} | [...], "dimensions": 2048, "encoding_format": "float" | "base64"}`（`input` 支持裸字符串、单对象或混合数组；对象支持纯图 `{"image"}`、纯文 `{"text"}` 及图文融合项 `{"image", "text"}`；`image` 支持 data-URI base64、裸 base64、`file://` 或 `http(s)://` Presigned GET URL；`dimensions ∈ {64, 128, 256, 512, 1024, 2048}`；单请求上限 `64` 项，Go 本地默认 `batch_size = 32`）
  * 响应：`{"object": "list", "data": [{"object": "embedding", "index": 0, "embedding": [...]}], "model": "tencent/WeMM-Embedding-2B", "usage": {"prompt_tokens": N, "completion_tokens": 0, "total_tokens": N}}`
* **语音转写与说话人分离（`POST /v1/asr/transcriptions`）**：
  * 请求：`{"audio_url": "<Presigned GET URL>", "hotwords": ["..."]}`（单次音频时长硬上限 `600s`，超出返回 HTTP `413`）
  * 响应：`{"segments": [{"start_ms": 1240, "end_ms": 3560, "spk": "S01", "text": "..."}]}`（无语音返回 `{"segments": []}`；无音轨由 Go 直接按空轨处理，不调用 Python）
