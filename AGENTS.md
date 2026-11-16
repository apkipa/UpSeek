# UpSeek 项目备忘

- 设计事实源：`docs/plans/DESIGN_v2.md`（`DESIGN_AND_RESEARCH.md` 已被取代，仅作历史调研存档，不得作为实现依据）。改设计先改文档，文档里的结论要标实测依据。
- 架构决策（「为什么选 A / 废除 B」）与工程经验归档于 [`docs/DECISIONS.md`](docs/DECISIONS.md)，不要把历史对比和事故复盘塞回 `DESIGN_v2.md` 或 `DEVELOPMENT.md`。
- 外部方案横向调研与专项根因排查报告归档于 [`docs/research/`](docs/research/)。
- 环境、端口与运行方式见 [`docs/DEVELOPMENT.md`](docs/DEVELOPMENT.md)。
- **镜像 pin 前必查 registry**：写 compose/CI 里任何固定版本 tag 前，先查 Docker Hub 当前 release（`hub.docker.com/v2/repositories/<img>/tags?ordering=last_updated`），不允许凭记忆写版本号——"tag 存在能拉下来"不等于"是当前版"。
- `python/testdata/local_paths.json` 与 `python/testdata/*.mp4/mkv/flv/jpg/png/webp` 为本地私有数据，不入库（`.gitignore` 已覆盖）。
