# 部署与开发手册

设计事实源见 [`docs/plans/DESIGN_v2.md`](plans/DESIGN_v2.md)；架构决策与工程经验见 [`docs/DECISIONS.md`](DECISIONS.md)。本手册只聚焦如何启动、配置、验证与清理。

## 1. 前置依赖

| 组件 | 要求 | 用途 |
|---|---|---|
| Docker + Compose v2 | 近期版本 | 中间件容器栈 |
| Go | 1.27+（见 `golang/go.mod`） | 后端与算力 Worker（含 `:8103` 外链解析 RPC） |
| JDK + Maven | JDK 21 LTS + Maven 3.9+（默认 `--backend=java` 需要） | Java 无状态控制面（`java/`） |
| cgo 开发库 | `libavformat-dev`、`libavcodec-dev`、`libavutil-dev`、`libswscale-dev`、`libwebp-dev`（`pkg-config` 可见） | 抽帧、缩放、WebP 编码 |
| Node.js + pnpm | 22.x | 前端工作台 |
| `yt-dlp` | 任意近期版本（可用 `ytdlp` 或 `UPSEEK_YTDLP` 指定路径） | YouTube 抓取 |
| Python + uv | 3.12+（见 `python/pyproject.toml`） | 本地推理服务（`--no-inference` 时可省） |
| GPU + CUDA | 16 GB 级（实测 RTX 5080 Laptop 同时驻留视觉 + ASR 约 `10.9 GB`） | 本地推理服务 |

## 2. 一键启动与中间件拓扑

```bash
./dev.sh                  # 默认 Java 控制面 (:8090) + Go Worker (:8103) + Elasticsearch (:9200)
./dev.sh --backend=go     # 切回 Go 单体控制面 + Worker 基线
```

按 **Compose 中间件 → Python 模型预检与 ASR/视觉推理 + Vite 前端 → 后端** 顺序启动并等待 `/readyz` 就绪；`Ctrl+C` 逆序停止应用进程及派生子进程，默认随后执行 `docker compose stop`。`8090 / 8101 / 8102 / 5173`（默认 `java` 模式额外含 `8103`）任一端口已被占用时直接报错退出。

- `--backend=java|go`（或环境变量 `UPSEEK_BACKEND=go`）：选择控制面实现。默认 `java` 模式自动拉起 `elasticsearch` 容器、以 `UPSEEK_ROLE=worker` 启动 Go 算力节点（暴露内网 `:8103` 外链解析 RPC），并按需打包运行 `java/` Fat JAR（监听 `:8090`，额外构建参数可通过 `UPSEEK_MVN_ARGS` 传入）；`--backend=go` 切回 Go 单体控制面。
- `--keep-infra`：`Ctrl+C` 时保留中间件运行。
- `--no-infra` / `--no-inference` / `--no-frontend`：跳过对应段（无 GPU 机器可直接 `./dev.sh --no-inference`；未起本地推理时 `ASR / VISUAL` 工单会报错，但链接抓取拉到的原生 CC 台词与标题/标签检索仍立即可用，也可在管理面改配云端视觉/LLM 端点）。
- 热重载（仅 `--backend=go`）：Go 后端默认优先走 `air`（`go install github.com/air-verse/air@latest`，未安装时自动回退为单次 `go build`）；`--no-reload` 显式关闭——**保存 `.go` 触发重启会打断在途入库任务，跑管线时建议加 `--no-reload`**。
- 首次拉齐依赖：脚本在缺 `.venv` 时自动跑 `uv sync`、缺模型缓存时自动跑 `upseek_inference.models` 按固定 commit SHA 下载权重、缺 `node_modules` 时自动跑 `pnpm install --frozen-lockfile`。

### 中间件端口与自动初始化资源

