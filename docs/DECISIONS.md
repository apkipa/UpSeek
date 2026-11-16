# 架构决策与工程经验

本文档集中归档演进过程中的架构取舍（「为什么选 A / 废除 B」）与底层组件踩坑经验，使 [`docs/plans/DESIGN_v2.md`](plans/DESIGN_v2.md) 保持纯粹的当前态契约，[`docs/DEVELOPMENT.md`](DEVELOPMENT.md) 保持精简的操作手册定位。新增条目直接按无序号小节追加即可。

---

## 架构决策

### 全链路唯一摘要 `SHA-256`（废除 `CRC64NVME` 与客户端自报直写）
- **背景**：早期曾设想复用 S3 原生 `CRC64NVME` 校验和加速对象去重，或信任客户端上传时自报的哈希直接落入正式前缀。
- **问题**：`CRC64NVME` 属于非密码学校验和，不具备抗碰撞安全性；而在全局内容寻址（CAS）存储中，一旦允许未由服务端亲自字节级复核的对象进入 `blobs/xx/{hash}`，恶意或损坏客户端即可污染所有同哈希条目的共享资产（CAS 投毒）。
- **结论**：全链路统一只用 **`SHA-256`**（数据库存 `BINARY(32)`）。客户端分片与 Worker 产出统一先写隔离暂存区 `tmp/`，**必须经服务端流式读取实际对象验算真实 `SHA-256` 一致后**，方可由 Master `Promote` 进 `blobs/`。

### 无 `ref_count` 列的事件驱动增量 Online GC
- **背景**：CAS 共享对象需要安全的垃圾回收，常见直觉是在 `cas_blob` 上维护整数 `ref_count`。
- **问题**：对象存储（S3）与关系库（MySQL）之间不存在跨系统事务；进程崩溃、重试或并发秒传极易造成 `ref_count` 永久漂移（多减导致误删在用资产，少减导致永久泄漏），而定时全表扫描在数据增长后代价过高。
- **结论**：不设 `ref_count` 列。仅在「新晋升登记、重做替换旧哈希、删除视频行」三处事务内幂等写入 `cas_gc_queue(sha256, review_after)`；后台 GC 对到期哈希加 `cas_blob FOR UPDATE` 行锁（与并发晋升/秒传严格互斥），通过 `video_item` 7 个 `*_hash` 二级索引与 `creator.avatar_hash` 二级索引执行 `EXISTS` 判活，确认零引用后再调幂等 `DeleteObject`，实现零漂移与 $O(\text{变更量})$ 回收。

### 显式轨道状态 + 内容哈希列（废除 `*_ver = task_id` 一列四用）
- **背景**：v1 曾将 `video_item.{media,cc,asr,visual,summary}_ver` 指向产出该资产的 `video_task.id`，一列同时充当「三态枚举、S3 路径版本号、Qdrant 过滤键、前端缓存破坏键」。
- **问题**：资产主表与历史任务表强耦合，无法独立清理过期 `video_task` 记录；无法自然表达“任务已完成但源视频确无 CC 字幕 / 无音轨”（缺席 $\ne$ 未跑完）；视觉检索每次查询完 Qdrant 都必须回表核对 `point.visual_ver == video_item.visual_ver` 过滤历史孤儿点，拖慢热路径且堆积陈旧向量。
- **结论**：拆分为 6 个显式状态列（`media_status` 为 `PENDING | READY`，其余五轨为 `PENDING | READY | EMPTY`）与 7 个 `BINARY(32)` 内容哈希列；`VISUAL` 收尾与视频删除时由 Master 直接对 Qdrant 执行 `DeleteByFilter(video_item_id) + Upsert` 原位覆盖，库内永无旧代孤儿点，检索端零版本过滤开销。

