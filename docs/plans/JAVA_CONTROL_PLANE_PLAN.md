# UpSeek Java 控制面迁移规划（Java Control Plane + Go Media Worker + Python Inference）

> **定位**：本规划定义在仓库根目录新增 [`java/`](../../java/) 实现标准大厂技术栈的 **Java 控制面（Master）**，与现有 [`golang/`](../../golang/)（纯算力 Worker）、[`python/`](../../python/)（GPU 推理）、[`frontend/`](../../frontend/)（Vue 3 前端）及中间件拓扑协同工作。
> **设计事实源**：业务领域模型、状态机不变量、检索打分公式与安全边界仍以 [`DESIGN_v2.md`](DESIGN_v2.md) 为准；历史权衡与事故复盘归档于 [`../DECISIONS.md`](../DECISIONS.md)。

---

## 1. 职责切分原则：一刀切，零重叠

**Java 和 Go 绝不重复承担 Worker 职责。** 当以 Java 模式运行时，三语言按负载特征严格垂直分层：

```mermaid
flowchart LR
    UI["Vue 3 前端 / Vite (:5173)<br/>/api + /upseek/"] -->|"HTTP / SSE"| JAVA["Java Control Plane (:8090)<br/>可多实例水平扩展 · Spring Boot 3.5 + JDK 21"]
    UI -.->|"SigV4 Presigned PUT/GET/Range"| S3["SeaweedFS S3 (:8333)"]

    JAVA --> MYSQL["MySQL 8.4 (:3307)<br/>业务表 · video_task · obj_gc_queue"]
    JAVA --> RCORE["Redis Core (:6380)<br/>会话 · 限流 · Redisson锁 · Pub/Sub · 日志"]
    JAVA --> RCACHE["Redis Cache (:6381)<br/>查询向量 · NormSeq · sys_config L2"]
    JAVA --> ES["Elasticsearch 9.5 (:9200)<br/>元数据 + 字幕倒排粗召回"]
    JAVA --> QDRANT["Qdrant (:6333)<br/>画面多模态向量"]
    JAVA --> S3
    JAVA <-->|"派发任务 / 消费 TASK_DONE, TASK_EVENT, %DLQ%"| RMQ["RocketMQ 5.5 Proxy (:8081)"]

    RMQ <-->|"消费 6 类算力任务 / 上报事件与结果"| GOW["Go Compute Worker (UPSEEK_ROLE=worker)<br/>无状态 · 零 DB/Redis/ES/Qdrant 连接"]
    GOW --> S3
    GOW <-->|"HTTP"| ASR["Python ASR (:8101)<br/>MOSS-Transcribe"]
    GOW <-->|"HTTP"| VIS["Python Visual (:8102)<br/>WeMM-Embedding-2B"]
    JAVA -->|"同步只读预览/创作者解析 (:8103)"| GOW
    JAVA -->|"查询侧文本/图文编码"| VIS
```

| 层级 | 目录 | 承担职责 | 严禁越界（边界红线） |
|---|---|---|---|
| **控制面（Master）** | `java/` | HTTP API、RBAC 鉴权、限流、分片上传状态机、RocketMQ 任务编排/结算/DLQ、`dispatch_gen` 栅栏、`obj_gc_queue` 在线清扫、ES+Qdrant+Redis 检索聚合、跨节点 SSE 推送；仅保留 `~150` 行纯字符串 URL 工具（`IsHTTPURL`/`Analyze`/`SearchTokens`/`RenderURL`） | **不消费 6 个算力任务队列**；不引入 FFmpeg/JavaCV/JNI；不重复实现 B站 WBI / `buvid` / `yt-dlp` 外网爬取 |
| **算力与外链面（Worker + Extractor RPC）** | `golang/`（`UPSEEK_ROLE=worker`） | ① 全部 6 类异步算力任务：`FETCH`、`DEMUX`、`ASR`、`SPRITE`、`VISUAL`、`SUMMARY`；② 内网只读端口 `127.0.0.1:8103` 统一托管外链爬取（`/internal/extract/{preview,meta,resolve-creator}`），供 Java 控制面同步调用 | **不连 MySQL / Redis / ES / Qdrant**；不对外暴露公网端口；不写业务状态表 |
| **推理面（Inference）** | `python/` | 无状态 GPU 模型推理服务（`:8101` ASR、`:8102` 视觉多模态 Embedding） | 不直连数据库、MQ 或 S3 |