| 服务 | 宿主端口 | 说明 |
|---|---|---|
| MySQL 8.4 | `3307` | 库 `upseek`（`root / upseek`）；Java 控制面由 Flyway（`V1__init.sql`，`baseline-on-migrate=true`）管理迁移，Go Master 由内嵌 goose 自动执行 `golang/internal/db/migrations` |
| Redis core | `6380` | 会话、锁、限流、任务实时日志（`noeviction`） |
| Redis cache | `6381` | 检索与查询向量缓存（`allkeys-lru`，无持久化） |
| Qdrant | `6333` | REST（gRPC `6334`，Java 控制面经 gRPC 连接）；首个 `VISUAL` 任务收尾时自动建集合与 4 个 Payload Index |
| Elasticsearch 9.5 | `9200` | 全文倒排引擎（Java 与 Go 控制面共用 `upseek_video_meta_v{N}` / `upseek_subtitle_track_v{N}`；单节点关认证、`512m` 堆、内置 `ng1/ng2/ng3` 零插件） |
| SeaweedFS S3 | `8333` | 凭据 `upseek / upseeksecret`；一次性 `s3-init` 容器自动建 `upseek` 桶并挂载 Lifecycle（`1d` 分片中止 + `3d` `tmp/` 过期）与 Bucket CORS |
| RocketMQ gRPC | `8081` | 独立 `rmqproxy`（Cluster Mode，后端连 `rmqbroker`）；一次性 `rocketmq-init` 容器按 `deploy/rocketmq/{topics,groups}.json` 批量预建业务/延迟/死信 Topic 与订阅组 |

此外，空库首次启动控制面时会自动写入初始管理员、补齐默认 `ai.{visual,asr,llm}.config`（已存在不覆盖），并自动初始化共享的 Elasticsearch 9.5 索引。

## 3. 分组件手动启动

### 3.1 Go 后端（`golang/`）

```bash
docker compose up -d          # 单独跑后端前先确保中间件与 *-init 容器已完成
cd golang && go build ./cmd/upseek

./upseek                      # A) 默认 role=all：单进程合跑 Master + Worker
UPSEEK_ROLE=master ./upseek   # B) 物理分离：仅控制面 API / 编排 / Online GC（连共享 ES 9.5）
UPSEEK_ROLE=worker ./upseek   #    纯无状态算力节点（不连 MySQL/Redis/ES/Qdrant，可水平多开）
UPSEEK_CONFIG=/etc/upseek/config.yaml ./upseek   # C) 指定外部部署配置
UPSEEK_DISPATCH_IN_PROCESS=1 ./upseek            # D) 纯内存通道调度（仅限单进程调试，无延迟重试与 DLQ）
```

健康检查与监控：`GET http://127.0.0.1:8090/healthz`（存活）、`GET http://127.0.0.1:8090/readyz`（MySQL / Redis / Elasticsearch 就绪）与 `GET http://127.0.0.1:8090/metrics`（Prometheus 指标：HTTP RED、Go Runtime、`sql.DB` 连接池、ES 操作、任务结算、Online GC 与 Pub/Sub 重连自愈计数）。Master 启动时会自动将超 24h 的陈旧 `RUNNING` 工单置 `FAILED(stale_running)`、后台同步旧版 `norm_version` 字幕索引，并在 MQ 模式下补投递滞留 `PENDING` 工单。

### 3.2 Java 无状态控制面（`java/`）

与 Go Worker（`UPSEEK_ROLE=worker`）配合运行，可任意多开（如 `--server.port=8091`）：

```bash
# 1) 启动中间件（含 elasticsearch）与 Go 算力 Worker（暴露内网 :8103 外链解析 RPC）
docker compose up -d
cd golang && go build -o upseek ./cmd/upseek && UPSEEK_ROLE=worker UPSEEK_EXTRACTOR_ADDR=127.0.0.1:8103 ./upseek

# 2) 构建、运行单测（含 ArchUnit 门禁）并启动 Java 控制面
cd java
mvn test
mvn -DskipTests package
java -jar target/upseek-control-plane-0.1.0-SNAPSHOT.jar
# 多实例水平扩展验证：
# java -jar target/upseek-control-plane-0.1.0-SNAPSHOT.jar --server.port=8091
```

