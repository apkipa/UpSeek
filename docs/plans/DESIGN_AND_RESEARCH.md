# UpSeek 系统设计与技术深度调研文档

> **文档状态**：Draft v0.5（v0.2：MMEB-V2/V3 榜单与接口验证；v0.3：字幕检索方案定案；v0.4：主后端切换为 **Golang (`golang/`)**、引入 SeaweedFS 分片断点续传与 Go 生态第三方库深度调研；v0.5：归档优先 UX、双轨物理分库索引与职责边界定案）  
> **项目定位**：视频内容结构化归档、多模态检索与按需 AI 导读系统（核心业务与编排后端采用 **Golang** 实现，位于 `golang/`；无状态模型推理服务采用 **Python** 实现，位于 `python/`；归档工作台前端采用 **Vue 3** 实现，位于 `frontend/`）  
> **信息可信度标记说明**：`[官方文档]` 源自官方模型卡/API/库文档；`[源码核实]` 源自第三方库源码直接查证；`[榜单实测]` 源自公开评测集原始分数；`[社区资料]` 源自社区维护的接口文档（如 `bilibili-API-collect` / `yt-dlp`）；`[待本机验证]` 需在目标机器跑 Benchmark 最终确认。

---

## 1. 系统定义、UX 交互流程与功能边界

### 1.1 系统是什么
**UpSeek** 首先是一个**视频内容结构化归档与索引系统（Video Content Archive & Indexing System）**，多模态检索是建立在归档索引库之上的核心能力之一。

系统不长期托管原视频文件，而是将各平台创作者的视频（支持 **服务端按链接自动抓取** 与 **用户手动分片上传视频文件并绑定外部链接/创作者** 两种入库方式）转化为结构化的归档资产：
1. **台词与画面双路归档索引（入库流水线自动构建）**：为每期归档视频构建**带热词增强与说话人分离的字符 n-gram 位置倒排索引（Bleve）**与**关键帧视觉向量索引（Qdrant）**。
2. **按需触发的 AI 结构化导读（On-Demand Summary）**：在归档视频详情页，用户可**按需触发** LLM 生成全片核心摘要、带时间戳的可跳转章节提纲（Chapters），以及多说话人访谈的角色实名映射（如 `[S01] -> UP主(xxx)`、`[S02] -> 嘉宾(yyy)`），避免批量归档时无意义地消耗大模型 Token。
3. **跨库/单视频多模态检索**：支持在全库、指定创作者或单期视频内部，通过**文本（搜台词 + 搜画面）**或**图片（含鼠标框选局部子图搜原帧）**精准定位到视频内的具体时间区间 `[start_sec, end_sec]`，并一键跳转回绑定的外部原视频对应秒数。

---

### 1.2 用户交互流程与页面规划（UX Flow）

前端（`frontend/`，Vue 3 单页应用）以**“创作者与视频归档库”**为主体工作台，包含三个核心视图：

#### 视图一：归档库主页与视频详情导读视图（Archive Library & Detail UX，默认主视图）
1. **左侧创作者导航栏**：按创作者账号（含平台标识，如 `bilibili`、`youtube`、`douyin`、`other` 等开放标识）浏览已归档的视频列表与各轨索引状态徽标（`CC 字幕` / `ASR 转写` / `画面索引` / `AI 导读`）。
2. **视频归档详情、补传关联与按需 AI 导读**：点击任意已归档视频进入详情页：
   * **归档头部与流关联管理**：展示视频标题、所属创作者、绑定的外部原视频链接 `source_url`；**支持对已有视频条目补充上传并关联本地音视频文件**（例如自动拉流受阻或仅建了元数据的条目，补传后直接触发/重跑 ASR 与画面索引）；若 SeaweedFS 中的临时流仍在 `1 天 TTL` 有效期内，也支持直接复用缓存流重跑任务；
   * **AI 结构化导读区（按需触发）**：若尚未生成导读（`summary_status = 'NONE'`），显示 **「生成 AI 章节导读与角色映射」** 按钮；用户点击后将已就绪的 `asr_transcript_json`（含说话人标签）与 `cc_subtitle_json`（若有）一并送入 LLM 互补参考，生成并持久化展示全片摘要（`overall_summary`）、说话人实名映射标签（`speaker_map`）以及**可点击跳转原片对应秒数的章节时间轴（`chapters`）**；
   * **单视频内部检索**：支持直接在当前视频内部检索台词（可选 `全部 / 仅 CC / 仅 ASR`）或画面节点。

#### 视图二：新建归档抽屉——支持“链接自动抓取”与“手动上传新建/补传关联”（Ingest UX）
1. **方式 A（链接自动抓取新建，适用于已内置抓取器的站点如 `bilibili` / `youtube`）**：
   * 粘贴单视频链接或创作者主页链接 $\to$ 预览并手动勾选需归档的视频/分 P（限制单次上限 $N$ 个） $\to$ 自动启动双路索引：若存在平台 CC 字幕则拉取存入 `cc_subtitle_json`；**不论有无 CC 字幕，默认一律拉取音频流跑 ASR 精转写**存入 `asr_transcript_json`，并将双轨字幕统一写入 Bleve 倒排索引，同时抽帧构建画面向量索引（`visual_status = 'READY'`）。
2. **方式 B（手动上传本地视频——支持直接新建条目，或关联到已有条目）**：
   * **上传新建**：选择已有创作者（或新建任意平台的创作者账号），填写视频标题与外部原视频链接 `source_url`，选择本地音视频文件通过 `File.slice()` 按 `4MB` 分片断点续传至 SeaweedFS（`?cm=true&ttl=1d`），自动启动 ASR 转写与画面向量索引；
   * **对已有条目补传关联**：在拉流失败或待补流的已有视频条目上直接上传本地文件绑定 `audio_fid / video_fid`，无缝接续跑完 ASR 与画面索引。
3. **SSE 渐进式状态反馈**：
   * 解析期间通过原生 `EventSource` 实时推送 `media_status`、`cc_status`、`asr_status`、`visual_status` 与 `summary_status`；台词轨与画面轨任意一路变为 `READY` 即刻开放对应检索，互不阻塞。

#### 视图三：多模态混合检索视图（Multimodal Search & Crop UX）
1. **双模态检索输入**：
   * **文本检索**：输入台词、梗、报错码或画面描述，支持按 `创作者`、`站点类型`、`字幕轨来源 (ASR 转写轨 / CC 原生轨 / 全部)`、`发布时间` 过滤；各轨命中结果保留真实来源标识（`[ASR · S01]` 或 `[CC]`），不做跨轨强行缝合；
   * **图片 / 局部框选检索**：粘贴或上传截图，支持在原生 `<canvas>` 上用鼠标拖拽矩形框切出局部子图（如 PPT 角落的小图表、半张表情包）搜原片帧。
2. **结果卡片与一键跳回原片**：
   * 展示命中类型徽标（`音画双命中` / `台词命中` / `画面命中`）、视频封面（来自 SeaweedFS `cover_fid`）、精确命中时间窗（如 `02:14 - 02:21`）、前后 $\le 80$ 字高亮台词 Snippet，以及折叠的同类画面其余出现时间点；点击时间窗直接打开由对应平台 `Extractor` 渲染的精确秒数原片跳转链接。

---

### 1.3 系统合规与功能边界（不做什么）
1. **不长期托管原片、不提供视频在线播放**：音视频流与抽帧在 SeaweedFS 中设置原生 **`?ttl=1d`（1 天有效期）**——在 24 小时 TTL 期内保留以支持免重传/免重拉直接复用重跑，到期后由 SeaweedFS 底层 Volume 自动清理回收；系统长期落盘的仅有文本倒排索引、256 维特征向量与轻量视频封面（`cover_fid`）。
2. **不提供完整逐字稿导出**：搜索接口仅返回命中处 $\le 80$ 字的上下文 Snippet，详情页仅展示 AI 提炼后的摘要与章节提纲，不对外暴露 `cc_subtitle_json / asr_transcript_json` 原文下载。
3. **所有播放流量归还源站**：点击检索结果或章节时间戳 100% 跳转回原视频对应秒数。

### 1.4 用户鉴权与权限控制（共享归档工作台 + Redis Session）
系统采用轻量的 **共享归档工作台 + 角色权限控制（RBAC）**，所有用户共享同一套底层归档资产与检索索引（避免同一视频被多人重复解析浪费算力）：
1. **认证机制（Redis Session + `Cookie / Bearer` 双通道提取）**：
   * 密码经 `bcrypt` 哈希存储；登录成功后由 `crypto/rand` 生成 32 字节随机 `session_id`，存入 Redis `upseek:sess:{session_id}`（含 `user_id, username, role`，TTL `7d`）；
   * 响应同时通过 JSON 返回 `session_id` 并种下 `HttpOnly; SameSite=Lax` Cookie（使得浏览器原生 `EventSource` SSE 进度流与 `<img src>` 封面请求无需把 Token 拼入 URL 即可自动完成鉴权）；登出或封禁直接 `DEL` Redis Key 即时生效。
2. **角色权限边界（3 级角色）**：
   * **`VIEWER`（只读用户）**：浏览创作者与归档列表、查看视频详情与已生成的 AI 导读、执行多模态检索；
   * **`MEMBER`（普通成员）**：在 `VIEWER` 基础上，可新建归档（`URL_FETCH`）、手动分片上传关联视频（`FILE_UPLOAD`）、按需点击触发 AI 导读（`GENERATE_SUMMARY`）及在 TTL 内重跑任务；
   * **`ADMIN`（管理员）**：在 `MEMBER` 基础上，可执行归档视频彻底移除与用户管理（系统首次启动若无用户自动按环境变量初始化默认 `ADMIN`）。

---

### 1.5 核心业务逻辑与状态流转规则（Core Business Rules）

1. **归档入库、幂等判重与手动补传关联（`URL_FETCH` vs `FILE_UPLOAD`）**：
   * **链接抓取新建（`URL_FETCH`）**：
     * 用户输入单视频或创作者主页 URL，先调用预览接口（`Extractor.Analyze` + 拉取列表），手动勾选需归档的分 P（限制单次提交上限 $N$ 个）；
     * 提交时以唯一键 `(creator_id, external_id, part_id)` 判重：若记录已存在且未处于 `FAILED` 态，直接幂等返回已有条目，不重复建行；
     * 新建 `video_item` 初始状态为 `media_status = 'FETCHING'`、`cc_status = 'PENDING'`、`asr_status = 'PENDING'`、`visual_status = 'PENDING'`、`summary_status = 'NONE'`，同时插入 1:1 的 `video_content` 空记录，投递 `FETCH_MEDIA` 消息。
   * **手动分片上传新建（`FILE_UPLOAD`）**：
     * 用户选择已有 `creator`（或新建任意 `platform` 的创作者），填写 `title` 与 `source_url`；
     * 新建 `video_item` 初始状态为 `media_status = 'UPLOADING'`、**`cc_status = 'NONE'`**（本地视频文件无平台原生 CC 轨）、`asr_status = 'PENDING'`、`visual_status = 'PENDING'`、`summary_status = 'NONE'`；
     * 前端按 `4MB` 分片完成 `init -> chunks -> complete` 上传并合成 SeaweedFS `video_fid` 后，置 `media_status = 'READY'`，直接投递 `EXTRACT_FRAMES` 消息。
   * **对拉流失败的已有条目手动补传关联**：
     * 当 `URL_FETCH` 条目在 `FETCH_MEDIA` 阶段因源站风控拉流失败（`media_status = 'FAILED'`，此时可能已抓取并保存了标题、简介、`cover_fid` 甚至 `cc_subtitle_json`）时，用户可直接在该条目上走 `init -> chunks -> complete` 补传本地视频文件；
     * 补传 `complete` 后将 `media_status` 置为 `'READY'`，**完整保留该条目已有的 `cover_fid` 与 `cc_subtitle_json` 不被覆盖**（`EXTRACT_FRAMES` 仅在 `cover_fid == ''` 时才截取首张非黑屏关键帧生成封面），直接投递 `EXTRACT_FRAMES` 接续跑完 ASR 与画面索引。

2. **双轨字幕（CC + ASR）统一处理、热词构造与建索引规则**：
   * **`FETCH_MEDIA` 仅拉取落库、不建倒排**：在 `FETCH_MEDIA` 阶段，若原视频存在平台 CC 字幕，仅将其原始 JSON 存入 `video_content.cc_subtitle_json`（无 CC 则置 `cc_status = 'NONE'`），**不在此阶段单独操作 Bleve**；
   * **ASR 热词（Hotwords）构造规则**：仅提取结构化短词——取 **`creator.name`（创作者昵称）+ `video_item.tags_json`（标签数组，过滤长度 $>15$ 的长句）** 传入 Python ASR 接口（严禁将整段自然语言简介 `description` 或长标题塞入 `hotwords`，以免干扰声学解码器先验）；
   * **`TRANSCRIBE_AUDIO` 统一构建双轨 Bleve 索引**：当 Python ASR 返回带声纹代号（`"S01"`, `"S02"`）的转写结果并存入 `video_content.asr_transcript_json` 后，Go 将该视频的 `cc_subtitle_json`（若非空）与 `asr_transcript_json` **一起执行归一化，通过 `bleve.Batch` 一次性写入 `"{id}:cc"` 与 `"{id}:asr"` 两个独立文档**，随后原子更新 `asr_status = 'READY'`（若有 CC 则同步置 `cc_status = 'READY'`）及 `norm_version = CurrentNormVersion`。

3. **按需 AI 导读（`GENERATE_SUMMARY`）与 `speaker_map_json` 业务规则**：
   * **默认态**：视频入库及 ASR 跑完后，`summary_status` 保持为 `'NONE'`，`video_content` 表中的 `overall_summary`、`chapters_json`、`speaker_map_json` **默认全为 `NULL`**（ASR 声纹模型仅能按音色区分出匿名编号 `"S01"`、`"S02"`，无法得知真实人名）。
   * **触发前置条件**：仅当字幕已就绪（`asr_status == 'READY'` 或 `cc_status == 'READY'`）且 `summary_status != 'PROCESSING'` 时，允许 `MEMBER / ADMIN` 在详情页点击触发 `GENERATE_SUMMARY`；否则返回 `409 Conflict`。
   * **LLM 输入组装与角色推断**：
     * Go 从 MySQL 读取 **`creator.name` + `video_item.title / part_title` + `video_content.description`（视频简介）+ `asr_transcript_json`（带 `[S01]/[S02]` 的对话文本）+ `cc_subtitle_json`（若有，提供准确专有名词写法参照）** 一并送入 LLM；
     * 通过 `ResponseFormatJSONSchema` 一次性生成并落库 `overall_summary`、`chapters_json` 与 `speaker_map_json`：若 LLM 能从简介、片头自我介绍或互相称呼中推断出具体身份，则输出如 `{"S01": "UP主(xxx)", "S02": "嘉宾(yyy)"}`；若上下文无姓名线索，则兜底输出角色描述（如 `{"S01": "主讲人"}`）；若仅有无声纹的 CC 字幕而无 ASR，则输出 `{}`。
   * **展示层降级与原始数据不可变性**：`asr_transcript_json` 原文内永远保持稳定的 `"S01"` / `"S02"` 不被改写；当 `speaker_map_json` 为 `NULL` 时，检索结果与详情页直接展示 `[ASR · S01]`；当 `speaker_map_json` 非空时，前端在展示层将 `S01` 映射渲染为可读角色名。

4. **单阶段失败重跑（Retry）与 `1d TTL` 过期回退规则**：
   * 当某个阶段处于 `FAILED` 时，用户点击重试，Go 检查 `checkpoint_json` 中该阶段所需的上游 SeaweedFS 临时产物（`audio_fid / manifest_fid / video_fid`）是否存在且未过期（`now < expire_at`）：
     * **未过期（在 1 天 TTL 有效期内）**：直接复用 SeaweedFS 中已有的临时产物，仅重投失败阶段对应的消息（如仅重投 `TRANSCRIBE_AUDIO` 或 `EMBED_VISUAL`）；
     * **已过期（超过 1 天 TTL）**：若 `ingest_mode == 'URL_FETCH'`，则自动回退重投 `FETCH_MEDIA` 重新拉流；若 `ingest_mode == 'FILE_UPLOAD'`，则置 `media_status = 'UPLOADING'` 并提示用户临时流已过期、需重新上传视频文件。

5. **归档视频下架删除规则**：
   * **删除前置校验**：若目标 `video_item` 有任何阶段处于执行中（`media_status IN ('FETCHING', 'UPLOADING')` 或 `asr_status / visual_status / summary_status == 'PROCESSING'`），拒绝删除并返回 `409 Conflict`；
   * **同步幂等清理顺序**：对处于终态的视频，Go 在请求内按 **“先删内嵌 Bleve 文档（`"{id}:asr"` 与 `"{id}:cc"`）$\to$ 再删 Qdrant 向量（按 `visual_model` 对应 Collection 的 `video_item_id` Filter）$\to$ 再删 SeaweedFS 封面 `cover_fid` 与残留临时 `fid` $\to$ 全部成功后再物理删除 MySQL `video_content` 与 `video_item` 行”** 的顺序同步执行。因前序删除均幂等，若中途报错 MySQL 记录仍在，再次调用即可删净。

---

## 2. 平台提取器抽象（`Extractor`）与外部平台接口调研

### 2.1 `Extractor` 插件化抽象层（分析 / 拉取 / 渲染）