### 封面与头像 `?h={sha256}` 强不可变缓存（废除伪造 `ETag`）
- **背景**：早期封面接口直接拼接查询参数构造响应 `ETag`，浏览器仍需发起条件请求往返，且查询参数与真实对象内容不一致时存在缓存污染隐患。
- **结论**：接口回表核对当前 `cover_hash` / `avatar_hash`；当请求参数 `?h=` 与数据库当前哈希一致时直接返回 `Cache-Control: private, max-age=31536000, immutable`（内容不变 URL 恒定、浏览器零重验证；重做换图后哈希必变、前端 URL 自动切换立即穿透缓存）。

### 剥离客户端 `uploads` 会话（废除伪造来源键与全表硬唯一锁）
- **背景**：v1 将浏览器分片上传也建成 `video_task` 行，并在 `video_item` 上对 `(creator_id, external_id, part_id)` 建强唯一索引；无外链的本地上传被迫伪造 `up_<uuid>` / `url_<hash>` 塞进 `external_id`。
- **问题**：用户关掉网页即留下半截僵尸 `video_item` / `video_task`；平台私有标识（B 站 `cid`、`page_no`）侵入主表模式；强唯一键既阻碍源站“换源重传”时并列保留新旧媒体快照，又迫使本地抢救性上传去请求可能已 404/风控的源站接口。
- **结论**：`video_task` 只承载服务端可独立调度的 6 类算力工单；客户端上传剥离为 `redis-core` + S3 Multipart 纯字节会话（`tmp/uploads/{session_id}/raw`），`complete` 验算通过后才单事务建档，中途放弃零数据库残留。平台私有拉流参数收敛进 `Extractor` 与 `FETCH.payload_json`，主表仅留可重复的不透明软关联键 `source_key`（无源上传置空串 `''`），本地上传对可选 `source_url` 仅做纯离线规范化（0 外网请求），防重交由 `URL_FETCH` 建档行锁判重与 `FILE_UPLOAD` 的 `video_hash` 秒传软确认。

### 流式静帧折叠与 Master 内联建索引（废除 `FRAMES` 与 `INDEX` 工单）
- **背景**：v1 设有独立 `FRAMES` 工单（抽帧打包落 S3 再由 `VISUAL` 拉回编码）与独立 `INDEX` 工单（异步建 Bleve 字幕倒排）。
- **问题**：中间帧落盘再拉取产生无谓的 S3 I/O；字幕落盘与异步 `INDEX` 完工之间存在状态不一致窗口，且仅重刷分词规则时还要走整套 MQ 调度。
- **结论**：抽帧解码经 Go 有界内存 Channel（`2 × batch_size`，峰值 ~1.6MB）在 `VISUAL` Worker 进程内背压直推 Embedding 服务；Bleve 单视频双轨更新与 Qdrant 单视频点集覆盖耗时仅数十毫秒，全部收口至 Master `CG_GO_ORCH` 收尾流程同步完成（`redo` 的 `target="index"` 亦直接毫秒级同步重刷）。

### 纯无状态 Worker 与无断点从头幂等重跑
- **零核心句柄与僵尸 Worker 免疫**：Worker 不连 DB/Redis/Bleve/Qdrant 且只写独占暂存区 `tmp/{task_id}/`；超时或取消后的旧 Worker 即使苏醒跑完，上报 `TASK_DONE` 时也会被 Master 按 `video_task.id` Fencing 直接丢弃，从根源上杜绝乱序覆盖。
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
- **结论**：字幕轨仅用 Bleve `BM25` 做按词分组归一化的 Top-`C` 粗召回；精排直接从 `redis-cache` `MGet` 按 `(NormVersion, sha256)` 不可变寻址的纯 UTF-8 `NormSeq`，用首双字哈希索引单趟扫描提取极大连续公共子串（与二维 LCP DP 严格等价，零矩阵分配），仅对最终 Top-`M` 命中按需反序列化 `SubtitleDoc` 还原毫秒时间戳与 Snippet。