- 健康与监控：`GET :8090/healthz`、`GET :8090/readyz`（校验 MySQL + `redis-core` + Elasticsearch）、`GET :8090/actuator/prometheus`。
- 数据库迁移：使用 Flyway（`java/src/main/resources/db/migration/V1__init.sql`）并默认开启 `baseline-on-migrate=true`，直接复用现有 Go `goose` 库无损接管。
- 默认配置见 `java/src/main/resources/application.yml`，支持标准 Spring Boot 环境变量/命令行覆写（如 `UPSEEK_EXTRACTOR_URL`、`UPSEEK_ES_URL`）。

### 3.3 Python 推理服务（`python/`）

```bash
cd python
uv sync
uv run python -m upseek_inference.models          # 校验本地缓存，缺失时按固定 commit SHA 下载权重

uv run python -m upseek_inference.serve asr    --port 8101
uv run python -m upseek_inference.serve visual --port 8102
```

- 支持 `--host / --port / --log-level` 或 `UPSEEK_INFER_{HOST,PORT,LOG_LEVEL}`；探活 `GET /healthz` 与 `/readyz`（加载完前返 `503`）。
- `serve` 运行时强制 `HF_HUB_OFFLINE=1` + `local_files_only=True` 并绑定 `upseek_inference/models.py` 中的精确 commit SHA，运行期绝不联网；预下载支持 `HF_HOME` 与 `HF_ENDPOINT` 镜像。

### 3.4 前端工作台（`frontend/`）

```bash
cd frontend
pnpm install --frozen-lockfile
pnpm run dev       # http://127.0.0.1:5173 ，/api 默认代理至 127.0.0.1:8090（UPSEEK_API_PROXY），/<bucket>/ 默认同源反代至 S3 127.0.0.1:8333（UPSEEK_S3_PROXY / UPSEEK_S3_BUCKET）
pnpm run build     # 产物输出至 dist/
```

生产环境由网关托管 `dist/`，将 `/api` 同源反代至 Go `:8090`（会话 Cookie 与原生 `EventSource` 均依赖同源），并将 `/<s3.bucket>/` 同源透传至内网 S3 `:8333`（或配置外网对象存储 `s3.public_endpoint` 直连；生产网关配置模板留作 **TODO**）。

## 4. 启动配置（`config.yaml` + 环境变量）

读取优先级：**内置默认 → `config.yaml`（可用 `UPSEEK_CONFIG` 指定路径）→ `UPSEEK_*` 环境变量**（首段 `_` 对应 YAML `.`，显式空串亦覆盖；布尔值接受 `1/true/yes/on` 与 `0/false/no/off`）。仓库内 `golang/config.yaml` 仅放本地开发默认值（如初始密码 `admin1234`、`log.format: text`、`mq.endpoint: 127.0.0.1:8081`）。

