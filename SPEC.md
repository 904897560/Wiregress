# Wiregress — Windows 托盘程序：用户态 WireGuard + SOCKS5/HTTP 代理

## 目标
Windows 程序用 WireGuard 连到中转服务器，在**隧道 IP**上监听 SOCKS5 和 HTTP 代理。
VPN 内其他 client 通过代理，以 Windows 本机网络作为出口访问目标。
全部在用户态完成：不装 wintun 驱动，不需要管理员权限，不改系统路由。

## 技术栈（固定）
- Go，toolchain 在 `../go/bin/go`（执行前 `export PATH=$PWD/../go/bin:$PATH`，GOPATH/GOCACHE 放在 `../gocache` 下）
- `golang.zx2c4.com/wireguard`（device、conn、tun/netstack）
- 托盘：`fyne.io/systray`（或 getlantern/systray）
- 配置窗口：本地 HTTP 页面，只监听 127.0.0.1 随机端口，带随机 token；托盘菜单"打开配置"会调用系统浏览器打开它。不要用 CGO，保证 `GOOS=windows GOARCH=amd64 CGO_ENABLED=0` 能交叉编译
- 构建时用 `-ldflags "-H windowsgui"` 隐藏控制台

## 功能
1. 导入标准 wg-quick 配置（粘贴文本或选择文件）：[Interface] 的 PrivateKey、Address、DNS、MTU；[Peer] 的 PublicKey、PresharedKey、Endpoint、AllowedIPs、PersistentKeepalive。base64 密钥要转成 hex 给 IpcSet。Endpoint 是域名时先解析
2. netstack.CreateNetTUN 使用 Interface Address，MTU 默认 1420
3. SOCKS5（RFC1928，只做 CONNECT，支持 ATYP 域名、IPv4、IPv6）加用户名密码认证（RFC1929）。默认端口 1080
4. HTTP 代理：支持 CONNECT 和普通 http:// 请求转发，Basic 认证（Proxy-Authorization），默认端口 8080
5. 两个代理都通过 tnet.ListenTCP 监听在隧道 IP 上。出站使用 `net.Dialer` 走 Windows 系统网络，域名在 Windows 侧解析
6. 出站访问控制：默认拒绝 loopback、本机地址、link-local；支持配置允许/拒绝 CIDR 列表。域名解析后再检查 IP，防止绕过
7. 认证可选，默认关闭：用户名和密码都为空时不认证（SOCKS5 接受 NO AUTH，HTTP 代理不检查 Proxy-Authorization）；两者都填写时开启认证；只填一个时配置校验失败（"用户名和密码需同时填写或同时留空"）。任何地方都不自动生成密码。认证关闭时配置页显示醒目提示"当前未启用认证，VPN 内任何主机都可以使用此代理"；README 的安全提示写明默认不认证、对 VPN 内所有主机开放，建议配合访问控制规则或开启认证。已有配置文件里保存的账号密码照常使用
8. 托盘菜单：状态（已连接/未连接、最近握手时间）、连接/断开、打开配置、开机自启（写 HKCU\...\Run，不需要管理员）、退出
9. 配置页：wg 配置、代理端口与账号、ACL、运行状态（握手时间、收发字节、当前连接数）、最近日志
10. 配置保存在 `%APPDATA%\Wiregress\config.json`，私钥用 Windows DPAPI 加密（`golang.org/x/sys/windows` 的 CryptProtectData）；非 Windows 平台允许明文以便测试
11. 日志写 `%APPDATA%\Wiregress\wiregress.log`，做大小轮转；日志里不能出现密钥和密码
12. 单实例运行（命名互斥量）
13. Console over Telnet：把 COM 口映射成隧道 IP 上的 TCP 端口，用基础 Telnet 协商（服务端发 `IAC WILL ECHO/SGA/BINARY` 和 `IAC DO SGA/BINARY`，不回应客户端的协商）。依赖 `go.bug.st/serial`，Windows 用 `enumerator.GetDetailedPortsList` 列端口，非 Windows 用 `serial.GetPortsList`（用 build tag 隔离，所有平台保持 `CGO_ENABLED=0` 可构建）。
    - 配置：`consoles` 列表，每项 `enabled`、`port`、`tcp_port`、`baud`（默认 9600，上限 4000000）、`data_bits`（5–8，默认 8）、`parity`（none/odd/even/mark/space）、`stop_bits`（"1"/"1.5"/"2"）。校验覆盖已启用和未启用的映射：TCP 端口不能与代理端口或其他映射重复，同一 COM 口（不区分大小写）不能出现两次，错误信息指出第几条映射。
    - 会话：每个映射一个 Hub，第一个连接时打开 COM 口，最后一个断开后关闭；串口输出广播给所有连接，所有连接的输入写入串口；新连接先收协商字节，再收最近 4 KiB 回放和一行在线人数提示；每个连接有 256 块的有界发送队列，满了就断开该连接；打开失败或串口读出错时通知并断开连接，之后的新连接重新尝试打开。`IAC BRK` 触发 250 ms 的 break；输入方向过滤 IAC 命令和子协商，`CR NUL` 还原为 CR，`IAC IAC` 还原为 0xFF，输出方向 0xFF 转义。
    - console 不受出站 ACL 约束，不做认证；多人同时连接时输入会互相干扰。不支持流控（RTS/CTS、XON/XOFF），不实现 RFC2217。
    - 配置页：`GET api/serial-ports` 列出 COM 口；"Console 映射" 区块编辑映射；状态区显示监听地址、COM 口是否打开、在线人数、收发字节和最近错误；`api/status` 含 `consoles`。