### 为什么外链爬取不重复写两份
1. **外网站点爬取唯一收敛在 Go（方案 A）**：B站 WBI MD5 签名、`buvid` Cookie、`-352` 风控对抗与 `yt-dlp` 解析统一留在 [`golang/internal/extractor/`](../../golang/internal/extractor/)；Go Worker 进程顺手监听内网只读端点 `127.0.0.1:8103` 暴露 `preview` / `meta` / `resolve-creator`（通过请求体透传 `bili_sessdata`，仍保持 Worker 零 DB/Redis 依赖）。Java 侧仅保留 `~150` 行零网络纯字符串 URL 规则（用于毫秒级检索 ID 匹配与跳秒链接拼接），彻底消除双份维护。
2. **保留 `golang/` 现有 Master 代码**：同仓不删除 `golang/` 控制面代码，保留 `./dev.sh --backend=go` 作为契约对照与回归基线；切换到 `--backend=java` 时 Go 强制以 `UPSEEK_ROLE=worker` 启动，**任何时刻集群内仅存在一套控制面与一套算力面**。

---

## 2. 技术栈选型与实测版本矩阵

> 以下所有组件版本均于 `2026-12-10` 实查 Maven Central 与 Docker Hub 确认（遵守仓库 `AGENTS.md` 镜像与依赖查源规则）；本地开发机已预装 **Temurin OpenJDK 21.0.13 LTS** 与 **Apache Maven 3.10.0**。