系统以 `platform`（如 `bilibili`、`youtube`，以及兜底的 `other`）为键值维护 `Extractor` 注册表。特定平台的协议细节（如 B 站 WBI 签名、或 `YouTubeExtractor` 内部调用 `yt-dlp` 解析签名）**完全封装在各自的 `Extractor` 实现内部，不向业务层或数据库表结构泄漏**。

每个 `Extractor` 统一承担以下三类职责：
1. **分析（Analyze）**：识别输入的 URL 是否属于本平台，解析提取 `platform_uid`（创作者标识）、`external_id`（视频标识）与 `part_id`（分 P 标识）。
2. **拉取（Fetch）**：
   * 拉取创作者资料与分页投稿列表；
   * 拉取单视频元数据、分 P 列表、封面图字节流（转存为 SeaweedFS 永久 `cover_fid`）及平台原生 CC 字幕；
   * 解析分离后的纯音频流与 360p 纯画面流直链及所需请求头，交由 Go 统一的 `4MB Range` 分片下载器写入 SeaweedFS（`?cm=true&ttl=1d`）。
3. **渲染（Render）**：
   * 根据 `video_item`（含 `external_id`、`part_id`、`page_no`、`extractor_meta_json`）与目标秒数 `sec`，统一渲染**精确到秒的原视频跳转链接**（如 B 站 `?p=2&t=134`、YouTube `&t=134s`、`other` 回退 `source_url`）、**创作者主页链接**以及可选的**平台官方 `iframe` 嵌入播放器参数**。

---

### 2.2 Bilibili `Extractor` 核心接口实现细节 `[社区资料]`

| 功能模块 | 接口地址（GET） | 认证与签名要求 | 核心返回数据与工程注意事项 |
| :--- | :--- | :--- | :--- |
| **WBI 签名密钥获取** | `https://api.bilibili.com/x/web-interface/nav` | 无需登录也可调 | 提取返回中的 `wbi_img.img_url` 和 `sub_url`，按 64 位重排映射表生成 32 位 `mixin_key`，用于计算所有 WBI 接口必填的 `wts`（秒级时间戳）与 `w_rid`（MD5 签名）。**在 `BilibiliExtractor` 实例进程内存中带 TTL 缓存并按日刷新（不污染全局 Redis）**。 |
| **UP 主投稿列表** | `https://api.bilibili.com/x/space/wbi/arc/search` | **必须 WBI 签名** + 常规浏览器 `User-Agent` | 旧版 `/x/space/arc/search` 已废弃（返回 `-799`）。请求需携带常规浏览器 UA 与 `buvid3` Cookie 以降低触发 `-352` 风控的概率。 |
| **视频详情与分 P 列表** | `https://api.bilibili.com/x/web-interface/wbi/view` | WBI 签名 | 返回 `aid`、`bvid`、UP主 `owner.mid`、`pic`（封面）、`pages[]`（含每个分 P 的 `cid`、`part` 标题、`duration`）。封面由 Go 下载转存至 SeaweedFS `cover_fid`（解决 `hdslb.com` 防盗链）。 |
| **原生 CC 字幕** | `https://api.bilibili.com/x/player/wbi/v2` | **需携带登录态 Cookie (`SESSDATA`)** + WBI | `[社区资料]` 接口返回包含 `need_login_subtitle: true`——**若未携带有效 `SESSDATA`，`data.subtitle.subtitles` 数组通常为空 `[]`**。拿到 `subtitle_url` 后下载的 JSON 格式为 `{ "body": [{ "from": 1.24, "to": 3.56, "content": "..." }] }`，存入 `cc_subtitle_json`。 |
| **音视频分离流获取** | `https://api.bilibili.com/x/player/wbi/playurl` | WBI + `fnval=16` (DASH 格式，低清流可免登录，高清需 `SESSDATA`) | 传 `fnval=16` 返回 DASH 音视频分离流 JSON，其中 `dash.audio[0].baseUrl` 为纯音频 `.m4s` 直链，`dash.video[]` 末尾最低清晰度项的 `baseUrl` 为 360p 纯画面 `.m4s` 直链。拿到 CDN 直链后，由 **Go 原生 `net/http` 客户端**携带 `Referer: https://www.bilibili.com` 与 `Range: bytes=start-end` 按 `4MB` 分片拉取并直传 SeaweedFS。 |

### 2.3 YouTube `Extractor` 核心机制（以 `yt-dlp -J` 为内部实现细节） `[社区资料]`

1. **`yt-dlp` 仅作为 `YouTubeExtractor` 内部的直链解析实现细节**：
   * YouTube 的音视频流 URL 带有动态 JS 混淆签名（`signatureCipher` 与 `n` 限速参数）。`YouTubeExtractor` 内部调用 `yt-dlp --dump-single-json --no-playlist --skip-download`（`-J` 模式，**只解析 JSON、不直接下载媒体文件**），提取视频元数据、封面（下载转存至 SeaweedFS `cover_fid`，解决国内网络无法直连 `i.ytimg.com` 的问题）、字幕直链以及解密后的 `formats[]` 音视频流直链。
2. **音视频流在 Go 端的统一 `4MB` 分片拉取**：
   * 从 `formats[]` 中选出纯音频流（`vcodec == "none"`）和 360p 纯画面流（`acodec == "none" && height <= 360`），拿到解密后的 `googlevideo.com/videoplayback?...` 直链、`filesize` 及 `http_headers`；
   * 交由 Go 统一的分片下载器按 `4MB` 窗口通过 HTTP `Range: bytes=start-end` 分片拉取写入 SeaweedFS Chunk `fid` 并更新 `checkpoint_json`。
3. **原生字幕提取**：
   * 从 `subtitles`（人工 CC 字幕）中提取 `vtt` / `srv3` 直链由 Go 下载解析存入 `cc_subtitle_json`。

---

## 3. 多模态与语音模型深度调研及选型对比

> **完整评测榜单与 190 个数据集细粒度指标拆解**请参见配套文档：<ref_file file="/home/apkipa/github-repos/UpSeek-java/docs/plans/LEADERBOARD_BENCHMARKS.md" />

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

#### 3.1.3 异构模型向量空间不兼容性、真实 Embedding API 协议与 `visual_model` 失效标记机制 `[官方文档]` `[源码核实]`

1. **为什么不同 Embedding 模型（甚至同系列 `8B` 与 `2B`）的向量绝对不能混用？**
   * **正交旋转不确定性（Orthogonal Rotation Indeterminacy）**：对比学习（InfoNCE Loss）仅约束同一模型内部正负样本对之间的相对余弦夹角 $\cos(u, v) = u^\top v$。对于任意正交矩阵 $R \in O(D)$，旋转后的向量空间 $(Ru)^\top (Rv) = u^\top v$ 损失完全不变。
   * **同系不同尺寸同样不兼容**：经源码核实，哪怕同属 `Qwen3-VL-Embedding` 系列，**`Qwen3-VL-Embedding-8B`（36 层，原生 4096 维）**、**`Qwen3-VL-Embedding-2B`（28 层，原生 2048 维）** 与 **阿里云百炼 `qwen3-vl-embedding`（默认 2560 维）** 均为各自独立训练的模型；即使全部使用 MRL 截断至 `256` 维，其子空间基底方向也完全错位，跨模型计算余弦相似度等同于随机噪声。
2. **本地推理与在线 Serverless API 的统一接口封装（纠偏记录）**：
   * **① 本地 GPU 模型（`tencent/WeMM-Embedding-2B` 与 `Qwen/Qwen3-VL-Embedding-2B`）——底层模板已由模型仓库自带的 `SentenceTransformers / vLLM` 统一封装**：
     * **无需手拼底层 Chat Template**：虽然两模型底层池化细节不同（`WeMM-2B` 池化末尾 `<embedding>` 位置，`Qwen3-VL-2B` 池化 `[EOS]` 位置且默认带系统指令 `"Represent the user's input."`），但两者的 HuggingFace/ModelScope 仓库均已原生内置 `modules.json` 与 `config_sentence_transformers.json` `[源码核实]`。
     * **完全统一的本地调用与服务化接口**：
       * 通过 **`SentenceTransformer(model_id, trust_remote_code=True)`** 加载后，两模型共用完全相同的调用签名：`model.encode(inputs, prompt=instruction, truncate_dim=256, normalize_embeddings=True)`（`inputs` 统一支持字符串、`{"image": ...}` 或图文组合 `{"image": ..., "text": ...}`；定制 `instruction` 建议统一用英文编写）；
       * 或通过 **`vllm serve <model_id> --runner pooling`**（或 `Xinference`）一键启动，对外统一暴露标准的 `POST /v1/embeddings` 接口（注：`WeMM-Embedding-2B` 目前无公有云按量付费 Serverless API，仅支持本地/自建 GPU 部署）。
   * **② 在线 Serverless 方案 A：硅基流动 `Qwen/Qwen3-VL-Embedding-8B`**：
     * 硅基流动已上线满血 `Qwen/Qwen3-VL-Embedding-8B`（MMEB-V2 总分 `77.82`），同样兼容 `POST https://api.siliconflow.cn/v1/embeddings`，支持传入 `input: [{"text": "..."}, {"image": "data:image/webp;base64,..."}]`、`dimensions: 256` 及 `encoding_format: "base64"` `[官方文档]`。
   * **③ 在线 Serverless 方案 B：阿里云百炼 `qwen3-vl-embedding`（三大私有协议限制）**：
     1. **不支持 OpenAI 兼容端点**：必须调用百炼原生 REST 接口 `POST https://dashscope.aliyuncs.com/api/v1/services/embeddings/multimodal-embedding/multimodal-embedding` `[官方文档]`；
     2. **单次 Batch 图片上限为 `10` 张**：`input.contents` 元素总数 $\le 20$ 且**单次图片数量最多 `10` 张**（若传 32 张会直接报 `400 InvalidParameter`）；
     3. **`enable_fusion` 独立/融合模式切换**：入库批量编码关键帧时必须传 `"enable_fusion": false`（每张图返回独立向量）；而在查询端做“裁剪子图 + Task Prompt”联合检索时，必须传 **`"enable_fusion": true`** 将指令与裁剪图融合编码为 1 个查询向量。
3. **为什么否决“运行时动态切换模型”，改用“启动配置静态绑定 + `visual_model` 失效标记机制”？**
   * **运行时切模型的致命缺陷**：字幕底稿（`cc_subtitle_json / asr_transcript_json`）永久保存在 MySQL 中，因此升级 `norm_version` 时可随时从文本全自动重建 Bleve 索引；但视觉路的原视频流与关键帧在 SeaweedFS 中仅有 **`1 天 TTL`**，过期即物理销毁。若在运行期动态切换 Embedding 模型，所有超过 1 天 TTL 的历史视频视觉向量将瞬间失效（在新模型下无法检索），且**无法在不重新爬流/重传文件的情况下自动重建**。
   * **Go 端 `EmbeddingProvider` 接口与 `visual_model` 失效标记设计**：
     1. **配置期静态选型**：通过 `config.yaml` 在启动时绑定唯一激活的 `EmbeddingProvider`（封装 `ModelSpaceID() string`、`Dimensions() int`、**`MaxBatchSize() int`**［本地 GPU 返回 `32`，百炼 API 返回 `10`］及内部 Prompt 组装逻辑），对应 Qdrant Collection `visual_frames_{modelSpaceId}`。
     2. **Invalidation 判定与恢复逻辑（读时动态判定 vs 启动自愈）**：
     * **字幕失效（启动自动自愈）**：Go 启动时扫描到 `norm_version != CurrentNormVersion` 的记录，直接从 `video_content` 里的 JSON 文本自动重建 Bleve 索引并更新 `norm_version`；
     * **视觉失效（读时计算 `OUTDATED`，零全表更新）**：数据库 `visual_status` 物理列仍保持 `'READY'`，同时记录构建该向量时的 `visual_model`；在 API 序列化返回或检索过滤时，若检测到 `visual_status == 'READY' && visual_model != CurrentModelSpaceID`，对外计算的生效状态即为 **`OUTDATED（模型已变更/待重建）`**（好处：无需全表 `UPDATE`，且若将配置切回原模型，原 Collection 中的向量即刻恢复 `READY` 可用）。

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
| **输出格式** | 原生生成 `[start][S01]文本[end]`，官方报告支持最长 90 分钟音频 | 直接返回结构化 `sentence_info: [{start, end, spk, text}]`（毫秒级时间戳） |
| **多说话人准确率** | 报告评测 AISHELL-4 `cpCER` `15.83%`、播客 `cpCER` `7.37%`，结合语义上下文与音色，跨长时段说话人一致性极强 `[官方文档]` | 中文单人 CER `7.81%~9.89%` `[官方文档]`，声纹聚类在常规访谈中稳定，但对 `<1s` 极短插话偶有归属漂移 |
| **热词支持（Hotwords）** | **原生支持**：在 Prompt 末尾追加 `热词提示：热词1, 热词2` | **原生支持**：`Paraformer-zh` 支持传入 `hotword='热词1 热词2'` |
| **GPU 推理速度（参考值）** | H100 + SGLang/vLLM 报告 RTF 约 `0.02 ~ 0.06`（约 16x~50x 实时速度）`[官方文档]` `[待本机验证]` | GPU（A100）上 `SenseVoice-Small` 报告 RTF `0.0059`（约 169x 实时速度）`[官方文档]` |
| **纯 CPU 推理速度（参考值）** | **较慢（受限于自回归逐 Token 生成）**：在 20 核 CPU（8 线程）上，PyTorch 参考实现 RTF 为 `1.23`，C++17 `ggml` 移植版 `moss-transcribe.cpp` 实测 RTF 为 `0.55 ~ 0.78`（即 10 分钟音频约需 6~8 分钟），且耗时随音频长度非线性增长 `[社区资料]` `[待本机验证]` | **极快（纯 CPU 友好）**：FunASR 基准测试中 8 线程 CPU 上 `SenseVoice-Small` 约 17.2x 实时速度、`Paraformer` 约 10x~21x 实时速度 `[官方文档]` `[待本机验证]` |
| **工程集成方案** | 1. **禁止外挂外部 VAD 预先切碎音频**（会破坏跨片段的 `[S01]` 全局说话人一致性）`[官方文档]`；<br>2. 长视频需将 `max_new_tokens` 设为 `32768~65536` 防截断；<br>3. 需启用 `sdpa` 或 `flash_attention_2`。 | **统一无状态推理封装**：`FunASR (>=1.4.12)` 已内置 `MOSS-Transcribe-Diarize` Adapter，Python 推理服务在启动时按配置加载选定模型（有 GPU 环境配 `MOSS` 或 `SenseVoice/Paraformer + CAM++`），对外暴露统一的转写接口。 |

---

### 3.3 Python 纯无状态推理服务与容器化分工（`uv` + `Docker Compose`）

为了兼顾本地开发调试效率与职责解耦，系统采用 **“Go 独占业务编排与中间件访问 + Python 仅作 100% 纯粹的无状态模型推理服务（Stateless Inference Server）”** 的架构：
1. **状态、存储与消息队列中间件（`MySQL 8.0` + `Redis` + `Qdrant` + `SeaweedFS` + `RocketMQ 5.x`）**：统一编写在根目录 `docker-compose.yml` 中，**仅由 Go 核心后端连接与读写**。其中：
   * **SeaweedFS**（Apache-2.0，基于 Facebook Haystack 论文的海量小文件合并存储架构）负责持久化视频封面（`cover_fid`，不设 TTL）以及各解析阶段的中间产物（`.m4s` 音视频流、30~80 张去重关键帧 `.webp`、Batch 向量分片，均带 `?ttl=1d` 在有效期内保留复用，到期自动清理）；
   * **RocketMQ 5.x**（采用 `namesrv` + `mqbroker --enable-proxy` Local 同进程模式部署）由 **Go 端独占生产与消费**：负责异步入库与总结任务削峰、`SimpleConsumer` 算力背压与按 Batch 动态续期、以及原生定时延迟重试。
2. **Python 纯模型推理服务（FastAPI，零业务与中间件耦合）**：
   * **职责纯粹性**：Python 进程**不连接 RocketMQ、不连接 MySQL、不连接 Redis 或 Qdrant**，仅对外提供无状态的 **多模态 Embedding 接口** 与 **ASR 语音转写接口**（使 Go 调用本地 Python 推理服务与调用云端在线 API 完全同构）。
   * **本地开发期直接使用 `uv`**：使用 `pyproject.toml` + `uv.lock` 管理 Python 3.12 虚拟环境（`uv sync`、`uv run uvicorn app.main:app`），直接复用宿主机显卡与 `~/.cache/huggingface` 权重缓存。
   * **生产/演示交付期**：在 Python 子目录提供基于官方 `ghcr.io/astral-sh/uv` 镜像的多阶段 `Dockerfile`，可通过 `docker compose --profile ai-worker up` 一键拉起。

---

### 3.4 Golang 核心后端第三方库现状深度调研与选型 `[官方文档]` `[源码核实]`

围绕本项目 10 个核心前后端模块，我们对当前（2025/2026）Go 生态主流第三方库的维护活跃度、底层源码实现与工程边界进行了逐一核查：

