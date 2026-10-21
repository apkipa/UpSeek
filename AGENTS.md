# UpSeek 项目备忘

## 基础设施

- 中间件栈：`docker compose up -d`（`docker-compose.yml` + `deploy/`）。Go 开发期连接：MySQL `localhost:3307/upseek`（root/upseek）、Redis `localhost:6380`（redis-core：sess/lock/ratelimit，noeviction）+ `localhost:6381`（redis-cache：emb 缓存，allkeys-lru，无持久化）、Qdrant `localhost:6333`、S3 `localhost:8333`（凭据 `upseek`/`upseeksecret`，见 `deploy/seaweedfs/s3.json`）、RocketMQ gRPC `localhost:8081`（broker `--enable-proxy` 内嵌，无独立 proxy 容器）。
- Python 推理（`python/upseek_inference`）：开发期宿主机 `uv` 直接跑，不容器化（GPU 直通与权重缓存约束，见设计文档 §6）。
- SeaweedFS ≥4.x：S3 Lifecycle（`Expiration`/`AbortIncompleteMultipartUpload`）由独立的 `weed admin`（调度，日粒度）+ `weed worker`（执行）落地，不是网关内联执行。
- SeaweedFS 卷按 `(collection, ttl, replication)` 严格分类，且 PUT 与 Multipart 上传可能申请不同 ttl 的卷类——`-volume.max` 必须留足组合余量（当前 100；默认 8 会在第二个卷类出现时写满报 `No writable volumes`/S3 500）。

## 工作约定

- **镜像 pin 前必查 registry**：写 compose/CI 里任何固定版本 tag 前，先查 Docker Hub 当前 release（`hub.docker.com/v2/repositories/<img>/tags?ordering=last_updated`），不允许凭记忆写版本号——"tag 存在能拉下来"不等于"是当前版"。
- 设计事实源：`docs/plans/DESIGN_AND_RESEARCH.md`（Draft v0.13）。改设计先改文档，文档里的结论要标实测依据。
- `python/testdata/local_paths.json` 与 `python/testdata/*.mp4/mkv/flv/jpg/png/webp` 为本地私有数据，不入库（.gitignore 已覆盖）。
