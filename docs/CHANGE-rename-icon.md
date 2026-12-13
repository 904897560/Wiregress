# 变更：项目改名为 Wiregress，嵌入图标

## 改名
1. Go module 从 `wgproxy` 改为 `wiregress`，所有 import 路径同步修改。
2. 目录改名：`cmd/wgproxy` → `cmd/wiregress`，`cmd/wgproxy-cli` → `cmd/wiregress-cli`。产物分别是 `dist/wiregress.exe`（GUI）和 `dist/wiregress-cli.exe`（windows/amd64）。
3. 用户可见的名字统一改为 Wiregress，包括托盘提示、菜单、配置页标题、日志前缀、CLI 帮助。
4. 程序里用到的标识统一改为 `Wiregress`：配置目录 `%APPDATA%\Wiregress`、日志文件 `wiregress.log`、单实例互斥量名、开机自启注册表值名（HKCU\...\Run）、DPAPI 描述字符串。
5. 迁移：启动时，如果 `%APPDATA%\Wiregress\config.json` 不存在而 `%APPDATA%\wgproxy\config.json` 存在，就复制旧配置到新目录（DPAPI 数据属于同一用户，可以直接用），并记一条日志。不要删除旧目录。如果 HKCU Run 里有旧的 `wgproxy` 值，删掉它；用户之前开启过自启时，改写成新值名，指向当前 exe。迁移逻辑写成可测试的函数，用临时目录写单元测试（注册表部分只在 Windows 上编译）。
6. SPEC.md 和 README.md 里的名字、路径、命令同步修改。README 中已有的内容保持不变，只替换名字。

## 图标
素材在 `assets/icon/`：`icon-connected-*.png` 是已连接状态（青色箭头），`icon-disconnected-*.png` 是未连接状态（灰色箭头），尺寸有 16、32、48、256、1024，另有 SVG。
1. 写一个生成工具 `tools/mkico`（纯 Go，只用标准库），把 16、32、48、256 四张 PNG 打包成 ICO（PNG-in-ICO 格式），输出 `assets/icon/wiregress.ico`（已连接）和 `assets/icon/wiregress-off.ico`（未连接）。生成的 .ico 提交到仓库。
2. exe 文件图标：用 `github.com/akavel/rsrc` 或 `github.com/tc-hib/go-winres` 生成 `cmd/wiregress/rsrc_windows_amd64.syso`，嵌入 `wiregress.ico`。同时加入版本信息（ProductName=Wiregress），以及声明 asInvoker 的 manifest，不要求管理员权限。生成的 .syso 提交到仓库。CLI 版也加上同样的图标。
3. 托盘图标：用 go:embed 嵌入两个 .ico。隧道有握手、处于已连接状态时显示 wiregress.ico，其余状态显示 wiregress-off.ico，状态变化时切换。替换掉 `internal/ui/icon.go` 里原来生成的图标。
4. 配置页加 favicon，使用 32px 的 PNG。
5. 增加 `Makefile` 或 `build.sh`：重新生成 ico 和 syso，然后构建两个 windows exe（GUI 版带 `-H windowsgui -s -w -trimpath`）。

## 其他
- 增加 `.gitignore`，忽略 `dist/` 和 `*.log`。
- 完成后执行 `go vet ./...`、`GOOS=windows CGO_ENABLED=0 go vet ./...`、`go test -count=1 ./...`，重新构建 dist/ 下的两个 exe，用 `file` 确认是 PE32+ GUI 程序。再用 `grep -ri wgproxy` 确认除了迁移代码、迁移测试以及 docs/ 下的历史文档，没有遗留的旧名。