| 类别 | 选型与固定版本 | 选型理由（兼顾大厂主流与本项目真实需求） |
|---|---|---|
| **JDK & 构建** | **JDK 21 LTS** + **Maven 3.10** 单模块 | 国内大厂 Java 构建主流为 Maven；开启 JDK 21 **Virtual Threads**（`spring.threads.virtual.enabled=true`）优雅承接大量 SSE 长连接与阻塞 IO；单模块配合 ArchUnit 防环，避免无意义的跨模块 POM 样板 |
| **核心框架** | **Spring Boot `3.5.16`** | 选 3.5 LTS 轨道（Spring Security 6 + Jackson 2.x），避开 Spring Boot 4.x 切换 Jackson 3 带来的第三方 Starter 生态摩擦，也是大厂现役绝对主力版本 |
| **持久层 & 迁移** | **MyBatis-Plus `3.5.19`** (`mybatis-plus-spring-boot3-starter`) + `JdbcTemplate` 仓储 + **HikariCP** + **Flyway**（SB3 BOM 管理） | 单表 CRUD 与定长点查用 MP 提效；全部复杂手写 SQL（`FOR UPDATE`、有序加锁、`obj_gc_queue` 租约条件 `UPDATE`、`JSON_VALUE` 原子栅栏、联合筛选分页）统一收口至 `dal/repo/*Repository`（`JdbcTemplate`，零 XML，配 `local-cache-scope=statement` 与 ArchUnit 门禁） |
| **缓存与分布式锁** | **Spring Data Redis (Lettuce)** + **Redisson `3.52.0`** (`org.redisson:redisson`) + **Caffeine** | 保留 `redis-core` / `redis-cache` 双池物理隔离；上传完成互斥锁改用 **Redisson Watchdog** 自动续期；`sys_config` 采用 Caffeine L1 + `redis-cache` L2 + Pub/Sub 跨节点失效 |
| **分布式定时锁** | **ShedLock `6.11.0`** (`shedlock-spring` + `shedlock-provider-redis-spring`) | 保护多实例环境下的定时清理（`retention`）、僵死任务巡检（`RecoverStale`）与启动修复（`startupRepair`）单点执行 |
| **消息队列** | **Apache RocketMQ Java Client `5.2.2`** (`rocketmq-client-java`) | 与现有 `apache/rocketmq:5.5.0` Proxy 集群无缝互通，Java 为官方一等公民客户端 |
| **全文检索** | **Elasticsearch `9.5.7`**（镜像 `docker.elastic.co/elasticsearch/elasticsearch:9.5.7`）+ **`co.elastic.clients:elasticsearch-java:9.5.7`** | 彻底摆脱嵌入式 Bleve 单机磁盘锁，解锁控制面水平多开；使用 ES 内置 `ngram(1~3)` 零插件直接跑官方镜像，与 §5.1 `NormSeq` 精排无缝对接 |
| **对象存储** | **AWS SDK for Java v2 `2.60.3`** (`s3` + 底层 `AwsV4HttpSigner`) | 对接 SeaweedFS S3；下沉到 `AwsV4HttpSigner` 精确支持 UTC 零点跨日预签名与 `UploadPart` `Content-Length` 强制签名 |
| **向量检索** | **Qdrant Java Client `1.20.0`** (`io.qdrant:client`) | 与 compose 中 `qdrant/qdrant:v1.20.0` 同版本对齐，复用现有 `visual_frames_{space}` 集合与 4 个 Payload Index |
| **鉴权与校验** | **Spring Security 6** + **Jakarta Validation** | 自定义 `OncePerRequestFilter` 解析 `upseek_session` Cookie / `Bearer` 查 `redis-core`，配合 `@PreAuthorize` 方法级 RBAC，前端零改动 |
| **头像缩略图** | **`org.sejda.imageio:webp-imageio:0.1.6`** | 仅用于替代 Master 中唯一一处 `imageio.Thumbnail(raw, 256, 80)`（创作者头像转 256px WebP） |
| **可观测性** | **Spring Boot Actuator** + **Micrometer Prometheus** + **Logback JSON/Text + MDC** | 透传 `request_id` 与 MQ `trace_id`；暴露任务结算、GC 清扫、ES/Qdrant 检索耗时与连接池指标 |
| **架构守护** | **ArchUnit `1.5.1`** (`archunit-junit5`, `test` scope) | 测试期自动校验 7 包单向无环 DAG、禁止 `storage` 之外直接删 S3 对象、禁止 `dal` 之外直接依赖 `JdbcTemplate`，零运行时开销 |

> **刻意不引入的组件**：不硬拆 Spring Cloud 微服务，不引入 Nacos / OpenFeign / Seata。控制面不是 QPS 瓶颈，按负载特征拆分为「Java 无状态控制面集群 + RocketMQ + Go 媒体算力 Worker 集群 + Python GPU 推理服务」是最清晰、可解释性最强的大厂架构。

---

## 3. 工程结构（`java/`，单 Maven 模块 + 7 包无环分层）

采用 **统一 `dal/` 数据层 + 上层 5 大业务域纵切**（结合国内大厂 `dal` 单一表事实源实践与现代 Spring `Package-by-Feature` 扁平目录），`com.upseek` 下最深不超过 2 层，并由测试期 **ArchUnit** 焊死严格 7 层无环 DAG（`core ← dal ← {storage, system} ← search ← pipeline ← catalog`）及「仅 `storage` 可调用 S3 `deleteObject*`」红线：

