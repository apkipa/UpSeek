# 架构决策与工程经验

本文档集中归档演进过程中的架构取舍（「为什么选 A / 废除 B」）与底层组件踩坑经验，使 [`docs/plans/DESIGN_v2.md`](plans/DESIGN_v2.md) 保持纯粹的当前态契约，[`docs/DEVELOPMENT.md`](DEVELOPMENT.md) 保持精简的操作手册定位。新增条目直接按无序号小节追加即可。

---

## 架构决策

### 不可变业务路径一步直写与本地上传唯一指纹判重（废除全量 `SHA-256` CAS、`CopyObject` 晋升与重复秒传建档）
- **背景**：v2 初版为维持“全站单一对象存储抽象”，曾将源视频、外网拉取的 `.m4s` 流、分离音轨、封面、头像、雪碧图、双轨字幕与 AI 导读共 8 类对象全部计算 `SHA-256` 后经 `tmp/ → CopyObject → blobs/xx/{sha256}` 入库，配 `cas_blob` 表与 8 路二级索引 `EXISTS` Online GC，并在本地上传命中已有哈希时提供 `force_duplicate`「继续秒传新建」重复条目。
- **问题**：
  1. **业务模型错配（检索库 $\ne$ 多租户个人网盘）**：UpSeek 全库为共享检索空间，允许同一视频文件重复建档只会白烧一轮 GPU 推理并在台词/画面检索结果中制造双胞胎脏数据，且与 `URL_FETCH` 命中 `(creator_id, source_key)` 直接 `409 already_exists` 硬拦截的行为自相矛盾。一旦收紧为同文件禁止重复建档，全系统便不存在任何“多条目共享同一物理文件”的场景。
  2. **无谓算力、索引与跨云 `CopyObject` 开销**：内部受控 Worker 产出的派生资产与官方 CDN 拉取的 `.m4s` 流既无客户端投毒风险，跨视频撞哈希概率也为 `0`，却被迫全量流式跑 `SHA-256`（甚至 `100.75 MiB` 临时文件 `visual.json` 算完哈希当场丢弃）；因哈希在写完前未知，所有文件必须先落 `tmp/` 再调 `CopyObject` 二次搬运（公有云 S3 收双倍 Tier-1 请求费且跨分片真实拷贝字节）；同时为支撑无主哈希反向判活，主表被迫背负 7 棵 `BINARY(32)` 二级索引。
  3. **为什么不用固定文件名原地覆写，也不用 S3 `PutObject If-Match` 条件写**：对标线上生产系统（B 站 `videoshotpvhdboss/{cid}_{6位随机盐}-0001.jpg`、PeerTube UUID 文件名、Rails ActiveStorage 不可变随机 `key` + `purge_later`）与本地覆盖反例（Jellyfin 固定 `.trickplay` 目录重生成易致网格/缓存错位），在 S3 + 强缓存 + 分布式无状态 Worker 下原地覆写同名 Key 会引发在途读偏移失配（如雪碧图 `Range` 切片）与缓存脏读；而 `PutObject If-Match / If-None-Match` 在阿里云 OSS S3 兼容接口（报错 `0017-00000245`）等跨云网关上不通用。
- **结论**：
  1. **仅本地上传保留服务端流式 `SHA-256` 唯一指纹（`uk_video_hash`）**：`/uploads/init` 命中已有 `video_hash` 时 **0 字节上传直接返回 `409 already_exists` 引导查看已有归档**；未命中时直接分配 `uploads/{uuid}.{ext}` 分片直传（无需等待数据库自增 `id`），`/complete` 流式复核真实 `SHA-256` 防传输损坏与谎报指纹。检索层查询缓存键保留 `SHA-256` 防外部输入碰撞投毒；其余内部与外网流全部 `0` 哈希计算。
  2. **带短随机版本串 `tok` 的预分配不可变路径一步直写（`0` 次 `CopyObject`）**：废除 `cas_blob` 表、`blobs/` 前缀与 7 棵哈希二级索引；Master 派发时预生成目标输出路径并预埋 `48h` 回收记录，Worker 直接一次 `PUT / MultipartUpload` 写入 `videos/{id}/{type}_{tok}.{ext}` 与 `avatars/{creator_id}/avatar_{tok}.webp`，主表存无索引相对路径 `*_key`。
  3. **业务表零耦合的无锁异步回收（`obj_gc_queue`）**：仅维护 `(target, is_prefix, review_after)`，仅调基础 `DeleteObject / DeletePrefix`（公有云 `DELETE` 免费）；建档/收尾事务提交时同事务 `DELETE` 拆掉新路径预埋行并将 `old_key` 延迟 `5m` 入队，任务失败/取消/验牌拒收时立即将 `review_after` 置 `NOW()`，删视频时将 `'videos/{id}/'` 前缀入队，GC 模块对业务表 `0` 依赖。

### 显式轨道状态 + 不可变对象路径列（废除 v1 `*_ver = task_id` 一列四用）
- **背景**：v1 曾将 `video_item.{media,cc,asr,visual,summary}_ver` 指向产出该资产的 `video_task.id`，一列同时充当「三态枚举、S3 路径版本号、Qdrant 过滤键、前端缓存破坏键」。
- **问题**：资产主表与历史任务表强耦合，无法独立清理过期 `video_task` 记录；无法自然表达“任务已完成但源视频确无 CC 字幕 / 无音轨”（缺席 $\ne$ 未跑完）；视觉检索每次查询完 Qdrant 都必须回表核对 `point.visual_ver == video_item.visual_ver` 过滤历史孤儿点，拖慢热路径且堆积陈旧向量。
- **结论**：拆分为 6 个显式状态列（`media_status` 为 `PENDING | READY`，其余五轨为 `PENDING | READY | EMPTY`）与无二级索引的对象路径列 `*_key`；`VISUAL` 收尾与视频删除时由 Master 直接对 Qdrant 执行 `DeleteByFilter(video_item_id) + Upsert` 原位覆盖，库内永无旧代孤儿点，检索端零版本过滤开销。

### 控制面与数据面彻底旁路：全链路 S3 Presigned URL 直连与按天时间窗对齐缓存（废除 Master 字节转发与伪造 `ETag`）
- **背景**：早期客户端分片上传（`PUT /uploads/.../chunks`）及封面、头像、雪碧图读取全部流经 Go Master `io.Copy` 转发，多并发大文件上传或密集列表刷新会占满控制面网卡带宽；而若朴素按 `time.Now()` 签发短期 Presigned `GetObject` URL，每次刷新页面 `X-Amz-Date` 均变化会导致浏览器本地图片缓存全部失效。
- **结论**：基于 `s3.public_endpoint`（兼容同源反代透传 `/upseek` 免 CORS 预检，或独立 S3/CDN 端点配 Bucket CORS）由 Master 纯内存离线签发预签名 URL：写路径签发分片 `UploadPart` URL 直传 S3；读路径将 `cover_key / avatar_key / sprite_key` 按 UTC 天向下取整（`Truncate(24h)`，有效期 `48h`）签发 `GetObject` URL，既保证日内 URL 恒定命中浏览器缓存、重做换新 `*_key` 立即刷新，又使前端可直接对 `sprite_url` 发 HTTP `Range` 按页读取 `USPR`，彻底移除 Master 上的媒体字节转发接口。

