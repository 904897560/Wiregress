# 变更：引入版本号

1. 仓库根目录新增 `VERSION` 文件，内容为 `0.1.0`（语义化版本；Windows 部分尚未实机验证，所以从 0.x 开始）。
2. 新增 `internal/version` 包：`var Version = "dev"`、`var Commit = ""`，通过 `-ldflags "-X wiregress/internal/version.Version=... -X ...Commit=..."` 注入。提供 `String()`，返回 `0.1.0 (abc1234)`；没有 Commit 时只返回版本号。
3. Makefile：从 `VERSION` 读取版本，从 `git rev-parse --short HEAD` 读取 commit（不在 git 仓库里时为空）。两个 exe 都注入版本信息。go-winres 生成 syso 时也用这个版本号填 FileVersion 和 ProductVersion（四段格式，例如 `0.1.0.0`，可以用 go-winres 的 `--file-version`/`--product-version` 参数，或者在生成前改写 winres.json）。产物文件名保持 `dist/wiregress.exe` 和 `dist/wiregress-cli.exe`。新增 `make release`：在 `dist/` 下生成 `wiregress-<版本>-windows-amd64.zip`（包含两个 exe 和 README.md）以及 `SHA256SUMS`。
4. 显示版本：托盘提示和菜单第一行显示 `Wiregress <版本>`；配置页标题旁和 `/api/status` 返回 version 字段；CLI 增加 `-version` 参数，打印后退出；启动日志记录版本。
5. 新增 `CHANGELOG.md`（Keep a Changelog 格式，中文），写 0.1.0 条目，内容根据 SPEC.md、README.md 和 docs/ 下的变更总结，包括已知限制。
6. 测试：version.String() 的单元测试，配置页 status 中包含 version 字段。
7. 完成后执行 go vet ./...、GOOS=windows CGO_ENABLED=0 go vet ./...、go test -count=1 ./...、make、make release，并用 `strings` 或 `grep -a` 确认 exe 里包含版本字符串。最后输出改动的文件和结果。