```text
java/
├── pom.xml                                  # 单模块 Spring Boot 3.5.16 + JDK 21
└── src/
    ├── main/
    │   ├── java/com/upseek/
    │   │   ├── UpseekApplication.java       # 启动入口（@MapperScan 收口于 dal/DalConfig 避免污染 @WebMvcTest 切片）
    │   │   ├── core/                        # 底座（0 内部依赖）：ApiException、ErrorCodes、JsonCodec、RequestIdFilter、UpseekProperties、RedisConfig、UrlRules、Health
    │   │   ├── dal/                         # 统一数据访问层（entity/ + mapper/ + repo/）：MyBatis-Plus 映射与 JdbcTemplate 仓储统一收口（local-cache-scope=statement）
    │   │   ├── storage/                     # 对象全生命周期：S3Config、ObjectKeys、AwsV4Presigner、S3StorageService、ObjGcService、ObjGcSweeper
    │   │   ├── system/                      # 安全与系统治理（auth/ + config/ + ratelimit/）：Spring Security/会话/用户、SysConfig(L1+L2+PubSub)、AI Provider、限流
    │   │   ├── search/                      # 多模态检索：ElasticsearchConfig、QdrantConfig、EsIndexService、SubtitleReranker、All/VisualSearchService、SearchController
    │   │   ├── pipeline/                    # 异步编排（mq/ + orchestrator/ + task/）：RocketMQ 契约/UVIS、Orchestrator、Task 中心、Redis Pub/Sub SSE、ShedLock 巡检
    │   │   └── catalog/                     # 内容档案（creator/ + video/ + upload/ + preview/）：Creator、Video CRUD/删除/重做/导读、分片上传状态机、Extractor RPC(:8103)
    │   └── resources/
    │       ├── application.yml              # 端口 8090、虚拟线程、Flyway baseline-on-migrate、双 Redis/ES/Qdrant/S3/MQ 配置
    │       ├── db/migration/V1__init.sql    # 合并 0001..0004 的 Flyway 基线迁移
    │       └── opencc/TSCharacters.txt      # 繁转简字表（SubtitleNorm 规范化）
    └── test/java/com/upseek/
        └── ArchitectureTest.java            # ArchUnit: 7 包严格单向 DAG + 零环 + 仅 storage 可删 S3 + 仅 dal 可用 JdbcTemplate
```

---

## 4. 真正“无状态可水平多开”的四项架构升级

在迁到 Java 的同时，一次性消除原 Go Master 的全部单机状态假设，使 Java 控制面可以任意启动多实例部署在负载均衡后：

### 4.1 倒排索引外置：Bleve → Elasticsearch `9.5.7`
- **索引设计**（保持与 `DESIGN_v2.md` §5.1 数学等价，零外置分词插件）：
  - `upseek_video_meta_v{N}`（`N = SubtitleNorm.CURRENT_NORM_VERSION`）：存储静态检索字段 `video_item_id`、`creator_id`、`platform`、`pub_ts` 与规范化分段数组 `parts`（`parts.{g1,mg2,mg3}` 绑定内置 `ng1/ng2/ng3`、`position_increment_gap=100`，支持 `match_phrase` 精确子串匹配；不双写高频可变的 `list_status` / `updated_at`）。
  - `upseek_subtitle_track_v{N}`：主键 `{video_item_id}:{track}`（`cc` / `asr`），字段含 `video_item_id`、`creator_id`、`platform`、`pub_ts`、`track` 与 `norm_seq.{g1,g2,g3}`（`index_options: freqs` 关闭无用位置索引），专职 BM25 Top-`C` 粗召回与单次 `filters` 聚合取平滑 IDF；删视频走跨索引单次 `_bulk`（`refresh=true`）。
- **两阶段精排原样保留**：ES 返回 Top-`C` 候选轨后，从 `redis-cache` `MGET` 拉取不可变 `(norm_version, sub_key)` 的纯 UTF-8 `NormSeq`，在 Java 内存执行首双字哈希单趟极大公共子串精排，仅对 Top-`M` 按需加载 S3/缓存 `SubtitleDoc` 还原毫秒时间戳。
- **防 MySQL ↔ ES 双写乱序复活**：
  - `Close(ASR/FETCH)` 提交 MySQL 事务后写 ES 前，若并发发生了 `DELETE /videos/{id}`，写入后复查一次 MySQL `video_item` 是否仍存在（不存在则补发 ES `delete`）；同时保留启动巡检 `SyncMeta` / `SyncSubtitles` 兜底对齐。
