# UpSeek

视频归档、双路索引与多模态检索：Java 无状态控制面（Spring Boot 3.5 + JDK 21）负责认证、建档、任务编排、Elasticsearch 字幕检索、Qdrant 画面检索与对象在线回收，Go 无状态 Worker 负责六类媒体算力管线（FETCH/DEMUX/ASR/SPRITE/VISUAL/SUMMARY）与外链解析，Python 提供无状态视觉/ASR 推理，Vue 3 提供归档工作台。

<a href="docs/screenshots/home.png"><img src="docs/screenshots/home.png" width="100%" alt="UpSeek 归档库首页"></a>

<table>
  <tr>
    <td width="50%" align="center" valign="top">
      <a href="docs/screenshots/visual-search.png"><img src="docs/screenshots/visual-search.png" width="100%" alt="画面语义检索与时间轴相似度热力条，悬停预览命中关键帧"></a><br>
      <b>画面语义检索与时间轴热力预览</b>
    </td>
    <td width="50%" align="center" valign="top">
      <a href="docs/screenshots/subtitle-search.png"><img src="docs/screenshots/subtitle-search.png" width="100%" alt="台词精准检索，展示说话人分段、高亮片段与秒级跳转"></a><br>
      <b>台词精准高亮检索与秒级定位</b>
    </td>
  </tr>
  <tr>
    <td width="50%" align="center" valign="top">
      <a href="docs/screenshots/video-detail.png"><img src="docs/screenshots/video-detail.png" width="100%" alt="视频详情页，带雪碧图分段进度条悬停预览与多模态 AI 章节导读"></a><br>
      <b>雪碧图分段预览与 AI 章节导读</b>
    </td>
    <td width="50%" align="center" valign="top">
      <a href="docs/screenshots/tasks-pipeline.png"><img src="docs/screenshots/tasks-pipeline.png" width="100%" alt="异步任务中心，展示多阶段 DAG 状态与 SSE 实时运行日志"></a><br>
      <b>异步 DAG 任务编排与实时日志</b>
    </td>
  </tr>
</table>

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
