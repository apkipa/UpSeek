# 部署与开发手册

设计以 [`docs/plans/DESIGN_v2.md`](plans/DESIGN_v2.md) 为准；本文件只讲怎么把系统跑起来、怎么验证、怎么清理。

## 1. 前置依赖

| 组件 | 要求 | 用途 |
|---|---|---|
| Docker + Compose v2 | 近期版本 | 中间件 |
| Go | 1.27+（见 `golang/go.mod`） | 后端 |
| cgo 开发库 | `libavformat-dev`、`libavcodec-dev`、`libavutil-dev`、`libswscale-dev`、`libwebp-dev`，且 `pkg-config` 可见 | 抽帧、缩放、WebP 编码 |
| Node.js + pnpm | 22.x（本仓库按 v22 验证） | 前端 |
| `yt-dlp` | 任意近期版本（YouTube 提取器依赖，可用 `ytdlp` 或 `UPSEEK_YTDLP` 指定路径） | 平台抓取 |
| Python + uv | 3.12+（见 `python/pyproject.toml`） | 推理服务，可后补 |
| GPU + CUDA | 16 GB 级；实测 RTX 5080 Laptop 16 GB 同时驻留视觉+ASR 约 10.9 GB | 推理服务 |

## 2. 启动中间件

```bash
docker compose up -d
docker compose ps
docker ps -a --filter name=s3-init       # 期望 Exited (0)：建桶 + 挂生命周期
docker ps -a --filter name=rocketmq-init # 期望 Exited (0)：建 topic / 订阅组 / 死信 topic
```

| 服务 | 宿主端口 | 说明 |
|---|---|---|
| MySQL | 3307 | 库 `upseek`，root/upseek |
| Redis core | 6380 | 会话、锁、限流；`noeviction` |
| Redis cache | 6381 | 检索与 embedding 缓存；`allkeys-lru`，无持久化 |
| Qdrant | 6333 | HTTP；gRPC 6334 |
| SeaweedFS S3 | 8333 | 凭据 `upseek` / `upseeksecret`，见 `deploy/seaweedfs/s3.json` |
| RocketMQ gRPC | 8081 | broker 内嵌 proxy（local mode），无独立 proxy 容器 |
| RocketMQ init | — | 一次性任务：业务 topic、DELAY retry topic、订阅组、六个 `%DLQ%` 死信 topic；声明在 `deploy/rocketmq/{topics,groups}.json`，由两条批量命令提交 |

注意：compose 里没有应用服务。Go 后端、前端、Python 推理都跑在宿主机。

## 3. RocketMQ topic 与订阅组

本仓库用 RocketMQ 官方的 **local mode**（`mqbroker --enable-proxy`，Broker 与 Proxy 同进程）。该拓扑下 gRPC 消费者启动时会直读 broker 的订阅组表，不会触发自动建组，所以 topic 和订阅组必须先建。`docker compose up -d` 已包含一次性 `rocketmq-init` 服务：它读 `deploy/rocketmq/topics.json` / `groups.json`，用 `updateTopicList` / `updateSubGroupList` 各一次 RPC 建齐全量。

> 为什么是批量：每次 `sh mqadmin` 都要起一个完整 JVM（冷启动实测 3.6s，页缓存热了以后 0.4s 左右），逐条建 15 项就是 55 秒的启动尾巴；批量命令把整批塞进一个 `CreateTopicListRequestBody`，两次 JVM 就够了。新增 topic/订阅组时请改这两个 json，别再往 `init.sh` 里加单条命令。

> 为什么要等约 10 秒才算 broker 就绪：首次注册来自 `BrokerController.start()` 的定时任务，`scheduleAtFixedRate(..., 10000L, max(10000, min(registerNameServerPeriod, 60000)), MS)` 的初始延迟是硬编码 10s。`start()` 里那次同步 `registerBrokerAll` 在冷启动时是空跑：`BrokerOuterAPI.registerBrokerAll` 开头就判 `getAvailableNameSrvList().size() > 0`，而 `availableNamesrvAddrMap` 只在 `NettyRemotingClient.scanAvailableNameSrv()` 连接成功后写入——主线程跑在扫描线程之前，整段被静默跳过（不发请求、不打日志），栈上 6.7s 时 main 已是 `DestroyJavaVM`，那 10 秒里没有任何线程在注册。实测 broker 服务 16:27:03 起完、16:27:13 才打印 `Registering current broker to name server completed`，namesrv 同一刻才出现 `new topic registered`，之后每 30s 一次。没有配置开关：扫描周期复用 `nettyClientConfig.connectTimeoutMillis`（不在 broker.conf 里），关掉 `isScanAvailableNameSrv` 会抹掉唯一的写入点，注册彻底不发生。
>
> 所以 `rocketmq-init` 只能等注册完成再用 `-c DefaultCluster` 经 namesrv 解析集群。直连 `-b 127.0.0.1:10911` 能省掉这约 10 秒（remoting 端口 2.4s 就应答 admin 请求），但会在 broker 尚未注册时建 topic，且只在单 broker 下成立——不在这个 dev 栈的收益里接受这种前提，故不采用；compose 的 broker 健康检查因此用 `mqadmin clusterList | grep -q DefaultCluster` 而不是端口探测——注意 `clusterList` 在集群为空时**也退出 0**（只打印表头），只看退出码等于没判。