- **Compose 本地资源控制**：`docker-compose.yml` 新增单节点 `elasticsearch:9.5.7`（`discovery.type=single-node`、`xpack.security.enabled=false`、`ES_JAVA_OPTS=-Xms512m -Xmx512m`，宿主端口 `9200`）。

### 4.2 SSE 跨节点广播：进程内 Hub → `redis-core` Pub/Sub
- 浏览器 SSE 连接（`GET /api/v1/videos/{id}/events`、`GET /api/v1/tasks/events`）由接入节点通过 JDK 21 虚拟线程 + `SseEmitter` 持有，建连瞬间先推一次全量 `snapshot`（重连自愈）。
- 任意 Java 节点在状态变更（`Close` / `HandleEvent` / `cancel` / `retry` / `delete` / `uploadComplete`）后，向 `redis-core` 频道 `upseek:events:video` 发布轻量 `video_id`。
- 所有 Java 节点均订阅该频道，收到 `video_id` 后向本机监听该视频及全局任务流的 `SseEmitter` 扇出更新（保持 `150ms` 节流合并与 `15s` 心跳 `: ping`）。

### 4.3 配置热更跨节点一致性：`SysConfig` L1 + L2 + Pub/Sub
- 读路径：Caffeine L1（`30s` TTL）→ `redis-cache` L2（`upseek:cfg:{key}`，`30s` TTL）→ MySQL `sys_config`。
- 写路径（`PUT /config/ai/{name}`、`PATCH /config/sys`）：写 MySQL → 删 `redis-cache` 键 → 向 `redis-core` 频道 `upseek:cfg:invalidate` 广播 `cfg_key`，所有 Java 节点立即驱逐对应 Caffeine L1 条目，消除多节点 30s 漂移。

### 4.4 后台任务多实例防冲突
- **`obj_gc_queue` 在线清扫（每 1 分钟）**：继续采用 MySQL `SELECT ... FROM obj_gc_queue WHERE review_after <= NOW(3) ORDER BY review_after ASC LIMIT 64 FOR UPDATE SKIP LOCKED` + 单条失败延迟 `+5m`，多实例并发扫表天然无冲突、不队头阻塞。
- **`retention`（24h）、`RecoverStale`（5m）、`startupRepair`**：使用 **ShedLock**（基于 `redis-core`）保证多实例下同一窗口仅一个节点执行。

---

## 5. 跨语言契约与核心不变量（严禁破坏）

### 5.1 HTTP API 与前端零改动契约
- 严格保持 [`server.go`](../../golang/internal/httpapi/server.go) 中全部 `/api/v1/**` 路由路径、请求/响应 JSON 字段（`snake_case`）、HTTP 状态码（含 `201` / `409` / `429`）与错误码枚举不变；Cookie 名固定 `upseek_session`（`HttpOnly`、`SameSite=Lax`、`Path=/api`）。
- 验收标尺：现有 [`frontend/`](../../frontend/) 无需改一行业务代码即可通过全部页面交互与 103 个 Vitest 单测。