14. 同目录配置（sidecar）：`config.ImportSidecar(exeDir, settings)`。先找 exeDir 下的 `wiregress.conf`（不区分大小写）；没有时把所有 `*.conf`（不区分大小写，不递归）按文件名排序，用第一个能通过 `wgconf.Parse` 的文件；存在 `wiregress.conf` 时只用它，它无效即报错。去掉 UTF-8 BOM，CRLF 正常处理。文件内容 SHA-256 与 `config.json` 的 `sidecar_hash` 不同才写入 WGConfig 并更新哈希（由调用方保存）；相同则不覆盖。全部无效时返回错误，Settings 不变。不删除、不修改文件。`cmd/wiregress`、`cmd/wiregress-cli`（未指定 `-config` 时）用 `os.Executable()` 解析符号链接后的目录调用它。有有效文件时每次启动自动连接，忽略 AutoConnect，GUI 首次运行不打开浏览器。全部无效时日志、托盘提示/菜单行、`api/status` 的 `sidecar_error` 都体现，然后按原逻辑启动。`api/status` 另有 `sidecar_file`（仅文件名）。
15. 远程管理：配置 `remote_admin`（默认 true，旧配置缺字段按 true）和 `remote_admin_port`（默认 9090），端口 1–65535，不能与 SOCKS、HTTP 或任何 console 的 TCP 端口（含未启用的）冲突。`service.Service.AdminHandler`（`http.Handler`）非 nil 且 `remote_admin` 为 true 时，`Start` 通过 `tnet.ListenTCP` 只在隧道 IP 上监听，用带超时的 `http.Server` 提供；失败时整体回滚，`Stop` 关闭；不受出站 ACL 约束。`Status.AdminListen` 列出地址，如 `http://10.8.0.4:9090/`。
    - `ui.NewRemoteWeb(app).Handler()` 提供远程模式：路径不带 token（`/`、`/api/...`、`/favicon.png`）；Host 必须等于请求实际到达的本地地址（`http.LocalAddrContextKey`），否则 403；POST 必须是 `application/json`（否则 415）且带与 Host 相同的 `Origin`（否则 403）；未登录只开放 `GET /`、`POST api/login`、`GET favicon.png`、`GET api/auth`（返回 `{"logged_in":bool,"psk_available":bool}`），其余 401。
    - 凭据是当前 WGConfig 中任意一个 `[Peer]` 的 PresharedKey：输入去空白后 base64 解码为 32 字节，与每个 PSK 做 `subtle.ConstantTimeCompare`，遍历全部不提前退出。没有任何 PSK 时 `api/login` 返回 403，`psk_available` 为 false，首页提示"当前 WireGuard 配置没有 PresharedKey，无法远程登录"，并记一条日志。
    - 会话：登录成功生成 32 字节随机值（hex）作为 cookie `wiregress_session`（`HttpOnly; SameSite=Strict; Path=/`，无 Secure），服务端内存保存，空闲 12 小时过期，每次有效请求刷新；`POST api/logout` 删除会话。时间来源可注入。PSK 集合变化（本机或远程保存后）时清空所有会话。
    - 限速：按远端 IP，一分钟内失败 5 次后锁定 5 分钟，锁定期间 `api/login` 返回 429（密码正确也一样），成功登录清零失败计数。
    - 日志记录登录成功、失败、锁定、登出和每个修改类 POST 的远端地址与接口名，不记录 PSK 和请求体。`api/state` 有 `remote` 字段；远程模式下密钥和代理密码显示为 `<unchanged>`。本机配置页仍是 127.0.0.1 + token，不需要登录。
    - 页面（本机和远程共用 `index.html`）：远程模式有登录界面、常驻警告横幅、退出登录按钮，断开或修改 WireGuard 配置前 `confirm`，保存触发重连时显示"正在重连…"并每 2 秒轮询 `api/status`（最多 60 秒）；本机页面有"远程管理"区块和 sidecar 状态显示。
    - 保存时按需热更新（`Service.Apply`，`App.Save` 返回 `(reconnected, err)`，`api/save` 响应带 `reconnected`）：运行中保存时 WGConfig（去 BOM、统一换行、去首尾空白后比较）变化才 Stop+Start 重连；否则按组件更新。ACL（`acl.Dialer.SetACL`，atomic）和代理认证（`SetCredentials`，读写锁）原地替换，只影响新连接；SOCKS/HTTP 端口变化只重建对应监听器，已建立的连接继续；Console 映射以全部字段为键，完全相同的保留 Hub 和会话，TCP 端口相同而其他字段变化的保留监听器、换新 Hub 并断开旧会话，被删除、停用或改了 TCP 端口的关闭监听器和 Hub，被断开的会话收到 `\r\nWiregress: 映射配置已修改，连接已断开\r\n`；远程管理端口或开关变化时在新端口用新的 http.Server 监听，旧服务器在提交后 Shutdown（远程会话由 ui 保存，不受影响）。顺序：先打开所有新监听器，全部成功后才关闭旧监听器并切换（netstack 不允许在仍有连接的端口上重新绑定，所以不能先关后开）；任何新监听器失败时关闭本次新开的，恢复 ACL 和认证，返回错误，已应用设置不变。新端口是本次保存正在释放的旧端口时拒绝（提示分两次保存）。Apply、Start、Stop 互斥，Status 看不到半更新状态。日志记录每项变化（"已热更新: SOCKS 端口 1080→1081、ACL、…"），不含密码。配置先写盘，Apply 失败时错误为"已保存，但应用失败: …"。
    - 页面：`reconnected=false` 时提示"已保存，已应用（未重连）"且不轮询重连；`reconnected=true` 沿用原逻辑。远程页面只在 WireGuard 配置有改动时弹出重连确认；修改远程管理端口或关闭远程管理前 `confirm`，端口修改成功后显示新地址链接。
