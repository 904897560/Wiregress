# Wiregress 项目说明

## 基本要求
- 用中文回答。
- 需求和设计以 `SPEC.md` 为准；每次变更写成 `docs/CHANGE-*.md`，再交给 Claude Code 实现，然后由 Codex 独立复核。
- 删除文件一律用 `trash`，不用 `rm`。

## 构建环境
- 本机没有系统 Go，便携版 Go 1.27.5 和模块缓存都在项目内的 `.toolchain/`（已在 .gitignore 中忽略）。使用前在项目根目录执行 `source scripts/env.sh`。
  如果 `.toolchain/` 丢失：从 https://go.dev/dl/ 下载 go1.27.5.darwin-arm64.tar.gz 解压到 `.toolchain/go`，或者改用 Homebrew 的 Go 并更新这一节。
- 构建：`make`，产物是 `dist/wiregress.exe`（GUI）和 `dist/wiregress-cli.exe`。首次生成 syso 需要联网（go-winres）。
- 验收：`go vet ./...`、`GOOS=windows CGO_ENABLED=0 go vet ./...`、`go test -count=1 ./...` 全部通过。

## 现状
- Windows 专有部分（托盘、DPAPI、开机自启、单实例、注册表迁移）只经过交叉编译和 vet，还没有在真实 Windows 上运行过。
- 图标源文件在 Figma：https://www.figma.com/design/FXTBz76Lb8iGfbnSuyPTjL （组件 Icon/Connected、Icon/Disconnected）。导出的文件在 `assets/icon/`。