### 5.2 RocketMQ 5.x + `UVIS` 跨语言二进制契约
- 复用现有 [`deploy/rocketmq/topics.json`](../../deploy/rocketmq/topics.json) 与 [`groups.json`](../../deploy/rocketmq/groups.json)：Java 生产者向 `UPSEEK_INGEST_TASK` / `UPSEEK_RETRY_TASK` 发消息，Java 消费者继续使用 `CG_GO_ORCH` 订阅 `UPSEEK_TASK_DONE` / `UPSEEK_TASK_EVENT`（Tag 过滤 `TASK_DONE||TASK_EVENT`）及全部 7 个 `%DLQ%` Topic。
- Jackson 严格配置 `PropertyNamingStrategies.SNAKE_CASE`、`JsonInclude.Include.NON_NULL`，日期统一 UTC ISO-8601/RFC3339。
- 在 [`PipelineTest.java`](../../java/src/test/java/com/upseek/pipeline/PipelineTest.java) 建立**跨语言 JSON & UVIS 二进制契约测试**，验证 Java ↔ Go Worker 双向编解码（含 `dispatch_gen`、`out_keys`、`visual.bin` `UVIS` 魔数/限额/`NaN`/`Inf` 拒绝）。

### 5.3 `obj_gc_queue` 与 `dispatch_gen` 不变量（直接继承已验证设计）
1. **`obj_gc_queue` 两条铁律**：
   - `INSERT ... ON DUPLICATE KEY UPDATE`（`Stage`）**只允许在对象键首次分配、尚未落库提交前调用**；
   - 一切后续续租（`ExtendStaged`）与失败/取消/中止/拒绝清理（`Expedite` / `ExpediteAfter`）**必须为纯 `UPDATE` SQL**，严禁 `INSERT` 复活已提交对象；严禁业务层直接调用 `s3.deleteObject`。
   - 提交事务内 `DisarmStaged` 必须强校验 `affectedRows > 0`，否则回滚并返回 `409 upload_session_lost` 或重抛失败。
2. **`dispatch_gen` 全链路栅栏**：
   - `BuildWorkMessage` 在单短事务内 `FOR UPDATE` 锁定 `PENDING` 行，原子固定 `dispatch_gen`、`out_keys`、`space`/`model` 并调用 `Stage`；
   - `HandleEvent` 的 4 个无锁 `UPDATE` 均保留 `COALESCE(JSON_VALUE(payload_json, '$.dispatch_gen' RETURNING SIGNED DEFAULT 0 ON EMPTY DEFAULT 0 ON ERROR), 0) IN (0, ?)` 原子条件；
   - 取消/重试墓碑继续按代次隔离为 `tmp/cancel/{task_id}/{dispatch_gen}`，临时目录为 `tmp/{task_id}/{dispatch_gen}/{attempt}/`。

### 5.4 AWS SDK for Java v2 预签名 3 项硬要求
使用 `AwsV4HttpSigner`（`AuthLocation.QUERY_STRING`）实现，必须通过 SeaweedFS 4.48 实测验证：
1. **读预签名**：`SIGNING_CLOCK` 截断至当日 UTC `00:00:00Z`，`EXPIRATION_DURATION = 48h`（`172800s`），配合上传对象头 `Cache-Control: private, max-age=86400, immutable`。
2. **分片上传预签名**：`UploadPart` 显式写入并签入精确分片 `Content-Length`（`X-Amz-SignedHeaders` 必含 `content-length`），单次批量上限 `128` 片；合并前校验全部分片存在且字节数精确匹配后调用 `completeMultipartUpload` 固定 `(PartNumber, ETag)`。
3. **默认端口剥离与相对路径**：签名前剥离 `http` 的 `:80` 与 `https` 的 `:443`；`s3.public_endpoint` 为空时输出同源相对路径 `/<bucket>/...`（走 Vite / 反代）。

### 5.5 Flyway 平滑接管现有 `goose` 数据库
- 将现有 [`0001_init.sql`](../../golang/internal/db/migrations/0001_init.sql) ~ [`0004_drop_cas.sql`](../../golang/internal/db/migrations/0004_drop_cas.sql) 的最终表结构整理为单份基线 `V1__init.sql`（不删除历史 `goose` 文件，供 Go 模式继续使用）。
- 配置 `spring.flyway.baseline-on-migrate=true`、`spring.flyway.baseline-version=1`：
  - 连接已有数据的开发库时，Flyway 自动打 `V1` 基线跳过建表，**零数据丢失**；
  - 连接全新空库时，Flyway 从 `V1__init.sql` 完整建表。

