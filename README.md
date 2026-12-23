# UpSeek

视频归档、双路索引与多模态检索：Java 无状态控制面（Spring Boot 3.5 + JDK 21）负责认证、建档、任务编排、Elasticsearch 字幕检索、Qdrant 画面检索与对象在线回收，Go 无状态 Worker 负责六类媒体算力管线（FETCH/DEMUX/ASR/SPRITE/VISUAL/SUMMARY）与外链解析，Python 提供无状态视觉/ASR 推理，Vue 3 提供归档工作台。

![UpSeek 归档库首页](docs/screenshots/home.png)

- 设计事实源：[docs/plans/DESIGN_v2.md](docs/plans/DESIGN_v2.md)
- 部署与开发手册：[docs/DEVELOPMENT.md](docs/DEVELOPMENT.md)
- 架构决策与工程经验：[docs/DECISIONS.md](docs/DECISIONS.md)

## 目录

| 路径 | 内容 |
|---|---|
| `java/` | 无状态控制面（默认）：HTTP API、Spring Security RBAC、分片上传状态机、RocketMQ 编排与 Online GC、Elasticsearch 9.5 + Qdrant 检索、跨节点 Redis Pub/Sub SSE |
| `golang/` | 纯无状态算力 Worker（6 类算力任务 + 内网 `:8103` 外链解析 RPC），同时保留 `--backend=go` 单体基线 |
| `frontend/` | Vue 3 + Vite 工作台：归档库、创作者详情、视频详情、多模态检索、上传 |
| `python/upseek_inference/` | 无状态推理服务：`/v1/embeddings`、`/v1/asr/transcriptions` |
| `docker-compose.yml`、`deploy/` | MySQL / Redis / Elasticsearch / Qdrant / SeaweedFS S3 / RocketMQ 与它们的一次性初始化 |
| `dev.sh` | 本地一键启动/停止：compose 中间件、ASR/视觉推理、Java 控制面 + Go Worker（或 `--backend=go`）、Vite |

## 快速开始

```bash
# 一键启动：compose 中间件 + ASR/视觉推理 + Java 控制面 + Go Worker + Vite（默认 --backend=java）
./dev.sh

# 如需切回 Go 单体控制面对照基线：
./dev.sh --backend=go

# 浏览器打开 http://127.0.0.1:5173 ，本地开发默认账号 admin / admin1234
```

常用参数（`--backend=java|go`、`--keep-infra`、`--no-inference`、`--no-reload`）、分组件手动启动、配置项与验收清单见 [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md)。