> `topics.json` 的属性键必须带 `+` 前缀（`"+message.type": "DELAY"`）：`AttributeUtil#alterCurrentAttributes` 在新建和更新两条路径都把 `TopicConfig.attributes` 当作补丁指令解析，裸键在新建路径报 `"only add attribute is supported while creating topic"`、在已存在路径报 `"wrong format key"`（此前旧卷上裸键看似不报错，是因为排首位的 `UPSEEK_INGEST_TASK` 触发了下方批量早退缺陷，根本没执行到 `UPSEEK_RETRY_TASK`）。`+` 在入库时被剥掉，最终落盘仍是 `attributes={"message.type":"DELAY"}`，与 `mqadmin updateTopic -a +message.type=DELAY` 等价。
>
> 为什么 `init.sh` 先跑 `topicList` 过滤缺失项再调 `updateTopicList`：反编译 `apache/rocketmq:5.5.0` 的 `AdminBrokerProcessor#updateAndCreateTopicList`（字节码偏移 `643–768`）及核对上游 `develop` 源码证实，broker 遍历批量列表时只要遇到第一个已存在且配置未变的 topic（如排首位的 `UPSEEK_INGEST_TASK`），就会直接 `return response;` 提前退出整个方法，跳过排在后面的所有新增 topic，而客户端仍打印 `submit batch ... success` 并以 `0` 退出（已向上游提交 `apache/rocketmq#11519` / PR `#11520`）。先按名称过滤出未注册的 topic 子集（全齐时直接跳过）即可绕开该早退缺陷；注意按名称过滤只覆盖**新增** topic，若修改已有 topic 的队列数或属性需手工跑下面的 `mqadmin updateTopic`（`updateSubGroupList` 走 `AdminBrokerProcessor#updateAndCreateSubscriptionGroupList`，无此早退缺陷）。同时 `dev.sh` 在端口探活后额外等待 `rmqbroker` 容器健康检查通过，并在 `deploy/rocketmq/*` 修改时间晚于上次 `rocketmq-init` 完成时间时仅重建初始化容器（`--no-deps --force-recreate`）。

下面的手工命令只在重置 broker 元数据或临时调试时使用：

```bash
# 3.1 业务 topic + 延迟退避 topic（gRPC 生产者启动即校验路由，缺 topic 会直接 TOPIC_NOT_FOUND）
docker exec upseek-rmqbroker-1 sh -lc 'cd /home/rocketmq/rocketmq-5.5.0/bin && \
  sh mqadmin updateTopic -n rmqnamesrv:9876 -c DefaultCluster -t UPSEEK_INGEST_TASK'
docker exec upseek-rmqbroker-1 sh -lc 'cd /home/rocketmq/rocketmq-5.5.0/bin && \
  sh mqadmin updateTopic -n rmqnamesrv:9876 -c DefaultCluster -t UPSEEK_RETRY_TASK -a +message.type=DELAY'

# 3.2 阶段订阅组 + 死信读取组
for g in CG_GO_FETCH CG_GO_DEMUX CG_GO_ASR CG_GO_VISUAL CG_GO_SUMMARY CG_GO_ORCH CG_GO_DLQ; do
  docker exec upseek-rmqbroker-1 sh -lc "cd /home/rocketmq/rocketmq-5.5.0/bin && \
    sh mqadmin updateSubGroup -n rmqnamesrv:9876 -c DefaultCluster -g $g"
done

# 3.3 六个死信 topic（CG_GO_DLQ 启动时一次订阅全部，缺一个就整体无法接入）
for g in CG_GO_FETCH CG_GO_DEMUX CG_GO_ASR CG_GO_VISUAL CG_GO_SUMMARY CG_GO_ORCH; do
  docker exec upseek-rmqbroker-1 sh -lc "cd /home/rocketmq/rocketmq-5.5.0/bin && \
    sh mqadmin updateTopic -n rmqnamesrv:9876 -c DefaultCluster -t \"%DLQ%$g\""
done
```