---

## 6. 分阶段实施路线与验收标准

按垂直切面分 5 个阶段推进，每个阶段结束都可独立编译、单测、联调验收：

### Phase 0：基础设施与工程骨架
- [x] [`docker-compose.yml`](../../docker-compose.yml) 新增单节点 `docker.elastic.co/elasticsearch/elasticsearch:9.5.7` 服务（`9200:9200`，`512MB` 堆、健康检查）。
- [x] 初始化 `java/` 单模块 Maven 骨架（7 包无环分层 + ArchUnit 架构单测），配置 JDK 21 虚拟线程、双 Redis Bean（`@Qualifier("coreRedisTemplate")` / `@Qualifier("cacheRedisTemplate")`）、Redisson、Flyway 基线 `V1__init.sql`、Logback MDC、Actuator `/healthz` + `/readyz` + `/actuator/prometheus`。
- **验收**：`mvn test` 通过；连接现有 MySQL/Redis/ES/SeaweedFS/Qdrant 启动成功，`GET /readyz` 返回 `200`，存量 5 条视频毫发无损。

### Phase 1：控制面基础 API、鉴权、配置与 S3 预签名分片上传
- [x] Spring Security 6 + `upseek_session` Cookie/Bearer Redis 会话 + 登录/改密/登出/撤销会话 + 用户管理 RBAC + `ratelimit` Redis 原子 Lua 固定窗限流。
- [x] `SysConfig`（Caffeine L1 + `redis-cache` L2 + Pub/Sub 失效）+ `/api/v1/config/sys` & `/api/v1/config/ai/**`（含脱敏回传、草稿探活、`/models` 探测）。
- [x] 创作者 CRUD（含 256px WebP 头像缩略图与 `objgc.DisarmStaged`）+ 视频列表/详情/删除（含 `objgc.Retire` 退场 + 删 Qdrant/ES）。
- [x] `AwsV4HttpSigner` 预签名（UTC 零点 48h 读签名 + `Content-Length` 分片签名）+ 分片上传全接口（`init` / `parts` / `complete` / `abort`，Redisson Watchdog 续期锁、20h 硬顶、0 字节判重、`1062` 三分支）。
- **验收**：对 SeaweedFS 4.48 实测通过 UTC 零点预签名（20,198B 封面直读）、`403` 错误 `Content-Length` 拒签、分片 `PUT` 直传、`/parts` 续签、`0` 字节 `409 already_exists` 判重与 `abort`。

### Phase 2：RocketMQ 编排状态机、Online GC、SSE 与外链预览 RPC
- [x] `obj_gc_queue` 在线清扫（`FOR UPDATE SKIP LOCKED` + 单条延迟重试 `+5m`）+ ShedLock 保护 `retention` / `RecoverStale` / `esStartupSync`。
- [x] RocketMQ 5.2.2 生产者与消费者（`CG_GO_ORCH` 消费 `TASK_DONE` / `TASK_EVENT` + 7 个 `%DLQ%`）+ `Orchestrator` 全状态机（`BuildWorkMessage`、`HandleEvent` 原子 `dispatch_gen` 栅栏、`Close`、`applyFacts`、`promoteChildren`、`reclaimRejectedDone`、`UVIS` 读取写 Qdrant）。
- [x] 任务中心全接口（列表/日志/重试/取消/删除/批量清理/重做 `redo` / 触发与查询导读，脱敏 `summaryView`）+ 基于 `redis-core` Pub/Sub 的跨节点 SSE（`/videos/{id}/events`、`/tasks/events`）。
- [x] Go Worker 增加极薄内网只读端口 `127.0.0.1:8103`（`POST /internal/extract/{preview,meta,resolve-creator}`，复用现有 `golang/internal/extractor/`），Java 侧对接该内网 RPC 实现 `POST /api/v1/extract/preview`、`POST /api/v1/videos` 与外链创作者解析（`core/UrlRules` 仅保纯字符串 URL 工具）。
- **验收**：启动 Java Master（`:8090` + `:8091`）+ Go Worker（`UPSEEK_ROLE=worker`, 内网 `:8103`），实测本地 MP4 上传经 RocketMQ 触发 Go Worker `DEMUX`（170B WebP 封面）+ `SPRITE`（345B `USPR` 包）并由 Java `CG_GO_ORCH` 验牌结算，`obj_gc_queue` 在线清扫正常。