| YAML 键 | 环境变量 | 内置默认 | 说明 |
|---|---|---|---|
| `role` | `UPSEEK_ROLE` | `all` | `all` \| `master` \| `worker` |
| `http.addr` | `UPSEEK_HTTP_ADDR` | `:8090` | HTTP 监听地址（仅 `all` / `master`） |
| `http.cookie_secure` | `UPSEEK_HTTP_COOKIE_SECURE` | `false` | TLS 反代后置 `true` 以附加 `Secure` 属性 |
| `http.trusted_proxies` | `UPSEEK_HTTP_TRUSTED_PROXIES` | 空 | 可信反代 IP/CIDR（逗号分隔），供登录限流提取真实 IP |
| `log.level` / `log.format` | `UPSEEK_LOG_LEVEL` / `UPSEEK_LOG_FORMAT` | `info` / `json` | `debug\|info\|warn\|error`；`json\|text` |
| `mysql.dsn` | `UPSEEK_MYSQL_DSN` | `root:upseek@tcp(127.0.0.1:3307)/upseek?...` | 自动补齐 `parseTime=true` 与 UTC 时区 |
| `redis.core_addr` / `redis.cache_addr` | `UPSEEK_REDIS_CORE_ADDR` / `UPSEEK_REDIS_CACHE_ADDR` | `127.0.0.1:6380` / `127.0.0.1:6381` | 支持 `host:port` 或 `redis(s)://` |
| `qdrant.url` / `qdrant.api_key` | `UPSEEK_QDRANT_URL` / `UPSEEK_QDRANT_API_KEY` | `http://127.0.0.1:6333` / 空 | Qdrant REST 地址与可选鉴权头 |
| `es.url` / `es.username` / `es.password` | `UPSEEK_ES_URL` / `UPSEEK_ES_USERNAME` / `UPSEEK_ES_PASSWORD` | `http://127.0.0.1:9200` / 空 / 空 | Elasticsearch 9.5 地址与可选 Basic Auth 凭据（与 Java 控制面环境变量完全一致） |
| `s3.endpoint` / `s3.region` / `s3.bucket` | `UPSEEK_S3_ENDPOINT` / `UPSEEK_S3_REGION` / `UPSEEK_S3_BUCKET` | `http://127.0.0.1:8333` / `us-east-1` / `upseek` | 单一私有内网桶 |
| `s3.public_endpoint` | `UPSEEK_S3_PUBLIC_ENDPOINT` | 空 | 浏览器直连预签名 URL 的外部端点；默认空表示按内网 `s3.endpoint` 签名并输出同源相对路径 `/upseek/...`（由 Vite / 生产反代透传） |
| `s3.access_key` / `s3.secret_key` | `UPSEEK_S3_ACCESS_KEY` / `UPSEEK_S3_SECRET_KEY` | `upseek` / `upseeksecret` | S3 凭据 |
| `ytdlp` | `UPSEEK_YTDLP` | `yt-dlp` | YouTube 提取器可执行文件路径 |
| `mq.endpoint` | `UPSEEK_MQ_ENDPOINT` | 空 | RocketMQ gRPC 地址（非进程内调度时必填） |
| `mq.access_key` / `mq.secret_key` | `UPSEEK_MQ_ACCESS_KEY` / `UPSEEK_MQ_SECRET_KEY` | 空 | Broker 开启 ACL 时填写 |
| `dispatch.in_process` | `UPSEEK_DISPATCH_IN_PROCESS` | `false` | 仅限 `role=all` 本地调试 |
| `admin.username` / `admin.password` | `UPSEEK_ADMIN_USERNAME` / `UPSEEK_ADMIN_PASSWORD` | `admin` / 空 | 仅空库首次启动生效；未设密码时生成随机口令打入日志（显式设置须 $\ge 8$ 位） |
| `session.ttl` | `UPSEEK_SESSION_TTL` | `168h` | 正数 Go duration 或秒数 |

## 5. 运行期配置（`sys_config`）与管理接口

`sys_config` 经 L1（30s）→ `redis-cache` L2（`upseek:cfg:<key>`，30s）→ MySQL 读取，写库主动删除 L2 并经 `redis-core` Pub/Sub（`upseek:cfg:invalidate`）广播全节点即时驱逐 L1（重连自动清空 L1 自愈），热改无需重启。

### 5.1 AI Provider 与系统旋钮