校验：

```bash
docker exec upseek-rmqbroker-1 sh -lc 'cd /home/rocketmq/rocketmq-5.5.0/bin && \
  sh mqadmin topicRoute -n rmqnamesrv:9876 -t UPSEEK_INGEST_TASK' | head
docker exec upseek-rmqbroker-1 sh -lc 'cd /home/rocketmq/rocketmq-5.5.0/bin && \
  sh mqadmin getConsumerConfig -n rmqnamesrv:9876 -g CG_GO_FETCH'
docker exec upseek-rmqbroker-1 sh -lc 'cd /home/rocketmq/rocketmq-5.5.0/bin && \
  sh mqadmin topicRoute -n rmqnamesrv:9876 -t "%DLQ%CG_GO_FETCH"' | head
```

UPSEEK_RETRY_TASK 必须是 message.type=DELAY 类型：出口限流遇到 429/-352 时会把工单以 DeliveryTimestamp 延迟重投（§1.3），而 5.5 的 local mode 不支持 MIXED 类型 topic，普通 topic 会拒绝定时消息。两个 topic 共用同一批订阅组。

注意在 broker 容器里 nameserver 是 `rmqnamesrv:9876`，不是 `127.0.0.1:9876`（后者在容器内解析不到 broker 地址）。若改走官方 cluster mode（独立 `mqproxy -n ...`），订阅组会经 broker 的 `GET_SUBSCRIPTIONGROUP_CONFIG` 自动创建，这一节可省。

## 4. 启动配置（config.yaml + 环境变量覆盖）

模型端点、维度、凭据等运行期参数不在这里，它们在 `sys_config`（第 12 节）。进程级接线由 `knadh/koanf/v2` 读取 `golang/config.yaml` 并叠加环境变量覆盖。

读取顺序：内置默认值 → `config.yaml` → 环境变量。`UPSEEK_CONFIG` 未设置时读取工作目录下的 `config.yaml`；显式指定的文件不存在、YAML 未知字段、非法 duration/boolean 或少于 8 位的显式 `admin.password` 都会让启动失败，默认文件缺失则回退默认值并打印日志提示。环境变量名统一为 `UPSEEK_` + YAML 路径大写（首段 `_` 对应层级 `.`），并按 `os.LookupEnv` 生效（显式设为空串同样会覆盖文件值）。

仓库内的 `golang/config.yaml` 只含本地开发默认值（例如开发口令 `admin1234` 与控制台 `text` 日志）。生产环境用 `UPSEEK_CONFIG` 指向仓库外的部署配置，或用环境变量注入凭据，不要把真实密钥提交进仓库。

### 基础设施与日志

| YAML 键 | 环境变量覆盖 | 内置默认 | 说明 |
|---|---|---|---|
| `role` | `UPSEEK_ROLE` | `all` | 进程角色：`all`（默认合跑 Master + Worker）、`master`（仅 API / 编排 / Online GC）、`worker`（纯无状态算力节点，不连接 MySQL / Redis / Bleve / Qdrant） |
| `http.addr` | `UPSEEK_HTTP_ADDR` | `:8090` | HTTP 监听地址（仅 `all` / `master`） |
| `http.cookie_secure` | `UPSEEK_HTTP_COOKIE_SECURE` | `false` | TLS 反代后置 `true`，为会话 Cookie 附带 `Secure` |
| `http.trusted_proxies` | `UPSEEK_HTTP_TRUSTED_PROXIES` | 空（不信任转发头） | 可信反代 IP/CIDR 列表（环境变量以逗号分隔），供登录限流识别真实客户端 IP |
| `log.level` / `log.format` | `UPSEEK_LOG_LEVEL` / `UPSEEK_LOG_FORMAT` | `info` / `json` | 进程日志级别（`debug/info/warn/error`）与格式（`json/text`；`golang/config.yaml` 设为 `text`） |
| `mysql.dsn` | `UPSEEK_MYSQL_DSN` | `root:upseek@tcp(127.0.0.1:3307)/upseek?parseTime=true...` | MySQL DSN（打开时自动补齐 `parseTime=true`、`loc=UTC` 与 `time_zone='+00:00'`） |
| `redis.core_addr` | `UPSEEK_REDIS_CORE_ADDR` | `127.0.0.1:6380` | 会话/限流 Redis（支持 `host:port` 或 `redis://` / `rediss://` URL） |
| `redis.cache_addr` | `UPSEEK_REDIS_CACHE_ADDR` | `127.0.0.1:6381` | 缓存 Redis（同上） |
| `qdrant.url` / `qdrant.api_key` | `UPSEEK_QDRANT_URL` / `UPSEEK_QDRANT_API_KEY` | `http://127.0.0.1:6333` / 空 | Qdrant REST 地址与可选 `api-key` 请求头 |
| `bleve.root` | `UPSEEK_BLEVE_ROOT` | `./data/bleve` | 字幕索引目录（Master 单实例持有） |
| `s3.endpoint` | `UPSEEK_S3_ENDPOINT` | `http://127.0.0.1:8333` | 内网 S3 网关 |
| `s3.access_key` / `s3.secret_key` | `UPSEEK_S3_ACCESS_KEY` / `UPSEEK_S3_SECRET_KEY` | `upseek` / `upseeksecret` | S3 凭据 |
| `s3.region` | `UPSEEK_S3_REGION` | `us-east-1` | S3 region |
| `s3.bucket` | `UPSEEK_S3_BUCKET` | `upseek` | 单一私有内网桶（`blobs/` 全局 CAS + `tmp/` 暂存区） |
| `ytdlp` | `UPSEEK_YTDLP` | `yt-dlp` | YouTube 提取器使用的可执行文件 |

