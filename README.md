# UpSeek

视频归档、双路索引与多模态检索：Go 后端按 Master / 无状态 Worker 分离架构负责认证、建档、Y 字型算力管线、全局 CAS 存储与检索，Vue 3 提供归档工作台，Python 提供无状态视觉/ASR 推理。

- 设计事实源：[docs/plans/DESIGN_v2.md](docs/plans/DESIGN_v2.md)
- 部署与开发手册：[docs/DEVELOPMENT.md](docs/DEVELOPMENT.md)
- 架构决策与工程经验：[docs/DECISIONS.md](docs/DECISIONS.md)

## 目录

| 路径 | 内容 |
|---|---|
| `golang/` | 后端：HTTP API、Master 编排与增量 Online GC、五类无状态 Worker（FETCH/DEMUX/ASR/VISUAL/SUMMARY）、Bleve 字幕检索、Qdrant 画面检索 |
| `frontend/` | Vue 3 + Vite 工作台：归档库、创作者详情、视频详情、多模态检索、上传 |
| `python/upseek_inference/` | 无状态推理服务：`/v1/embeddings`、`/v1/asr/transcriptions` |
| `docker-compose.yml`、`deploy/` | MySQL / Redis / Qdrant / SeaweedFS S3 / RocketMQ 与它们的一次性初始化 |
| `dev.sh` | 本地一键启动/停止：compose 中间件、ASR/视觉推理、Go 后端、Vite |

## 快速开始

```bash
# 一键启动：compose 中间件 + ASR/视觉推理 + Go 后端 + Vite
./dev.sh

# 浏览器打开 http://127.0.0.1:5173 ，本地开发默认账号 admin / admin1234
```

常用参数（`--keep-infra`、`--no-inference`、`--no-reload`）、分组件手动启动、配置项与验收清单见 [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md)。