### 「综合」异构混排去除分档特判，收敛为单一通道权重
- **背景**：初版混排曾叠加创作者前后缀加分、分档跳变（`tier`）、ASCII `0.5` 字重、`0.50` 准入硬门槛、多值字段 `0.95` 折扣、`?p=N` 额外 `+0.02` 补丁以及原始 URL 域名入索引等大量局部规则。
- **问题**：分段函数与硬阈值在边界处产生非单调排序跳变，原始 URL 中的 `bilibili.com/video` 还会污染英文关键词召回。
- **结论**：`{id}:meta` 有提取器词元时只索引离线词元（含 `BV?p=N`、`BV ↔ av`、YouTube ID），不索引域名模板与创作者名；创作者匹配度统一用查询覆盖度 $R_q$ 与实体非空白码点占比 $P_e$ 的调和平均 $F_1(R_q, P_e)$ 度量（精确匹配自然满分，短通用词命中长频道名因 $P_e$ 低自然下沉）；全局仅保留一套线性通道权重（ID `1.50`、创作者 `1.40`、标题 `1.15`、字幕 `1.00`、标签 `0.85`）配合 `DisjunctionMax`（$\lambda = 0.20$）平滑合成。

### RocketMQ 5.5 独立 Proxy（Cluster Mode，废除 `--enable-proxy` Local Mode）
- **背景**：单机开发态最初采用 `mqbroker --enable-proxy`（Local Mode）同进程内嵌 gRPC Proxy，以减少一个 JVM 容器。
- **问题**：定位长视频任务无限重跑时发现 RocketMQ `5.0 ~ 5.5.x` Local Mode 存在上游续租缺陷（`LocalMessageService#changeInvisibleTime`）：当单 Topic 多 Tag 过滤或批量拉取使消息偏移量 `offset` 大于拉取起始点 `startOffset` 时，Broker 侧 `ChangeInvisibleTimeProcessor#appendCheckPointThenAckOrigin` 以 `ck.setStartOffset(offset)` 写入新 Checkpoint，但 `LocalMessageService` 组装返回给客户端的新 `ReceiptHandle` 时仍填入了旧的 `handle.getStartOffset()`。自第二次续租起，后续续租与最终 `Ack` 携带的 `startOffset` 均无法命中新 Checkpoint，每次续租到期都会向 `%RETRY%` 裂变出一条幽灵重投消息。
- **结论**：Compose 切换为官方主干 **Cluster Mode**（独立 `rmqbroker` + `rmqproxy`，`ClusterMessageService` 经 `MQClientAPIImpl` 原生以 `offset` 构造新 `ReceiptHandle`，客户端无需侵入解析私有句柄格式）。同时保留纵深防线：`queue.RenewMessageLease` 在 RPC 报错或返回空句柄时回滚原 `ReceiptHandle`（防止 Go SDK 置空句柄），`WaitGroup` 串行等待续租协程退出后再发 `Ack`，且 Master 在任务进入终态或收到已终态任务的迟到 `TASK_EVENT` 时统一写 `tmp/cancel/{task_id}` 墓碑（重试派发前清理），确保任何至少一次重投都能被无状态 Worker 毫秒级短路。