16. 本机网卡信息：`internal/netinfo`，`Interface{Name, Description, MAC, Status("up"/"down"/"other"), SpeedBps, MTU, DHCP, Addrs(CIDR), Gateways, DNS, Loopback, Virtual}` 和 `List()`。Windows 用 `golang.org/x/sys/windows.GetAdaptersAddresses`（`AF_UNSPEC`，`GAA_FLAG_INCLUDE_GATEWAYS`）；非 Windows 用 `net.Interfaces`，网关、DNS、DHCP 留空（build tag 隔离，`CGO_ENABLED=0` 可构建）。排序：Up 在前，然后按名称。`GET api/interfaces` 返回 `{"interfaces":[...]}`，出错时 200 加 `error`；远程模式需要登录（未登录 401）；`App.NetLister` 可注入假实现。配置页"本机网卡"卡片默认折叠，展开时才请求，带"刷新"按钮和"显示环回和虚拟接口"复选框（默认隐藏 Loopback 和 Virtual）。
17. FTP 服务器：配置 `ftp` 段（`enabled` 默认 false、`port` 默认 21、`listen` 默认 `["tunnel"]`、`root` 空为 exe 目录、`read_only`、`passive_ports` 如 `50000-50100`，旧配置缺字段填默认值）。校验：`port` 1–65535，`listen` 非空、每项为 `tunnel` 或 IP 字面量且不重复，被动范围 `a-b`（1024 ≤ a ≤ b ≤ 65535，b-a ≤ 1000）且不含控制端口，这些格式类字段始终检查；enabled 时再检查（listen 含 `tunnel`）端口不与 SOCKS、HTTP、任何 console TCP 端口、`remote_admin_port` 冲突、被动范围不与它们重叠，以及 `root` 非空时必须是已存在的目录。`internal/ftpd` 自己实现，不引第三方库：`Server{Root, ReadOnly, HiddenDir, PassiveMin, PassiveMax, MaxConns(20), IdleTimeout(5min), Log}`，`Serve(l, nw Network)`，`Network{Listen, Dial}`（隧道用 netstack，本机地址用系统网络；PASV/EPSV 的数据监听在控制连接的本地 IP 上经同一个 Network 打开），`Close()`，`Status()`。
    - 登录：USER 为 `anonymous` 或 `ftp`（不区分大小写）才 331，PASS 任意；其他用户 530；未登录时除 USER/PASS/QUIT/FEAT/SYST/OPTS/NOOP 外返回 530。命令：USER PASS SYST FEAT OPTS PWD/XPWD CWD/XCWD CDUP TYPE MODE STRU PASV EPSV PORT EPRT LIST NLST MLSD MLST RETR STOR APPE REST SIZE MDTM DELE MKD/XMKD RMD/XRMD RNFR RNTO NOOP QUIT ABOR；其他 502。文件名 UTF-8，LIST 为 Unix `ls -l` 风格，MLSD/MLST 按 RFC 3659，TYPE A 不转换换行。REST 支持下载和上传（STOR 从偏移处写入，不截断）。
    - 安全：所有文件操作经 `os.OpenRoot(Root)` 得到的 `*os.Root`，路径先按 `/` 为根做 `path.Clean`，`../`、绝对路径和符号链接都不能逃出根目录。HiddenDir（exe 目录）里以 `.conf` 结尾（不区分大小写）的文件不出现在 LIST/NLST/MLSD，RETR/STOR/APPE/DELE/RNFR/RNTO/SIZE/MDTM/MLST 返回 550；目录用 `os.SameFile` 判断（不受符号链接、大小写影响），指向该目录里 `.conf` 的符号链接和硬链接同样 550。只读模式下 STOR/APPE/DELE/MKD/RMD/RNFR/RNTO 返回 550。PORT/EPRT 的目标 IP 必须等于控制连接的对端 IP，端口不小于 1024；被动数据连接的对端 IP 也必须等于控制连接的对端 IP。超过 MaxConns 回 421 并关闭；控制连接空闲超时（传输中不算）；数据连接等待 30 秒。日志记录登录、下载、上传（含字节数）、删除、改名、建删目录，带远端地址和路径。ABOR 中止当前传输（426 然后 226）。
    - 生命周期（`internal/service`）：`Start` 在 FTP enabled 时按 `listen` 打开监听（`tunnel` 为每个隧道 IP 上的 `ListenTCP`，其他地址为系统 `net.Listen`），任何一个失败整体回滚；`Stop` 关闭 FTP。`Service.ExeDir`（main 设置）既是默认根目录，也是 HiddenDir。`Apply`：FTP 设置变化时不重连隧道；监听集合（按"类型+地址+端口"为键）不变时就地 `Server.Update` 根目录、只读、被动范围（新会话生效）；否则只打开新增的监听器，全部成功后才关闭多余的并更新，失败时关闭新开的、保持旧的；enabled 变为 false 时关闭 Server 和所有监听。`Status.FTP{Listen, Conns, LastError}`。FTP 不受出站 ACL 约束，不认证，只在服务运行时可用。
    - 页面："FTP 服务"区块（开关、端口、监听地址复选框、根目录（占位文字为 `api/state` 的 `exe_dir`）、只读、被动端口范围）和状态区的 FTP 监听、连接数、错误；`api/save` 的 `ftp` 字段缺省时沿用原设置。