| 模块职责 | 最终选定库 / 方案 | 被淘汰的同领域的备选库 | 选型依据与源码级避坑要点 |
| :--- | :--- | :--- | :--- |
| **1. 内嵌字幕全文检索**<br>*(对应 4.3 节 1/2/3-gram 位置索引)* | **`github.com/blevesearch/bleve/v2`**<br>*(最新 `v2.6.1`，Apache-2.0，默认 `scorch` 引擎 + `zapx` 段格式)* | • `blugelabs/bluge`（原作者分支项目，近两年提交停滞）<br>• `go-sqlite3` FTS5 `trigram`（不支持 1~2 字符检索，且无法暴露底层位置流算极大公共片段） | 1. **活跃度**：Bleve v2 由 Couchbase 团队及社区持续维护（LFX 健康度 84/100）`[官方文档]`。<br>2. **⚠️ 源码级避坑（极重要）**：查证 `bleve/v2/analysis/token/ngram/ngram.go` 源码发现，其内置 `NgramFilter` 切出的所有子 n-gram 均复用了父 Token 的同一个 `Position = 1` `[源码核实]`，会导致 `PhraseQuery` 位置连续判定失效！**必须自定义一个 20 行的 `RuneNGramTokenizer`（实现 `analysis.Tokenizer` 接口），按 `[]rune` 下标输出 `Position = i + 1`**。<br>3. **底层位置流读取**：通过 `index.Advanced()` 获取 `index.IndexReader` $\rightarrow$ 调用 `TermFieldReader(ctx, term, field, false, false, true)`，即可直接读取 `reader.Count()`（文档频率 DF）并通过 `Next(preAlloced)` 遍历 `TermFieldDoc.Vectors` 中的 `Pos / Start / End` `[源码核实]`，功能与 Java Lucene `PostingsEnum` 完全等价。 |
| **2. 字符归一化与繁转简**<br>*(对应 4.3.2 节)* | **`golang.org/x/text/unicode/norm`**<br>+ `//go:embed` 内嵌 OpenCC **`TSCharacters.txt` 单字表（取首候选，`map[rune]rune`）** | • `liuzl/gocc` / `longbridge/opencc` 默认 `t2s`（含 `TSPhrases.txt` 词组表）<br>• 单字等价类并查集坍缩 | **⚠️ 源码与词表实测核查（三难取舍）**：<br>1. **纯单字首候选（`TSCharacters.txt[0]`）已覆盖 99% 一简对多繁**：实测 `發/髮→发`、`後→后`、`乾/幹→干`、`復/複→复`、`裏/裡→里`、`臺/檯/颱→台`、`係/繫→系`、`鐘/鍾→钟`、`匯/彙→汇`、`麵→面` 的首候选已全部收敛到同一简体字 `[源码核实]`，且严格保持逐字上下文无关（100% 满足 4.3.7“任意原文子串必进第一档”属性测试）与简体 0 Misfire。<br>2. **为何否决“单字等价类坍缩”**：`TSCharacters.txt` 中有 71 个多候选字（含 `畫→画 划`、`像→像 象`、`鍊→炼 链`、`哩→哩 里`）`[源码核实]`，坍缩会导致简体高频字 `画=划`、`像=象`、`链=炼`、`哩=里` 合并而产生严重 Misfire。<br>3. **为何否决 `TSPhrases.txt` 词组表**：词组匹配依赖上下文边界，截断词组边界的子串（如从 `今天反覆測試` 截取 `覆測`，或从 `康乾盛世` 截取 `乾盛`）会使入库与查询转换不一致，直接打破 4.3.7 的属性测试。<br>4. **边界处理**：极少数“两个字在简体均独立存在、仅港台特定词用字不同”的情况（如港台写 `反覆/計畫/沈沒` vs 大陆写 `反复/计划/沉没`），跨写法检索时自然落入第二档（部分命中，如 `反复测试` 命中 `反`+`测试` 3/4 覆盖率），不在归一化层引入词典破坏子串不变性。 |
| **3. 向量数据库与 Go 客户端**<br>*(Qdrant `v1.19.2`)* | **`Qdrant`** (`Rust` 单二进制容器)<br>+ 官方 Go SDK **`github.com/qdrant/go-client`** (`v1.19.4`，Apache-2.0) | • **`Milvus` (`v2.6.14`)**：标准 Compose 需 `standalone + etcd + minio` 3 容器，必须 `LoadCollection` 驻留内存，且旧 `milvus-sdk-go/v2` 已废弃迁入主仓库 `milvus/client/v2`<br>• **`Weaviate` (`v1.37+`)**：Go SDK `v5.7.3` 仍以 GraphQL 为主（gRPC 搜索仅标为 Experimental）<br>• **`pgvector` (`0.8`)**：需额外部署 PostgreSQL，与现有 MySQL 8.0 双栈割裂<br>• **`Chroma`**：不支持嵌套数组 Metadata 且缺官方 gRPC Go SDK | 1. **轻量零依赖**：Rust 单容器空载内存仅 `~80MB`、空载 CPU `0%`，支持 `mmap` 按需读盘与 `v1.18/v1.19` 的 Scalar/Binary/TurboQuant 4-bit 量化 `[官方文档]`。<br>2. **Filterable HNSW**：将 Payload 倒排索引直接织入 HNSW 图遍历过程，按 `creator_id / platform / pub_ts` 过滤时不掉召回率。<br>3. **原生嵌套 JSON Payload**：直接存储多时间段数组 `intervals: [{start_sec, end_sec}]`，由 Go 端通过官方 Protobuf gRPC SDK 独占读写。 |
| **4. 对象存储客户端**<br>*(SeaweedFS)* | 标准库 **`net/http`** 轻量封装（80 行）<br>*(支持小文件批量预分配与大文件 `?cm=true` 分片清单)* | • `aws-sdk-go-v2` 走 S3 网关（增加额外协议转换层且无法直接用 Volume 级批量 `fid` 分配与原生 `ChunkManifest`） | 1. **小文件批量分配**：Master `GET /dir/assign?count=N&ttl=1d` 一次为去重后的关键帧预分配 $N$ 个连续 `fid`。<br>2. **大流分片断点续传（`?cm=true`）**：查证 SeaweedFS `weed/operation/chunked_file.go` 源码，Volume Server 原生支持 **`ChunkManifest`（`PUT /{fid}?cm=true&ttl=1d`）**`[源码核实]`：Go 按 `4MB` `Range` 分片拉取音视频流并各自上传为独立 Chunk `fid`（支持按分片断点续传），最后提交 `ChunkManifest` JSON 合成单一入口 `audio_fid / video_fid`；下游读取或 `DELETE` 该入口 `fid` 时，SeaweedFS 自动流式拼接或级联删除全部分片。<br>3. **⚠️ 双端 TTL**：`ttl=1d` 必须在 `/dir/assign` 和 `PUT` 上传时**同时传递两次** `[官方文档]`。 |
| **5. 关系型数据库访问**<br>*(MySQL 8.0)* | **`gorm.io/gorm`** (`v1.31.2`，可选配 `gorm.io/gen` `v0.3.29`) | • `entgo.io/ent`（图模型代码生成过重）<br>• `sqlc`（处理动态可选搜索过滤条件较繁琐） | 全库共 4 张表（`sys_user`、`creator`、`video_item`、`video_content`，主表与大文本字段 1:1 冷热分离，彻底砍掉每视频上千行的 `subtitle_segment` 碎片表）。`GORM` 支持 `AutoMigrate` 与动态条件拼接。 |
| **6. 消息队列与任务编排**<br>*(Go 独占生产与消费)* | **`RocketMQ 5.x`** (`Apache-2.0`)<br>• Go: `github.com/apache/rocketmq-clients/golang/v5` (`v5.1.4`)<br>*(Python 仅作纯 HTTP/gRPC 推理服务，无需接入 MQ)* | • `apache/rocketmq-client-go/v2`（旧 4.x Remoting 协议）<br>• `Kafka`（分区模型不适合作分钟级单条任务流控与任意精度定时延迟重试） | **✅ 已定案（Go 单端闭环编排）**：<br>1. **Go 独占消费与编排**：由 Go 统一拉取 RocketMQ 异步解析任务、按 Batch 调无状态推理接口并直接操作 MySQL/Bleve/Qdrant，省去跨语言 MQ 回执队列。<br>2. **原生任意精度定时/延迟消息**：遇源站 `-352` 或模型 API `429` 限流时一行代码设 `DeliveryTimestamp` 指数退避重试。<br>3. **`SimpleConsumer` 背压与按 Batch 续期**：Go 的视觉/ASR 消费者使用 `Receive(1, invisibleDuration)` 控制对推理端的并发度，每算完一个 Batch 调 `ChangeInvisibleDuration` 动态续期。<br>4. **版本与容器轻量化**：Go 锁定修复了 `Sign` 空指针的 `v5.1.4`；Docker 启用 `sh mqbroker --enable-proxy`（Local 同进程模式）`[官方文档]`。 |
| **7. 进程内 L1 缓存与并发原语** | • L1 缓存：**`github.com/maypok86/otter`**（或 `hashicorp/golang-lru/v2/expirable`）<br>• 并发：**`golang.org/x/sync/errgroup`** + **`singleflight`** + **`x/time/rate`** | **`github.com/dgraph-io/ristretto/v2`** | 实测基准表明 `ristretto` 在混合读写争用下因缓冲通道丢弃写入（drop writes），在小容量缓存（$< 10,000$ 条）上命中率显著退化；`otter`（无锁/低争用 `W-TinyLFU`）或带 TTL 的 `golang-lru/v2/expirable` 在吞吐与命中率上更稳定。并发编排与请求合并直接使用 Go 官方 `x/sync` 原语。 |
| **8. Web 框架与 LLM 总结 SDK** | • Web + SSE：**`github.com/gin-gonic/gin`**<br>• LLM SDK：**`github.com/openai/openai-go/v3`** (`v3.79.0`) | `gofiber/fiber`（底层基于 `fasthttp`，不兼容标准库 `net/http` 接口与上下文） | `Gin` 兼容标准 `net/http`，写 SSE 实时进度流极简；`openai-go/v3` 原生兼容 Go 1.27，支持自定义 `BaseURL`（无缝切换通义千问 / DeepSeek API）与 `ResponseFormatJSONSchema` 结构化输出。 |
| **9. 轻量前端技术栈**<br>*(`frontend/` 目录)* | **`Vue 3 + TypeScript + Vite + Tailwind CSS`**<br>*(零重型外设库：手写原生 `<canvas>` 矩形框选裁剪 + 原生 `EventSource` SSE)* | • `Next.js / Nuxt`（SSR 对独立 Go 后端纯属冗余）<br>• `vue-cropper`（已停更 2 年） / `react-easy-crop`（仅限固定视口头像裁剪）<br>• `@microsoft/fetch-event-source`（已冻结停更） | 前端仅承担归档浏览、上传与检索交互，不引入容易过时且增加包体积的第三方裁剪/SSE 封装库，直接用几十行原生 `<canvas>` 鼠标框选切 `Blob` 与浏览器原生 `EventSource` 实现。 |
| **10. 视频流解码与像素预筛**<br>*(Go `EXTRACT_FRAMES`)* | **轻量 Cgo 绑定 `libavformat + libavcodec + libavutil`**<br>+ **`unsafe.Slice` 零拷贝原位访问 `AVFrame->data[0]`** | • `os/exec` 调 `ffmpeg` 子进程（每次 `fork/exec` + 全帧强制 `YUV->RGB` 转换 + 内核管道二次拷贝）<br>• `asticode/go-astiav`（`v0.43.0` 强绑死 FFmpeg `n8.0`，且其 `FrameData.ToImage()` 内部调用 `av_image_copy_to_buffer` 强制深拷贝 `[源码核实]`） | H.264/H.265/AV1 解码出的原生 `AVFrame` 为 `YUV420P` 平面格式，其中 `frame->data[0]` **本身就是现成的全分辨率 8-bit 灰度亮度平面（Luma $Y$）**。Go 用 `unsafe.Slice` 直接原位映射 `data[0]` 计算黑屏方差、64-bit `dHash`（`math/bits.OnesCount64`）与 `32×32` 缩略图 `SSIM`：**对 70%~85% 被过滤的静止废帧实现 0 字节拷贝、0 次 `YUV->RGB` 转换与 0 Go 堆内存分配**；仅对留下的 15%~30% 有效帧在 `av_frame_unref` 前原位包装为 `image.YCbCr` 编码上传。 |

---

## 4. 核心算法与检索流水线设计

### 4.1 视觉流：“Go Cgo `libavcodec` 零拷贝像素预筛 + 向量空间 Medoid 代表帧聚簇”二级压缩

1. **第一级（Go 进程内 `libavcodec` 零拷贝解码、手动上传音轨剥离与 $Y$ 平面像素级预去重）**：
   * **进程内解码与手动上传音轨免重编码剥离（Stream Copy）**：
     * 平台自动抓取（`URL_FETCH`）拿到的天然是分离好的 `audio_fid` 与 360p `video_fid`（`EXTRACT_FRAMES` 与 `TRANSCRIBE_AUDIO` 可立即并行启动）；
     * 若为用户手动分片上传的音画合成文件（`FILE_UPLOAD` 的 `.mp4 / .mkv`，初始仅有 `video_fid` 而 `audio_fid` 为空），则先执行 `EXTRACT_FRAMES`：Go 在 `libavformat` 解复用循环（`av_read_frame`）中，顺手将音频流包（`AVMEDIA_TYPE_AUDIO`）免重编码（Stream Copy）剥离写入独立的轻量 `audio_fid`（仅数 MB）存入 SeaweedFS（`?ttl=1d`），剥离完成后立即投递 `TRANSCRIBE_AUDIO` 与 `EMBED_VISUAL` 并行执行，避免 Python ASR 服务拉取数百 MB 的完整视频文件。
     * 对视频流（`AVMEDIA_TYPE_VIDEO`）配置 `codecCtx->skip_frame = AVDISCARD_NONREF` 跳过非参考 B 帧，解码出原生 `YUV420P` 的 `C.AVFrame`。
   * **原位 $Y$ 平面像素级预筛（砍掉 70%~85% 静止冗余帧，0 字节拷贝、0 次 `YUV->RGB` 转换）**：
     * 在每次调用 `av_frame_unref(frame)` 之前，使用 `unsafe.Slice((*byte)(unsafe.Pointer(frame.data[0])), yStride*h)` 直接原位映射 `YUV420P` 的 **Luma $Y$（灰度亮度）平面**，依次执行三道微秒级 CPU 过滤：
       1. **废帧剔除**：计算 $Y$ 平面采样点亮度标准差，直接丢弃片头片尾纯黑屏、纯白转场帧；
       2. **连续静帧折叠（`64-bit dHash` + `32×32` 亮度块 `SSIM/L1` 差分）**：用 `math/bits.OnesCount64(prevHash ^ currHash)` 计算相邻帧汉明距离；若画面未发生实质变化（如同一页静止 PPT 停留 40 秒），直接将上一张保留帧的结束时间 `end_sec` 向后顺延，当前 `AVFrame` 直接 `unref` 释放（**全程 0 次 Go 堆分配、不转 RGB、不编码图片、不上传 SeaweedFS**）；
       3. **跨镜头完全重复画面预折**：若当前帧与本视频已保留帧的 `dHash` 完全一致且 `32×32` 亮度块误差低于阈值，直接合并时间段。
     * **有效关键帧零转换编码**：仅对通过预筛的 15%~30% 有效关键帧（一部 30 分钟视频通常仅剩 **30 ~ 80 张**），将 `frame->data[0..2]` 原位包装为 Go 标准库 `image.YCbCr` 结构体直接编码为 `.jpg / .webp`（总共仅 `~1MB`），通过 `/dir/assign?count=N&ttl=1d` 批量写入 SeaweedFS（与 `video_fid` 均在 `1 天 TTL` 期内保留供重跑复用，到期自动清理）。
   * **单帧时间跨度（避免单帧簇退化为 0 秒单点）**：第 $i$ 张候选帧代表的时间区间定义为 **$[t_i, \min(t_{i+1}, t_i + \Delta_{\max}))$**（其中 $\Delta_{\max}$ 为最大保底抽帧间隔，如 $5\text{s}$），连续静帧折叠时直接将该区间并入前序保留帧，确保哪怕某个簇仅含 1 张关键帧，也具备非零的有效持续时间段。
2. **第二级（Go 调 `EmbeddingProvider` 批量编码 + Go 内存高阈值 Medoid 代表帧聚簇）**：
   * 对第一级预筛留下的 $n$ 张有效关键帧（常规视频 $n \in [30, 80]$），由 Go 按 `EmbeddingProvider.MaxBatchSize()`（本地 GPU 为 `32` 张/批，百炼 API 为 `10` 张/批）调用 `EmbeddingProvider` 计算视觉向量 $\{v_0, v_1, \dots, v_{n-1}\}$（统一按选定 MRL 维度截断并做 L2 归一化，使 $\|v_i\|_2 = 1$）。
   * 在 Go 进程内使用**高余弦相似度阈值的近重复聚簇**（余弦相似度阈值 $\tau \in [0.90, 0.94]$，专门合并“像素略微晃动但语义相同的重复机位或局部小动画 PPT”，避免固定 $K$ 的 K-Means 强行合并不同镜头）：由于第一级已将帧数压缩至数十张，Go 内存中计算 $n \times n$ 余弦点积矩阵仅需不到 `0.1ms`（若遇数小时超长录像导致保留帧 $n > 2000$，则自动切换为增量在线阈值聚簇）。
   * **Medoid（中心代表帧）提取（摒弃算术均值质心 Mean Centroid）**：对每个簇 $C_k$，**不计算算术平均向量**（避免多帧平均造成局部小图表/文字特征被平滑稀释、以及产生现实中不存在的合成向量），而是直接选取**与簇内所有帧平均余弦相似度最高的那一张真实帧 $i^*$（即 Medoid）**：
     $$i^* = \arg\max_{i \in C_k} \sum_{j \in C_k} (v_i \cdot v_j), \qquad \mu_k = v_{i^*}, \qquad \text{rep\_sec}_k = t_{i^*}$$
     由于 $v_{i^*}$ 本身就是单张清晰真实画面的单位归一化向量（$\|v_{i^*}\|_2 = 1$），**既 100% 保留了单帧细粒度局部特征（对局部截图框选检索 `I-VG` 至关重要），又天然处于单位球面上无需二次归一化，还能自动避开镜头切换边缘带动态模糊的过渡帧**。
   * **多时间区间合并**：将该簇内所有帧的时间跨度 $[t_{i, \text{start}}, t_{i, \text{end}})$ 按相邻或间隔 $\le 1\text{s}$ 合并为连续时间段数组（允许一个代表帧挂载多个不连续的时间区间，自然压缩反复出现的机位或 PPT）：
     $$\text{intervals}_k = \big[[t_{\text{start}, 1}, t_{\text{end}, 1}], [t_{\text{start}, 2}, t_{\text{end}, 2}], \dots\big]$$
   * **写入向量库与 TTL 自动回收**：将 $(\text{video\_item\_id}, \mu_k, \text{intervals}_k)$ 写入 Qdrant 并将 `visual_status` 置为 `READY`；SeaweedFS 中的暂存文件在 `?ttl=1d` 有效期内保留供重跑复用，到期自动回收（详见 4.5）。