| `cfg_key` | 默认值摘要 | 说明 |
|---|---|---|
| `ai.visual.config` | `active_model: "wemm_2b_2048d"`（`local_python` `127.0.0.1:8102`，`dim: 2048`，`batch_size: 32`） | `models` 的 key 即向量空间 `visual_frames_{key}`；支持 `local_python \| openai_compat \| bailian` |
| `ai.asr.config` | `active_model: "moss_transcribe"`（`local_python` `127.0.0.1:8101`） | 一期实现 `local_python` |
| `ai.llm.config` | `{"active_model":"","models":{}}`（默认未启用） | 支持 `openai_compat`；`active_model` 为空表示未启用导读；条目设 `"vision": true` 时导读附送重拼后的 `4×4` 雪碧图（无雪碧图时回退封面） |
| `extractor.bilibili` | `{"sessdata":""}` | 留空或失效时需登录的 CC 字幕保持 `PENDING`，公开元数据与音视频正常抓取 |
| `summary.auto` | `{"enabled":false}` | 建档时是否自动挂载末位 `SUMMARY` 工单（等 `ASR` 与 `SPRITE` 完成） |
| `visual.frames` | `{"mad_threshold":3,"max_gap_sec":10,"cluster_tau":0.96}` | 视觉锚点静帧折叠阈值、最大静态间隔与 Medoid-Ball 聚簇余弦阈值（新归档与重做画面索引生效） |
| `sprite.master` | `{"min_interval_sec":5,"max_sheets":18}` | 母版雪碧图采样步长下限与 `10×10`（`320×180`）最大页数（重做雪碧图后生效） |
| `summary.sprite` | `{"min_interval_sec":5,"cols":4,"rows":4,"max_sheets":18}` | 视觉导读 Contact Sheet 重采样参数（`max_sheets: 0` 时仅传封面图） |
| `task.retention` | `{"done_days":30,"failed_days":90}` | 终态任务组自动清理天数 |
| `search.subtitle.candidates` | `{"c":300}` | 字幕 BM25 粗召回候选轨数（范围 `50 ~ 5000`） |
| `search.subtitle.m` | `{"m":2000}` | 字幕精排归组前截断上限 Top-M |
| `search.visual.k` | `{"k":1000}` | 画面检索单次 Qdrant 取回候选点数 |
| `search.visual.prompts` | `{"text":"...","image":"...","image_text":"..."}` | 画面检索三态查询侧 Prompt（置空 `""` 禁用该模态指令）；热改后即时生效并按三元组哈希自动隔离 Redis 查询缓存，仅作用于查询侧、无需重刷 Qdrant |
| `ratelimit.login` / `ratelimit.search` / `ratelimit.ingest` / `ratelimit.summary` | `60s` 窗默认 `20 / 60 / 10 / 5` | 结构均为 `{"limit": N, "window_sec": W}` |

### 5.2 管理与自服务接口速查
- **运行配置（ADMIN）**：`GET /api/v1/config/ai`（`credential` 自动脱敏，原样回传自动还原库内明文）、`PUT /api/v1/config/ai/{visual|asr|llm}`（落库前自动探活校验）、`POST /api/v1/config/ai/{name}/test`（草稿探活）、`POST /api/v1/config/ai/{name}/models`（探测远端 `/models` 列表）、`GET | PATCH /api/v1/config/sys`。
- **用户管理（ADMIN）**：`GET | POST /api/v1/users`、`PATCH | DELETE /api/v1/users/{id}`（禁用、改角色、改密或 `revoke_sessions: true` 均即时清空该用户全部 Redis 会话；保护自身与最后一个活跃 ADMIN）。
- **账号自服务（全角色）**：`POST /api/v1/auth/password`、`POST /api/v1/auth/sessions/revoke-others`。
- **两类日志区分**：进程运维日志由 `log/slog` + zap 输出至标准输出（含 `request_id` 与 MQ `trace_id`）；前端任务中心的“运行日志”独立存于 `redis-core` `upseek:task:log:{group_id}`（TTL `7d`，上限 200 条）。

## 6. 首次登录与最小验收清单

打开 `http://127.0.0.1:5173`，使用默认开发账号 `admin / admin1234` 登录（或 `POST /api/v1/auth/login`）：