### Phase 3：Elasticsearch 检索与 Qdrant 视觉多模态检索
- [x] ES `9.5.7` 索引管理（`upseek_video_meta_v{N}`、`upseek_subtitle_track_v{N}`，`norm_seq.{g1,g2,g3}` `index_options: freqs`）、增量写/单次 `_bulk` 删（带双写防复活复查）及启动全量校准 `SyncMeta` / `SyncSubtitles`。
- [x] 移植 `NormSeq` 规范化、首双字哈希最长公共子串精排、`POST /api/v1/search/subtitle` 与 `POST /api/v1/search/all`（四维异构融合与细分计数）。
- [x] 移植 `POST /api/v1/search/visual`（三态查询 Prompt、Redis 查询向量缓存、`local_python`/`openai_compat` 含 base64→float 降级/`bailian` 客户端、Qdrant 1.20 gRPC 过滤检索与片段归并）。
- **验收**：ES 9.5.7 启动自动同步存量 5 条视频与 5 条字幕轨；实测 `POST /search/all`、`POST /search/subtitle`、`GET /videos?q=` 与新上传条目即时召回均正常。

### Phase 4：开发脚本集成、双实例无状态实测与文档收口
- [x] [`dev.sh`](../../dev.sh) 增加 `--backend=java|go`（默认 `java` 模式起 ES + Go `UPSEEK_ROLE=worker` `:8103` + Java Master `:8090` + Python + Vite，传 `--backend=go` 可切回 Go 基线）。
- [x] 双节点实测：本机同时启动两台 Java Master（`:8090` / `:8091`，分别 5.8s / 5.3s 就绪），实测 `:8090` 登录会话在 `:8091` 共享、`sys_config` 在 `:8090` 修改后 `<250ms` 经 Pub/Sub 失效 `:8091` L1 缓存、SSE 连 `:8090` 实时收到 `:8091` 上传与 MQ 结算触发的 `event: change`（含 150ms 节流合并）、跨节点共享 Redis Lua 限流以及 ShedLock 跳过重复启动同步。
- [x] 同步更新 [`DESIGN_v2.md`](DESIGN_v2.md)、[`../DEVELOPMENT.md`](../DEVELOPMENT.md) 与 [`../DECISIONS.md`](../DECISIONS.md)。

### 最终实测记录（2026-12-10）
- **自动化测试**：Java `mvn clean package` **38/38 通过**（含 ArchUnit 4/4：7 包无环 DAG、仅 `storage` 删 S3、仅 `dal` 访问 `JdbcTemplate` 校验，产出 Fat JAR `145 MB`）；Go `go test ./...` 全量通过；前端 `pnpm run test` **26 文件 / 103 用例全部通过**（前端零改动）。
- **全栈双节点联调**：MySQL 8.4.13 + Redis 8.8（core/cache）+ Elasticsearch 9.5.7 + SeaweedFS 4.48 + Qdrant 1.20.0 + RocketMQ 5.5.0 + Go Worker `:8103` + 双实例 Java 控制面 `:8090` / `:8091`，端到端回归全部通过，存量 5 条视频与 5 位创作者完好无损。