---

### 4.2 听觉流：CC 字幕与自建 ASR 双轨独立存储、单索引按 `track` 标记与互补导读

1. **为什么不论有无 CC 字幕，默认都跑自建 ASR 并独立存储？**
   * **平台 CC 字幕（`cc_subtitle_json`）与自建 ASR（`asr_transcript_json`）性质不同、高度互补**：
     * **平台 CC 字幕**：若视频存在原生 CC 字幕，在 `FETCH_MEDIA` 阶段即可拉取落库 `cc_subtitle_json`（人工校对的词汇准确，但**完全没有说话人声纹标签 `[S01] / [S02]`**，且部分视频的 CC 轨实为 BGM 歌词轨、后期吐槽注释或外语翻译轨）；
     * **自建 ASR（`FunASR / MOSS`）**：**无论该视频是否有 CC 字幕，入库时均默认执行 ASR 转写**（提取结构化的 `creator.name` 与 `video_item.tags_json` 作为 **Hotwords 热词**，产出带 `[S01]/[S02]` 说话人代号与毫秒时间戳的完整人声转写），独立存入 `asr_transcript_json`，随后在 `TRANSCRIBE_AUDIO` 阶段将 `cc_subtitle_json`（若有）与 `asr_transcript_json` 一起写入 Bleve 索引并更新 `norm_version`，两份数据并存、绝不互相覆盖。
2. **单 Bleve 索引内按 `track` 字段标记双轨独立文档（共享全库 IDF 基数，绝不跨轨缝合）**：
   * **单索引双轨独立文档**：`asr_transcript_json` 与 `cc_subtitle_json` 写入同一个内嵌 Bleve 索引实例 `./data/bleve/subtitles_v{norm_version}.bleve`，Document ID 分别为 `"{video_item_id}:asr"` 与 `"{video_item_id}:cc"`，并通过 `track` 字段（`"asr"` 或 `"cc"`）标记轨来源。
   * **为什么同库按 `track` 标记比拆成两个独立目录更合理？**
     1. **共享全库语料基数，防止 `cc` 稀疏导致 IDF 坍缩与跨库分数不可比**：全库 100% 的视频都有 ASR，但大量视频（无原生字幕视频、手动上传视频）没有 CC 字幕。若拆成两个索引，当仅少数视频有 CC 时，`subtitles_cc` 的总文档数 $N_{\text{cc}}$ 极小，会导致第二档 IDF 失真且与 ASR 索引的分数不在同一量纲；合在同一索引内，分子 $N$ 与分母 $\text{DF}$ 按相同比例缩放（$\log\frac{(1+p)V}{(1+p)\text{DF}} = \log\frac{V}{\text{DF}}$），既不扭曲词项相对稀缺度，又让 `cc` 与 `asr` 共享统一的 IDF 标尺，默认搜 `track = all` 只需跑 1 次查询；
     2. **杜绝跨轨张冠李戴**：`:cc` 与 `:asr` 依然是两个完全独立的 Bleve 文档；检索时支持按 `track = all`（不加 `track` 过滤）或 `track = asr | cc`（加 `track` 字段 `TermQuery` 过滤）查询，每条命中原样展示其真实轨来源（`[ASR · S01]` 或 `[CC]`），**绝不按时间戳重叠强行合并两轨或将 ASR 的说话人标签嫁接给 CC 文本**。
   * **按需 AI 总结时双轨互补**：当用户点击「生成 AI 导读」时，将 `asr_transcript_json`（提供 `[S01]/[S02]` 说话人归属与完整口播）与 `cc_subtitle_json`（若存在，提供准确专有名词写法）作为两份明确标注来源的上下文一并送入 LLM 互补生成摘要、章节与角色映射。
3. **SeaweedFS 音频流 TTL 期内保留复用**：
   * 拉取或用户上传剥离出的 `audio_fid` 写入 SeaweedFS 时携带 `?ttl=1d`，在 24 小时有效期内保留而不立即删除，方便在有效期内遇到异常时直接复用重跑 ASR 而无需重拉/重传音频流；到期后由 SeaweedFS 自动清理。
4. **按分 P 整体建倒排索引 + 内存 L1 缓存时间锚点二分（MySQL 为唯一事实源）**：
   * 每个索引内，单条字幕轨按时间顺序拼成一条归一化码点序列 `norm_seq` 作为 1 个 Bleve 文档（仅对 `g1 / g2 / g3` 建倒排，不在 Bleve 中重复存储原文或二进制锚点）；
   * Go 进程以 MySQL `video_content` 中的 JSON 为唯一事实源，按需构建并缓存在 `otter` L1 内存中的 `SubtitleDoc{NormSeq, CaseMask, Anchors(含 Spk/StartMs/EndMs), RawSegments}`（单视频仅 `~15KB`）；检索命中码点区间 `[pos_start, pos_end)` 后，直接在 Go 内存中对 `Anchors` 二分查找即可还原毫秒时间戳、说话人标签 `[S01]` 与原文 Snippet。检索方案详见 4.3。

---

### 4.3 字幕检索：不分词的字符 n-gram 位置索引（TBD-02 定案）

#### 4.3.1 设计目标
1. **字面命中必召回**：归一化后的 query 只要作为连续子串出现在所查字幕轨（`asr` 或 `cc`）的某个分 P 中，就必须返回，并排在所有非字面命中之前。
2. **整串未出现时仍可排序**：query 只有部分出现（片段换序、中间插字、多字少字）时，按片段稀缺度、覆盖率与距离排序。
3. **零语言资源维护**：不使用分词词典、词干规则、同义词表；新词新梗无需任何更新即可检索。
4. **中英文同一套规则**：汉字、字母、数字、符号、空格都按字符平等处理。与文字类型有关的只有两处：排版字符处理（4.3.2）与第一档的词边界特征（4.3.4）。原因是只有英文等文字在原文中用空格写出了词边界。

#### 4.3.2 索引文档与序列构造
* **文档单位**：在统一的内嵌 Bleve 索引（`subtitles_v{norm_version}.bleve`）中，**一个 Bleve 文档 = 一个分 P 的单条字幕轨（`docID = "{video_item_id}:{track}"`，`track` 取 `"asr"` 或 `"cc"`）**。不切时间窗口，"一处命中"的范围由匹配本身决定（见 4.3.4）。
* **字幕来源**：`asr_transcript_json` 写入 `"{video_item_id}:asr"` 文档，`cc_subtitle_json`（若有）写入 `"{video_item_id}:cc"` 文档；说话人标签等元数据不进入 `norm_seq` 匹配序列。
* **拼接**：字幕段按时间顺序拼接，段与段之间插入一个空白，再统一执行下面的归一化（中文段之间的空白会被删除，英文单词之间保留一个空格）。
* **归一化**（索引与 query 调用同一个函数）：
  1. NFKC（统一全角/半角）、大小写折叠、逐字繁转简（仅使用 OpenCC `TSCharacters.txt` 单字表首候选，不用任何词组表；已覆盖 `發/髮→发`、`復/複→复`、`後→后`、`乾/幹→干`、`裏/裡→里`、`臺/檯/颱→台` 等全部多对一繁简字，且严格保持逐字上下文无关与简体零误命中）、弯引号转直引号。
  2. 排版字符：
     * 中文标点（`。、「」《》…` 等），以及紧邻汉字的英文停顿标点（`, . ; : ! ?`、引号、括号），视为空白；
     * 空白：两侧最近的内容字符都不是汉字/假名时，压缩为一个空格；否则删除；
     * 其余符号一律是普通字符，原样保留：`C++`、`C#`、`Node.js`、`3.14` 不受影响；
     * 理由：字幕中的停顿标点和空格是字幕作者或 ASR 加上的排版，不是说出来的内容；若不统一，同一句话会因字幕排版不同而落入不同档位。
  3. query 额外去掉首尾的空白与停顿标点，保证"query 是原文子串 ⇒ 归一化后仍是归一化原文的子串"。
* **位置与时间锚点映射（Go 内存 `otter` L1 缓存二分，Bleve 仅作纯倒排索引）**：位置单位为归一化序列 `norm_seq` 的码点下标。拼接各时间段字幕时，**仅对归一化后非空（`seq_end > seq_start`，即过滤掉纯标点或纯空白行）的语段生成时间锚点** `{seq_start, seq_end, seg_idx, start_ms, end_ms, spk}`，从而保证 `anchors` 数组在 `[0, len(norm_seq))` 上严格单调递增且互不重叠。Bleve 仅索引 `g1/g2/g3`，而 `norm_seq`、`case_mask` 与 `anchors` 由 Go 从唯一事实源 MySQL `video_content` 解析后驻留于 `otter` L1 内存缓存（单分 P 仅 `~15KB`），命中位置 `[pos_start, pos_end)` 在 Go 内存中对 `anchors` 做一次二分查找即得精确毫秒区间、说话人 `spk` 与原文 Snippet（$\le 80$ 字）。

#### 4.3.3 索引结构
* `g1` / `g2` / `g3` 三个字段：分别存储序列中每个位置起始的 1/2/3-gram 及其位置（含偏移），不区分字符类型。
* n-gram 只是查找的加速路径，不是语义单位。只存 `g1`（单字 + 位置）在逻辑上已足以判定任意子串；`g2`/`g3` 把相邻关系预先物化，换取更短的倒排表和更有区分度的粗召回。
* **分词器实现（`blevesearch/bleve/v2`）**：
  * 自定义 20 行的 `RuneNGramTokenizer{N: n}`（实现 `analysis.Tokenizer` 接口），将归一化字符串转为 `[]rune`，对每个下标 $i \in [0, L-n]$ 输出 `Position = i + 1` 的 Token，并在字段映射上开启 `IncludeTermVectors = true` `[源码核实]`。（注：**严禁**使用 Bleve 内置的 `single` + `analysis/token/ngram` TokenFilter，因内置 Filter 会将所有子 n-gram 的 `Position` 全部赋为父 Token 的 `1` `[源码核实]`）。

#### 4.3.4 查询：两档排序
**第一档：字面命中**（归一化 query 整串出现在原文中）
1. query 长度为 1、2 时直接查 `g1`、`g2` 词项；长度 $\ge 3$ 时在 `g3` 上做位置连续的短语查询（相邻 3-gram 位置差为 1，等价于整串匹配）。
2. 取出全部出现位置，重叠或相邻的出现合并为一处。
3. 档内排序（只排序、不过滤）：
   * **词边界对齐**：仅当命中的首/尾字符是拉丁字母或数字时计算。紧挨着的字符不是字母或数字（汉字不算字母）即视为对齐。例如搜 `go`，独立的 `Go` 与 `用Go写` 排在 `good`、`algorithm` 之前。可选：原文中小写→大写的切换也视为边界（`CompletableFuture` 中的 `Future`）。命中首尾为汉字时不计算此特征。
   * 视频内出现次数等其他特征（待定）。
4. 已知局限：1~2 个汉字的 query（如 `神`）会命中大量 `精神`、`原神` 等位置。原文不含汉字词边界，档内无法靠文本区分，这是 query 本身信息量的限制。

**第二档：部分命中**（整串未出现；query 长度 $\le 2$ 时不启用）
1. **粗召回**：对 query 的 2/3-gram 做 OR 查询，取前 $C$ 个分 P。
2. **找片段**：在每个候选分 P 内，用 `g1` 位置找出 query 与原文之间所有极大公共片段（无法再向两侧延长的连续匹配）。
3. **片段权重**：取该片段字符串本身的 IDF（多少个分 P 含有这个子串），由索引现算，不依赖词典。片段越长，含它的文档越少，权重自然越高。IDF 低于阈值的片段不计分（压制零散单字母等噪声）。
4. **聚成"一处命中"**：原文中相互靠近的片段聚为一处，范围由距离决定而非预先切好。一处命中内每个 query 位置最多计一次（选一组在 query 上互不重叠、权重和最大的片段），防止重复文本（如"哈哈哈哈"）刷分。
5. **打分**：初始形式为"片段权重之和 × 覆盖率 × 距离衰减"；片段顺序与 query 一致时加分，逆序不淘汰（顺序约束只适用于单个连续片段内部）。
6. 与第一档命中重叠的位置不再重复输出。

**输出**：第一档在前、第二档在后。每条命中给出时间区间（命中起点所在字幕段的 `start_ms` 至终点所在字幕段的 `end_ms`）与原文 Snippet（$\le 80$ 字），其名次作为 4.4 融合中的 $r_{\text{sub}}$。

**示例**：
* `怎么玩原神` 对 `原神新手到底怎么玩`：第二档；命中 `原神`（稀缺）与 `怎么玩`（常见），顺序相反但距离近，得分高。对 `你怎么玩得这么菜`：只命中 `怎么玩`，得分低。"原神比怎么玩稀缺"来自片段本身的文档频率，而非词典。
* `future` 对 `CompletableFuture` 与 `completablefuture`：均为第一档，召回相同；前者在原文中有大小写切换，可获得边界加分。
* `configuring` 对原文 `configure`：第二档；公共片段 `configur` 覆盖 8/11，得分较高，英文词形变化因此获得部分容错。
* `原神 攻略`：归一化后为 `原神攻略`。原文中有该序列则为第一档；否则落入第二档，`原神` 与 `攻略` 各自作为片段计分，效果等同多关键词搜索。

#### 4.3.5 实现要点（Go + Bleve v2）
* **分工**：内嵌倒排库（**`bleve/v2`** `scorch` 引擎）负责存储 `g1/g2/g3` 倒排、第一档短语查询与第二档粗召回，并暴露候选文档内的词项位置流（通过 `indexReader.TermFieldReader` 读取 `TermFieldDoc.Vectors` `[源码核实]`）；Go 业务层负责归一化、第二档的极大公共片段计算与打分、位置到时间戳的映射。
* **片段 IDF 需自行计算**：Bleve 默认的短语打分使用组成词项 IDF 之和，而非短语自身的文档频率。精确值可通过短语查询匹配文档数现算并按 query 缓存；也可用片段内最稀有 n-gram 的 IDF 近似（由 `TermFieldReader.Count()` 直接读取 $O(1)$ 元数据，它是精确短语 IDF 的下界）。
* **query 限长**：精确计算时待查子串数随 query 长度平方增长，且布尔析取子句数受限，需截断过长 query（如上限 64 个码点）。
* **删除与更新**：按 `video_item_id` 删除或整篇替换文档（`bleveIndex.Delete(docID)` / `bleveIndex.Index(docID, doc)`，复用第 8 节的下架接口）。
* **规则版本**：索引元数据记录归一化与 n-gram 规则的版本号，版本变化时从 MySQL（`video_content` 中的 `asr_transcript_json` / `cc_subtitle_json`）流式读取全量重建。规则随代码发布变更、频率低，不同于词典需要随新词持续更新。
* **部署与进程内写入约束**：Bleve（`scorch`）底层 `boltdb` 文件锁为单进程独占写入；因此 Bleve 索引的写入与删除均由持有该索引句柄的 **Go 后端进程本身直接执行**（无需通过外部 MQ 绕一圈发给自己；若写入中途崩溃，进程重启时扫描 `cc_status / asr_status` 或 `norm_version` 落后的记录即可从 `video_content` 幂等自愈）。

#### 4.3.6 待实测参数 `[待本机验证]`
| 参数 | 说明 |
| :--- | :--- |
| n 的上限 | 3 为起点；影响索引体积与长 query 的速度 |
| 粗召回候选数 $C$ | 过小会漏掉第二档的好结果 |
| 片段权重的统计口径 | 默认按分 P 统计 DF；整段字幕较长，常见子串的 DF 容易饱和，备选按全库出现次数计算（不依赖文档划分） |
| 片段 IDF 计算方式 | 精确计数 vs 最稀有 n-gram 近似 |
| IDF 阈值、距离衰减函数、覆盖率权重 | 决定第二档的打分形状 |
| 第一档档内排序特征 | 边界对齐、大小写切换、出现次数的取舍与顺序 |
| query 长度上限 | 受布尔子句上限与计算量约束 |
| 索引体积与查询延迟 | 每个码点约产生 3 个 token |

#### 4.3.7 验证方法
1. **字面召回属性测试**：从已索引字幕中随机截取任意子串（包括跨字幕段、含符号的子串）作为 query，必须 100% 出现在第一档。
2. **归一化单元测试**：`原神，启动`、`原神 启动`、`“原神”启动` 归一化结果一致；`C++`、`C#`、`Node.js`、`don't` 保持不变；`用 Redis 做` 归一化为 `用redis做`。
3. **排序评测**：人工标注一组 query（新梗、半截词、带口水词的自然句、中英混合、英文词形变化），计算 MRR / nDCG@10，并检查跳转时间是否落在正确字幕段。

