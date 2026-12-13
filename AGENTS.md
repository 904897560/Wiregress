# Wiregress 项目说明

## 基本要求
- 用中文回答。
- 需求和设计以 `SPEC.md` 为准；每次变更写成 `docs/CHANGE-*.md`，再交给 Claude Code 实现，然后由 Codex 独立复核。
- 删除文件一律用 `trash`，不用 `rm`。

## 构建环境
- 本机没有系统 Go，便携版 Go 1.27.5 位于 `/Users/hollis/Documents/Codex/2026-12-12/z/work/go`，模块缓存在同级 `gocache/`。使用前：
  ```bash
  W=/Users/hollis/Documents/Codex/2026-12-12/z/work
  export PATH=$W/go/bin:$PATH GOPATH=$W/gocache/gopath GOCACHE=$W/gocache/build GOMODCACHE=$W/gocache/mod GOTOOLCHAIN=local
  ```
  如果以后改用 Homebrew 的 Go，请更新这一节。
- 构建：`make`，产物是 `dist/wiregress.exe`（GUI）和 `dist/wiregress-cli.exe`。首次生成 syso 需要联网（go-winres）。
- 验收：`go vet ./...`、`GOOS=windows CGO_ENABLED=0 go vet ./...`、`go test -count=1 ./...` 全部通过。

## 现状
- Windows 专有部分（托盘、DPAPI、开机自启、单实例、注册表迁移）只经过交叉编译和 vet，还没有在真实 Windows 上运行过。
- 图标源文件在 Figma：https://www.figma.com/design/FXTBz76Lb8iGfbnSuyPTjL （组件 Icon/Connected、Icon/Disconnected）。导出的文件在 `assets/icon/`。