### 独立 `SPRITE` 节点与单包两级雪碧图（废除入口混装与临时多图散存）
- **背景**：时间轴悬停预览与多模态 AI 导读均需要视频关键帧雪碧图。但前端预览需要高密度（如 B 站 `5s` 最小步长、`10×10` 分页至多 `18` 张共 `1,800` 帧，详参 [`docs/research/sprite_sheet_sampling.md`](research/sprite_sheet_sampling.md)），而多模态 LLM 视觉编码器单图长边约 `1024~1536px`，直接塞 `10×10` 会压糊文字且单次塞十几张消耗数万视觉 Token。
- **为什么不塞进 `FETCH / DEMUX` 或 `VISUAL`**：塞进 `FETCH` 会迫使原本零落盘流式直传 S3 的外网拉流节点混入本地 FFmpeg 解码，且历史稿件补刷或调整母版参数时若走 `DEMUX` 特判 `payload_json` 会导致同一条 `URL_FETCH` 视频同时出现 `FETCH` 与 `DEMUX` 两个互斥入口状态；塞进 `VISUAL` 则把纯 CPU 预览资产强绑到慢速 GPU 服务与 `visual_model` 空间重算上，并阻塞导读。至于早年废除的 `FRAMES` 只是 `VISUAL` 上游用完即焚的临时跳板，而 `SPRITE` 是与 `ASR` 平级的一等持久化资产。
- **结论**：
  1. **中游对称分支 `FETCH|DEMUX → {ASR, SPRITE, VISUAL}` + `{ASR, SPRITE} → SUMMARY`**：`SPRITE` 仅读本地 `blobs/xx/{video_hash}` 做 Cgo 关键帧跳解，可独立 `redo("sprite")` 零外网补刷，同时解除自动导读对慢速 GPU `VISUAL` 的无谓等待。
  2. **确定性单包容器 `USPR` + 两级解耦采样**：多张 `320×180 @ 10×10` WebP 分页与时间戳清单封装进单一 `USPR` 二进制对象（`video_item.sprite_hash` 一列接入无计数器 CAS Online GC，前端接口通过 S3 `Range` 零解包按页直出 WebP）；`SUMMARY` 阶段按 `sys_config`（`summary.sprite`，默认 `4×4` 最多 `18` 张）从母版等距挑格零缩放拼成 `1280×720` Contact Sheet 推送给多模态 LLM。

---

## 工程经验

### RocketMQ 5.5 启动与批量初始化踩坑
- **Broker 冷启动首次向 NameServer 注册存在硬编码 `10s` 延迟，且健康检查不宜直接跑 `mqadmin`**：`BrokerController.start()` 末尾虽然同步调用了一次 `registerBrokerAll`，但 `BrokerOuterAPI.registerBrokerAll` 入口检查 `getAvailableNameSrvList().size() > 0`，而该列表由异步线程 `NettyRemotingClient.scanAvailableNameSrv()` 连接成功后才写入——冷启动时主线程跑在扫描线程之前，首次同步注册被静默跳过（无报错、无日志），真正的首次注册来自 `scheduleAtFixedRate(..., 10000L, ...)` 的 10 秒后定时触发。由于 `rmqproxy` 启动时自动建 `DefaultHeartBeatSyncerTopic` 与 `rocketmq-init` 均依赖 `DefaultCluster` 已在 NameServer 可见，健康判据必须验证「本轮启动已完成注册」而不能只看 `:10911` 端口；若健康检查直接调 `sh mqadmin clusterList`，每次探针都会拉起 `-Xms1g` JVM 并在退出时卡满 `NettyRemotingClient.shutdown()` -> `EventLoopGroup.shutdownGracefully()` 的硬编码 `2s` quietPeriod（单次耗时 `~3.3s` 且稳态持续轮询吃资源），因此 compose 改为在容器每次启动前向 `broker.log` 写入 `=== BOOT ===` 标记，由 `:10911` TCP + `awk` 检查标记后出现 `Registering current broker to name server completed`（单次 `~2ms`，配合 `start_interval: 500ms` 毫秒级放行）。同时官方 `mqnamesrv` / `mqbroker` / `mqproxy` 启动脚本未用 `exec`，直接运行会让 PID 1 `sh` 吞掉 `SIGTERM` 导致 `stop` 硬等 `10s` 触发 `SIGKILL` 并留下 `store/abort`，因此统一 `trap` 转发至 `mqshutdown` 优雅停机。
- **`sh mqadmin` 单次调用耗时 `~3.3–3.6s`**：`tools.sh` 默认带 `-Xms1g` 起完整 JVM，且 `NettyRemotingClient.shutdown()` 无参调用 `shutdownGracefully()` 每次退出固定等待 `2s`；逐条创建 2 个业务 Topic + 7 个 `%DLQ%` + 8 个订阅组共 17 次调用需 `~60s`；改为 `updateTopicList` / `updateSubGroupList` 读 `deploy/rocketmq/{topics,groups}.json` 批量提交后，仅需 2~3 次 JVM 启动（`dev.sh` 热重启在配置与 `rmqbroker` 容器未变更时进一步跳过重复 `rocketmq-init`）。
- **批量 JSON 中 Topic 属性键必须带 `+` 补丁前缀**：`AttributeUtil#alterCurrentAttributes` 在新建与更新两条路径都把 `TopicConfig.attributes` 当作增量补丁解析，裸写 `"message.type": "DELAY"` 会报 `"only add attribute is supported while creating topic"` 或 `"wrong format key"`，必须写为 `"+message.type": "DELAY"`（落盘时自动剥除 `+`）。
- **`apache/rocketmq:5.5.0` `updateTopicList` 批量早退上游缺陷（`apache/rocketmq#11519` / PR `#11520`，与 Proxy 模式无关）**：反编译 `AdminBrokerProcessor#updateAndCreateTopicList`（字节码偏移 `643–768`）及核对上游源码确认，该逻辑位于 Broker Remoting 管理面（`mqadmin` 直连 NameServer/Broker，不经过 `rmqproxy`）：遍历批量列表时只要遇到**第一个已存在且配置未变**的 Topic（如排首位的 `UPSEEK_INGEST_TASK`），就直接执行 `return response;` 提前结束整个方法，跳过排在后面的全部新增 Topic，而 `mqadmin` 仍打印成功并退出 `0`。因此 `deploy/rocketmq/init.sh` 先调 `topicList` 过滤出缺失子集再提交批量创建（修改已有 Topic 属性时手工跑单条 `updateTopic`）。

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