#### 4.3.8 被抛弃的方案与原因
字幕检索层被否决的 14 项方案（含词典分词、固定时间窗口、中英文分治、camelCase 拆分、MySQL ngram、ES/Meilisearch 等）已统一汇总至 **第 6.5 节**。

#### 4.3.9 不在本层解决的问题
拼写错误（第二档仅部分容错）、同义改写、跨语言（`死锁` / `deadlock`）、ASR 同音错字（`元神` / `原神`）、以及两个字在简体中均独立存在的异体用词习惯差异（如港台写 `反覆 / 計畫 / 沈沒` 对大陆写 `反复 / 计划 / 沉没`，跨写法检索时由第二档部分命中承接）。

---

### 4.4 检索与“时间轴展开 RRF（Unrolled Temporal RRF）”融合算法

系统**仅对画面建向量库、仅对字幕建全文倒排索引（不建字幕向量，不引入重型多模态 Reranker）**：

#### 路径 A：用户上传图片搜索（以图/裁剪子图搜画面）
1. Go 端对上传图片（或前端 `<canvas>` 框选裁剪出的局部子图）做尺寸规整与 SHA-256 哈希，先查缓存；未命中则调用 `EmbeddingProvider`（携带 `QUERY_IMAGE_TO_FRAME` 非对称子图定位 Task Prompt 与图片）生成查询向量 $q_{\text{img}}$。
2. 在 Qdrant `visual_frames_{modelSpaceId}` 中检索 Top-$K$ 视觉代表帧（Medoid）；对每个命中代表帧默认取其代表时刻所在的区间（其余重复出现的时间段折叠在附属字段 `other_intervals` 中，防止同一高频机位刷屏），并对同一视频内的命中做数量上限截断（Per-Video Cap）后返回。

#### 路径 B：用户输入文本搜索（跨模态搜画面 + 倒排搜台词）
1. **双路并发召回（`errgroup.WithContext` + `singleflight`）**：
   * **路 1（跨模态搜画面）**：调用 `EmbeddingProvider`（携带 `QUERY_TEXT_TO_FRAME` 任务 Prompt）将文本 Query 编码为向量 $q_{\text{text}}$（带 L1 `otter` + L2 `Redis` 缓存与 `singleflight` 合并），去 Qdrant 检索 Top-$K$ 视觉代表帧（排名记为 $r_{\text{vis}} \in \{1, \dots, K\}$）。
   * **路 2（字幕倒排检索）**：将文本 Query 送入内嵌 Bleve 索引（按 `track = all | asr | cc` 过滤，见 4.3），按“第一档字面命中 → 第二档部分命中”返回 Top-$M$ 个命中（每个命中带时间区间、所属轨标识 `track`、档位 `tier` 与查询覆盖率 $\text{cov} \in (0, 1]$，排名记为 $r_{\text{sub}} \in \{1, \dots, M\}$）。
2. **时间轴展开与防刷屏区间重叠 RRF 融合**：
   * **Step 1（单路基础分与字幕档位加权）**：
     * 视觉代表帧基础分：$S_{\text{vis}}(r_{\text{vis}}) = \frac{1}{k_0 + r_{\text{vis}}} \quad (k_0 = 60)$
     * 字幕命中基础分（防止第二档低覆盖率弱匹配靠虚高名次压过优质视觉结果）：
       $$S_{\text{sub}}(r_{\text{sub}}) = \frac{\alpha_{\text{sub}}}{k_0 + r_{\text{sub}}}, \quad \alpha_{\text{sub}} = \begin{cases} 1.2 & \text{（第一档：字面完整命中，优先置顶）} \\ 0.8 \times \text{cov} & \text{（第二档：部分命中，按覆盖率折减）} \end{cases}$$
   * **Step 2（同一视频分 P 内的时序碰撞合并）**：对于同一 `video_item_id` 下的视觉代表帧 $C_k$（挂载时间段集合 $\{W_{v,1}, W_{v,2}, \dots\}$）与字幕命中区间 $W_s = [s_s, s_e]$：
     * 若 $C_k$ 中存在某个子时间段 $W_{v,j} = [v_s, v_e]$ 与 $W_s$ 存在时间交集或边界距离 $\le \Delta t$（如 $3\text{s}$），则抽出该子时间段与 $W_s$ 合并为音画共振窗口 $W_{\text{merged}}$（跳转起点优先取字幕精确命中秒数 $s_s$），分数叠加并标记为 `BOTH_MATCH（音画双命中）`：
       $$S_{\text{total}} = S_{\text{vis}}(r_{\text{vis}}) + S_{\text{sub}}(r_{\text{sub}})$$
   * **Step 3（未碰撞代表帧防分裂刷屏与单视频去重）**：
     * **关键防刷屏规则**：若某个视觉代表帧 $C_k$（如整期视频反复出现 30 次的主讲人正机位）未与任何字幕命中发生碰撞，**绝不将其分裂为 30 个并列排名的独立结果**，而是仅保留 1 条代表窗口（挂载其余出现时间点作为折叠标签），得分为 $S_{\text{vis}}(r_{\text{vis}})$；
     * 最终按单视频最多展示前 $N$ 个高分片段（Per-Video Cap，如 $N=3$）进行全局排序，并由对应平台的 `Extractor.RenderJumpURL()` 渲染精确秒数跳转链接。

---

### 4.5 异步解析流水线、RocketMQ 5.x 编排、SeaweedFS 暂存与进度可视化

长视频解析链路横跨外部平台拉流、FFmpeg 解码抽帧、GPU 批量编码、ASR 转写、Bleve/Qdrant 建索引与 LLM 总结。为防止中途异常（GPU OOM、网络抖动、进程重启）导致任务从头重跑并触发 B 站/YouTube `-352` 风控，系统采用 **“并行分支状态机 + RocketMQ 5.x + SeaweedFS 带 TTL 暂存 + SSE 实时进度推送”** 架构：

#### 4.5.1 RocketMQ 5.x、Go 总控编排与 Python 纯无状态推理服务的职责边界
1. **Go 独占任务消费与存储编排，Python 仅作 100% 纯粹的无状态推理服务（Inference Server）**：
   * **Python 推理端 (`python/`)**：**不连接 RocketMQ、不连接 MySQL / Redis / Bleve / Qdrant**，不包含任何业务状态机逻辑。仅对外暴露无状态的 **Embedding 推理接口**与 **ASR 转写接口**（与云端在线模型 API 完全同构）。
   * **Go 核心后端 (`golang/`)**：作为**唯一的 RocketMQ 生产者与消费者**，独占全部业务编排与持久化存储访问：
     * 消费 `FETCH_MEDIA`：调 `Extractor` 拉取封面（存入 SeaweedFS 永久 `cover_fid`）、拉取原生 CC 字幕（若有则存入 MySQL `cc_subtitle_json`，无则置 `cc_status = 'NONE'`）、按 `4MB Range` 分片拉流写入 SeaweedFS（`?cm=true&ttl=1d`）；
     * 消费 `EXTRACT_FRAMES`：Cgo `libavcodec` 零拷贝映射 $Y$ 亮度平面预筛，将留下的 30~80 张关键帧写入 SeaweedFS（若为手动上传的音画合成文件：当 `cover_fid == ''` 时自动取首张非黑屏关键帧写入永久 `cover_fid`，并将 `AVMEDIA_TYPE_AUDIO` 音轨包 Stream Copy 剥离为独立的轻量 `audio_fid`）；
     * 消费 `TRANSCRIBE_AUDIO`：提取 `creator.name + tags_json` 作为热词调用 Python 无状态 ASR 接口拿到转写结果，在 Go 进程内落库 MySQL `asr_transcript_json`，并将 `cc_subtitle_json`（若有）与 `asr_transcript_json` 通过 `bleve.Batch` 一起写入内嵌 Bleve `"{id}:cc"` 与 `"{id}:asr"` 文档，更新 `norm_version = CurrentNormVersion`；
     * 消费 `EMBED_VISUAL`：Go 按 `EmbeddingProvider.MaxBatchSize()`（本地 GPU 为 32 张/批，百炼 API 为 10 张/批）调用 `EmbeddingProvider` 拿到向量，在 Go 进程内保存 Batch 分片、调 `ChangeInvisibleDuration` 续期、推 SSE 进度，全部 Batch 完成后**直接在 Go 内存中执行高阈值 Medoid 代表帧折叠与 `intervals` 合并（几十个向量算余弦点积耗时 `< 0.1ms`）**并批量 `Upsert` 到 Qdrant；
     * 消费 `GENERATE_SUMMARY`（用户按需触发）：读取 `creator.name + title + description + asr_transcript_json + cc_subtitle_json` 调 LLM API 一次性生成全文摘要、章节时间轴与 `speaker_map_json` 落库。
   * **同步幂等下架删除（无需绕行 MQ）**：删除归档视频（仅允许删除非 `PROCESSING` 的终态视频，否则返回 `409 Conflict`）由 Go 在 HTTP 接口内直接同步幂等执行：**先依次删除内嵌 Bleve 索引文档（`"{id}:asr"` 与 `"{id}:cc"`）、Qdrant 向量（按 `video_item.visual_model` 对应 Collection 的 `video_item_id` Filter 删除）及 SeaweedFS 封面与残留临时 `fid`，全部成功后再物理删除 MySQL `video_content` 与 `video_item` 记录**（因前序删除均幂等，若中途报错 MySQL 记录仍在，再次请求即可完整清理）。
2. **`SimpleConsumer` 算力背压与按 Batch 续期**：Go 的 `EMBED_VISUAL` 和 `TRANSCRIBE_AUDIO` 消费者使用 `SimpleConsumer` 控制并发度（匹配 Python 推理端算力），每完成 1 个视觉编码 Batch 后由 Go 调用 `ChangeInvisibleDuration` 延长消息不可见时间并上报进度。
3. **原生定时消息指数退避与死信兜底（DLQ）**：遇到源站 `-352` 或模型 API `429` 限流时，投递带 `DeliveryTimestamp` 的定时重试消息；超过最大重试次数自动进入死信队列标记为 `FAILED`（用户可在界面直接手动补传关联本地音视频文件继续完成索引）。
4. **SeaweedFS 封面永久存储、临时流分片续传（`?cm=true`）与 `1 天 TTL` 保留复用（`?ttl=1d`）**：
   * **视频封面永久保存**：每个归档视频的封面压缩为 `~20KB` `.webp` 存入 SeaweedFS（**不带 TTL**，记入 `video_item.cover_fid`）。
   * **临时产物在 `1 天 TTL` 有效期内保留复用，到期自动清理**：所有音视频流（`audio_fid / video_fid`）、去重关键帧与 Batch 分片均携带 `?ttl=1d` `[官方文档]`。当次任务完成后在 1 天 TTL 期内保留，方便用户在有效期内无需重传/重拉即可直接复用重跑，到期后由底层 Volume 自动回收。

#### 4.5.2 归档入库四步流水线与“按需触发 AI 总结”分离设计

> **关键业务规则**：
> 1. **入库自动构建双路索引（不论有无 CC 默认均跑 ASR 并存）**：导入或上传视频时，系统自动拉取 CC 字幕（若有）并同时跑 ASR 转写与画面向量索引；
> 2. **AI 结构化总结（`GENERATE_SUMMARY`）由用户按需触发（On-Demand）**：入库时不自动调用 LLM（`summary_status` 初始为 `NONE`），仅当用户在视频详情页点击「生成 AI 导读」时才按需投递 `GENERATE_SUMMARY` 任务。

| 任务阶段 Tag | 触发方式与执行主体 | 执行动作 | 落盘与暂存位置 | 异常中断与重跑恢复行为 |
| :--- | :--- | :--- | :--- | :--- |
| **`FETCH_MEDIA`** | **`URL_FETCH` 入库自动触发**<br>Go 消费 | 调 `Extractor` 拉取元数据、封面（转存为永久 `cover_fid`）与原生 CC 字幕（若有则写 MySQL `cc_subtitle_json`，无则置 `cc_status = 'NONE'`）；按 `4MB Range` 分片拉取纯音频流与低清纯画面流，合成 `?cm=true&ttl=1d` 清单，置 `media_status = 'READY'` 并并行投递 `EXTRACT_FRAMES` 与 `TRANSCRIBE_AUDIO` | 封面入 **SeaweedFS (永久)**；CC 原文入 **MySQL**；音视频流写入 **SeaweedFS (`?ttl=1d`)** | **分片续传 + 支持手动补传关联**：网络中断从断点 Chunk 续传；若源站风控无法拉流（`media_status = 'FAILED'`），用户可在界面对该条目手动分片上传本地文件（保留已抓封面与 CC）继续后续流程 |
| **`EXTRACT_FRAMES`** | **`FETCH_MEDIA` 完成后**<br>*(或前端手动分片上传 `complete` 后)*<br>Go 消费 | 从 SeaweedFS 流式读取 `video_fid`，Cgo `libavcodec` 零拷贝映射 $Y$ 亮度平面执行 `黑屏剔除 + dHash/SSIM` 过滤 70%+ 静帧，仅编码保留的 30~80 张关键帧及 `manifest.json`（若为手动上传单文件：当 `cover_fid == ''` 时取首张有效帧存为永久 `cover_fid`，并免重编码剥离音轨生成 `audio_fid` 后并行投递 `TRANSCRIBE_AUDIO` 与 `EMBED_VISUAL`） | 去重后的 30~80 张关键帧（共 `~1MB`）、清单（及剥离出的 `audio_fid`）写入 **SeaweedFS (`?ttl=1d`)** | 后续模型推理挂掉或 TTL 期内重跑时，直接复用已落盘的 `manifest_fid`、`audio_fid` 或 `video_fid` |
| **`TRANSCRIBE_AUDIO`**<br>*(分支 1：字幕路)* | **音频流就绪后自动触发**<br>Go 消费 $\to$ 调 Python ASR 接口 | **不论是否有 CC 字幕均执行**：Go 传 `audio_fid` 与 `creator.name + tags_json` 热词调 Python ASR 接口 $\rightarrow$ 落库 `video_content.asr_transcript_json` $\rightarrow$ **将 `cc_subtitle_json`（若有）与 `asr_transcript_json` 通过 `bleve.Batch` 一次性写入内嵌 Bleve `"{id}:cc"` 与 `"{id}:asr"` 文档**，成功后更新 `asr_status = 'READY'`（若有 CC 则置 `cc_status = 'READY'`）与 `norm_version = CurrentNormVersion` | 双轨字幕原文存 **MySQL**；在单 **Bleve** 索引中以 `:cc` / `:asr` 及 `track` 字段统一建档；`audio_fid` 在 `1d TTL` 内保留复用 | 若 TTL 期内需重跑 ASR，直接复用 SeaweedFS 中的 `audio_fid`；若归一化规则升级，直接从 `video_content` 的两份 JSON 一起幂等重建 |
| **`EMBED_VISUAL`**<br>*(分支 2：画面路)* | **`EXTRACT_FRAMES` 完成后自动触发**<br>Go 消费 $\to$ 按 Batch 调 `EmbeddingProvider` | Go 按 `MaxBatchSize()`（本地 32 张/批，百炼 10 张/批）调 `EmbeddingProvider` 算向量 $\rightarrow$ Go 内存执行高阈值 Medoid 代表帧折叠 $\rightarrow$ 先按 `Filter(video_item_id)` 清理旧点再批量 `Upsert` 到 Qdrant | 每算完 1 批将向量分片写回 **SeaweedFS (`?ttl=1d`)** 并用 `JSON_SET` 更新 `done_batch_fids`；入 **Qdrant** 后置 `visual_status = 'READY'` 与 `visual_model` | 若长视频算到第 `5/8` 批时限流或超时，重试时检测到前 4 批分片已存在，**直接从第 5 批继续算** |
| **`GENERATE_SUMMARY`** | **用户按需触发 (On-Demand)**<br>Go 消费 | 用户在详情页点击「生成 AI 导读」（需 `asr_status` 或 `cc_status` 已 `READY`）：Go 读取 `creator.name + title + description + asr_transcript_json + cc_subtitle_json` 互补参考，调 LLM 一次性生成全文摘要 `overall_summary`、章节时间轴 `chapters_json` 与角色实名映射 `speaker_map_json` | 写入 **MySQL `video_content`**（未触发前此三列均为 `NULL`），`summary_status` 由 `NONE -> PROCESSING -> READY` | 按需单独触发或重新生成，完全不影响归档入库流水线；`speaker_map_json` 为 `NULL` 时前端展示原始 `[ASR · S01]` |

---

## 5. 待讨论与待拍板的设计决策（Open Decisions / TBD）