### 队列与调度

| YAML 键 | 环境变量覆盖 | 内置默认 | 说明 |
|---|---|---|---|
| `mq.endpoint` | `UPSEEK_MQ_ENDPOINT` | 空 | RocketMQ gRPC 端点（如 `127.0.0.1:8081`）；`dispatch.in_process=false` 或 `role=worker` 时必填 |
| `mq.access_key` / `mq.secret_key` | `UPSEEK_MQ_ACCESS_KEY` / `UPSEEK_MQ_SECRET_KEY` | 空 | broker 未开 ACL 时留空 |
| `dispatch.in_process` | `UPSEEK_DISPATCH_IN_PROCESS` | `false` | 仅 `role=all` 单进程开发：`true` 时走进程内内存通道调度（忽略 `mq.endpoint`）；没有延迟重试 Topic、DLQ 接管与跨进程租约，不得用于部署 |

仓库内的 `golang/config.yaml` 把 `mq.endpoint` 设为 `127.0.0.1:8081`；内置默认仍为空，所以不提供 `config.yaml` 的部署必须显式给端点，或显式开启进程内调度。

### 账号与会话

| YAML 键 | 环境变量覆盖 | 内置默认 | 说明 |
|---|---|---|---|
| `admin.username` / `admin.password` | `UPSEEK_ADMIN_USERNAME` / `UPSEEK_ADMIN_PASSWORD` | `admin` / 空 | 初始管理员（仅空库首次启动写入）；未配密码时自动生成随机密码打印到启动日志，仓库内 `golang/config.yaml` 设为 `admin1234` |
| `session.ttl` | `UPSEEK_SESSION_TTL` | `168h` | 会话有效期；接受正数 Go duration 或整数秒 |

布尔型环境变量接受 `1/true/yes/on` 与 `0/false/no/off`。

## 5. 不需要手动创建的东西

| 资源 | 创建方式 |
|---|---|
| MySQL 库与 7 张表 | compose 的 `MYSQL_DATABASE` + Master 启动时 `db.Migrate` 用 goose 跑内嵌迁移（`golang/internal/db/migrations`，已应用版本记在 `goose_db_version`） |
| 初始管理员 | `db.BootstrapAdmin`（用户表为空时写一条 ADMIN） |
| `ai.visual/asr/llm.config` | 首次启动由 `providers.SeedDefaults` 写入默认值，已存在的行不覆盖 |
| S3 `upseek` 单桶与生命周期规则 | compose 的 `s3-init` 一次性任务（1d 未完成分片中止 + 3d `tmp/` 前缀过期） |
| Qdrant collection 与 4 个 payload index | 首个 VISUAL 任务收尾时 Master 执行 `EnsureCollection` |
| Bleve 索引目录 | Master 启动时 `search.OpenIndex`（`subtitles_v{N}.bleve`） |
| Redis 键（会话/缓存/限流） | 运行时按需创建 |
| RocketMQ 业务 topic、订阅组、`%DLQ%` | compose 的 `rocketmq-init` 一次性任务；`%RETRY%` 由 broker 在首次需要时创建 |

## 6. 启动

### 一键启动（推荐）

```bash
./dev.sh
```