### 剥离客户端 `uploads` 会话（废除伪造来源键与全表硬唯一锁）
- **背景**：v1 将浏览器分片上传也建成 `video_task` 行，并在 `video_item` 上对 `(creator_id, external_id, part_id)` 建强唯一索引；无外链的本地上传被迫伪造 `up_<uuid>` / `url_<hash>` 塞进 `external_id`。
- **问题**：用户关掉网页即留下半截僵尸 `video_item` / `video_task`；平台私有标识（B 站 `cid`、`page_no`）侵入主表模式；强唯一键既阻碍源站“换源重传”时并列保留新旧媒体快照，又迫使本地抢救性上传去请求可能已 404/风控的源站接口。
- **结论**：`video_task` 只承载服务端可独立调度的 6 类算力工单；客户端上传剥离为 `redis-core` + S3 Multipart 纯字节会话（直传 `uploads/{uuid}.{ext}`），`complete` 验算 `SHA-256` 通过后才单事务建档，中途放弃零数据库残留。平台私有拉流参数收敛进 `Extractor` 与 `FETCH.payload_json`，主表仅留可重复的不透明软关联键 `source_key`（无源上传置空串 `''`），本地上传对可选 `source_url` 仅做纯离线规范化（0 外网请求），防重统一收口为 `URL_FETCH` 的 `(creator_id, source_key)` 行锁判重与 `FILE_UPLOAD` 的 `uk_video_hash` 唯一索引 `0` 字节硬拦截。

### 流式静帧折叠与 Master 内联建索引（废除 `FRAMES` 与 `INDEX` 工单）
- **背景**：v1 设有独立 `FRAMES` 工单（抽帧打包落 S3 再由 `VISUAL` 拉回编码）与独立 `INDEX` 工单（异步建 Bleve 字幕倒排）。
- **问题**：中间帧落盘再拉取产生无谓的 S3 I/O；字幕落盘与异步 `INDEX` 完工之间存在状态不一致窗口，且仅重刷分词规则时还要走整套 MQ 调度。
- **结论**：抽帧解码经 Go 有界内存 Channel（`2 × batch_size`，峰值 ~1.6MB）在 `VISUAL` Worker 进程内背压直推 Embedding 服务；Bleve 单视频双轨更新与 Qdrant 单视频点集覆盖耗时仅数十毫秒，全部收口至 Master `CG_GO_ORCH` 收尾流程同步完成（`redo` 的 `target="index"` 亦直接毫秒级同步重刷）。

### 纯无状态 Worker 与无断点从头幂等重跑
- **零核心句柄与僵尸 Worker 免疫**：Worker 不连 DB/Redis/Bleve/Qdrant，每次产出均生成带新随机版本串的不可变对象路径一步直写 S3；超时或取消后的旧 Worker 即使苏醒写出孤儿文件，上报 `TASK_DONE` 时也会被 Master 按 `video_task.id` Fencing 直接拒收并入队 `obj_gc_queue` 清理，绝不污染线上生效指针。
- **无推理断点缓存**：视频解码受 GOP 帧间预测约束，且 `MAD <= 3.0` 静帧折叠是顺序状态机，无法跳帧恢复；实测端到端吞吐视觉达 `19 ~ 99× 实时`（407.5s 视频仅 `20.5s`）、ASR 达 `23 ~ 85× 实时`（180s 口播仅 `7.78s`）。重跑成本极低，省去断点序号错位与切换模型后的脏缓存治理复杂度。

### 推理输入一律主动 Push（废除内网 S3 Presigned URL 传参）
- **背景**：若让推理服务凭内网 SeaweedFS Presigned URL 回源拉取图片或音频，一旦管理面将视觉或导读 Provider 切换至阿里云百炼或公网 OpenAI 兼容端点，公网服务根本无法访问宿主机内网 S3。
- **结论**：图像统一编码为 `data:image/webp;base64,...`、音频统一走 `multipart/form-data` 二进制流由 Go Worker 主动推送，既省去临时对象写读往返，又保证本地 Python 与公网 API 同构互通。

### 画面检索不设全局 `min_score` 阈值、不裁切片内伴随簇
- **实测依据**（详参 [`docs/plans/EXPERIMENTS_VISUAL.md`](plans/EXPERIMENTS_VISUAL.md)）：图搜帧真命中余弦集中在 `0.53 ~ 0.77`，而跨模态纯文搜帧与不同纹理复杂度场景存在显著分数基线漂移；叠加 Qdrant `turbo8` 量化近似误差及同创作者固定机位布景的平顶分布，任何固定绝对阈值或断崖截断都会把已归档内容误杀为 0 结果。
- **结论**：移除 `search.visual.min_score`；服务端按 Top-K 原样归组片内全部命中簇，交由前端水平时间轴热力条按**相对得分**映射视觉权重（真命中峰块醒目突起，伴随帧自然退化为背景参照）。