| 编号 | 决策项 | 备选方案对比 | 当前倾向 / 待确认点 |
| :--- | :--- | :--- | :--- |
| **TBD-01** | **多模态与语音模型选型** | **视觉 Embedding**：通过 `EmbeddingProvider` 接口静态配置绑定（本地 GPU 部署 **`tencent/WeMM-Embedding-2B`**，无本地 GPU 环境可配硅基流动 **`Qwen/Qwen3-VL-Embedding-8B`** 或百炼 **`qwen3-vl-embedding`** API，由 `video_item.visual_model` 做版本失效标记）；**不引入独立 OCR 模型**。<br>**语音 ASR/分离**：不论有无 CC 字幕默认均跑 **`FunASR`（`SenseVoice/Paraformer + CAM++` 或 `MOSS-Transcribe-Diarize 0.9B`）** 并与平台 CC 字幕双轨独立存储、按 `track` 独立建档。 | **✅ 已拍板（Decided）** |
| **TBD-02** | **字幕检索（倒排索引）方案** | Go 内嵌 **`blevesearch/bleve/v2`**，自定义 20 行 `RuneNGramTokenizer` 构建字符 1/2/3-gram 位置索引（不分词、不用词典）；单索引 `subtitles_v{norm_version}.bleve` 内以 `docID = "{video_item_id}:{track}"` 及 `track` 字段（`cc \| asr`）标记双轨独立文档，共享全库 IDF 基数且绝不跨轨时间重叠缝合。详见 4.3 及第 6.5 节。 | **✅ 已拍板（Decided）**；参数待实测（见 4.3.6） |
| **TBD-03** | **存储与消息队列中间件选型** | **关系库**：`MySQL 8.0` (`GORM v1.31.2`)；**向量库**：`Qdrant` (`qdrant/go-client v1.19.4`)；**对象存储**：`SeaweedFS`（永久保存封面 `cover_fid`，音视频流与抽帧带 `?ttl=1d` 在有效期内保留复用、到期自动清理）；**消息队列**：`RocketMQ 5.x`（由 Go 端独占生产与消费，Python 仅作无状态推理服务）。 | **✅ 已拍板（Decided）** |
| **TBD-04** | **视频归档入库方式与配额** | 支持 **① 外部链接自动抓取**（通过平台 `Extractor` 分析/拉取/渲染，手动勾选上限 N 期）与 **② 用户手动分片上传视频并绑定外部链接/创作者（含新建条目与对已有条目补传关联）** 双模式。 | **✅ 已拍板（Decided）** |
| **TBD-05** | **AI 总结与说话人角色实名推断（按需触发）** | 从自动入库流水线剥离，改为**用户在详情页按需触发（On-Demand）**：Go 端同时读取 `asr_transcript_json` 与 `cc_subtitle_json` 互补参考，采用 `openai-go/v3` 调 OpenAI 兼容接口一次性生成全文摘要、章节提纲及 `speaker_map`。 | **✅ 已拍板（Decided）** |
| **TBD-06** | **关键帧抽样与聚类超参数** | 1. Cgo `libavcodec` $Y$ 平面 `dHash` 汉明距离与 `SSIM` 静帧折叠阈值；<br>2. Medoid 代表帧聚簇的余弦相似度合并阈值 $\tau$（初步拟定 `0.90 ~ 0.94`）。 | 属于经验参数，`[待本机验证]`，需拿 3~5 个典型视频实测调优。 |
| **TBD-07** | **前端技术栈与核心交互实现** | **`Vue 3 + TypeScript + Vite + Tailwind CSS`**，以“创作者与视频归档库”为主体视图，手写原生 `<canvas>` 鼠标矩形框选裁剪、`File.slice()` `4MB` 分片断点续传及原生 `EventSource` SSE 进度监听（砍掉鸡肋的 `videoshot` 雪碧图预览）。 | **✅ 已拍板（Decided）** |

---

## 6. 被否决的方案与设计取舍汇总（Rejected Alternatives & Design Trade-offs）

本节按系统的 6 个技术层次，集中列出所有在调研与推演中被否决（或降级为非主力）的方案及其具体淘汰原因。

### 6.1 外部平台接入与音视频采集层

| 被否方案 | 淘汰原因 | 当前定案 |
| :--- | :--- | :--- |
| 下载完整的高码率音视频合成文件（`.mp4` / `.flv`） | 视频流体积大，而 ASR 只需音频、抽帧只需低清画面；下载完整高清合成流浪费数倍带宽与磁盘 I/O | 各平台 `Extractor` 解析分离流：ASR 只拉纯音频流，抽帧只拉 360p 最低清晰度纯画面流 |
| 在 `creator` 表与 `video_item` 表上同时定义 `platform` 列，或将 `platform` 锁死为 `BILIBILI \| YOUTUBE \| LOCAL` 枚举 | 1. 父表与子表同时存 `platform` 违反第三范式（3NF），极易产生“UP主平台与视频平台不一致”的数据打架；<br>2. 系统不长期存原视频，叫 `LOCAL` 严重误导；且锁死枚举无法支持用户手动上传抖音/播客等任意其它平台的视频归档 | `platform` 作为开放字符串（如 `bilibili` / `youtube` / `other`）**仅挂在 `creator` 账号表上**，`video_item` 通过 `creator_id` 继承所属平台，自身不重复存 `platform` |
| 引入原平台进度条雪碧图（B 站 `videoshot` / YouTube `storyboard`）做命中帧缩略图预览 | 1. 平台雪碧图每隔 5~10 秒才粗略截一帧，与实际命中的 PPT/画面秒数经常错位；<br>2. B 站部分视频无 `videoshot` 且有防盗链，YouTube `storyboard` 携带 `sqp/sigh` 加密签名几小时即 `403` 过期，而手动上传或 `other` 平台视频根本没有雪碧图 | 彻底砍掉 `videoshot / storyboard` 机制；统一由 `Extractor` 下载视频封面（手动上传则取首张非黑屏关键帧）永久存入 SeaweedFS `cover_fid` |
| 只要检测到视频网站有原生 CC/AI 字幕就跳过下载音频流与自建 ASR，或把 CC 字幕与 ASR 塞进同一列互相覆盖 | 1. 平台字幕完全没有说话人声纹分离标签（`[S01]/[S02]`），跳过 ASR 会导致多说话人角色映射彻底失效；<br>2. 平台通用自动字幕未注入领域热词，专有名词同音错字多，且部分 CC 轨实为歌词轨；<br>3. 若入库完即删音频流，事后根本无法“随时无流重跑 ASR” | **不论有无 CC 字幕，入库时默认一律拉取音频流跑自建 ASR（热词+声纹分离）**；在 `video_content` 中独立存储 `cc_subtitle_json` 与 `asr_transcript_json`，并在 Bleve 索引中以 `:cc` / `:asr` 独立建档 |
| 直接用 HTTP 客户端裸爬 YouTube 页面，或让 `yt-dlp` / `BBDown` 直接黑盒落盘下载音视频文件 | 1. 裸爬 YouTube 极易触发机器人校验与动态 JS `signatureCipher` 失败；而让外部工具直接下载落盘到本地目录则无法接入 Go 统一的 `4MB Range` 分片断点续传与 SeaweedFS `?cm=true` 清单；<br>2. 经查证 **`nilaoda/BBDown`**（C# 命令行工具）源码与 `json-api-doc.md`：`BBDown` **不支持**类似 `yt-dlp -J` 的结构化 JSON 直链导出（其 `--only-show-info` 仅打印人类可读的控制台文本，而 `BBDown serve` 模式仅支持将文件黑盒下载到本地磁盘 `WorkDir`，不暴露分 P 列表、字幕 JSON 或 DASH `baseUrl`）；且 B 站 Web 端 WBI 签名本身仅为固定的 64 位重排表 + `MD5`（Go 标准库 35 行代码即可原生实现） | • **YouTube**：将 `yt-dlp --dump-single-json --skip-download` 封装为 `YouTubeExtractor` 内部直链解析器；<br>• **Bilibili**：`BilibiliExtractor` 直接用 Go 标准库 `net/http` + 原生 WBI 签名请求 5 个 JSON 接口；<br>• 两平台拿到解密/签名后的 CDN 直链后，统一交由 Go 按 `4MB Range` 分片拉取直传 SeaweedFS |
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
| 不同 Embedding 模型（如 `Qwen3-VL-8B` vs `2B` vs `WeMM-2B`）向量混存，或支持“运行时动态切换（Runtime Switching）嵌入模型” | 1. 即使同系列 `8B` 与 `2B` 均用 MRL 截断至 256 维，因独立训练存在正交旋转不确定性，向量空间完全不兼容；<br>2. 视觉路的视频流与抽帧在 SeaweedFS 仅保留 `1 天 TTL`，若在运行期动态切换模型，历史归档视频的视觉向量将全部失效且无法像字幕那样从 MySQL 文本自动重建 | 采用 **启动配置静态绑定 `EmbeddingProvider` + `video_item.visual_model` 失效标记机制**（若更改配置模型，历史不一致条目自动标记为 `OUTDATED`） |
| 盲目假设 `WeMM-Embedding-2B` 有公有云 Serverless API，或用 OpenAI `/v1/embeddings` 格式直接调阿里云百炼多模态向量 | 1. 经查证，`WeMM-Embedding-2B` 目前无公有云按量付费 API，仅支持本地 GPU（`vLLM --runner pooling` / `Xinference`）部署（在线 Serverless 可选硅基流动 `Qwen/Qwen3-VL-Embedding-8B` 或百炼 `qwen3-vl-embedding`）；<br>2. 百炼多模态向量不支持 OpenAI 兼容接口，且单次请求硬限制最多 **10 张图片**（超 10 张直接报 `400`）`[官方文档]` | 在 Go `EmbeddingProvider` 接口中显式定义 `MaxBatchSize()`（本地 `vLLM` 返回 `32`，百炼返回 `10`），并在各自 Provider 内封装原生请求格式与 `Task Prompt` 注入逻辑 |
| 采用 `CC-BY-NC-4.0` 等限制性协议的模型（如 `jina-embeddings-v5-omni`） | 带有非商业限制条款，存在开源合规瑕疵 | 全链路模型统一限定为 **Apache-2.0** 协议 |

### 6.3 音频表征与语音转写分离层（ASR & Diarization）

| 被否方案 | 淘汰原因 | 当前定案 |
| :--- | :--- | :--- |
| 直接对音频流计算 Audio Embedding 向量（如 `CLAP`、`LCO-Embedding-Omni`、`Ovis-Omni` 音频塔）来检索台词 | 1. MAEB / MMEB-Audio 榜首模型在跨模态音频检索上准确率仅 `30% ~ 50%`，且单次音频上限仅 30 秒 `[榜单实测]`；<br>2. 音频向量无监督聚类几乎失效（MAEB `Clust` 榜首仅 `1.7%`，最高 `CLAP` 仅 `22.7%`），无法做质心压缩；<br>3. 声学特征（BGM、环境音、音色）与精确词汇语义冲突，无法精确定位专有名词与报错码 | 听觉流一律走“平台字幕 / ASR 转写为精确文字 $\rightarrow$ 字符位置倒排索引”，不建音频向量 |
| 传统 `Whisper-Large-v3 + pyannote.audio` 级联方案 | 中文测试集字错率（`CER` `12.15%`）劣于 `SenseVoice-Small`（`7.81%`）与 `Paraformer-zh`（`9.89%`）`[官方文档]`；纯 CPU 推理极慢（RTF `> 1.50`）；且无原生说话人分离，外挂 `pyannote` 在长播客中易发生跨窗口说话人漂移 | 统一通过 `FunASR` 封装双引擎：`SenseVoice/Paraformer + CAM++` 与 `MOSS-Transcribe-Diarize 0.9B` |
| 在 `MOSS-Transcribe-Diarize` 前外挂外部 VAD 将长音频预先切碎 | `MOSS-Transcribe-Diarize` 依赖 128K 上下文结合语义与音色维持全局说话人标签（`[S01]/[S02]`）一致；外部 VAD 切碎音频会破坏跨片段的说话人身份连续性 `[官方文档]` | 调用 `MOSS` 时整段喂入（支持最长 90 分钟音频），仅在非自回归 `SenseVoice/Paraformer` 管线中使用 `FSMN-VAD` |
| 在纯 CPU 环境下强跑自回归 `MOSS-Transcribe-Diarize` | 受限于自回归逐 Token 解码，8 线程 CPU 上 PyTorch RTF 为 `1.23`、`ggml` 移植版 RTF 为 `0.55 ~ 0.78`，且耗时随音频长度非线性增长 `[社区资料]` | 纯 CPU 环境部署时直接配置非自回归 `SenseVoice-Small / Paraformer + CAM++`（CPU 10x~21x 实时速度） |

### 6.4 视觉抽帧与向量空间压缩层

| 被否方案 | 淘汰原因 | 当前定案 |
| :--- | :--- | :--- |
| 固定每秒均匀抽帧并逐帧原样写入向量库，或在全部抽帧算完 GPU Embedding 后再去重 | 1. 口播、PPT 教程等视频存在 70%+ 连续静帧，若不加过滤直接送去算 Embedding 会白白浪费 70% 以上的 GPU 算力或 API 额度；<br>2. 通过 `os/exec` 调 `ffmpeg` 子进程每次需 `fork/exec`、强制全帧 `YUV->RGB` 转换与内核管道二次拷贝 | 第一级在 Go 进程内用 **Cgo `libavcodec` + `unsafe.Slice` 零拷贝原位读取 `YUV420P` 的 $Y$ 亮度平面**，通过 `黑屏剔除 + dHash + SSIM` 在算 Embedding 前直接过滤掉 70%~85% 静帧；第二级再对跨镜头重复机位做高阈值 Medoid 折叠 |
| 固定簇数 $K$ 的 K-Means 聚类 | 不同时长（3 分钟 vs 2 小时）与不同类型（单机位口播 vs 高频切换混剪）视频的真实镜头数差异极大，无法预设固定 $K$ | 采用基于高余弦相似度阈值 $\tau \in [0.90, 0.94]$ 的近重复层次聚簇（超长视频切换为增量在线阈值聚簇） |
| 对簇内多帧向量求算术均值质心（Mean Centroid / Mean Pooling）再重归一化作为簇向量 | 1. **局部特征平滑稀释（Feature Dilution）**：当主讲人走动或 PPT 局部弹窗变化时，求算术均值会把角落的小图表、报错代码等局部高频特征稀释模糊掉，严重损害局部裁剪子图检索（`I-VG`）精度；<br>2. **合成幽灵向量**：均值向量不对应任何一帧真实画面，且多个单位向量的算术均值模长严格 $<1$，需额外重归一化 | 采用 **Medoid（中心代表帧选择）**：直接选取簇内与其余帧平均余弦相似度最高的那一张真实帧向量 $v_{i^*}$ 入库（保留 100% 单帧细粒度特征、天然单位长度无需重归一化、自动避开镜头边缘动态模糊帧） |
| 每个视觉代表帧仅记录单一连续时间区间 `[start_sec, end_sec]` | 教程或访谈视频经常在“主讲人机位”与“PPT 画面”之间反复横跳；单区间会把中间穿插的无关画面全部包裹进去，导致跳转时间失真 | 每个代表帧挂载不连续的多时间段数组 `intervals: [[t1, t2], [t3, t4], ...]` |

### 6.5 字幕检索与倒排索引层