按 compose 中间件 → ASR/视觉 → Go 后端 → Vite 的顺序启动并等待就绪；Ctrl+C 逆序停止应用进程，默认随后执行 `docker compose stop`。已有实例占用 `8090/8101/8102/5173` 时脚本直接报错，避免连到旧进程。

- `--keep-infra`：Ctrl+C 保留中间件；默认会停止 compose 里的全部服务（包括脚本启动前已在运行的）。
- `--no-infra`：中间件已由别的终端启动时跳过 compose。
- `--no-inference` / `--no-frontend`：无 GPU 或只调一端时跳过对应段。
- 后端默认用 `air` 热重载（改 `.go` 后自动重编译重启），需先 `go install github.com/air-verse/air@latest`；找不到 air 时自动回退为「构建一次再运行」。`--no-reload` 可强制回退——热重载会在保存时重启后端，**正在跑的入库任务会被打断**，跑管线时记得关掉。前端本来就由 Vite HMR 热更新；Python 推理不支持热重载，改代码要重启进程（权重离线加载，`/readyz` 就绪前返回 503）。
- 脚本会按需执行 `go build`、`uv sync`（仅缺 `.venv` 时）和 `pnpm install --frozen-lockfile`（仅缺 `node_modules` 时）。

### 手动启动后端

```bash
cd golang
go build ./cmd/upseek

# A) 标准路径：单进程合跑 Master + Worker（golang/config.yaml 已配置 mq.endpoint）
./upseek

# B) 物理分离部署：Master 与纯无状态 Worker 独立运行
UPSEEK_ROLE=master ./upseek
UPSEEK_ROLE=worker ./upseek

# C) 使用仓库外的部署配置
UPSEEK_CONFIG=/etc/upseek/config.yaml ./upseek

# D) 进程内通道调度（仅 role=all 单进程调试：无延迟重试 Topic / DLQ / 跨进程租约）
UPSEEK_DISPATCH_IN_PROCESS=1 ./upseek
```

- 模型来自 `sys_config`：Master 启动会补写缺失的 `ai.*.config`，并打印当前 `visual model` / `summary model`。

健康检查：

```bash
curl -s http://127.0.0.1:8090/healthz   # {"status":"ok"}
curl -s http://127.0.0.1:8090/readyz    # mysql / redis_core 状态
```

Master 进程持有 `bleve.root` 的文件锁，同一目录只能起一个 Master 实例（无状态 `role=worker` 实例可水平起任意多个）。Master 启动时先把超过 24h 的 `RUNNING` 行置 `FAILED(stale_running)`，并在后台静默同步 `norm_version != CurrentNormVersion` 的历史字幕索引；MQ 模式下随后把滞留 `PENDING` 任务补投递。

## 7. 首次登录与最小验收

```bash
curl -s -c /tmp/jar -H 'Content-Type: application/json' \
  -d '{"username":"admin","password":"admin1234"}' \
  http://127.0.0.1:8090/api/v1/auth/login
```

浏览器打开 `http://127.0.0.1:5173`（第 8 节）后用同一账号登录，然后：

1. 归档库 →「新建归档」：链接方式粘贴 B 站单视频链接；或「本地文件」方式先选定/新建创作者，再选本地音视频（`POST /uploads/init` 命中全局 `cas_blob` 支持秒传软确认，否则浏览器按 8MB 多路并发分片上传至 `tmp/uploads/{session_id}/raw`）。
   - `POST /uploads/{session_id}/complete` 合成后由服务端对 S3 实际对象流式验算真实 `SHA-256`，通过后原子 `Promote` 至 `blobs/xx/{sha256}`，单事务创建 `video_item` 并派发 `DEMUX` 提取时长、纯音轨与首帧封面，`blobs/` 永不接收未验算对象。
2. 详情页看徽标推进：`FETCH → {ASR, VISUAL}`（链接抓取）或 `DEMUX → {ASR, VISUAL}`（本地上传），Bleve 字幕倒排与 Qdrant 向量由 Master 收尾内联提交；`GET /api/v1/tasks` 可看任务记录。
3. 详情页「AI 导读」手动生成一次；`summary_status` 变为 `READY` 后可见章节。
4. 归档库顶部检索栏：在「视频条目」输入标题或 `BV / av` 号检索；切到「台词片段」输入台词；切到「画面帧」输入描述，或粘贴/选择截图（可选局部裁剪），通过时间轴热力条或「命中明细」抽屉定位秒数。
5. `GET /api/v1/videos/{id}` 检查五个显式轨道状态：`media_status / cc_status / asr_status / visual_status / summary_status` 及 `cover_hash`。
6. 归档库选中创作者 →「创作者详情」：核对头像、归档数、总时长、最近归档与五轨覆盖；列表按发布时间倒序，点击视频进入详情，返回时保留筛选与滚动位置。
7. 桌面侧栏点品牌右侧的折叠按钮，确认缩为 72px 图标轨道、刷新后保持；≤760px 时折叠按钮隐藏，侧栏恢复顶部横向导航。

