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
- 本机没有系统 Go，便携版 Go 1.27.5 和模块缓存都在项目内的 `.toolchain/`（已在 .gitignore 中忽略）。使用前在项目根目录执行 `source scripts/env.sh`。
  如果 `.toolchain/` 丢失：从 https://go.dev/dl/ 下载 go1.27.5.darwin-arm64.tar.gz 解压到 `.toolchain/go`，或者改用 Homebrew 的 Go 并更新这一节。
- 构建：`make`，产物是 `dist/wiregress.exe`（GUI）和 `dist/wiregress-cli.exe`。首次生成 syso 需要联网（go-winres）。
- 验收：`go vet ./...`、`GOOS=windows CGO_ENABLED=0 go vet ./...`、`go test -count=1 ./...` 全部通过。

## 现状
- 最新进度、已发布版本与未验证项以 `docs/STATUS.md` 为准（当前已发布 `v0.5.1`，Windows 专有部分仍待真机实测）。
- 图标源文件在 Figma：https://www.figma.com/design/FXTBz76Lb8iGfbnSuyPTjL （组件 Icon/Connected、Icon/Disconnected）。导出的文件在 `assets/icon/`。