| 被否方案 | 淘汰原因 | 当前定案 |
| :--- | :--- | :--- |
| `LIKE '%q%'` 全表扫描 | 无索引加速、无相关性排序，且完全不支持整串未出现时的部分命中 | Go 内嵌 Bleve v2 1/2/3-gram 位置索引 + 两档打分 |
| 词典分词（IK / Jieba / SmartCN）作为索引召回单位 | 入库与查询切分不一致就会漏召回（如 `小黄龙` 被切为 `小 / 黄龙`，搜 `小黄` 即漏）；互联网新梗新词层出不穷，静态词典永远滞后，且每次更新词典都必须把全库历史视频字幕推倒重建索引才生效 | 彻底摒弃分词词典，按归一化码点序列构建无先验的字符 n-gram 位置索引 |
| 词典分词作为额外加分字段 | 其唯一价值（识别多字组合的稀缺度）已由第二档直接从语料统计的“极大公共片段 IDF”自然取代，保留词典只增加维护负担 | 不维护词典字段；直接用短语查询匹配文档数或 `TermFieldReader.Count()` 最稀有 n-gram 计算片段 IDF |
| 固定时间窗口作为检索文档（如 20 秒窗口、5 秒重叠） | 字幕属于分 P 整体，人为切窗口会导致长于重叠区的 query 在跨边界处漏召回；窗口重叠还会导致同一处命中重复出现并扭曲 DF 统计 | 一个分 P 的完整字幕作为一个 Bleve 文档；“一处命中”的时间范围由匹配结果本身动态决定 |
| 中英文分治规则（中文“单字+二元组”、英文“整词+三元组”） | 统一的 1/2/3-gram 已完全覆盖；英文整词字段提供的“整词 DF”与“词边界”已分别被片段 IDF 与第一档词边界对齐特征取代；且英文若只建三元组会导致 `Go`、`AI` 等两字母 query 无法检索 | 中英文、数字、符号共用同一套 1/2/3-gram 规则，仅在第一档排序时检查拉丁字母/数字的天然词边界 |
| camelCase 驼峰拆分召回 | 依赖原文大小写书写习惯，若字幕原文为全小写 `completablefuture` 则拆不出 `future`，导致同一个字符序列因大小写不同而漏召回 | 召回层统一靠小写化后的连续子串匹配（100% 召回），原文小写$\to$大写切换仅作为第一档排序加分项 |
| 英文词干提取（Stemming） | 属于语言规则先验；第二档的极大公共片段匹配（如 `configuring` 与 `configure` 共享 8 字符片段 `configur`）已天然提供大部分词形容错 | 不引入词干提取器 |
| 逆序（负位置距离）直接淘汰 | 顺序约束只在单个连续片段内部成立；query 的不同片段在原文中换序极其常见（如搜 `怎么玩原神`，原文为 `原神新手到底怎么玩`） | 片段内部要求连续保序，不同片段之间允许换序（正序仅作加分项，逆序不淘汰） |
| 仅存单字（`g1`）+ 位置 | 逻辑上虽足以判定任意子串（未被原理性否定），但常用单字倒排表过长，第二档粗召回缺乏区分度 | 增加 `g2 / g3` 作为相邻关系的预物化加速层（`g3` 是否保留待基准测试最终确认） |
| MySQL `FULLTEXT` + ngram parser | `ngram_token_size` 为只读启动参数，全局只能取固定一个 $n$ `[官方文档]`；且 SQL 层无法读取命中字符位置、无法实现极大公共片段拼接与自定义打分 | 仅用 MySQL `video_content`（`cc_subtitle_json` 与 `asr_transcript_json`）存分 P 完整字幕底稿，检索交由内嵌 Bleve v2 |
| 将单期视频字幕拆成上千行存入 MySQL `subtitle_segment` 明细表 | 1000 期视频会产生百万行碎片记录；建索引与 LLM 总结每次都要 `SELECT` 上千行重新拼接；且检索命中时原本可在内存对偏移数组做微秒级二分查找，拆表反而导致多余的 SQL 查询 | 砍掉多行字幕表，每个分 P 在唯一事实源 `video_content` 中独立存储整篇 `cc_subtitle_json` 与 `asr_transcript_json`，由 Go 在内存 `otter` L1 缓存中维护 `anchors` 数组进行微秒级二分定位秒数与说话人 |
| Elasticsearch / OpenSearch 独立集群 | 虽然支持 n-gram 与短语查询，但第二档需逐候选文档读取底层词项位置流做极大公共片段聚合，在 ES 中需写自定义插件或跨网络拉回海量位置数据，且额外增加集群运维开销 | 采用 Go 进程内嵌 Bleve v2，直接通过 `TermFieldReader` 读取 `TermFieldDoc.Vectors` |
| Meilisearch | 中文切分底层由 `charabia` 调用 `jieba` 完成 `[官方文档]`，本质仍是词典分词，无法替换为纯字符 n-gram；且其桶式排序规则固定（`words → typo → proximity → …`）`[官方文档]`，无法实现片段 IDF 自定义打分 | 放弃 Meilisearch |
| Qdrant 内置全文索引 | 定位于向量检索时的 Payload 过滤，缺乏暴露底层字符位置流与自定义片段打分的接口 | Qdrant 仅存视觉代表帧向量，不承担字幕倒排检索 |
| 从零手写磁盘倒排索引 | 需要重复造轮子实现跳表压缩、段合并（Segment Merge）、文档删除与崩溃恢复，工程收益低 | 复用 **Bleve v2 (`scorch/zapx`)** 底层存储与位置读取接口，仅自研上层归一化、20 行 `RuneNGramTokenizer` 与两档打分器 |
| 直接使用 Bleve 内置 `single` Tokenizer + `analysis/token/ngram` Filter | 查证 Bleve 源码发现内置 `NgramFilter` 切出的所有 n-gram 均共用父 Token 的 `Position = 1` `[源码核实]`，导致短语查询无法判断相邻位置关系 | 自定义实现 `analysis.Tokenizer` 接口的 `RuneNGramTokenizer`，按 `[]rune` 下标赋予 `Position = i + 1` |
| 将 CC 与 ASR 拆成两个独立的 Bleve 索引目录，或在检索时按时间戳重叠强行把 CC 与 ASR 命中去重缝合（如把 ASR 的 `[S01]` 贴到 CC 文本上） | 1. **拆成两个独立目录会导致 `cc` 小样本 IDF 失真与跨库分数不可比**：全库 100% 视频有 ASR，但大量视频无 CC；若独立建 `subtitles_cc` 目录，当仅少数视频有 CC 时总文档数 $N_{\text{cc}}$ 极小，会导致第二档 IDF 坍缩且与 ASR 分数量纲不一致，搜 `all` 还要查两次索引；<br>2. **跨轨内容异构不可缝合**：平台 CC 轨可能是 BGM 歌词、后期吐槽注释或翻译轨，断句与时间轴也与人声 ASR 不同，强行按时间重叠合并或嫁接说话人标签会导致张冠李戴 | 单一 Bleve 索引目录 `subtitles_v{norm_version}.bleve` 内以 `docID = "{video_item_id}:{track}"` + `track` 字段（`cc \| asr`）存储独立文档（共享全库 IDF 基数）；检索结果各自标明真实轨来源（`[ASR · S01]` vs `[CC]`），绝不跨轨缝合 |
| 繁转简启用 `TSPhrases.txt` 词组表（如 `liuzl/gocc` 默认 `t2s`）或做“单字等价类坍缩” | 1. 启用 `TSPhrases.txt` 词组表会使字符转换依赖上下文词边界，一旦 query 截断词组（如从 `今天反覆測試` 截取 `覆測` 或从 `康乾盛世` 截取 `乾盛`）就会导致入库与查询转换结果不一致，直接打破 4.3.7“任意原文子串必进第一档”的属性测试；<br>2. 实测 `TSCharacters.txt` 有 71 个一繁对多简字（含 `畫 → 画 划`、`像 → 像 象`、`鍊 → 炼 链`、`哩 → 哩 里`）`[源码核实]`，若做单字等价类坍缩会导致简体高频字 `画=划`、`像=象`、`链=炼`、`哩=里` 合并而产生严重误命中（Misfire） | 仅使用 `TSCharacters.txt` 单字表第 1 候选（`map[rune]rune`），100% 保证子串不变性与简体零 Misfire；`反覆/反复`、`計畫/计划` 等异体用词差异交由第二档部分命中承接 |

### 6.6 多模态融合、存储选型与工程交付层

| 被否方案 | 淘汰原因 | 当前定案 |
| :--- | :--- | :--- |
| 对字幕文本也构建稠密 Embedding 向量库 | 双倍向量编码与内存开销；且用户搜字幕的核心诉求是精确台词、梗、报错码与专有名词，字符位置索引在字面召回与精确时间戳定位上远比稠密向量可靠（同义改写由视觉跨模态路及 AI 摘要补充） | 仅对画面建向量库、仅对字幕建 Bleve 位置倒排索引 |
| 引入重型多模态 Cross-Encoder Reranker 二次重排 | 对召回的数十个视频片段实时抽帧送入多模态大模型做 Cross-Attention 重排，单次查询延迟高达数秒，无法满足实时检索体验 | 采用轻量的“时间轴展开 RRF（Unrolled Temporal RRF）”在毫秒级完成音画双路融合 |
| 传统文档级（视频级）RRF 融合 | 传统 RRF 仅按 `doc_id`（整期视频）合并名次，会丢失视频内部的时间轴信息，无法区分“画面在 01:20 命中、台词在 45:00 命中”与“01:20 音画同时命中” | 先将视觉代表帧（Medoid）挂载的不连续时间段展开为候选窗口，再与同一 `video_item_id` 下的字幕命中区间按时间重叠（$\le \Delta t$）碰撞合并并叠加 RRF 分数 |
| 向量数据库选用 Milvus Standalone、Weaviate、Chroma 或 PostgreSQL `pgvector` | 1. `Milvus (v2.6)` 标准部署依赖 `etcd + MinIO` 共 3 个容器、要求显式 `LoadCollection` 常驻内存且空载有常驻 CPU 轮询开销，旧版 `milvus-sdk-go/v2` 也已废弃；<br>2. `Weaviate` 的 Go SDK (`v5.7`) 仍以 GraphQL 为主，gRPC 搜索仅处于 Experimental 阶段；<br>3. `Chroma` 不支持嵌套数组型 Metadata（无法存 `intervals`）且无官方 gRPC Go SDK；<br>4. 关系库已选定 MySQL 8.0，若为 `pgvector` 再引入 PostgreSQL 会造成关系库双栈割裂 | 选用 Rust 单二进制容器、支持 `mmap` 按需读盘、Filterable HNSW 与原生嵌套 JSON Payload 的 **`Qdrant` (`v1.19.2` + `qdrant/go-client v1.19.4`)** |
| 本地永久保存原视频、抽帧原图或提供完整逐字稿下载 | 触碰版权与平台服务条款（ToS）红线，且本地磁盘迅速膨胀 | 音视频流与抽帧仅在 **SeaweedFS** 中带 `?ttl=1d` 保留 24 小时供断点续跑与重跑复用，到期由底层 Volume 自动清理；永久保存的仅有轻量封面 `cover_fid`；字幕接口仅返回 $\le 80$ 字 Snippet，点击直接跳转原视频归还流量 |
| 用裸本地临时目录 `/tmp` 无检查点跑完全链路，或选用 MinIO 作为对象存储 | 裸 `/tmp` 在中途报错或跨机部署时无法断点续传，重跑会反复请求 B 站/YouTube 触发 `-352` 风控，且失败孤儿文件需手写定时任务清理；MinIO 已改为强传染性的 **AGPLv3** 协议且社区版阉割了管理功能 | 选用 **Apache-2.0** 协议的 **SeaweedFS**（Haystack 小文件合并存储 + 原生 `?ttl=1d` 自动过期）配合四步入库流水线与 Batch 级断点续算 |
| 本地开发期将 Python AI 推理服务强行封装在 Docker 容器内运行 | 本地调试需频繁处理宿主机 GPU/CUDA 驱动直通、`FFmpeg`/`yt-dlp` 调用及数 GB 的 HuggingFace/ModelScope 权重缓存挂载，容器内热重载与排障效率低 | 状态与对象存储中间件（MySQL/Redis/Qdrant/SeaweedFS）用 `Docker Compose`；Python 推理在开发期用宿主机 **`uv`** 直接运行，交付期再通过多阶段 `Dockerfile` 打包 |
| 让 Python 推理进程直接消费 RocketMQ 任务并同时引入 `UPSEEK_AI_CALLBACK` 回执队列 | 若让 Python 消费 MQ 却又不让其直连数据库，会导致每个 Batch 都需要在两个 MQ Topic 与临时结果文件之间来回倒手；而若让 Python 直连数据库又会导致表结构与业务状态机在 Go/Python 两端撕裂 | **由 Go 独占 RocketMQ 生产与消费编排**，Python 退化为 100% 纯粹的无状态 HTTP/gRPC 模型推理服务（仅暴露 `Embed` 与 `Transcribe` 算子接口） |

---

## 7. 全链路持久化存储模型与索引结构规范（DDL & Schemas）

系统中所有会落盘（含临时暂存与消息持久化）的数据分布在 5 个组件中：**MySQL 8.0**、**Bleve v2 倒排索引**、**Qdrant 向量库**、**SeaweedFS 对象存储** 以及 **Redis / RocketMQ 5.x**。以下为完整落盘规范。

---

### 7.1 MySQL 8.0 完整建表 DDL 与索引设计（4 张表，主表与大文本冷热分离）

统一使用 `InnoDB` 引擎、`utf8mb4` 字符集与 `utf8mb4_0900_ai_ci` 排序规则。全库共 **4 张表**：`sys_user`（系统用户与角色表）、`creator`（创作者账号表）、`video_item`（分 P 轻量元数据与状态机主表，单行 $<1\text{KB}$，保障列表与聚合高频查询极速）、`video_content`（1:1 大文本内容表，存放整篇字幕 JSON 与 AI 结构化总结，彻底砍掉每视频上千行的 `subtitle_segment` 碎片表）：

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
    platform_uid VARCHAR(128)    NOT NULL COMMENT '平台侧账号标识: B站mid / YouTube channel_id / 自定义标识',
    name         VARCHAR(128)    NOT NULL COMMENT '创作者昵称',
    avatar_fid   VARCHAR(64)     NOT NULL DEFAULT '' COMMENT 'SeaweedFS永久保存的头像fid(无TTL，解决B站防盗链与YouTube外网不可达)',
    space_url    VARCHAR(512)    NOT NULL DEFAULT '' COMMENT '主页链接',
    created_at   DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at   DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    UNIQUE KEY uk_platform_uid (platform, platform_uid),
    KEY idx_name (name)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='创作者账号主表';