### 预览与批量入库

- `POST /api/v1/extract/preview`（MEMBER）：`{"url": "...", "limit": 20}`。单视频链接会展开全部分 P；创作者主页返回第一页最新投稿，`limit` 上限 `20`。
- 创作者主页依赖平台投稿列表：bilibili 会携带 buvid3 + WBI 尝试匿名访问，被风控时（`code -352` / `http 412`）返回 `502` 并提示配置 `extractor.bilibili.sessdata`；YouTube 频道页由 `yt-dlp --flat-playlist` 解析。
- 前端「新建归档 → 链接抓取 → 预览」勾选后逐条调用 `POST /videos` 建档；单次上限 20 条。

推理服务没起来时的表现：视觉服务不可用 → VISUAL 失败、画面检索无数据；ASR 不可用 → ASR 失败（若 `FETCH` 已拉取到平台原生 CC 字幕，CC 台词检索依然立即可用）。三者配置都能在 `sys_config` 里改，30s 生效，不需要重启后端。

## 8. 前端

```bash
cd frontend
pnpm install --frozen-lockfile
pnpm run dev       # http://127.0.0.1:5173，/api 默认代理到 127.0.0.1:8090（可用 UPSEEK_API_PROXY 覆盖）
pnpm run build     # 产物在 dist/
pnpm run preview   # http://127.0.0.1:4173，同样代理 /api
```

生产部署时把 `dist/` 交给任意静态服务器，并把 `/api` 反代到 Go 的 `:8090`（会话 Cookie 与 SSE 都要求同源；仓库里没有内置的 nginx 配置）。

- 路由用 vue-router（history 模式，`@` 指向 `src`）。
- 样式统一采用 Tailwind CSS 4 + shadcn-vue：`src/ui.css` 定义亮/暗双主题设计令牌并经 `@theme inline` 映射为语义工具类（含标准 Preflight 重置），视图与业务组件全部使用 Tailwind 工具类与 `shadcn-vue` 原语，不再维护独立的 `<style scoped>` 样式表。
- 基础 UI 原语源码位于 `src/components/ui/`（button、input、textarea、native-select、switch、checkbox、badge、card、dialog、sheet、skeleton、sonner），需要调整全局控件质感时直接修改对应组件。

ADMIN 登录后侧栏出现「管理」入口（`/admin`），可维护用户、AI 模型配置与运行配置；封面与头像通过带会话 Cookie 的 `GET /api/v1/videos/{id}/cover?h={cover_hash}` / `GET /api/v1/creators/{id}/avatar?h={avatar_hash}` 流式读取（`Cache-Control: private, max-age=31536000, immutable`），`<img>` 不需要额外的 Bearer 头。

## 9. Python 推理服务

```bash
cd python
uv sync

uv run python -m upseek_inference.serve asr    --port 8101
uv run python -m upseek_inference.serve visual --port 8102
```

- 默认监听 `127.0.0.1`（可用 `--host / --port / --log-level` 或环境变量 `UPSEEK_INFER_HOST / UPSEEK_INFER_PORT / UPSEEK_INFER_LOG_LEVEL` 指定）；`GET /healthz`，`GET /readyz`（模型加载中返回 503）。
- 权重离线加载（`HF_HUB_OFFLINE=1` + `local_files_only`）：`OpenMOSS-Team/MOSS-Transcribe-Diarize` 与 `tencent/WeMM-Embedding-2B` 必须事先在 HuggingFace 缓存里（默认 `~/.cache/huggingface`，可用 `HF_HOME` 改）。
- 两个进程可同卡并发；实测同时驻留约 10.9 GB 显存（16 GB 卡），显存与并发约束见 `upseek_inference/serve.py` 顶部注释。

## 10. RocketMQ 拓扑说明

