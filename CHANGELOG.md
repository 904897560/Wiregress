# 更新日志

本文件格式参考 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/)，版本号遵循[语义化版本](https://semver.org/lang/zh-CN/)。

## [0.5.3] - 2026-12-22

### 变更

- 二进制控制台输出与共用运行日志统一改为英文（涵盖 `wiregress-cli` 参数说明与终端打印、各服务运行日志、脱敏占位符 `[redacted]` / `[redacted key]` 与 Web“最近日志”），解决 Linux 终端环境中文支持不佳的问题；Web 管理界面与 Windows 托盘文案保持不变。
- 出站访问控制（ACL）改为默认放行所有合法目标地址（包括宿主机网卡地址与 loopback），移除“允许列表”（`acl_allow`）及默认拒绝规则，仅保留“拒绝列表”（`acl_deny`）。仍保留域名先解析再逐个检查 IP 的防绕过机制；旧 `config.json` 中的 `acl_allow` 加载时自动忽略，再次保存后不再写出。

## [0.5.2] - 2026-12-22

### 新增

- GitHub Actions CI（`.github/workflows/ci.yml`）：推送或提交 PR 到 `main` 时自动执行 `gofmt` 检查、`make test`（本机/Windows/Linux `go vet` 与全量测试）、`-race` 测试、配置页 JS 语法检查以及 Windows/Linux 交叉编译验证。
- GitHub Actions 自动发版（`.github/workflows/release.yml`）与发布说明脚本（`scripts/release_notes.sh`）：推送 `v*` 标签后由云端自动校验版本、运行测试、打包 Windows zip 与 Linux tar.gz 并发布 GitHub Release，同时自动构建并推送 `linux/amd64` 镜像至华为云 SWR。

### 修复

- `Makefile` 兼容 Linux GitHub Runner：`SHA256` 自动选用 `sha256sum` 或 `shasum -a 256`；`tar` 归档改用 `$(CURDIR)` 兼容 GNU `tar`；Windows 四段版本号自动剔除预发布后缀。

## [0.5.1] - 2026-12-21

### 新增

- Linux x86_64 静态构建与容器化部署：新增 `Dockerfile`、`.dockerignore`、`docker-compose.yml`；`Makefile` 新增 `make linux`、`make docker`，并将 `GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go vet ./...` 纳入 `make test`。
- 发布归档新增 `wiregress-0.5.1-linux-amd64.tar.gz`（包含静态二进制 `wiregress-linux-amd64`、`docker-compose.yml`、双语 README 与许可证文件）。
- 发布公开 `linux/amd64` Docker 镜像 `swr.cn-north-4.myhuaweicloud.com/infrawaves/wiregress:0.5.1` 与 `:latest`，`docker-compose.yml` 默认直接拉取该镜像并使用 `network_mode: host`。

### 说明

- Linux 容器下 `config.json` 以 `plain:`（base64，非加密）保存敏感字段，Telnet Shell 不可用（仅支持 Windows ConPTY），网卡信息卡片仅展示基础字段。

## [0.5.0] - 2026-12-16

### 新增

- HTTP 文件服务（新增 `internal/httpfiles`）：默认关闭，`config.json` 的 `http_files` 段（`enabled`、`port` 默认 8000）。根目录、监听地址和只读沿用 `ftp` 段的 `root`、`listen`、`read_only`。`GET`/`HEAD` 支持 `Range` 和 `If-Modified-Since`；`GET` 目录返回简单 HTML 列表（HTML 转义，无 JS，只读时不显示上传表单），目录 URL 不带 `/` 时 301；`PUT` 新建 201、覆盖 204，父目录不存在 409；对目录 `POST` multipart 表单（字段 `file`，可多个）后 303 跳回。文件名只取 base，拒绝空名、`.`、`..` 和含 `\` 的名字。上传先写同目录临时文件（`.wiregress-upload-*`，列表隐藏）再 rename，中断或出错时删除临时文件。只读时 `PUT`/`POST` 403，其他方法 405。所有文件访问经 `os.OpenRoot`，`../`、`%2e%2e/` 和符号链接不能逃出根目录；exe 目录里的 `*.conf`（含指向它们的链接）不出现在列表、访问 404、上传 403。匿名、明文、不受 ACL 约束，日志带远端地址、方法、路径、状态码和字节数。
- HTTP 文件服务的生命周期和热更新同 FTP：随服务启动停止，监听失败整体回滚；根目录和只读变化就地更新；端口或监听地址变化时先打开新监听、成功后才关闭旧的，失败保持旧设置；不重连隧道。`service.Status` 新增 `HTTPFiles{Listen, LastError}`。
- Telnet Shell（新增 `internal/shell`）：默认关闭，`config.json` 的 `shell` 段（`enabled`、`port` 默认 2323、`program` 为 `powershell` 或 `cmd`、`max_sessions` 默认 5（1–50）、`idle_timeout_min` 默认 30（1–1440））。只监听隧道 IP；连接后协商 ECHO/SGA/BINARY/NAWS，用 PresharedKey 登录（不回显、支持退格、60 秒超时、错 3 次断开）。配置没有 PresharedKey 时提示并断开。登录后在 ConPTY 里启动 PowerShell 或 cmd（工作目录为 exe 目录，放入 Job Object，UTF-8 输出），支持 NAWS 窗口大小（含登录前收到的），CR LF/CR NUL 转为 CR，输出 0xFF 转义。会话数上限、客户端空闲超时（shell 输出不算）、进程退出或连接断开时互相清理（断开则 Kill 进程）。Shell 设置变化时旧会话收到"Shell 配置已修改，连接已断开"，新设置立即生效，端口相同则复用监听器，不重连隧道。日志记录登录成功、失败、锁定和会话起止，不记录输入输出和密钥。`service.Status` 新增 `Shell{Listen, Sessions, LastError}`；`service.Service` 新增可注入的 `Limiter` 和 `Spawner`。
- 认证抽取（新增 `internal/auth`）：`PSKSet`、`VerifyPSK` 和按 IP 的登录失败限速 `Limiter`（`Locked`、`Fail`、`Success`，时间由调用者传入）从 `internal/ui/remote.go` 抽出。远程管理和 Telnet Shell 共用同一个 `Limiter` 实例（`ui.App.Limiter`，main 注入 `service.Service.Limiter`），所以任一入口触发的锁定对另一个也生效。
- `internal/console` 的 Telnet 输入过滤器导出为 `InputFilter`，新增 `OnNAWS`（解析 `IAC SB NAWS … IAC SE`）和 `CRLFToCR` 两个可选项，Console 映射的行为不变。
- 配置校验：`http_files.port` 和 `shell.port` 1–65535；`shell.program` 只能是 `powershell`/`cmd`，`max_sessions` 1–50，`idle_timeout_min` 1–1440（始终检查）。启用时端口不能与 SOCKS、HTTP 代理、Console、远程管理、FTP 控制端口和被动范围、HTTP 文件服务（监听含 `tunnel`）、Shell 的端口冲突；HTTP 文件服务启用且 `ftp.root` 非空时必须是已存在的目录。FTP 的校验相应检查与 `http_files`、`shell` 端口的冲突。旧配置缺这两段或缺字段时填默认值。
- 页面：原"FTP 服务"区块改名"文件服务（FTP / HTTP）"，增加 HTTP 开关和端口及 HTTP 示例；新增"Telnet Shell"区块（开关、端口、程序、最大会话数、空闲超时、风险警告、没有 PresharedKey 的提示）；状态区增加 HTTP 文件监听和错误、Shell 监听、会话数和错误。`api/save` 新增可选的 `http_files`、`shell`（缺省沿用原设置）；`api/state`/`api/status` 新增 `http_files{listen, last_error}` 和 `shell{listen, sessions, last_error}`。本机和远程页面共用。

### 已知限制

- HTTP 文件服务只有明文匿名 HTTP，没有 HTTPS、认证和 WebDAV；上传没有大小限制，不能创建目录。
- Telnet Shell 仅 Windows。能通过登录的人可以以运行 Wiregress 的 Windows 用户身份执行任意命令；拿到 conf 文件的人知道 PresharedKey。会话是隧道内的明文 Telnet，需要支持 NAWS 和 UTF-8 的客户端（不支持 NAWS 时为 120x30）。
- ConPTY、Job Object 和 PowerShell/cmd 的启动代码只经过交叉编译和 `go vet`，没有在真实 Windows 上运行过；会话逻辑用假进程测试。
- 登录失败计数只在内存里，程序重启后清空。
- 与 FTP 一样，刚关闭的隧道端口上还有旧连接时，短时间内重新启用它可能失败，稍后再保存即可。

## [0.4.0] - 2026-12-14

### 新增

- 本机网卡信息：配置页（本机和远程）新增"本机网卡"卡片，默认折叠，展开时请求 `api/interfaces`，带"刷新"按钮和"显示环回和虚拟接口"复选框（默认隐藏环回和虚拟接口）。每块网卡显示状态、名称和描述、地址、网关、DNS、DHCP、MAC、速率和 MTU。Windows 用 `GetAdaptersAddresses`，非 Windows 只有基础字段。新增 `internal/netinfo`；`GET api/interfaces` 在出错时仍返回 200 并带 `error`，远程模式需要登录。
- 匿名 FTP 服务器（新增 `internal/ftpd`，自己实现，不引第三方库）：默认关闭，配置页"FTP 服务"区块和 `config.json` 的 `ftp` 段（`enabled`、`port` 默认 21、`listen` 默认 `["tunnel"]`、`root` 空为 exe 目录、`read_only`、`passive_ports`）。监听地址可以是隧道 IP（`tunnel`）、本机 IPv4/IPv6 地址、`0.0.0.0`、`::`，页面按网卡分组列出可选地址。支持 PASV/EPSV/PORT/EPRT、LIST/NLST/MLSD/MLST、RETR/STOR/APPE、上传和下载续传（REST）、SIZE/MDTM、DELE/MKD/RMD/RNFR/RNTO、ABOR，文件名 UTF-8。所有文件操作经 `os.OpenRoot` 限制在根目录内，`../`、绝对路径和符号链接都无法逃逸；exe 目录里的 `*.conf`（含指向它们的符号链接和硬链接）被隐藏，所有操作返回 550；只读模式；`PORT`/`EPRT` 目标必须是控制连接的对端地址且端口不小于 1024；最多 20 个连接，空闲 5 分钟断开，数据连接等待 30 秒。日志记录登录、下载、上传（含字节数）、删除、改名、建删目录。
- FTP 生命周期和热更新：随服务启动和停止，监听失败整体回滚。保存时只改根目录、只读或被动端口时就地更新，新会话生效；改端口或监听地址时只打开新增的监听，成功后才关闭多余的；失败保持旧设置。FTP 设置变化不重连隧道。`service.Service` 新增 `ExeDir`，`service.Status` 新增 `FTP{Listen, Conns, LastError}`；`api/status` 新增 `ftp_listen`、`ftp_conns`、`ftp_error`，`api/state` 新增 `exe_dir`；`api/save` 缺省 `ftp` 字段时沿用原设置。
- 配置校验：FTP 端口 1–65535；`listen` 非空、每项合法、不重复；被动端口范围 `a-b`（1024 ≤ a ≤ b ≤ 65535，b-a ≤ 1000）且不含 FTP 控制端口；FTP 启用且监听隧道时，端口和被动范围不能与 SOCKS、HTTP、Console TCP 端口、远程管理端口冲突；启用时 `root` 非空必须是已存在的目录。旧配置缺 `ftp` 段或缺字段时填默认值。

### 已知限制

- FTP 只有明文匿名，没有 FTPS/SFTP，也没有用户和权限；默认可读可写，不受出站 ACL 约束。
- `PASV` 只支持 IPv4 控制连接，IPv6 请用 `EPSV`。
- 上传直接写目标文件，没有临时文件，传输中断会留下不完整的文件。
- `.conf` 隐藏只针对 exe 所在目录。
- 重新启用 FTP，或换回刚关闭的隧道端口时，netstack 可能因该端口上还有旧连接而拒绝监听，稍后再保存即可。
- 非 Windows 上网卡信息没有网关、DNS 和 DHCP；"虚拟接口"是按接口类型和名称关键字推测的。
- Windows 专有部分（`GetAdaptersAddresses`、Windows 防火墙行为、Windows 路径下的 `os.Root` 行为）只经过交叉编译和 `go vet`，尚未在真实 Windows 上运行。

## [0.3.0] - 2026-12-14

### 新增

- 免配置分发：把 `wiregress.conf`（或 exe 同目录下其他有效的 `*.conf`）和 `wiregress.exe` 放在同一目录，双击即上线。查找顺序：先找 `wiregress.conf`（不区分大小写），没有时把所有 `*.conf` 按文件名排序，用第一个能通过解析的文件。文件内容的 SHA-256 记入 `config.json` 的 `sidecar_hash`：哈希变化才重新导入，哈希不变则不覆盖本机在配置页里做的修改。有有效文件时每次启动都自动连接（忽略"启动后自动连接"开关），GUI 首次运行也不再自动打开浏览器。程序不会删除或修改这个文件。
- 所有候选文件都无效时：写日志，托盘菜单和提示里显示错误，配置页状态区显示 `sidecar_error`，其余按原逻辑启动。`api/status` 新增 `sidecar_file`（只含文件名）和 `sidecar_error`。
- 远程管理：在隧道 IP 的 9090 端口（`remote_admin_port`）上提供与本机配置页相同的页面，默认开启（`remote_admin`，旧配置文件缺该字段时按开启处理）。只监听隧道 IP，不受出站 ACL 约束。`api/status` 新增 `admin_listen`，托盘菜单显示远程管理地址。
- 远程管理认证：用 WireGuard 配置中任意一个 `[Peer]` 的 `PresharedKey` 登录（常数时间比较）。会话为 32 字节随机 cookie（`HttpOnly; SameSite=Strict`），空闲 12 小时失效，PresharedKey 集合变化后全部失效。同一远端 IP 一分钟内失败 5 次后锁定 5 分钟（锁定期间返回 429）。校验 `Host`（必须等于请求到达的本地地址）和 `Origin`，POST 只接受 JSON。登录、失败、锁定、登出和每个修改类请求都记入日志，不记录 PresharedKey 和请求体。远程页面回显的密钥和代理密码显示为 `<unchanged>`。配置里没有任何 PresharedKey 时无法登录，页面给出提示。
- 页面：远程模式下有登录界面、常驻警告横幅、"退出登录"按钮；断开或修改 WireGuard 配置前需确认；保存触发重连时显示"正在重连…"并每 2 秒轮询状态，最多 60 秒。本机页面新增"远程管理"区块（开关、端口、访问地址、是否有 PresharedKey），状态区显示同目录配置文件和错误。`api/state` 新增 `remote` 字段。
- `service.Service` 新增可注入的 `AdminHandler`；`Status` 新增 `AdminListen`。
- 保存配置时按需热更新：运行中保存只有 WireGuard 配置变化才重连，其余用 `Service.Apply` 就地更新。ACL 和代理认证原地替换（只影响新连接）；SOCKS/HTTP 端口变化只重建对应监听器，已建立的连接继续；Console 映射只处理变化的（未变的保留会话，被删除、停用或修改的断开会话并提示"映射配置已修改，连接已断开"）；远程管理端口或开关变化只重建其监听器。先打开所有新监听器，全部成功才关闭旧的；失败时旧设置保持不变并返回错误（配置已写盘，界面提示"已保存，但应用失败: …"）。`api/save` 响应新增 `reconnected`；页面据此不再进入重连轮询，远程页面修改端口或关闭远程管理前确认，端口修改成功后显示新地址链接，只有 WireGuard 配置有改动才弹出重连确认。

### 已知限制

- 远程管理是隧道内的明文 HTTP，没有 TLS；拿到 `wiregress.conf` 的人知道 PresharedKey，也能登录远程管理。
- 只要存在名为 `wiregress.conf` 的文件，就只使用它；它无效时报错，不会退回到其他 `*.conf`。
- 热更新不能在同一次保存里把某个端口改成本次正在释放的旧端口（例如对调 SOCKS 与 HTTP 端口），会被拒绝，需要分两次保存。原因是 netstack 不允许在仍有已建立连接的端口上重新监听。同理，刚被关闭的端口上若还有未结束的连接，短时间内重新启用它可能失败，稍后再保存即可。
- 修改代理认证后，客户端已建立的 HTTP 代理 keep-alive 连接上的后续请求会按新凭据判定（每个请求都带 `Proxy-Authorization`）；已建立的 CONNECT 隧道和 SOCKS5 连接不受影响。
- 远程管理端口或开关变化后，旧端口上正在处理的请求（包括这次保存）会先完成，之后旧服务器被 Shutdown 并断开空闲连接，最多等待 10 秒。
- 托盘（`systray`）不支持气泡通知，同目录配置文件无效时只在菜单行和托盘提示里显示。
- 登录限速和会话只保存在内存里，重启程序后清空。
- Windows 专有部分（托盘菜单新增行等）只经过交叉编译和 `go vet`，尚未在真实 Windows 上运行。

## [0.2.0] - 2026-12-14

### 新增

- Console over Telnet：把 Windows 的 COM 口映射成隧道 IP 上的 TCP 端口，协议为基础 Telnet 协商，远端用 telnet、SecureCRT 或 PuTTY 即可登录现场设备的 console。配置页的 "Console 映射" 区块可列出本机 COM 口（含 USB 设备的友好名称和 VID/PID，也可手填），设置波特率（默认 9600，上限 4000000）、数据位、校验和停止位。
- 支持多个映射；同一个口多人共享会话：串口输出广播给所有连接，所有连接的输入都写入串口。新连接会先收到最近 4 KiB 输出的回放和一行在线人数提示。第一个连接到来时打开 COM 口，最后一个断开后关闭。
- 收到 Telnet `IAC BRK` 时向串口发送 250 ms 的 break（telnet 中 `Ctrl+]` 后输入 `send brk`）。
- 串口读出错（如 USB 拔出）时通知并断开所有连接，之后的新连接会重新尝试打开。发送太慢的连接会被断开，不影响其他人。
- 配置页和 `/api/status` 显示每个映射的监听地址、COM 口是否打开、在线人数、收发字节和最近错误。新增 `GET api/serial-ports`。
- 依赖新增 `go.bug.st/serial`。

### 已知限制

- 没有认证：VPN 内任何主机都可以连接 console 端口，也不受出站 ACL 约束。多人同时连接时输入会互相干扰。
- 不支持流控（RTS/CTS、XON/XOFF），不支持 RFC2217 远程改参数。
- 实际串口读写只在 Windows 真机上有设计意图，目前只用假串口测试过，尚未在真实串口和 USB 转串口设备上验证。

## [0.1.1] - 2026-12-13

首个正式发布版本，取代已撤回的 0.1.0。

### 变更

- 许可证由 MIT 改为 Apache-2.0，新增 `NOTICE`。
- README 默认英文，中文版移到 `README-CN.md`；架构图改为时序图。

## [0.1.0] - 2026-12-13 [已撤回]

已从 GitHub Releases 删除，由 0.1.1 取代。

首个版本。Windows 部分（托盘、DPAPI、开机自启、单实例、注册表迁移）目前只经过交叉编译和 `go vet`，还没有在真实 Windows 上运行过，所以版本号从 0.x 开始。

### 新增

- 用户态 WireGuard（wireguard-go + gVisor netstack）：不装 wintun 驱动，不需要管理员权限，不改系统路由和网卡。
- 导入标准 wg-quick 配置（粘贴文本或选择文件）：`[Interface]` 的 `PrivateKey`、`Address`、`DNS`、`MTU`，`[Peer]` 的 `PublicKey`、`PresharedKey`、`Endpoint`、`AllowedIPs`、`PersistentKeepalive`。`Endpoint` 是域名时连接前先解析。
- 在隧道 IP 上监听 SOCKS5（默认 1080，支持 CONNECT 和域名、IPv4、IPv6 地址类型）和 HTTP 代理（默认 8080，支持 CONNECT 和 `http://` 请求转发）。出站走 Windows 本机网络，域名在 Windows 侧解析。
- 代理认证可选：用户名和密码都留空则不认证（默认），都填写则开启认证，只填一个会校验失败。程序不会自动生成密码。认证关闭时配置页显示醒目提示。
- 出站访问控制（ACL）：默认拒绝 loopback、本机地址、link-local 和组播；支持自定义允许、拒绝 CIDR 列表，判定顺序为拒绝 > 允许 > 默认规则。域名解析后对每个结果检查 IP，用通过检查的 IP 直接拨号。
- Windows 托盘程序 `wiregress.exe`：状态和最近握手时间、连接/断开、打开配置、开机自启（写入 `HKCU\...\Run`）、退出。已握手时显示青色箭头图标，其余状态显示灰色箭头图标。
- 本地配置页：只监听 `127.0.0.1` 随机端口，URL 带随机 token，校验 `Host` 和 `Origin`。可编辑 WireGuard 配置、代理端口与账号、ACL，查看运行状态和最近 200 行日志。运行中保存配置会自动重连。
- 配置文件 `%APPDATA%\Wiregress\config.json`：WireGuard 配置和代理密码用 Windows DPAPI 加密。日志 `wiregress.log` 按 1 MiB 轮转并对密钥和密码脱敏。
- 单实例运行（命名互斥量）。
- 无 GUI 的 `wiregress-cli`，用于 macOS/Linux/Windows 控制台下测试。
- 项目由 wgproxy 改名为 Wiregress，启动时把旧的 `%APPDATA%\wgproxy` 配置复制到新目录（不删除旧目录），并迁移开机自启项。
- 应用图标和 exe 版本信息、asInvoker manifest；配置页 favicon。
- 版本号：`VERSION` 文件和 `internal/version` 包。托盘提示和菜单第一行、配置页标题旁、`/api/status` 的 `version` 字段、启动日志都会显示版本；CLI 增加 `-version` 参数。
- `make` 构建时把版本号和 commit 注入两个 exe，并用同一版本号填写 exe 的 FileVersion 和 ProductVersion。`make release` 在 `dist/` 下生成发布 zip 和 `SHA256SUMS`。

### 已知限制

- 只支持 TCP `CONNECT`，没有 UDP ASSOCIATE，也没有 SOCKS5 BIND。DNS-over-UDP、QUIC/HTTP3 无法经 SOCKS5 转发。
- `Endpoint` 域名只在连接时解析一次，服务器 IP 变化后需要断开重连。
- 只支持一个 WireGuard 配置、一个 `[Interface]`。
- 托盘只在 Windows 上可用；macOS/Linux 请使用 `wiregress-cli`。
- 普通 HTTP 转发只处理 `http://` 绝对 URI，不转发 WebSocket 等 `Upgrade` 请求。
- 转发连接没有空闲超时。
- 没有登录失败限速。
- 默认不认证，对 VPN 内所有主机开放，建议配合 ACL、中转服务器防火墙或开启认证。
- 非 Windows 平台的配置文件用 `plain:` 前缀保存，只是 base64，不是加密。
- Windows 专有功能尚未在真实 Windows 和中转服务器上做端到端测试。