### AI 导读一律走 SSE 流式（`stream: true`）+ 提示词内嵌契约与非空结构校验（废除非流式 `json_schema` 盲解）
- **实测现象与根因**：在 `auto/deepseek-v4.1-flash` 等 OpenAI 兼容推理模型网关上实测暴露两类问题：
  1. **非流式断流**：推理模型在吐出首个正文 Token 前会先生成数十秒 `delta.reasoning_content`；非流式请求在整个思考与长文本生成期间 TCP 响应体完全静默，极易触发网关、NAT 或反向代理的空闲读超时而断流，且客户端固定总超时（如 `5m`）还会误杀仍在正常输出的长视频导读。
  2. **非严格 `json_schema` + 空洞提示词导致空壳导读入库**：OpenAI `json_schema` 协议在未显式声明 `"strict": true` 与 `"additionalProperties": false` 时不保证受限语法解码（实测 `auto/deepseek-v4.1-flash` 在省略 `strict` 时退化为普通 `json_object` 自拟键名，而在传 `strict: true` 但提示词未解释字段语义时又会填出 `overall_summary: ""`、全 `0` 秒空串来满足裸 Schema），同时部分纯 `openai_compat` 端点（如官方 DeepSeek / 部分推理路由）仅支持 `json_object` 不支持 `json_schema`；旧版 `json.Unmarshal` 未做业务非空校验，导致空壳结果直接晋升入 `blobs/`。
- **结论**：`HTTPLLM` 统一开启 `stream: true`（`Accept: text/event-stream`），取消固定整包 `Client.Timeout`，改为响应头超时 + 单次读块空闲看门狗（`90s`，任意 SSE 注释行、`reasoning_content` 或正文增量均续期）；请求侧改用跨平台通用的 `response_format: {"type": "json_object"}`（遇 `400` 拒绝 `response_format` 的端点自动无该字段重试一次），提示词显式内嵌字段契约并为每条字幕标注 `[Ns | MM:SS]` 精确秒数，落库前强制剥离可选代码块围栏并校验 `overall_summary`、章节 `title / summary` 非空及时间区间有效。

