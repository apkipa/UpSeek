# UpSeek

视频归档、双路索引与多模态检索：Go 后端负责认证、建档、六阶段管线与检索，Vue 3 提供归档工作台，Python 提供无状态视觉/ASR 推理。

- 设计事实源：[docs/plans/DESIGN_v2.md](docs/plans/DESIGN_v2.md)
- 部署与开发手册：[docs/DEVELOPMENT.md](docs/DEVELOPMENT.md)

## 目录

| 路径 | 内容 |
|---|---|
| `golang/` | 后端：HTTP API、六阶段管线（MEDIA/FRAMES/ASR/INDEX/VISUAL/SUMMARY）、Bleve 字幕检索、Qdrant 画面检索 |
| `frontend/` | Vue 3 + Vite 工作台：归档库、视频详情、多模态检索、上传 |
| `python/upseek_inference/` | 无状态推理服务：`/v1/embeddings`、`/v1/asr/transcriptions` |
| `docker-compose.yml`、`deploy/` | MySQL / Redis / Qdrant / SeaweedFS S3 / RocketMQ 与它们的一次性初始化 |

## 快速开始

```bash
# 1) 中间件（应用本身不在 compose 里，Go/前端在宿主机跑）
docker compose up -d

# 2) RocketMQ 一次性前置：业务 topic + 延迟退避 topic + 7 个订阅组（说明见手册第 3 节）
docker exec upseek-rmqbroker-1 sh -lc 'cd /home/rocketmq/rocketmq-5.5.0/bin && \
  sh mqadmin updateTopic -n rmqnamesrv:9876 -c DefaultCluster -t UPSEEK_INGEST_TASK'
docker exec upseek-rmqbroker-1 sh -lc 'cd /home/rocketmq/rocketmq-5.5.0/bin && \
  sh mqadmin updateTopic -n rmqnamesrv:9876 -c DefaultCluster -t UPSEEK_RETRY_TASK -a +message.type=DELAY'
for g in CG_GO_MEDIA CG_GO_ASR CG_GO_INDEX CG_GO_VISUAL CG_GO_SUMMARY CG_GO_ORCH CG_GO_DLQ; do
  docker exec upseek-rmqbroker-1 sh -lc "cd /home/rocketmq/rocketmq-5.5.0/bin && \
    sh mqadmin updateSubGroup -n rmqnamesrv:9876 -c DefaultCluster -g $g"
done

# 3) 推理服务（GPU；两个模型同时驻留约 10.9 GB 显存）
cd python
uv run python -m upseek_inference.serve asr --port 8101 &
uv run python -m upseek_inference.serve visual --port 8102 &

# 4) 后端：模型端点/维度/凭据都在 sys_config，首次启动写入默认 ai.*.config
cd ../golang
go build ./cmd/upseek
./upseek

# 5) 前端
cd ../frontend
npm ci
npm run dev

# 6) 打开 http://127.0.0.1:5173 ，默认账号 admin / admin
```

启动顺序、环境变量、sys_config 里三个 AI provider 的写法、验收清单、重置与生产注意事项见 [docs/DEVELOPMENT.md](docs/DEVELOPMENT.md)。

## 状态

一期范围与明确未做的部分（换文件/补传换源、说话人实名映射、进程内 L1 缓存、单视频命中截断）以 [DESIGN_v2](docs/plans/DESIGN_v2.md) 为准；`docs/plans/DESIGN_AND_RESEARCH.md` 是历史调研存档，不作实现依据。