-- 2. 视频与分 P 归档主表（通过 creator_id 继承 platform，自身不冗余存 platform 防父子表冲突）
CREATE TABLE video_item (
    id              BIGINT UNSIGNED  NOT NULL AUTO_INCREMENT COMMENT '分P内部唯一主键(全局 video_item_id)',
    creator_id      BIGINT UNSIGNED  NOT NULL COMMENT '关联 creator.id (所属平台由 creator.platform 唯一决定)',
    external_id     VARCHAR(128)     NOT NULL COMMENT '外部视频标识(如 BV号 / YouTube ID / 手动上传生成的唯一标识)',
    part_id         VARCHAR(64)      NOT NULL DEFAULT '1' COMMENT '分P标识(如 B站 cid，单P视频默认 "1")',
    page_no         INT UNSIGNED     NOT NULL DEFAULT 1 COMMENT '分P序号(从1开始)',
    ingest_mode     VARCHAR(16)      NOT NULL DEFAULT 'URL_FETCH' COMMENT '入库方式: URL_FETCH (自动抓取) | FILE_UPLOAD (手动上传绑定)',
    created_by      BIGINT UNSIGNED  NOT NULL DEFAULT 0 COMMENT '发起归档的用户 ID (关联 sys_user.id)',
    title           VARCHAR(256)     NOT NULL COMMENT '视频主标题',
    part_title      VARCHAR(256)     NOT NULL DEFAULT '' COMMENT '当前分P子标题',
    tags_json       JSON             NULL     COMMENT '视频标签数组，如 ["Redis","分布式锁"]',
    duration_sec        INT UNSIGNED     NOT NULL DEFAULT 0 COMMENT '当前分P时长(秒)',
    pub_time            DATETIME         NULL     COMMENT '视频发布时间',
    cover_fid           VARCHAR(64)      NOT NULL DEFAULT '' COMMENT 'SeaweedFS永久保存的封面图fid(无TTL，由Extractor拉取转存或抽帧首帧生成)',
    source_url          VARCHAR(512)     NOT NULL DEFAULT '' COMMENT '绑定的外部原视频跳转URL',
    extractor_meta_json JSON             NULL     COMMENT '特定平台Extractor私有元数据(供Extractor渲染跳转链接/内嵌播放器)',
    norm_version        INT UNSIGNED     NOT NULL DEFAULT 0 COMMENT '当前已建字幕索引的归一化与n-gram规则版本号(未建索引为0，用于字幕索引失效与自愈判定)',
    visual_model        VARCHAR(64)      NOT NULL DEFAULT '' COMMENT '当前已建视觉向量的模型空间标识(如 wemm_2b_256d，用于视觉索引失效判定)',
    media_status        VARCHAR(16)      NOT NULL DEFAULT 'PENDING' COMMENT '媒体流状态: PENDING | UPLOADING(待分片上传) | FETCHING(拉流中) | READY | FAILED',
    cc_status           VARCHAR(16)      NOT NULL DEFAULT 'PENDING' COMMENT 'CC字幕状态: PENDING | NONE(无CC) | READY | FAILED',
    asr_status          VARCHAR(16)      NOT NULL DEFAULT 'PENDING' COMMENT 'ASR转写状态: PENDING | PROCESSING | READY | FAILED',
    visual_status       VARCHAR(16)      NOT NULL DEFAULT 'PENDING' COMMENT '画面路状态: PENDING | PROCESSING | READY | FAILED',
    summary_status      VARCHAR(16)      NOT NULL DEFAULT 'NONE' COMMENT '按需AI总结状态: NONE(未触发) | PROCESSING | READY | FAILED',
    checkpoint_json JSON             NULL     COMMENT '断点续跑元数据(SeaweedFS fid 与已完成分片/Batch 映射)',
    last_error      VARCHAR(1024)    NOT NULL DEFAULT '' COMMENT '最近一次异常原因摘要',
    created_at      DATETIME(3)      NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at      DATETIME(3)      NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (id),
    UNIQUE KEY uk_creator_ext_part (creator_id, external_id, part_id),
    KEY idx_creator_pub (creator_id, pub_time DESC),
    KEY idx_status_updated (asr_status, visual_status, updated_at)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='视频分P归档轻量主表与并行分支状态机';

-- 3. 视频分 P 大文本内容表（与 video_item 严格 1:1 冷热分离，CC 字幕与 ASR 转写独立存储）
CREATE TABLE video_content (
    video_item_id       BIGINT UNSIGNED NOT NULL COMMENT '关联 video_item.id (1:1 主键)',
    description         TEXT            NULL     COMMENT '视频简介原文(详情页展示，并在GENERATE_SUMMARY时提供给LLM作摘要背景与说话人身份推断依据)',
    cc_subtitle_json    MEDIUMTEXT      NULL     COMMENT '平台原生/人工CC字幕JSON(无CC时为NULL，无说话人标签): [{"start_ms":1240,"end_ms":3560,"text":"..."}]',
    asr_transcript_json MEDIUMTEXT      NULL     COMMENT '自建ASR+声纹分离转写JSON(spk固定为匿名声学代号S01/S02): [{"start_ms":1240,"end_ms":3560,"spk":"S01","text":"..."}]',
    overall_summary     TEXT            NULL     COMMENT '按需生成的AI全片核心摘要(未触发GENERATE_SUMMARY前默认为NULL)',
    chapters_json       JSON            NULL     COMMENT '按需生成的AI章节提纲(默认NULL): [{"start_sec":0,"end_sec":120,"title":"...","summary":"..."}]',
    speaker_map_json    JSON            NULL     COMMENT '按需由LLM结合简介与对话生成的说话人角色映射(默认NULL，为NULL时前端直接显示S01): {"S01":"UP主(xxx)","S02":"嘉宾(yyy)"}',
    created_at          DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3),
    updated_at          DATETIME(3)     NOT NULL DEFAULT CURRENT_TIMESTAMP(3) ON UPDATE CURRENT_TIMESTAMP(3),
    PRIMARY KEY (video_item_id)
) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_0900_ai_ci COMMENT='视频分P双轨字幕与按需AI总结内容表(1:1冷热分离)';
```

* **`checkpoint_json` 具体结构规范（归属于 `video_item` 的异步入库流水线，按 `FETCH_MEDIA` / `EXTRACT_FRAMES` / `EMBED_VISUAL` 三个阶段分块记录阶段内断点与 `1d TTL` 临时产物 `fid`，使用 MySQL `JSON_SET` 原子局部更新）**：
  ```json
  {
    "media": {
      "audio_total_size": 3145728,
      "audio_chunks": {
        "0": {"fid": "3,01637037d0", "offset": 0, "size": 3145728}
      },
      "video_total_size": 18450200,
      "video_chunks": {
        "0": {"fid": "3,01637037d1", "offset": 0, "size": 4194304},
        "1": {"fid": "3,01637037d2", "offset": 4194304, "size": 4194304}
      },
      "audio_fid": "3,01637037d6",
      "video_fid": "5,1ea9c7d93e",
      "expire_at": 1730086400
    },
    "frames": {
      "manifest_fid": "5,0284910ab1",
      "expire_at": 1730086400
    },
    "visual": {
      "batch_size": 32,
      "total_batches": 2,
      "done_batch_fids": {
        "0": "6,0912a1"
      },
      "expire_at": 1730086400
    }
  }
  ```

---

### 7.2 Bleve v2 纯派生倒排索引结构（以 MySQL `video_content` 为唯一事实源）

* **设计准则（Pure Derived Index）**：MySQL `video_content` 是字幕文本的唯一事实源（Single Source of Truth）。Bleve 仅承担 **`g1 / g2 / g3` 词项位置倒排索引与检索过滤**，**不开启任何 `Store: true` 字段**（不在 Bleve 中重复存储 `raw_text`、`norm_seq`、`anchors_bin` 或 `case_mask`）；词边界校验、极大公共片段提取与 `Anchors`（含 `spk`、`start_ms`、`end_ms`）二分查找均由 Go 从 `video_content` 解析并缓存于 `otter` L1 内存中完成。
* **底层存储引擎与索引目录**：`scorch`（基于 `zapx` 不可变段文件 + `boltdb` 元数据），单一索引目录 `./data/bleve/subtitles_v{norm_version}.bleve`（双轨文档共存于同一索引以共享全库 IDF 统计基数，通过 `track` 字段过滤）。
* **Document ID**：`fmt.Sprintf("%d:%s", videoItemID, track)`（如 `"101:asr"` 或 `"101:cc"`，与 Go 内存 `otter` L1 缓存的 Key 一一对应）。
* **文档结构与字段映射（`IndexMapping`，全部 `Store: false`）**：

| 字段名 | Bleve 字段类型 | `Index` | `Store` | `IncludeTermVectors` | 分词器 (`Analyzer`) | 用途说明 |
| :--- | :--- | :---: | :---: | :---: | :--- | :--- |
| `track` | `KeywordField` | ✅ | ❌ | ❌ | `keyword` | 标识字幕轨来源（`"asr"` 或 `"cc"`），支持 `track = all \| asr \| cc` 过滤 |
| `creator_id` | `NumericField` | ✅ | ❌ | ❌ | — | 搜索时按创作者过滤 |
| `platform` | `KeywordField` | ✅ | ❌ | ❌ | `keyword` | 搜索时按创作者所属平台过滤（建索引时从关联的 `creator.platform` 注入） |
| `pub_ts` | `NumericField` | ✅ | ❌ | ❌ | — | 搜索时按发布时间戳范围过滤 |
| `g1` | `TextField` | ✅ | ❌ | ✅ | `rune_1gram` | 1-gram 倒排 + 码点位置 `Pos`（单字查询与第二档位置读取） |
| `g2` | `TextField` | ✅ | ❌ | ✅ | `rune_2gram` | 2-gram 倒排 + 码点位置 `Pos`（双字查询与第二档粗召回） |
| `g3` | `TextField` | ✅ | ❌ | ✅ | `rune_3gram` | 3-gram 倒排 + 码点位置 `Pos`（长度 $\ge 3$ 的第一档 `PhraseQuery` 与第二档粗召回） |

---

### 7.3 Qdrant 向量数据库落盘结构

* **Collection 名称**：`visual_frames_{modelSpaceId}`（如 `visual_frames_wemm_2b_256d`，按模型空间物理隔离）。
* **Vector 参数**：`size = 256`（或 `512`），`distance = Cosine`，开启磁盘 WAL 与 HNSW 索引（可选开启 Qdrant 原生 `TurboQuant 4-bit` 量化）。
* **Point ID 与重跑幂等覆盖（先按 `video_item_id` 清理再写入）**：
  * `point_id = uuid.NewSHA1(uuid.NameSpaceOID, []byte(fmt.Sprintf("%d:%d", videoItemID, clusterIdx)))`；
  * 当某视频重跑 `EMBED_VISUAL` 写入 Qdrant 时，先按 `Filter(video_item_id == X)` 删除该视频旧代表帧点集（防止重跑后簇数量减少导致尾部旧 `cluster_idx` 残留为孤儿点），再批量 `Upsert` 新点集。
* **Payload JSON 结构**：
  ```json
  {
    "video_item_id": 101,
    "creator_id": 12,
    "platform": "bilibili",
    "pub_ts": 1728000000,
    "cluster_idx": 0,
    "frame_count": 18,
    "rep_sec": 14.5,
    "intervals": [
      {"start_sec": 12.0, "end_sec": 18.5},
      {"start_sec": 140.0, "end_sec": 152.0}
    ]
  }
  ```
* **必须创建的 4 个 Qdrant Payload Index（过滤加速索引）**：
  1. `video_item_id` (`Integer`)：用于重跑覆盖或视频下架时按 `Filter(video_item_id == X)` 毫秒级删除该视频全部代表帧向量；
  2. `creator_id` (`Integer`)：按创作者过滤；
  3. `platform` (`Keyword`)：按创作者所属平台过滤；
  4. `pub_ts` (`Integer`)：按发布时间区间过滤。

---

### 7.4 SeaweedFS 对象结构规范（永久封面 `cover_fid` vs 带 `?ttl=1d` 的临时解析产物）

| 对象类型 | 生命周期策略 | 存储格式与内容规范 |
| :--- | :--- | :--- |
| **归档视频封面 (`cover_fid`)** | **永久保存（不带 `ttl` 参数）** $\to$ 仅在彻底移除视频时主动 `DELETE` | 经 `Extractor` 拉取转存（或手动上传视频由 `EXTRACT_FRAMES` 取首张非黑屏关键帧生成）的 `.webp/.jpg` 缩略图（单张 `~20KB`） |
| **原始音视频流分片与清单 (`audio_fid` / `video_fid`)** | `FETCH_MEDIA`（或用户手动分片上传关联）按 `4MB` 分片写入并提交 `?cm=true&ttl=1d` 清单 $\to$ **在 `1d TTL` 有效期内保留供重跑/补跑复用，到期由 Volume 自动清理**（仅在彻底移除视频时主动级联 `DELETE`） | 每个 `4MB` 分片为独立 Chunk Needle，全部上传后提交 SeaweedFS 原生 `ChunkManifest` JSON (`PUT /{fid}?cm=true&ttl=1d`)：`{"name":"video.m4s","size":18450200,"chunks":[{"fid":"3,01d1","offset":0,"size":4194304},...]}` |
| **像素预筛后的有效关键帧 (`frame_fids`)** | `EXTRACT_FRAMES` (Go) 批量写入（`?ttl=1d`） $\to$ 在 `1d TTL` 有效期内保留，到期自动清理 | 经 `libavcodec` $Y$ 平面 `dHash+SSIM` 过滤掉 70%+ 静帧后留下的 30~80 张 `360p` `.webp/.jpg` 图片（共 `~1MB`），由 `/dir/assign?count=N&ttl=1d` 一次预分配连续 `fid` |
| **抽帧清单 (`manifest_fid`)** | `EXTRACT_FRAMES` (Go) 写入（`?ttl=1d`） $\to$ 在 `1d TTL` 有效期内保留，到期自动清理 | JSON 文件：`{"video_item_id": 101, "frames": [{"seq": 0, "start_sec": 0.0, "end_sec": 18.4, "fid": "4,01a8b1"}, ...]}` |
| **视觉编码分片 (`done_batch_fids`)** | `EMBED_VISUAL` (Go 调 `EmbeddingProvider` 后写入，`?ttl=1d`) $\to$ 在 `1d TTL` 有效期内保留，到期自动清理 | 标准二进制 Float32 矩阵文件，记录该 Batch 内各帧的 L2 归一化向量 |

---

### 7.5 Redis Key 规范与 RocketMQ 5.x Topic / 消息契约

#### 1. Redis Key 清单（仅存放平台无关的公共会话、缓存与分布式互斥锁，不双写 MySQL 业务状态）
| Key 模式 | 类型 | TTL | 存储内容与用途 |
| :--- | :--- | :---: | :--- |
| `upseek:sess:{session_id}` | `HASH` / `JSON` | `7d` | 用户登录会话信息（`user_id`, `username`, `role`, `issued_at`），配合浏览器 `HttpOnly; SameSite=Lax` Cookie 实现原生 `EventSource` (SSE) 与接口统一鉴权及主动注销 |
| `upseek:ratelimit:{scope}:{id}` | `STRING` | `60s` | 登录防爆破与高消耗写接口（入库提交、LLM 总结触发）令牌桶/滑动窗口限流计数 |
| `upseek:emb:q:{modelSpaceId}:{taskMode}:{sha256}` | `STRING` (Bytes) | `24h` | 文本（`TEXT_TO_FRAME`）或图片（`IMAGE_TO_FRAME`）Query 编码后的 Little-Endian `float32[]` 向量缓存 |
| `upseek:lock:ingest:{creator_id}:{external_id}:{part_id}` | `STRING` | `30s` | 防止同一分 P 被并发重复提交解析的短期互斥锁 |

> *注：特定平台的私有协议状态（如 B 站的 WBI `mixin_key`）严禁混入全局 Redis Key 规范，一律由对应的 `Extractor` 在进程内内存中自管理。*

#### 2. RocketMQ 5.x Topic 与消息体契约（Go 端独占生产与消费）
* **Topic 1：`UPSEEK_INGEST_TASK`（解析与总结任务队列，全部由 Go 进程消费编排）**
  * **Tag 与消费组划分**：
    * `FETCH_MEDIA`（`CG_GO_MEDIA`）：调 `Extractor` 拉取封面、CC 字幕及 `4MB Range` 音视频流；
    * `EXTRACT_FRAMES`（`CG_GO_MEDIA`）：Cgo `libavcodec` 零拷贝抽帧与 $Y$ 平面预筛；
    * `TRANSCRIBE_AUDIO`（`CG_GO_ASR`，`SimpleConsumer` 控流）：Go 调用 Python 无状态 ASR 接口，落库 `asr_transcript_json`，并将 `cc_subtitle_json`（若有）与 `asr_transcript_json` 一起写入内嵌 Bleve `"{id}:cc"` 与 `"{id}:asr"` 文档；
    * `EMBED_VISUAL`（`CG_GO_VISUAL`，`SimpleConsumer` `maxMessageNum=1` + 按 Batch 调 `ChangeInvisibleDuration`）：Go 按 Batch 调用 `EmbeddingProvider` 接口，执行 Medoid 折叠并写入 Qdrant；
    * `GENERATE_SUMMARY`（`CG_GO_SUMMARY`，用户按需触发）：Go 读取双轨字幕调 LLM 生成摘要、章节与角色映射。
  * **Message Key**：`fmt.Sprintf("%d:%s", videoItemID, stageTag)`。
  * **Message Body JSON**：
    ```json
    {
      "trace_id": "c4f1a2...",
      "video_item_id": 101,
      "creator_id": 12,
      "external_id": "BV1xx411c7mD",
      "part_id": "12345678",
      "stage": "EMBED_VISUAL",
      "attempt": 1
    }
    ```
* **下架删除同步幂等执行（不走 MQ 消息）**
  * **删除前置边界**：若目标 `video_item` 有任何任务阶段处于 `PROCESSING / FETCHING / UPLOADING`，直接拒绝删除请求并返回 `409 Conflict`。
  * 对处于终态的视频发起 `DELETE /api/v1/videos/{id}` 时，由持有内嵌 Bleve 句柄的 Go 进程直接在请求内同步幂等清理：**先删内嵌 Bleve 索引文档 (`"{id}:asr"` / `"{id}:cc"`) + Qdrant 向量（按 `video_item.visual_model` 对应 Collection 的 `video_item_id` Filter）+ SeaweedFS 封面与残留临时 `fid`，全部成功后再物理删除 MySQL `video_content` 与 `video_item` 记录**。

---

### 7.6 核心内部与外部接口边界规范（Upload / SSE / Python Inference）

1. **手动上传 `4MB` 分片断点续传的 Go 代理接口（禁止浏览器直连内网 SeaweedFS）**：
   * `POST /api/v1/videos/{id}/upload/init`：校验 `MEMBER/ADMIN` 权限，返回 `checkpoint_json` 中已上传成功的 `chunk_indices[]`；
   * `PUT /api/v1/videos/{id}/upload/chunks/{idx}`：Go 接收 $\le 4\text{MB}$ 分片写入 SeaweedFS 拿到 `chunk_fid`，并用 MySQL `JSON_SET` 原子记录 `checkpoint_json.media.video_chunks.{idx}`；
   * `POST /api/v1/videos/{id}/upload/complete`：Go 校验全部分片就绪后向 SeaweedFS 提交 `ChunkManifest`（`PUT /{fid}?cm=true&ttl=1d`）生成 `video_fid`，并投递 `EXTRACT_FRAMES` 任务。
   * **手动上传 `external_id` 生成规则**：若用户填写的 `source_url` 可被注册的 `Extractor.Analyze()` 识别（如 B 站/YouTube 链接），直接提取真实的视频标识与分 P 标识；若为未知平台非空 URL，取 `"url_" + sha256(source_url)[:16]`；若未填外部 URL，生成 `"up_" + uuid_v4()`。
2. **SSE 进度流（MySQL 权威初始态 + Go 进程内 `ProgressHub` 实时广播）**：
   * `GET /api/v1/videos/{id}/events`：新连接建立时直接从唯一事实源 MySQL `video_item` 读取当前权威状态作为首包发送；随后订阅 Go 进程内 `ProgressHub` 的内存 Channel 接收后续实时状态变更（不双写 Redis 状态）。
3. **Go $\leftrightarrow$ Python 无状态推理服务 HTTP 契约**：
   * **视觉 Embedding**：遵循标准 `POST /v1/embeddings`（见 3.1.3 节）；
   * **语音转写与分离（ASR）**：`POST /v1/audio/transcriptions`，请求体为 `{"audio_url": "http://seaweedfs:8080/{audio_fid}", "hotwords": ["..."]}`，返回结构化分句 `{"segments": [{"start_ms": 1240, "end_ms": 3560, "spk": "S01", "text": "..."}]}`。

---

### 7.7 本地 Benchmark 验证计划（写代码前先用小脚本验证）
在正式固化模型与参数前，通过轻量测试脚本验证以下几项：
1. **Embedding 延迟与显存/内存实测**：测试单张 360P 视频帧与单条文本/裁剪图 Query 在运行本地 `WeMM-Embedding-2B`（或在线 `Qwen3-VL-Embedding-8B` / 百炼 `qwen3-vl-embedding`）时的耗时。
2. **MRL 截断、像素预筛与 Medoid 聚簇阈值验证**：在 1 期含 PPT/代码的教程视频上对比 Cgo $Y$ 平面 `dHash+SSIM` 的静帧过滤比例（目标过滤 70%+ 静帧），以及 `256` 维与 `512` 维下“局部裁剪图搜原图（带 Task Prompt）”的 Top-3 召回率。
3. **B 站 / YouTube `Extractor` 连通性验证**：验证 WBI 签名、带 `SESSDATA` 的 CC 字幕获取及 `4MB Range` 分片下载与 SeaweedFS `?cm=true` 清单拼接读取。
4. **字幕检索验证**：字面召回属性测试、归一化单元测试与排序评测，见 4.3.7。

---

## 8. 合规、安全与风险边界说明

1. **知识产权与平台服务条款（ToS）边界**：
   * 本项目定位为**个人技术研究与校招演示原型（Toy / Demo Project）**，非商业运营产品。
   * 即使采用“原视频流 1 天 TTL 自动销毁 + 仅长期存特征向量与封面 + 仅展示短字幕 Snippet + 跳转回原视频”的最小化设计，抓取外部平台音视频流本身仍可能触及平台服务条款（ToS）限制。因此系统仅支持对用户主动提交的少量示例视频进行按需索引，严禁全站自动化爬虫或公开提供原片/完整字幕下载；且预留按 `video_item_id` 一键清理全部索引与向量的下架接口。
2. **敏感凭据安全（`SESSDATA` 与 API Key）**：
   * Bilibili 的 `SESSDATA` 属于高敏感登录态凭据，严禁硬编码或提交至 Git 仓库，必须仅通过本地环境变量（如 `BILI_SESSDATA`、`DASHSCOPE_API_KEY`）注入，且在日志拦截器中对 Cookie 与 Authorization 头做脱敏掩码处理。
   * 严格遵守请求限流（Rate Limiting），防止测试账号因高频请求触发平台封禁。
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