1. **新建归档（`/new`）**：测试「链接抓取」粘贴 B 站视频预览勾选入库（`POST /extract/preview` 单次上限 20 条，主页遇 `-352` 风控提示配 `sessdata`），或「本地文件」选定/新建创作者后经预签名 URL 分片直传 S3（重复传同一文件验证 `0` 字节前置唯一判重拦截并引导打开已有视频）。
2. **管线与导读（`/library/video/{id}`）**：观察五轨状态徽标随 SSE 推进至 `READY / EMPTY`；在 `/admin/ai` 添加并启用 LLM 后手动触发一次「AI 导读」生成章节时间轴。
3. **多模态检索（`/library`）**：空查询确认底线 Tab 仅展示 `[视频] · [创作者]`；输入标题、台词、创作者名或 `BV/av` 号回车，确认默认进入 `[综合]` 混排并展示细分计数角标；切换 `[视频]`、`[台词]`、`[画面帧]`（含粘贴截图与局部裁剪，通过水平时间轴热力条或「命中明细」抽屉跳秒）。
4. **三级空间联动**：点击卡片创作者进入 `/library/creator/{id}` 执行创作者内四维检索，浏览器后退确认恢复原筛选与滚动位置。

## 7. 中间件排障、清理重置与生产前必办

### 7.1 RocketMQ 手工排查命令

`docker compose up -d` 已由 `rocketmq-init` 自动批量建齐 Topic 与订阅组（新增项请直接编辑 `deploy/rocketmq/{topics,groups}.json`，容器内 NameServer 地址固定用 `rmqnamesrv:9876`；关于冷启动 10s 注册等待、`+message.type` 前缀与 `5.5.0` 批量早退缺陷绕过原理见 [`DECISIONS.md`](DECISIONS.md)）。仅在手工修改已有 Topic 属性或排障时使用：

```bash
# 查看路由与消费组配置
docker exec upseek-rmqbroker-1 sh -lc 'cd /home/rocketmq/rocketmq-5.5.0/bin && \
  sh mqadmin topicRoute -n rmqnamesrv:9876 -t UPSEEK_INGEST_TASK && \
  sh mqadmin getConsumerConfig -n rmqnamesrv:9876 -g CG_GO_FETCH'

# 手工单条更新已有 Topic（如调整队列数或属性；延迟 Topic 必须带 +message.type=DELAY）
docker exec upseek-rmqbroker-1 sh -lc 'cd /home/rocketmq/rocketmq-5.5.0/bin && \
  sh mqadmin updateTopic -n rmqnamesrv:9876 -c DefaultCluster -t UPSEEK_RETRY_TASK -a +message.type=DELAY'
```

### 7.2 重置数据与清理缓存

```bash
docker compose down -v              # 清空 MySQL / Redis / Elasticsearch / Qdrant / SeaweedFS / RocketMQ 卷数据
docker compose up -d                # 重新初始化桶与 Topic

# 修改视觉查询指令或图像预处理逻辑后，清理查询向量缓存
docker exec upseek-redis-cache-1 sh -lc \
  "redis-cli --scan --pattern 'upseek:emb:q:*' | xargs -r redis-cli del"
```

### 7.3 生产部署前必办
1. `docker-compose.yml` 所有端口映射收敛为 `127.0.0.1:port:port`（当前开发态绑 `0.0.0.0`）。
2. 移除仓库内开发默认凭据（`deploy/seaweedfs/s3.json`、`MYSQL_ROOT_PASSWORD`、`weed admin` 口令、`admin1234`），改由外部配置或环境变量注入。
3. `s3.json` 拆分最小权限身份：应用仅授予 `upseek` 桶读写，管理权限仅保留给 `s3-init`。
4. 按宿主机规格配置容器资源上限（`deploy.resources`），前置 TLS 反向代理统一转发 `/api` 与 `/<s3.bucket>/`（**禁止将 `/metrics` 与 `/actuator/prometheus` 暴露至公网**；生产 Nginx / Caddy 网关模板为 **TODO**，须满足三项硬约束：`proxy_request_buffering off`、`client_max_body_size 16m` 放行 8 MiB 分片 `PUT`、以及将转发 `Host` 头与 `s3.endpoint` / `s3.public_endpoint` 签名主机名保持严格一致），并开启 `http.cookie_secure: true` 与精确的 `http.trusted_proxies`。
5. 升级中间件镜像前先核对 Docker Hub 当前 release，再同步更新 `docker-compose.yml`。