### 视觉双侧语义指令与纯图对称编码（复盘单边裁剪偏置与「全零指令」小样本假象）
- **背景**：早年依据 [EXPERIMENTS_VISUAL.md §3.3](plans/EXPERIMENTS_VISUAL.md#L183-L205) 消融将视觉管线定为 4 条任务指令：入库帧 `"Describe the visual content of this video frame."`（`DOC_PROMPT`）、纯文本 `"Find the video frame that matches this description: "`、纯图 `"Find the video frame that contains this cropped region."`（`CROP_PROMPT`）、图文 `"Find the video frame that contains this cropped region and matches this description: "`。在一次外部放大封面搜索（`#4 VRChat` `13:13`）复现退化后，项目先后踩中并排查出前后两层 Prompt 认知陷阱（详参 [`docs/research/visual_query_prompt_and_clustering_2026.md`](research/visual_query_prompt_and_clustering_2026.md) §1~§4）：
- **踩坑复盘（两重陷阱）**：
  1. **坑一（早期 §3.3 单边偏置）**：`EXPERIMENTS_VISUAL.md §3.3` 在查询侧对比时漏测了与入库端同构的对称指令 `DOC_PROMPT`；而 `CROP_PROMPT` 相对 `DOC_PROMPT` 将查询向量偏转约 $41.8^\circ$（同图余弦仅 `0.7457`），把同舞台镜头得分全部压扁到 `0.68 ~ 0.73` 极窄带内——既把 `13:13` 放大封面推后到 `#26/#62`，又放大了 Qdrant `turbo8`（单对相对误差达 `~0.017`）的量化乱序。
  2. **坑二（「全零指令 `ALL NO-PROMPT`」的小样本稀疏池假象）**：随后的局部消融在一个 **46 帧稀疏采样池**（平均每分钟仅 1 帧、缺少同色异姿舞台竞争帧）上测出 `ALL NO-PROMPT` 领先；**但实际切回全零指令重刷全库 `5,897` 个 `turbo8` 点后再跑同口径 32 样本全库盲测，`ALL NO-PROMPT` 严重退化**——`G1_zoom_cover Top-5` 从 `10/11` 跌至 `5/11`（`MeanRank` 从 `2.55` 恶化到 `6.09`），`G3_sub_crop` 中位排名从 `5.5` 退化到 `8.0`。逐帧解码 `#4` 误排前五的画面（`01:56.7` 抱胸、`00:20.1` 垂手、`00:19.2` 大字 T-pose）与像素级真值帧 `13:13.13`（`RGB_MAD = 20.04`）证实：**去掉 `DOC_PROMPT` 后模型退化为底层灯光/色彩直方图匹配**——只要舞台恰好切着同款青蓝色聚光灯，动作完全无关的帧余弦就能飙到 `0.935 ~ 0.939`，压过真正比剪刀手的帧；而加上 `DOC_PROMPT` 强迫模型做视觉语义描述后，上述青蓝灯光异姿态干扰帧被压低 `~0.020`（`0.916` vs `0.9387`），`13:13.13` / `13:13.97` 立刻回到前排。
- **结论（定案，全部对齐官方源码模版并保持 `turbo8` 不变）**：
  - 核查官方 `Tencent/WeMM-Embedding` 仓 `mmeb_v3_eval/src/data/eval_dataset/` 硬编码模板与 `ziyjiang/MMEB_Test_Instruct` 原始数据，确认：
    1. 入库 `DOC_PROMPT`（`"Describe the visual content of this video frame."`）直接对应官方 `msvd_dataset.py` 候选指令 `"Describe the visual content of this video."`：单帧把宾语 `video` 替换为 `video frame` 属安全名词槽位内插（同图余弦 **`0.9881`** / $8.86^\circ$，正负安全分差反而略高 `+0.0340` vs `+0.0328`），是防止色彩直方图退化的必要护栏；
    2. 官方 MMEB `I-VG`（`RefCOCO` / `MSCOCO` / `Visual7W-Pointing`）实为**反向选择题**（`全图 + 指代文字 → 从候选裁剪框里挑对的框`，候选小图只带描述句 `"Represent the given cropped image of the object"`），**训练期从未包含“纯裁剪图 → 大图”的空间包含算子**，因此 `"contains this cropped region"` 属算子级 OOD；
    3. 仅保留纯图查询与入库同构对称的 `DOC_PROMPT`、纯文本保留 `"Find the video frame that matches this description:"`、**图文融合 `image_text` 同步改用官方 `momentseeker_dataset.py` 同构句 `"Select the video frame that aligns with the given text and image:"`**（15 样本自然视频 CIR + `redis` OCR 实测总均值 **`12.00` vs 旧版 `12.93`**，彻底消除整图换场景 `self-stuck` 自吸附且兼顾局部框消歧 `REF MeanRank 5.00`）。
  - 在「`DOC_PROMPT` 入库 + `turbo8`」基线上对比 `CROP_PROMPT` vs 对称 `DOC_PROMPT` 共 **6 组 62 样本实测**中，对称 `DOC_PROMPT` 全胜：`G1_zoom_cover`（`MeanRank 2.55 vs 6.36`，`13:13` 封面 `#3 vs #26`）、`G2_whole_frame`（`1.36 vs 1.82`）、`G3_sub_crop`（`7.80 vs 25.00`）、`redis` 66 帧终端 OCR（`2.20 vs 2.70`）、154 帧混合池 `9%~16%` 极小裁剪（`9.08 vs 12.00`）与 `25%~36%` 中等裁剪（`3.75 vs 5.62`）。

### 字幕倒排关闭位置向量，改用不可变 `NormSeq` 单趟线性扫描
- **背景**：在 Bleve 字符 `g1 / g2 / g3` 上开启 `IncludeTermVectors` 会为长视频逐字稿写入海量字符级位置数组，显著放大索引体积与建索引写放大。
- **结论**：字幕轨仅用 Bleve `BM25` 做按词分组归一化的 Top-`C` 粗召回；精排直接从 `redis-cache` `MGet` 按 `(NormVersion, sub_key)` 不可变路径寻址的纯 UTF-8 `NormSeq`，用首双字哈希索引单趟扫描提取极大连续公共子串（与二维 LCP DP 严格等价，零矩阵分配），仅对最终 Top-`M` 命中按需反序列化 `SubtitleDoc` 还原毫秒时间戳与 Snippet。

### 「综合」异构混排去除分档特判，收敛为单一通道权重
- **背景**：初版混排曾叠加创作者前后缀加分、分档跳变（`tier`）、ASCII `0.5` 字重、`0.50` 准入硬门槛、多值字段 `0.95` 折扣、`?p=N` 额外 `+0.02` 补丁以及原始 URL 域名入索引等大量局部规则。
- **问题**：分段函数与硬阈值在边界处产生非单调排序跳变，原始 URL 中的 `bilibili.com/video` 还会污染英文关键词召回。
- **结论**：`{id}:meta` 有提取器词元时只索引离线词元（含 `BV?p=N`、`BV ↔ av`、YouTube ID），不索引域名模板与创作者名；创作者匹配度统一用查询覆盖度 $R_q$ 与实体非空白码点占比 $P_e$ 的调和平均 $F_1(R_q, P_e)$ 度量（精确匹配自然满分，短通用词命中长频道名因 $P_e$ 低自然下沉）；全局仅保留一套线性通道权重（ID `1.50`、创作者 `1.40`、标题 `1.15`、字幕 `1.00`、标签 `0.85`）配合 `DisjunctionMax`（$\lambda = 0.20$）平滑合成。

### RocketMQ 5.5 独立 Proxy（Cluster Mode，废除 `--enable-proxy` Local Mode）
- **背景**：单机开发态最初采用 `mqbroker --enable-proxy`（Local Mode）同进程内嵌 gRPC Proxy，以减少一个 JVM 容器。
- **问题**：定位长视频任务无限重跑时发现 RocketMQ `5.0 ~ 5.5.x` Local Mode 存在上游续租缺陷（`LocalMessageService#changeInvisibleTime`，已提报 `apache/rocketmq#11694` / PR `#11695`）：当单 Topic 多 Tag 过滤或批量拉取使消息偏移量 `offset` 大于拉取起始点 `startOffset` 时，Broker 侧 `ChangeInvisibleTimeProcessor#appendCheckPointThenAckOrigin` 以 `ck.setStartOffset(offset)` 写入新 Checkpoint，但 `LocalMessageService` 组装返回给客户端的新 `ReceiptHandle` 时仍填入了旧的 `handle.getStartOffset()`，且因调用 9 段 `ReceiptHandle#encode()`（末尾默认 `0`）与 `ConsumerProcessor#createHandle` 二次拼接 `commitLogOffset` 撞成 10 段而使续租后的 `commitLogOffset` 归零。自第二次续租起，后续续租与最终 `Ack` 携带的 `startOffset` 均无法命中新 Checkpoint，每次续租到期都会向 `%RETRY%` 裂变出一条幽灵重投消息。
- **结论**：Compose 切换为官方主干 **Cluster Mode**（独立 `rmqbroker` + `rmqproxy`，`ClusterMessageService` 经 `MQClientAPIImpl` 原生以 `offset` 构造新 `ReceiptHandle`，客户端无需侵入解析私有句柄格式）。同时保留纵深防线：`queue.RenewMessageLease` 在 RPC 报错或返回空句柄时回滚原 `ReceiptHandle`（防止 Go SDK 置空句柄），`WaitGroup` 串行等待续租协程退出后再发 `Ack`，且 Master 在任务进入终态或收到已终态/旧代次任务的迟到 `TASK_EVENT` 时统一写按派发代次隔离的 `tmp/cancel/{task_id}/{dispatch_gen}` 墓碑（重试直接递增 `dispatch_gen`，绝不删除旧墓碑），确保任何至少一次重投都能被无状态 Worker 毫秒级短路。

### Worker 单 Topic + 原生 POP `ChangeInvisibleDuration` 退避（废除 `UPSEEK_RETRY_TASK`）
- **背景**：初版为兼容 RocketMQ 5.x 强类型 Topic（`NORMAL` 拒收延迟消息），单独建了 `DELAY` 类型的 `UPSEEK_RETRY_TASK`，并在每个 Worker 消费组内用单协程 `SimpleConsumer` 同时订阅 `UPSEEK_INGEST_TASK`（热）与 `UPSEEK_RETRY_TASK`（几乎常空），`awaitDuration = 10s`。
- **实测问题**：全链路压测中发现空闲 Worker 接取新 `FETCH` 工单竟在 `PENDING` 干等 `33.5s`（`09:09:37 → 09:10:10`），且相邻 `VISUAL` 任务间亦固定出现 `10~12s` 空窗。排查确认两层根因：① RocketMQ 5.x `ReceiveMessageRequest` 单次 RPC 仅长轮询单个队列，单协程串行轮询“一热一冷”两个 Topic 时，每次抽中空的 `UPSEEK_RETRY_TASK` 必然干等满 `10s`；② `rocketmq-clients/golang/v5@v5.1.4` 的 `simple_consumer.go:296-307` 每次 `Receive()` 重新遍历 Go `map` 拼装 `topics` 切片且未排序，导致 `topicIndex` 轮询失效、退化为 50% 随机抽签，连续 3 次抽中空重试 Topic 放大出 `33.5s` 卡顿。
- **结论**：废除独立 `UPSEEK_RETRY_TASK`，退避重试改走 RocketMQ 5.x `SimpleConsumer` 原生 POP 语义——遇可重试错误且 `wm.Attempt < maxWorkAttempts` 时，先串行停止后台心跳续租协程再调用 `ChangeInvisibleDuration(mv, delay)`（`retry.go` 退避区间 `30s~15m` 完全落在 Proxy 允许的 `[0, 12h]` 内）并跳过 `Ack`，由 Broker POP Revive 到期自动转入 `%RETRY%<Group>` 重投；Worker 消费端将 Broker 1-based `mv.GetDeliveryAttempt()` 映射为 `wm.Attempt`（保持 `tmp/{task_id}/{gen}/{attempt}` 隔离与 `video_task.retry_count` 语义不变），每个 stage 仅订阅单个 `UPSEEK_INGEST_TASK`，彻底消除 10~34s 多 Topic 空等并规避 Go SDK 随机轮询缺陷（改造后连续 3 次空闲派发实测 `created_at → 任务开始` 延迟降至 `181ms / 56ms / 54ms`）。

### 独立 `SPRITE` 节点与单包两级雪碧图（废除入口混装与临时多图散存）
- **背景**：时间轴悬停预览与多模态 AI 导读均需要视频关键帧雪碧图。但前端预览需要高密度（如 B 站 `5s` 最小步长、`10×10` 分页至多 `18` 张共 `1,800` 帧，详参 [`docs/research/sprite_sheet_sampling.md`](research/sprite_sheet_sampling.md)），而多模态 LLM 视觉编码器单图长边约 `1024~1536px`，直接塞 `10×10` 会压糊文字且单次塞十几张消耗数万视觉 Token。
- **为什么不塞进 `FETCH / DEMUX` 或 `VISUAL`**：塞进 `FETCH` 会迫使原本零落盘流式直传 S3 的外网拉流节点混入本地 FFmpeg 解码，且历史稿件补刷或调整母版参数时若走 `DEMUX` 特判 `payload_json` 会导致同一条 `URL_FETCH` 视频同时出现 `FETCH` 与 `DEMUX` 两个互斥入口状态；塞进 `VISUAL` 则把纯 CPU 预览资产强绑到慢速 GPU 服务与 `visual_model` 空间重算上，并阻塞导读。至于早年废除的 `FRAMES` 只是 `VISUAL` 上游用完即焚的临时跳板，而 `SPRITE` 是与 `ASR` 平级的一等持久化资产。
- **结论**：
  1. **中游对称分支 `FETCH|DEMUX → {ASR, SPRITE, VISUAL}` + `{ASR, SPRITE} → SUMMARY`**：`SPRITE` 仅读本地 `video_key` 做 Cgo 关键帧跳解，可独立 `redo("sprite")` 零外网补刷，同时解除自动导读对慢速 GPU `VISUAL` 的无谓等待。
  2. **单包容器 `USPR` + 两级解耦采样**：多张 `320×180 @ 10×10` WebP 分页与时间戳清单封装进单一 `USPR` 二进制对象（`videos/{id}/sprite_{tok}.pack`，将单视频至多 `19` 次小对象 `PUT/DELETE` 合并为 `1` 次，浏览器凭离线预签名 `sprite_url` 直接向 S3 发 `HTTP Range` 零解包按页拉取 WebP）；`SUMMARY` 阶段按 `sys_config`（`summary.sprite`，默认 `4×4` 最多 `18` 张）从母版等距挑格零缩放拼成 `1286×798` Contact Sheet 推送给多模态 LLM。

### Java 无状态控制面与三语言垂直分层（单模块 7 包 ArchUnit DAG、Go `:8103` 外链 RPC、Elasticsearch 9.5 外置倒排）
- **背景**：Go Master 原采用单写者内嵌 Bleve 磁盘索引与进程内 SSE Hub，无法在负载均衡后水平多开；同时团队希望引入标准大厂 Java 控制面技术栈（Spring Boot 3.5 + JDK 21 虚拟线程 + MyBatis-Plus + Redisson + ShedLock + Elasticsearch + Qdrant gRPC），但又不愿引入 FFmpeg/JNI 绑定或在 Java/Go 两端重复维护 B 站 WBI 签名、`buvid` 与 `yt-dlp` 外链爬取代码。
- **架构取舍**：
  1. **严格一刀切、零 Worker 重叠**：Java（`java/`）仅承担无状态控制面（API / 鉴权 / 限流 / 上传状态机 / MQ 编排结算 / Online GC / 检索聚合 / SSE），绝不消费 6 个算力队列、不引入 FFmpeg/JNI；Go（`UPSEEK_ROLE=worker`）继续独占 6 类算力任务，并顺手监听内网只读端点 `127.0.0.1:8103`（`/internal/extract/{preview,meta,resolve-creator}`，请求体透传 `bili_sessdata`，维持 Worker 零 DB/Redis 依赖），Java 侧仅留 `~150` 行纯离线字符串 URL 规则（`core/UrlRules`），彻底消除双份爬虫维护。
  2. **单 Maven 模块 + 7 包 ArchUnit 强门禁（废除拆 7 个子模块 POM）**：同仓控制面无需多工程独立发版，强拆多模块 Maven 会徒增跨模块 DTO 拷贝与 POM 样板；改为单模块 + 统一 `dal/` 数据访问层 + 上层 5 域纵切（`core ← dal ← {storage, system} ← search ← pipeline ← catalog`，最深 2 层），由测试期 **ArchUnit 1.5.1** 焊死无环 DAG 依赖与「仅 `com.upseek.storage..` 允许调用 S3 `deleteObject*`」P0 红线。
  3. **四项无状态水平多开改造**：① 倒排从内嵌 Bleve 迁至 **Elasticsearch 9.5.7**（内置 `ng1/ng2/ng3` 零外置插件，单次 `filters` 聚合取平滑 IDF，沿用 `NormSeq` 单趟 LCS 精排，带并发删除防复活复查）；② SSE 通过 `redis-core` Pub/Sub 频道 `upseek:events:video` 跨节点广播 + 150ms 节流合并；③ `sys_config` 采用 Caffeine L1 + `redis-cache` L2 + `redis-core` Pub/Sub `upseek:cfg:invalidate` 跨节点即时失效；④ 分片上传 `/complete` 改用 **Redisson 3.52 Watchdog** 自动续期锁，`retention / RecoverStale / esStartupSync` 由 **ShedLock** 防重，`obj_gc_queue` 沿用 `FOR UPDATE SKIP LOCKED`。
- **实测结论**：双节点实测（`:8090` + `:8091` + Go Worker `:8103` + ES 9.5.7 + SeaweedFS 4.48 + RocketMQ 5.5）下，`sys_config` 跨节点失效 `<250ms`、跨节点 SSE 实时触达、SeaweedFS SigV4 读预签名与 `Content-Length` `403` 拒签、`0` 字节指纹判重及 Java→MQ→Go `DEMUX/SPRITE`→Java 结算全链路一次跑通，且前端零改动通过全部 103 项 Vitest 单测。

### Elasticsearch 9.5 双索引隔离、版本化命名与静态元数据边界
- **背景**：Go 侧 Bleve 将 `{id}:meta` 与 `{id}:{cc|asr}` 共存于单本地索引（规避多目录/文件锁/段合并运维负担）；迁至 ES 9.5.7 后拆分为独立元信息索引与字幕轨索引，需通过对照实测确认单/双索引在存储、延迟、IDF 区分度与 BM25 长度归一化上的真实差异，并界定 MySQL ↔ ES 之间的状态边界。
- **ES 9.5.7 对照实测（500 视频、短 `_meta` + 633~12,476 字混合长字幕，中位数 3,730 字）**：
  1. **存储与延迟近乎持平**：同等 Multi-field 映射下，单索引 `5.24 MiB`（写入 `412ms`）vs 双索引 `5.26 MiB`（`meta 199 KiB + sub 5.07 MiB`，写入 `377ms`）；预热后 Top-300 字幕召回单索引 `12.2–13.8ms` vs 双索引 `12.5–14.3ms`，单次 `filters` 聚合取 IDF `3.48ms` vs `3.39ms`。
  2. **双索引避免 IDF 稀释与 BM25 短文本偏置**：热库（500 meta + 500 sub）下，双索引高频词与稀有词区分度 `IDF(红黑树)/IDF(视频) = 4.62 / 0.69 = 6.66×`，单索引因短 `_meta` 拉高全库文档数而使高频词 `视频` 的 IDF 虚高 `+51%`（`1.05`），区分度下降 `-29%` 至 `4.73×`；虽然 10k+ 长视频埋点稀有词排名无差异（平均第 `3.50` 名），但常见多词查询在单索引下因 `avgdl` 被短 `_meta` 稀释，Top-20 明显偏向较短字幕（平均 `5,483` vs `7,838` 字，`Jaccard@20 = 0.538`；中英混合 `5,858` vs `7,522` 字，`Jaccard@20 = 0.379`）。仅在全库 `0` 条字幕的冷启动窗口，单索引能借标题 DF 提供非恒定 IDF。
  3. **跨索引单次 `_bulk` 删除抹平删单开销**：`deleteVideo` 由 3 次串行 `DELETE`（`42.14ms`）合并为 1 次跨索引 `_bulk`（`refresh=true`），实测降至 `18.70ms`（与单索引 `_bulk` `17.89ms` 基本一致）。
- **结论**：
  1. **保留双索引并按 `CURRENT_NORM_VERSION` 版本化命名**：使用 `upseek_video_meta_v{N}` 与 `upseek_subtitle_track_v{N}`，确保 `SubtitleNorm` 规范化规则升级时标题/标签与字幕索引同步重建（启动时不激进自动删除旧版索引，保障多副本滚动升级平滑）。
  2. **字幕轨关闭冗余位置索引**：`norm_seq.{g1,g2,g3}` 仅走 `term` 召回，显式设为 `index_options: freqs`（与 Bleve `IncludeTermVectors=false` 对齐）；元信息 `parts.{g1,mg2,mg3}` 保留默认 `positions` 与 `position_increment_gap=100` 以支持 `match_phrase` 精确子串匹配。
  3. **严守 ES 静态元信息边界（禁止无 CDC 的应用层状态双写下推）**：ES 仅缓存创建后基本不变的检索字段（`video_item_id`、`creator_id`、`platform`、`pub_ts`、`parts` / `norm_seq`），绝不将高频可变的 `list_status`（由五轨实时推导）或 `updated_at`（受 `norm_version` 等内部更新触发 `ON UPDATE CURRENT_TIMESTAMP` 漂移）以应用层双写同步进 ES；列表分页与状态过滤继续以 MySQL 为单一事实源（`WHERE id IN (...)`），杜绝无 Binlog CDC 时的静默状态漂移与并发乱序覆盖。
  4. **Go 控制面同步迁至同一 ES 双索引**：Go 侧已彻底移除 Bleve 依赖及 `cmd/index-probe`，改用零外部依赖标准库 `net/http` 客户端直连同一套 `upseek_video_meta_v{N}` / `upseek_subtitle_track_v{N}` 并补齐写后 MySQL 存在性防复活复查，消除 `--backend=java|go` 切换时的双索引分裂与行为漂移。

---

## 工程经验

### RocketMQ 5.5 启动与批量初始化踩坑
- **Broker 冷启动首次向 NameServer 注册存在硬编码 `10s` 延迟，且健康检查不宜直接跑 `mqadmin`**：`BrokerController.start()` 末尾虽然同步调用了一次 `registerBrokerAll`，但 `BrokerOuterAPI.registerBrokerAll` 入口检查 `getAvailableNameSrvList().size() > 0`，而该列表由异步线程 `NettyRemotingClient.scanAvailableNameSrv()` 连接成功后才写入——冷启动时主线程跑在扫描线程之前，首次同步注册被静默跳过（无报错、无日志），真正的首次注册来自 `scheduleAtFixedRate(..., 10000L, ...)` 的 10 秒后定时触发。由于 `rmqproxy` 启动时自动建 `DefaultHeartBeatSyncerTopic` 与 `rocketmq-init` 均依赖 `DefaultCluster` 已在 NameServer 可见，健康判据必须验证「本轮启动已完成注册」而不能只看 `:10911` 端口；若健康检查直接调 `sh mqadmin clusterList`，每次探针都会拉起 `-Xms1g` JVM 并在退出时卡满 `NettyRemotingClient.shutdown()` -> `EventLoopGroup.shutdownGracefully()` 的硬编码 `2s` quietPeriod（单次耗时 `~3.3s` 且稳态持续轮询吃资源），因此 compose 改为在容器每次启动前向 `broker.log` 写入 `=== BOOT ===` 标记，由 `:10911` TCP + `awk` 检查标记后出现 `Registering current broker to name server completed`（单次 `~2ms`，配合 `start_interval: 500ms` 毫秒级放行）。同时官方 `mqnamesrv` / `mqbroker` / `mqproxy` 启动脚本未用 `exec`，直接运行会让 PID 1 `sh` 吞掉 `SIGTERM` 导致 `stop` 硬等 `10s` 触发 `SIGKILL` 并留下 `store/abort`，因此统一 `trap` 转发至 `mqshutdown` 优雅停机。
- **`sh mqadmin` 单次调用耗时 `~3.3–3.6s`**：`tools.sh` 默认带 `-Xms1g` 起完整 JVM，且 `NettyRemotingClient.shutdown()` 无参调用 `shutdownGracefully()` 每次退出固定等待 `2s`；逐条创建 2 个业务 Topic + 7 个 `%DLQ%` + 8 个订阅组共 17 次调用需 `~60s`；改为 `updateTopicList` / `updateSubGroupList` 读 `deploy/rocketmq/{topics,groups}.json` 批量提交后，仅需 2~3 次 JVM 启动（`dev.sh` 热重启在配置与 `rmqbroker` 容器未变更时进一步跳过重复 `rocketmq-init`）。
- **批量 JSON 中 Topic 属性键必须带 `+` 补丁前缀**：`AttributeUtil#alterCurrentAttributes` 在新建与更新两条路径都把 `TopicConfig.attributes` 当作增量补丁解析，裸写 `"message.type": "DELAY"` 会报 `"only add attribute is supported while creating topic"` 或 `"wrong format key"`，必须写为 `"+message.type": "DELAY"`（落盘时自动剥除 `+`）。
- **`apache/rocketmq:5.5.0` `updateTopicList` 批量早退上游缺陷（`apache/rocketmq#11519` / PR `#11520` 已合入上游 `develop`，与 Proxy 模式无关）**：反编译 `AdminBrokerProcessor#updateAndCreateTopicList`（字节码偏移 `643–768`）及核对上游源码确认，该逻辑位于 Broker Remoting 管理面（`mqadmin` 直连 NameServer/Broker，不经过 `rmqproxy`）：遍历批量列表时只要遇到**第一个已存在且配置未变**的 Topic（如排首位的 `UPSEEK_INGEST_TASK`），就直接执行 `return response;` 提前结束整个方法，跳过排在后面的全部新增 Topic，而 `mqadmin` 仍打印成功并退出 `0`。因此 `deploy/rocketmq/init.sh` 先调 `topicList` 过滤出缺失子集再提交批量创建（修改已有 Topic 属性时手工跑单条 `updateTopic`）。

### SeaweedFS 单节点 Raft 选举空窗与多 TTL 卷耗尽
- **单 Master 必须显式传 `-master.peers=none`**：省略该参数时 `isSingleMaster=false`，单节点仍走通用 Raft 选举等待满 `-electionTimeout`（默认 `10s`）才成为 leader，期间 filer 与 S3 网关一律报错 `raft.Server: Not current leader`；显式声明后走 `fastResume` 毫秒级就绪。
- **`-volume.max` 必须留足卷类余量**：SeaweedFS 按 `(collection, ttl, replication)` 切分物理卷类，普通 `PUT` 与带生命周期规则的对象会分配不同卷类；默认 `-volume.max=8` 在第二个卷类出现时即耗尽配额并抛 `No writable volumes`（S3 `500`），compose 显式设为 `100`。

### Python 推理 `trust_remote_code` 版本锁、离线隔离与弃用提示
- **固定 commit SHA 兼顾防漂移与新机自动拉取**：`MOSS-Transcribe-Diarize` 的自定义架构与 `WeMM-Embedding-2B` 的池化封装随 HuggingFace 模型仓分发（底层主干均复用 `transformers` 内置 `qwen3` / `qwen3_5`），加载时必须开 `trust_remote_code=True`。为杜绝运行期联网与上游模型仓代码静默改动，`serve` 进程强制 `HF_HUB_OFFLINE=1` + `local_files_only=True`，并在 `upseek_inference/models.py` 锁死已审计的 40 位 commit SHA；`dev.sh` 启动前先离线校验快照完整性，仅在新机缺缓存时按固定 SHA 下载。
- **`MOSS` 启动时的 `AutoFeatureExtractor` 弃用提示**：源自模型仓 `processing_moss_transcribe_diarize.py` 声明了 `feature_extractor_class = "AutoFeatureExtractor"`（触发 `transformers 5.x` 加载期单次提示），不影响推理结果或性能。

### `dev.sh` 退出时 `air` 子进程孤儿化与端口残留
- **`air` 编译运行路径不在工作目录根下**：`golang/.air.toml` 默认把热重载二进制编到 `golang/tmp/upseek` 运行；Bash 退出清理时若先向 `air` 发信号再查子进程树，或未等满 `.air.toml` 的 `kill_delay = "3s"`，`tmp/upseek` 容易脱离父进程残留并继续占用 `:8090`。`dev.sh` 因此改为发信号前递归快照整棵后代进程树并兜底匹配 `golang/tmp/upseek`，轮询等待退场后再清理 `golang/tmp`。

### Starlette `Request.is_disconnected()` 抢读 ASGI 流导致流式 Multipart 丢块
- **根因**：Starlette 的 `Request.is_disconnected()` 内部直接调用 `await self._receive()`，若此时请求体尚未读完且接收队列中恰好有待消费的 `http.request` 数据块，该块会被静默弹出并丢弃（仅判断 `type == "http.disconnect"`）。`api_asr.py` 原本在流式读取 `multipart/form-data` 前就启动了轮询 `is_disconnected()` 的 `disconnect_watcher`，一旦首块（含 `--boundary` 头）被抢读，`stream_multipart_request` 从音频裸字节块起读即报 `400 invalid multipart/form-data payload`；中途被抢读则会静默损坏音频流（`api_visual.py` 因 FastAPI 在进路由函数前已读完 JSON 请求体而未受影响）。
- **修复**：请求体接收阶段直接交由 Starlette `request.stream()` / `request.body()` 原生抛出 `ClientDisconnect` 感知断连，待请求体完整落入临时文件后再启动 `disconnect_watcher` 守护后续 GPU 推理与外部拉流。

### `MOSS-Transcribe-Diarize` 尾部静音早停/坍缩与非语音复读环治理
- **现象与根因**：在 `MossTranscribeDiarize` 单流因果序列中，提示词紧接 `<|audio_end|>`，解码首步隐藏状态对音频末尾块高度敏感。片尾带 `≥0.25s` 静音或残响底噪时，口播音频易丢失全篇 `[start][Sxx]` 标记（上游 `#61`），而首步 `'['` 与 `<|im_end|>` 本就处于临界平衡的伴奏翻唱歌曲（如 `BV1kP41127mA` 全长 `305.57s`，末尾 `1.6s` 近数字静音使首步 `logit('<|im_end|>')` 从 `20.375` 翻至 `21.000` 压过 `'['` 的 `19.875`）会直接在第 1 步输出 `<|im_end|>` 返回空轨。
- **为什么不用 `min_new_tokens` 或强行屏蔽首步 `<|im_end|>`**：上游实测（`#11`、`#63`、HF `#27`）与本地复现证实，纯音乐或微弱底噪一旦被强推跨过首步 EOS 进入 `'['`，极易陷入 `[0.00][S01][0.06][S02]...` 空时间戳无限循环直至耗尽 `max_new_tokens=32768`（独占 GPU 锁约 90s），或泄漏底座 `Qwen-Omni` 拒答复读（`#31`、`#59`）。
- **结论**：统一在推理锁外做全片静音短路与自适应尾部静音裁剪（保留 `≤100ms` 尾余量，不动片头、零时间戳偏移），在解码循环每 `256` 步做周期复读与空时间戳环早停截断，并将输出解析升级为兼容缺省 `[Sxx]`（默认赋 `S01`，对齐 `#40` / PR `#42`）的 $O(N)$ 字符状态机（消除旧版嵌套正则在连续异常标签串上的 $O(N^2)$ 回溯与伪正文吞并）。

### AI 导读一律走 SSE 流式（`stream: true`）+ 提示词内嵌契约、纯视觉无字幕准入与有界自修复（废除非流式 `json_schema` 盲解）
- **实测现象与根因**：在 `auto/deepseek-v4.1-flash` 等 OpenAI 兼容推理模型网关上实测暴露两类问题：
  1. **非流式断流**：推理模型在吐出首个正文 Token 前会先生成数十秒 `delta.reasoning_content`；非流式请求在整个思考与长文本生成期间 TCP 响应体完全静默，极易触发网关、NAT 或反向代理的空闲读超时而断流，且客户端固定总超时（如 `5m`）还会误杀仍在正常输出的长视频导读。
  2. **非严格 `json_schema` + 空洞提示词导致空壳导读入库**：OpenAI `json_schema` 协议在未显式声明 `"strict": true` 与 `"additionalProperties": false` 时不保证受限语法解码（实测 `auto/deepseek-v4.1-flash` 在省略 `strict` 时退化为普通 `json_object` 自拟键名，而在传 `strict: true` 但提示词未解释字段语义时又会填出 `overall_summary: ""`、全 `0` 秒空串来满足裸 Schema），同时部分纯 `openai_compat` 端点（如官方 DeepSeek / 部分推理路由）仅支持 `json_object` 不支持 `json_schema`；旧版 `json.Unmarshal` 未做业务非空校验，导致空壳结果直接晋升入 `blobs/`。
- **结论**：
  1. `HTTPLLM` 统一开启 `stream: true`（`Accept: text/event-stream`），取消固定整包 `Client.Timeout`，改为响应头超时 + 单次读块空闲看门狗（`90s`，任意 SSE 注释行、`reasoning_content` 或正文增量均续期）；请求侧改用跨平台通用的 `response_format: {"type": "json_object"}`（遇 `400` 拒绝 `response_format` 的端点自动无该字段重试一次），提示词显式内嵌字段契约；`HTTP 429 / 502 / 503 / 504` 与流空闲超时 `ErrStreamIdle` 统一经 `retry.After` 交由 RocketMQ POP 退避重投。
  2. **纯视觉无字幕准入与防幻觉边界**：针对纯动画 / 音乐 / 默片（如实测 `BV1ph4y1g75E`《火柴人 VS 数学》，`14:03`，`asr_status=EMPTY`），控制面与 Worker 统一放行「视觉 LLM + `sprite_status=READY` + `summary.sprite.max_sheets > 0`」，但纯视觉模式下若雪碧图读取/重拼失败或网关拒收多图则直接报错、**禁止降级回单封面或纯文本**以防标题幻觉（实测 `vid=21` 附送 `11` 张 `4×4` 宫格图、`29.95s` 一次产出 `23` 个严格升序无重叠章节，准确读出画面算式演进与结尾 `φ / ζ` 彩蛋，并落盘 `src_sprite_key` 参与过期检测）。
  3. **有界确定性校验 + 1 轮自修复**：落库前剥离可选代码块围栏，校验非空字段、合法时间码、拒绝同起点/嵌套吞并/`>10s` 大段重叠（仅对 `≤10s` 相邻边界微小交叠做钳位对齐）；仅在 JSON 提取或结构/时间轴校验失败时触发**最多 `1` 轮**文本自修复（回传原始响应与具体校验错误，不重传宫格图），不引入高延迟/高成本的多 Agent Planner-Critic 循环。

### 废除独立 `UPSEEK_RETRY_TASK`，改用 RocketMQ 5.x 原生 POP `ChangeInvisibleDuration` 退避重投
- **实测现象与根因**：在全链路压测中发现空闲环境下单次 `redo("sprite")` 从派发到 Worker 进入 `RUNNING` 出现 **`10s ~ 33.5s`** 的异常拾取抖动。追查 `rocketmq-clients/golang/v5@v5.1.4` 源码（`simple_consumer.go:296-307`）定位到两个叠加问题：
  1. 单 `SimpleConsumer` 同时订阅业务 Topic `UPSEEK_INGEST_TASK` 与几乎常年为空的 `UPSEEK_RETRY_TASK`，每次长轮询 `Receive(ctx, 1, 10s)` 仅挑一个 Topic；
  2. SDK 内部按 `topicIndex` 轮询前，把订阅集合存在 Go `map` 里直接 `for k := range sc.subscriptionExpressions` 遍历，Go `map` 迭代顺序每次随机化，导致原本的确定性轮询退化成 `50%` 掷硬币——连掷 2~3 次命中空 `UPSEEK_RETRY_TASK` 即空等 `20~30s`。
- **为什么不改 `PushConsumer` 或保留双 Topic 拆双消费者**：GPU/LLM 任务执行时间跨度大（秒级至数分钟）且本地推理严格要求每类 `concurrency=1` 顺序背压，`SimpleConsumer` 的显式 `Receive(1)` + `Ack` / `ChangeInvisibleDuration` 天然匹配长耗时算力节点；保留独立空重试 Topic 还会平白翻倍消费者与连接数。
- **结论**：彻底删除 `UPSEEK_RETRY_TASK` 及其全部生产/消费/建表配置，每个 Worker 消费组只订阅唯一的 `UPSEEK_INGEST_TASK`（按 `task_type` Tag 过滤）；遇到可退避错误（`429 / 502 / 503 / 504 / ErrStreamIdle`）时直接调用 `SimpleConsumer.ChangeInvisibleDuration(mv, delay)` 交由 Broker 延迟重投，并以 `mv.GetDeliveryAttempt()` 驱动精确重试计数与上限收敛。实测修复后空闲拾取延迟从 **`33.5s` 降至 `54 ~ 181ms`**；本地 mock `429 Retry-After: 15` 实测 Broker `%RETRY%CG_GO_SUMMARY` 于 `17.13s` 后精准触发第 2 次投递并 `DONE`（`retry_count=1`）。

### 高维浮点向量二进制化传输（`UVIS` v1 `visual.bin` 与 `/v1/embeddings` Base64，废除 JSON 十进制浮点文本）
- **实测现象与根因**：
  1. **聚簇交接文件 `3.16×` 体积膨胀与 `64 MiB` 击穿**：`#5 False Alarm`（`346s` 4K 高动 MV）保留 `7,805` 锚点帧，在 `2048d` + `τ = 0.960` 下聚簇出 `4,065` 个代表帧点位（`832.5 万` 个 `float32`，原生小端二进制仅 `31.76 MiB`），旧版序列化为十进制 ASCII `visual.json` 后暴涨至 **`105,647,063` 字节（`100.75 MiB`）**——既击穿了旧 `blob.GetBytes` `64 MiB` 单缓冲硬上限，又在 Worker/Master 双端白跑近千万次 `strconv` 浮点文本转换，且原 `UploadFileMultipart` 还对临时文件白算了一遍整文件 `SHA-256`。
  2. **聚簇前推理接口 `3,235 万` 浮点数文本编解码**：`#4` 29 分钟 4K 视频解码出 `15,799` 锚点帧（`15,799 × 2,048 = 3,235.6 万` 个 `float32`），旧版 `HTTPEmbedder` 请求 `"encoding_format": "float"`，导致 Python 推理端与 Go Worker 之间往返序列化/反序列化约 **`370 MiB`** 的十进制浮点 JSON。
- **解决**：
  1. **临时点集改用 `UVIS` v1 定长二进制流 `visual.bin` + 无哈希分片流上载**：`16B` 文件头（`"UVIS" + uint16(ver=1) + uint16(flags=0) + uint32(count) + uint32(dim)`）保障魔数与版本校验安全，逐点顺序写入标量头、区间与 `dim×4B` 小端 `float32` 裸块（`#5` 暂存体积由 `100.75 MiB` 压回 **`~31.9 MiB`**），Master 经 `blob.GetStream` + `limitedStreamReader`（上限 `1 GiB`）流式逐点读取入库 Qdrant。
  2. **本地与兼容推理默认启用 `encoding_format: "base64"`**：对齐 OpenAI 官方 SDK 默认行为，Python `/v1/embeddings` 直接输出小端 `<f4` 字节块的 Base64 字符串、Go 端直接按 `binary.LittleEndian` 还原 `[]float32`（仅对 `bailian` 驱动保留 `"float"` 兼容），彻底消除全链路浮点十进制字符串转换。

### 长视频单线程 `Medoid-Ball` 聚簇 `7.5 分钟` 卡顿（单帧初始堆 `>= τ` 精确剪枝 + 基线 `SSE2` 分块）
- **实测现象与根因**：为避免多任务并发时单 `VISUAL` Worker 抢占全部 CPU 核心，聚簇坚持**严格单线程执行**。但在 `29 分钟` 4K 演唱会（`#4`，存活 `15,799` 锚点帧、`2048d`）上单线程聚簇耗时长达 **`450.6 秒`（`7 分 30 秒`）**：
  1. `[][]float64` 矩阵占约 `2.0 GB` 内存，上三角镜像 `sim[j][i] = s` 按 `126 KB` 跨行随机写穿 L3 Cache，叠加单核标量循环无 SIMD（约 `220s`）；
  2. 更致命的是初始单元素簇对也按松弛下界 `minSim = 2τ² - 1 - 0.02 = 0.8232` 入堆。**数学上初始单帧簇存活期不原地扩容（合并总是新建簇 `u` 并淘汰 `a, b` 后再推 `(u, c)`），因此初始单帧对当且仅当 `sim >= τ (0.96)` 时才可能合并**——同舞台演唱会却把约 `1.25 亿` 对 `0.8232 ~ 0.9599` 的废对全塞进 `container/heap` 再逐个 `Pop` 丢弃（约 `230s`）。
- **解决**：维持**严格单线程**不动：`amd64 && cgo` 下采用 **2003 年 `x86-64-v1` 强制基线 `SSE2`（`128-bit`、`3×3` XMM 寄存器分块 + `64×64` 缓存分块、`[]float32` 展平矩阵减半至 `1 GB`，零 ISA 版本/CPUID 兼容风险，非 `amd64` 或 `!cgo` 自动走纯 Go 分块等价实现）**；堆逻辑将初始单帧堆收紧至 `>= τ`（实测同构池入堆数减少 `842×`），新簇入堆前做 $O(|u|+|c|)$ 中心可达性剪枝，并在 `worker/visual.go` 进入聚簇前补充 `emitLog` 消除任务日志长空白。单线程总耗时从 **`450.6s` 降至 `~21s`**（`SSE2` 矩阵 `11.72s` + 合并 `~9.5s`）。

### Java 控制面依赖对齐与构建部署踩坑（Spring Boot 3.5 + ES 9.5 + Reproducible JAR）
- **Spring Boot 3.5.16 BOM 与 `elasticsearch-rest5-client:9.5.7` 的 `httpclient5` 冲突**：SB 3.5 BOM 默认锁定旧版 `httpclient5 / httpcore5`，会在运行期触发 `NoSuchMethodError`；在 `java/pom.xml` 中显式覆写 `<httpclient5.version>5.6.3</httpclient5.version>`、`<httpcore5.version>5.4.3</httpcore5.version>` 并排除传递的 `commons-logging` 后彻底消除。
- **Elasticsearch 官方镜像拉取源**：国内网络直连 Docker Hub 拉取 `elasticsearch:9.5.7` 易遇 TLS `EOF`，`docker-compose.yml` 改用 Elastic 官方主镜像源 `docker.elastic.co/elasticsearch/elasticsearch:9.5.7` 可稳定直连拉取。
- **`@WebMvcTest` 切片隔离**：`@MapperScan` 不得直接挂在 `UpseekApplication` 主类（否则所有 `@WebMvcTest` 会尝试实例化 MyBatis Mapper 报错），须独立收口至 `dal/DalConfig`；同理 `SessionAuthFilter` 不标 `@Component` 而由 `SecurityConfig` 内 `new` 注册进 Security FilterChain，既避免 Servlet 容器重复注册过滤链两次执行，也避免污染 `@WebMvcTest`。
- **Spring Boot Reproducible Build 固定 JAR 时间戳陷阱**：`spring-boot-maven-plugin` 默认将 Fat JAR 的文件 `mtime` 置为 `1980-02-01`（`project.build.outputTimestamp`），若脚本直接用 `find src -newer app.jar` 判定增量构建会每次必重打；`dev.sh` 改用 `java/target/.dev-built` 独立时间戳文件判定源码是否更新。