18. 不做：UDP ASSOCIATE、IPv6 隧道地址可选支持、RFC2217、串口流控、远程管理的 TLS、FTPS/SFTP、FTP 用户与权限

## 代码结构建议
- `internal/wgconf` 解析 wg-quick 配置（带单元测试）
- `internal/tunnel` 管理 wireguard-go 加 netstack 的生命周期和状态
- `internal/proxy/socks5`、`internal/proxy/httpproxy`、`internal/acl`（带单元测试）
- `internal/console`（串口到 Telnet 的映射，带单元测试；用假串口测试）
- `internal/ftpd`（匿名 FTP 服务器，带协议测试）、`internal/netinfo`（本机网卡信息）
- `internal/ui`（托盘与配置页，平台相关代码用 build tag 分开）
- `cmd/wiregress/main.go`
- 另加 `cmd/wiregress-cli`：无 GUI 版本，用于 macOS/Linux 下测试（读取配置文件并启动）

## 验收
- `go vet ./...`、`go test ./...` 通过
- 交叉编译出 `dist/wiregress.exe`（windows/amd64），并且 `cmd/wiregress-cli` 能在 darwin 上编译
- 集成测试：在同一进程里起两个 wireguard-go netstack 设备互为 peer（走 127.0.0.1 UDP），从对端 netstack 通过 SOCKS5 和 HTTP CONNECT 访问一个本地 httptest 服务器，验证认证成功和失败两种情况、不认证模式能连通，以及 ACL 拒绝 loopback 的情况（测试里通过配置显式放行 httptest 地址）
- 集成测试 `TestEndToEnd` 含 console 子测试：通过 netstack 隧道连接 console 端口（底层是假串口），验证协商字节、双向数据、两个客户端共享会话；`./internal/console` 和 `./internal/service` 用 `-race` 跑一遍
- 同目录配置和远程管理的测试：sidecar（优先级、跳过无效文件、哈希不变不覆盖、内容变化重导入、全部无效 Settings 不变、BOM/CRLF）；config 的 `remote_admin` 默认值、旧配置兼容和端口冲突；认证（任一 peer 的 PSK 登录、错误 PSK、第 6 次 429、锁定期内正确密码也 429、无 PSK 时 403、未登录 401、会话过期、PSK 变化后会话失效、Origin/Host 校验、本机模式仍需 token、state 不回显密钥）；`TestEndToEnd` 新增远程管理子测试，`internal/ui` 的 `TestRemoteAdminOverTunnel` 经隧道走完 未登录 401、登录、改 ACL、读回；`./internal/service` 和 `./internal/ui` 用 `-race` 跑一遍
- `GOOS=windows CGO_ENABLED=0 go vet ./...`、`gofmt -l` 无输出、`make release` 通过
- README.md（英文）和 README-CN.md（中文）：构建方法、使用步骤、中转服务器侧配置示例（peer AllowedIPs、DOCKER-USER 放行、MASQUERADE 可选）、client 使用 socks5h:// 的示例、安全提示
