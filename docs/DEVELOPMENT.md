# 开发环境

## 中间件

`docker compose up -d`（`docker-compose.yml` + `deploy/`）。

| 服务 | 宿主端口 | 说明 |
|---|---|---|
| MySQL | 3307 | 库 `upseek`，root/upseek |
| Redis core | 6380 | 会话、锁、限流；`noeviction` |
| Redis cache | 6381 | Embedding 缓存；`allkeys-lru`，无持久化 |
| Qdrant | 6333 | HTTP；gRPC 6334 |
| SeaweedFS S3 | 8333 | 凭据 `upseek` / `upseeksecret`，见 `deploy/seaweedfs/s3.json` |
| RocketMQ gRPC | 8081 | broker 内嵌 proxy，无独立 proxy 容器 |

## Python 推理

`python/upseek_inference` 开发期在宿主机用 `uv` 直接跑，不容器化（GPU 直通与权重缓存）。

## SeaweedFS

- Lifecycle（`Expiration` / `AbortIncompleteMultipartUpload`）由 `weed admin`（日粒度调度）+ `weed worker` 执行，不是 S3 网关内联。
- 卷按 `(collection, ttl, replication)` 分类，PUT 与 Multipart 可能申请不同 ttl 的卷类；`-volume.max` 需留足组合余量（当前 100，默认 8 会在第二个卷类出现时写满并报 `No writable volumes` / S3 500）。