### 高动态 4K 视频 `visual.json` 突破 `64 MiB` 单缓冲上限（改用流式编解码与 Multipart 上传）
- **实测现象与根因**：`#5 False Alarm`（`346s` 4K 高动 MV）经 `MAD <= 3.0` 折叠保留 `7,805` 锚点帧，在 `2048d` + `τ = 0.960` 下聚簇出 `4,065` 个代表帧点位，序列化的 `visual.json` 达 **`105,647,063` 字节（`100.75 MiB`）**。`VISUAL` Worker 用单次 `PutFile` 上传，而 Master 结算 `Close` 调 `blob.GetBytes` 读 `tmp/{task_id}/{attempt}/visual.json` 时触发了对象读入单缓冲 `64 MiB`（`67,108,864` 字节）硬上限报错 `object exceeds 67108864 bytes` 并导致 MQ 工单反复 unacked。
- **解决**：`worker/visual.go` 改为逐点流式落盘（`writeVisualPointsJSON` + `256 KiB` 写缓冲）后经 `UploadFileMultipart(..., 8<<20)` 分片上载；`orchestrator/close.go` 改为 `loadVisualPoints` $\to$ `blob.GetStream` + `decodeVisualPointsStream` 用 `json.Decoder` 逐元素流式解码并配 `limitedStreamReader` 施加 **`1 GiB`**（`maxVisualJSONBytes`，约 4.2 万个 `2048d` 簇点）安全上限，彻底解除长视频/高动态视频视觉结算的 `64 MiB` 天花板。

### 长视频单线程 `Medoid-Ball` 聚簇 `7.5 分钟` 卡顿（单帧初始堆 `>= τ` 精确剪枝 + 基线 `SSE2` 分块）
- **实测现象与根因**：为避免多任务并发时单 `VISUAL` Worker 抢占全部 CPU 核心，聚簇坚持**严格单线程执行**。但在 `29 分钟` 4K 演唱会（`#4`，存活 `15,799` 锚点帧、`2048d`）上单线程聚簇耗时长达 **`450.6 秒`（`7 分 30 秒`）**：
  1. `[][]float64` 矩阵占约 `2.0 GB` 内存，上三角镜像 `sim[j][i] = s` 按 `126 KB` 跨行随机写穿 L3 Cache，叠加单核标量循环无 SIMD（约 `220s`）；
  2. 更致命的是初始单元素簇对也按松弛下界 `minSim = 2τ² - 1 - 0.02 = 0.8232` 入堆。**数学上初始单帧簇存活期不原地扩容（合并总是新建簇 `u` 并淘汰 `a, b` 后再推 `(u, c)`），因此初始单帧对当且仅当 `sim >= τ (0.96)` 时才可能合并**——同舞台演唱会却把约 `1.25 亿` 对 `0.8232 ~ 0.9599` 的废对全塞进 `container/heap` 再逐个 `Pop` 丢弃（约 `230s`）。
- **解决**：维持**严格单线程**不动：`amd64 && cgo` 下采用 **2003 年 `x86-64-v1` 强制基线 `SSE2`（`128-bit`、`3×3` XMM 寄存器分块 + `64×64` 缓存分块、`[]float32` 展平矩阵减半至 `1 GB`，零 ISA 版本/CPUID 兼容风险，非 `amd64` 或 `!cgo` 自动走纯 Go 分块等价实现）**；堆逻辑将初始单帧堆收紧至 `>= τ`（实测同构池入堆数减少 `842×`），新簇入堆前做 $O(|u|+|c|)$ 中心可达性剪枝，并在 `worker/visual.go` 进入聚簇前补充 `emitLog` 消除任务日志长空白。单线程总耗时从 **`450.6s` 降至 `~21s`**（`SSE2` 矩阵 `11.72s` + 合并 `~9.5s`）。