官方 Deployment 文档把 Broker/Proxy 同进程的 **Local mode** 列为无特殊需求时的推荐形态（[Deployment Method](https://rocketmq.apache.org/docs/deploymentOperations/01deploy)），本仓库 compose 用的就是它。差异只在元数据读取路径：

- local mode：proxy 用 `LocalMetadataService` 直读 broker 的 `subscriptionGroupTable`，不触发 `findSubscriptionGroupConfig` 的自动建组 → 订阅组必须预建（第 3 节）。
- cluster mode：独立 `mqproxy`，经 broker 的 `GET_SUBSCRIPTIONGROUP_CONFIG` 读配置，该路径会自动建组。

死信：消费超过重试上限的消息进入 `%DLQ%CG_GO_*`；`rocketmq-init` 预建六个死信 topic（local mode 不会在订阅时自动创建路由），Master 以 `CG_GO_DLQ` 一次订阅全部。若 topic 被删，消费者每分钟重试接入，接入后把对应工单置 `FAILED(dead_letter)`。

## 11. SeaweedFS 说明

- Lifecycle（`Expiration` / `AbortIncompleteMultipartUpload`）由 `weed admin`（日粒度调度）+ `weed worker` 执行，不是 S3 网关内联。
- 卷按 `(collection, ttl, replication)` 分类，PUT 与 Multipart 可能申请不同 ttl 的卷类；`-volume.max` 需留足组合余量（当前 100，默认 8 会在第二个卷类出现时写满并报 `No writable volumes` / S3 500）。
- **单 master 必须显式 `-master.peers=none`**：不写时 `isSingleMaster=false`，master 仍走 raft 的通用选举路径，单节点要等满 `-electionTimeout`（默认 10s）才成为 leader，期间 filer/S3 一律返回 `raft.Server: Not current leader`，冷启动多花十余秒；声明后走 fastResume（1ms 选举）或立即 bootstrap。

## 12. 运行期配置（sys_config）

优先走 `redis-cache`（`upseek:cfg:<key>`，30s TTL，未配 Redis 时回退进程内 30s 缓存），写库时主动失效缓存，热改无需重启。AI 模型参数全部在这里；DESIGN_v2 §2.3 定义语义，本节是操作速查。

### AI Provider

三个键结构相同：`{"active_model": "<key>", "models": {"<key>": {...}}}`。首次启动若缺失会写入下表默认值，已存在的行不会被覆盖。

| key | 默认 active_model | 默认条目 |
|---|---|---|
| `ai.visual.config` | `wemm_2b_2048d` | `{"driver":"local_python","endpoint":"http://127.0.0.1:8102","model":"tencent/WeMM-Embedding-2B","dim":2048,"batch_size":32}` |
| `ai.asr.config` | `moss_transcribe` | `{"driver":"local_python","endpoint":"http://127.0.0.1:8101"}` |
| `ai.llm.config` | `stub` | `{"driver":"stub"}` |

- `driver`：视觉与 LLM 支持 `local_python` / `openai_compat` / `bailian` / `stub`；ASR 一期实现 `local_python`（`multipart/form-data` 二进制音频流 + `hotwords` 主契约，兼容 JSON `audio_url` 供本地调试），其余 driver 会明确报错。`stub` 只用于无模型联调，不是默认部署形态。
- 视觉条目的 `credential` 会作为 `Authorization: Bearer` 头发给编码服务；`model` 为空时用空间名。
- LLM 条目可加 `"vision": true`：`SUMMARY` 生成时会把 `cover_hash` 对应的 WebP 编码为 `data:image/webp;base64,...` 一并送模型；未声明则只发文本。
- **models 的 key 就是向量空间**：Qdrant 集合为 `visual_frames_{key}`。`active_model` 决定写入与检索用哪个空间；切换后旧空间的点保留但对检索不可见（读时按 `visual_model` 派生 OUTDATED）。
- 改 `active_model` 后 30s 内生效、无需重启；需要清 embedding 查询缓存时见第 13 节。
- Master 派发算力工单时把当前激活模型条目快照进 `WorkMessage`，任务中途改配置不会串空间。

### 配置读写接口（ADMIN）

- `GET /api/v1/config/ai`：返回 visual/asr/llm 三份配置，`credential` 脱敏成 `***`（长度 > 6 时保留前 3 位加 `***`）。
- `PUT /api/v1/config/ai/{visual|asr|llm}`：请求体就是配置 JSON。写入前校验 `active_model ∈ models`、driver 合法、endpoint 可探活（`local_python` 探 `/readyz` 并核对 `model` 与 `mrl_dims`；`openai_compat` / `bailian` 探 `/models`），失败返回 `422` 和 `detail`。`POST /api/v1/config/ai/{name}/test` 可在不落库的前提下探活草稿。
- 脱敏后的 `credential` 原样回传时会按模型名恢复库里的明文，管理面不需要持有密钥。
- `GET / PATCH /api/v1/config/sys`：批量读取与修改其余运行期旋钮（支持按 key 重置回默认值）。

### 用户与会话管理接口

- `GET /api/v1/users`（ADMIN）：列出 `id / username / role / status / created_at`。
- `POST /api/v1/users`（ADMIN）：请求体 `{"username":"...","password":"...","role":"VIEWER|MEMBER|ADMIN"}`；用户名唯一，密码至少 8 位。
- `PATCH /api/v1/users/{id}`（ADMIN）：支持修改 `status`（`ACTIVE|DISABLED`）、`role`、`password` 或传 `"revoke_sessions": true`。禁用、改角色、重置密码或显式踢线都会删除该用户全部 Redis 会话（旧 Cookie 立即 401）；不允许禁用或踢线自己，且系统至少保留一个活跃 ADMIN。
- `DELETE /api/v1/users/{id}`（ADMIN）：删除用户并清理其会话（不允许删自己或最后一个 ADMIN）。
- `POST /api/v1/auth/password` / `POST /api/v1/auth/sessions/revoke-others`（全角色自服务）：修改本人密码或踢掉本账号其他终端登录态。
- 首次启动仍按 `admin.username` / `admin.password`（或 `UPSEEK_ADMIN_USERNAME` / `UPSEEK_ADMIN_PASSWORD` 覆盖；空密码自动生成随机初始口令并打日志）初始化默认 ADMIN。

### 其他旋钮

| key | 默认 JSON | 说明 |
|---|---|---|
| `extractor.bilibili` | `{"sessdata":""}` | 未填或失效时无法拉取需登录字幕，`cc_status` 保持 `PENDING`；无字幕视频置 `EMPTY` |
| `summary.auto` | `{"enabled":false}` | 建档时是否把 `SUMMARY` 烘进 DAG |
| `task.retention` | `{"done_days":30,"failed_days":90}` | 历史任务记录清理周期 |
| `search.subtitle.m` | `{"m":2000}` | 字幕命中归组前的 Top-M |
| `search.visual.k` | `{"k":1000}` | 画面检索单次取回候选点数 |
| `ratelimit.{login,search,ingest,summary}` | 见代码 | `{"limit": N, "window_sec": W}` |

### 日志

进程日志走标准库 `log/slog`，编码与级别由 zap 承载（`golang/internal/logging`）：一行一个 JSON 对象，含 `level / ts / caller / msg` 和结构化字段。HTTP 请求带 `request_id` 并回写响应头 `X-Request-Id`；MQ 消息的 `trace_id`（信封里的 `TraceID`）出现在重排、重复投递与接管的日志行上，用来串联同一次派发。

任务中心面板里的"运行日志"是另一套：`golang/internal/tasklive` 写 Redis `upseek:task:log:{group_id}`（TTL 7d、上限 200 条），面向用户展示过程，不是运维日志。

日志级别与格式由 `config.yaml` 的 `log.level` / `log.format`（或 `UPSEEK_LOG_LEVEL` / `UPSEEK_LOG_FORMAT`）统一配置，见第 4 节。

## 13. 重置与清理

```bash
docker compose down -v              # 清 MySQL/Redis/Qdrant/SeaweedFS/RocketMQ 数据
rm -rf golang/data/bleve            # 清字幕索引（进程需先停）
docker compose up -d                # s3-init 重新建桶

# 改了编码指令或查询图像预处理后，必须清 embedding 查询缓存（DESIGN_v2 §5.2）
docker exec upseek-redis-cache-1 sh -lc \
  "redis-cli --scan --pattern 'upseek:emb:q:*' | xargs -r redis-cli del"
```

## 14. 生产前必办

见 `docker-compose.yml` 顶部注释，摘要：

1. 所有 published port 收成 `127.0.0.1:port:port`，当前绑 `0.0.0.0`。
2. 明文凭据出 git（`deploy/seaweedfs/s3.json`、`MYSQL_ROOT_PASSWORD`、`weed admin` 密码），改模板 + secrets。
3. `s3.json` 拆双身份：应用只读写业务桶，admin 只给 `s3-init`。
4. 按服务画像配 `deploy.resources` 上限。
5. 镜像 tag 已 pin 到 compose 实值（mysql:8.4.13 / redis:8.8-alpine / qdrant:v1.20.0 / seaweedfs:4.48 / rocketmq:5.5.0）；升级前先查 registry 再同步 compose 与本表。

另：HTTP 侧本身不终止 TLS；对外暴露时请放在 TLS 反向代理之后，并开启 `http.cookie_secure: true` 与精确的 `http.trusted_proxies`。
