# Wiregress 项目说明

## 基本要求
- 用中文回答。
- 需求和设计以 `SPEC.md` 为准；每次变更写成 `docs/CHANGE-*.md`，再交给 Claude Code 实现，然后由 Codex 独立复核。
- 删除文件一律用 `trash`，不用 `rm`。
- 远端设备连接遵循全局 `AGENTS.md`：未经用户明确同意，不主动连接中转服务器、交换机或 Windows 现场主机。

## 目录与多对话协作约定
- `docs/`：长期事实与共享状态：
  - `docs/OVERVIEW.md`：项目概览、能力清单与目录入口。
  - `docs/STATUS.md`：当前版本、已验证项、未验证项与下一步待办。
  - `docs/DECISIONS.md`：长期决策口径（早期记录在 `docs/设计记录.md`）。
  - `docs/CHANGE-*.md`：各次需求变更规格，只增不改历史文档。
  - `docs/references/`：原始输入资料，只读不改。
- `tasks/`：按子任务拆分的任务单与交接记录（如 `tasks/01-windows-e2e-verification.md`）。
- `work/<task>/`：按任务隔离的中间过程文件、草稿、临时脚本（已加入 `.gitignore`，不入库）。
- 源码与产物沿用现有 Go 布局（`cmd/`、`internal/`、`assets/`、`tools/`、`scripts/`、`dist/`），不额外搬迁到 `outputs/`。
- 动工前先读 `AGENTS.md`、`docs/STATUS.md`、`docs/DECISIONS.md` 及对应 `tasks/<task>.md`；阶段收尾或有新决定时及时回写。
- 多对话并行改动代码时优先使用 `git worktree`，各自独占 `work/<task>/`，不并发覆盖 `docs/STATUS.md`。

## 构建环境
- 本机不再保留 `.toolchain/` 便携 Go 和 `dist/` 本地构建产物，后续构建、测试与发布均由 GitHub Actions 云端执行：
  - CI（`.github/workflows/ci.yml`）：推送或提 PR 到 `main` 时自动执行 `gofmt`、`make test`、`-race` 测试、前端 JS 语法检查与 Windows/Linux 交叉编译。
  - Release（`.github/workflows/release.yml`）：推送 `v*` 标签后自动校验 `VERSION`、运行测试、执行 `make release` 发布 GitHub Release（含 Windows zip、Linux tar.gz、`docker-compose.yml`、`SHA256SUMS`）并推送华为云 SWR 镜像。
- 如后续需要在本机临时调试 Go 代码，可按需安装系统 Go（`brew install go`）后再运行 `make test` / `make`。

## 现状
- 最新进度、已发布版本与未验证项以 `docs/STATUS.md` 为准（当前已发布 `v0.5.2`，Windows 专有部分仍待真机实测）。
- 图标源文件在 Figma：https://www.figma.com/design/FXTBz76Lb8iGfbnSuyPTjL （组件 Icon/Connected、Icon/Disconnected）。导出的文件在 `assets/icon/`。
