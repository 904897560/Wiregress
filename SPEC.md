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
6. 出站访问控制：默认放行所有合法目标地址（含本机地址与 loopback），仅保留拒绝 CIDR 列表（`acl_deny`）。域名解析后再逐个检查 IP，并用通过检查的 IP 直连，防止通过域名解析或 IPv4-mapped IPv6 绕过拒绝列表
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
    - 页面："文件服务（FTP / HTTP）"区块（FTP 开关和端口、HTTP 开关和端口、监听地址复选框、根目录（占位文字为 `api/state` 的 `exe_dir`）、只读、被动端口范围（仅 FTP））和状态区的 FTP 监听、连接数、错误；`api/save` 的 `ftp` 字段缺省时沿用原设置。
18. HTTP 文件服务（`internal/httpfiles`）：配置 `http_files` 段（`enabled` 默认 false、`port` 默认 8000，旧配置缺段或缺字段填默认值）；根目录、监听地址和只读沿用 `ftp` 段的 `root`、`listen`、`read_only`（`EffectiveRoot` 同 FTP）。校验：`port` 1–65535 始终检查；enabled 且 `ftp.listen` 含 `tunnel` 时，端口不与 SOCKS、HTTP 代理、任何 console TCP 端口、`remote_admin_port`、Shell 端口（Shell 启用时）、FTP 控制端口和 FTP 被动范围（FTP 启用时）冲突；enabled 时 `ftp.root` 非空必须是已存在的目录；FTP 的校验相应检查与 http_files 端口（启用时）的冲突。
    - 服务：`http.Server` 加自己的 Handler，所有文件访问经 `os.OpenRoot`；URL 路径先 `url.PathUnescape`，含 `..` 段、NUL（Windows 上还有 `\`、`:`）的返回 400，其余 `path.Clean` 后以根为界。`GET`/`HEAD` 文件用 `http.ServeContent`（Range、If-Modified-Since）；`GET` 目录返回简单 HTML 列表（名称、大小、修改时间，全部 HTML 转义；目录链接以 `/` 结尾；只读时不显示底部的 multipart 上传表单；无 JS），目录 URL 不以 `/` 结尾时 301。`PUT /路径` 上传，`POST` 到目录接受 multipart 表单字段 `file`（可多个），完成后 303 跳回目录；文件名取 base，拒绝空名、`.`、`..`、含 `\` 的名字（400）。上传先写同目录临时文件（`.wiregress-upload-*`，列表隐藏），写完 `Root.Rename` 覆盖，出错（含请求体中断）删除临时文件；父目录不存在或不是目录 409，目标是目录 409；`PUT` 新建 201、覆盖 204。只读时 PUT/POST 403，其他方法 405。exe 目录（`Service.ExeDir`）下 `*.conf`（不区分大小写，包括指向它们的符号链接和硬链接）不出现在列表，任何访问 404，上传到该名 403。不认证，不受 ACL 约束。日志记录远端地址、方法、路径、状态码、字节数。
    - 生命周期和热更新同 FTP：监听按 `ftp.listen`（`tunnel` 为每个隧道 IP 上的 `ListenTCP`，其他地址为系统 `net.Listen`），按"类型+地址+端口"为键增量更新；根目录或只读变化就地 `Server.Update`；先开新监听，成功后才关旧的；`reconnected=false`。`Status.HTTPFiles{Listen, LastError}`。
19. 认证抽取（`internal/auth`）：`PSKSet(wgconfig) [][]byte`、`VerifyPSK(input, psks) bool`（去空白、base64 解码为 32 字节、对每个 PSK 常数时间比较）、`Limiter`（按 IP，`Locked(ip, now)`、`Fail(ip, now) (lockedNow)`、`Success(ip)`，1 分钟内失败 5 次锁定 5 分钟，时间由调用者传入）。远程管理（`internal/ui`）和 Telnet Shell 共用同一个 Limiter：`ui.App.Limiter` 在 `NewApp` 里创建，main 把它赋给 `service.Service.Limiter`。
20. Telnet Shell（`internal/shell`）：配置 `shell` 段（`enabled` 默认 false、`port` 默认 2323、`program` 默认 `powershell`（只能是 `powershell` 或 `cmd`）、`max_sessions` 默认 5（1–50）、`idle_timeout_min` 默认 30（1–1440），旧配置缺段或缺字段填默认值）。范围类字段始终检查；enabled 时端口只监听隧道 IP，不能与 SOCKS、HTTP 代理、console、`remote_admin_port`、FTP 控制端口和被动范围（FTP 启用且监听含 `tunnel` 时）、`http_files` 端口（启用且监听含 `tunnel` 时）冲突。
    - 接口：`Spawner{Spawn(program, dir, cols, rows) (Process, error)}`，`Process{io.ReadWriteCloser; Resize(cols, rows) error; Wait() error; Kill() error}`。Windows 实现（`spawn_windows.go`）用 ConPTY：两对管道、`CreatePseudoConsole`、`PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE`、`CREATE_SUSPENDED`，先放进设置了 `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` 的 Job Object 再 `ResumeThread`；命令行用 `%SystemRoot%\System32` 下的绝对路径（PowerShell 为 `...\WindowsPowerShell\v1.0\powershell.exe -NoLogo -NoExit -Command "[Console]::OutputEncoding=[Text.Encoding]::UTF8"`，cmd 为 `cmd.exe /K chcp 65001>nul`），工作目录为 exe 目录；Close 时关闭 ConPTY、管道和 Job。非 Windows 的 Spawn 返回"仅支持 Windows"。
    - 会话：连接数（含未登录的）达到 `max_sessions` 时发 `\r\nWiregress: 会话数已达上限\r\n` 后断开；发送 `IAC WILL ECHO`、`WILL SGA`、`DO SGA`、`WILL BINARY`、`DO BINARY`、`DO NAWS`；认证 60 秒超时，Limiter 锁定时提示后断开，配置没有 PSK 时发"当前配置没有 PresharedKey，无法登录"后断开，否则提示 `PresharedKey: `（不回显、支持退格、读到 CR/LF 为止），失败最多重试 3 次（`Fail` 返回锁定则立即断开），成功调用 `Success`。输入经 `console.InputFilter`（复用 console 的 IAC 状态机，扩展了 `IAC SB NAWS w1 w0 h1 h0 IAC SE` 解析和 `CRLFToCR`），CR LF、CR NUL 都变成 CR，认证前收到的 NAWS 用于 Spawn 的初始尺寸（默认 120x30），之后的 NAWS 触发 `Resize`；输出 0xFF 转义。客户端超过 `idle_timeout_min` 没有输入断开（Shell 输出不算）；进程退出则断开；连接断开则 `Kill`。PSK 来自 `Service` 当前已应用设置的 WGConfig（每次认证时读取）。日志记录登录成功、失败、锁定、会话开始和结束（远端地址、时长），不记录输入输出和 PSK。
    - 生命周期和热更新（`internal/service`）：`Start` 在 enabled 时在每个隧道 IP 上监听，任何一个失败整体回滚；Shell 设置有任何变化时，旧 Server 关闭（会话收到 `\r\nWiregress: Shell 配置已修改，连接已断开\r\n`），按新配置启动，端口相同则复用监听器；先开新监听、成功后才关旧的；`reconnected=false`。`Service.Limiter`、`Service.Spawner`（nil 为真实实现）可注入。`Status.Shell{Listen, Sessions, LastError}`。
21. 页面和接口：配置页"FTP 服务"区块改名"文件服务（FTP / HTTP）"，新增"Telnet Shell"区块（开关、端口、程序、最大会话数、空闲超时、能通过认证的人可以以当前 Windows 用户身份执行任意命令的警告、没有 PSK 时的提示）；`api/save` 增加可选的 `http_files`、`shell` 字段（缺省沿用原设置，`shell.program` 去空白并转小写）；`api/state` 的 `settings` 带这两段，`api/status`（以及 `api/state` 的 `status`）新增 `http_files{listen, last_error}` 和 `shell{listen, sessions, last_error}`；本机和远程页面共用。遵守 CSP。
22. 不做：UDP ASSOCIATE、IPv6 隧道地址可选支持、RFC2217、串口流控、远程管理的 TLS、FTPS/SFTP、FTP 用户与权限、HTTPS 和 WebDAV、Telnet Shell 的加密和多因素认证

## 代码结构建议
- `internal/wgconf` 解析 wg-quick 配置（带单元测试）
- `internal/tunnel` 管理 wireguard-go 加 netstack 的生命周期和状态
- `internal/proxy/socks5`、`internal/proxy/httpproxy`、`internal/acl`（带单元测试）
- `internal/console`（串口到 Telnet 的映射，带单元测试；用假串口测试）
- `internal/ftpd`（匿名 FTP 服务器，带协议测试）、`internal/netinfo`（本机网卡信息）
- `internal/httpfiles`（匿名 HTTP 文件服务）、`internal/shell`（Telnet Shell，ConPTY 仅 Windows，会话逻辑用假 Spawner 测试）、`internal/auth`（PSK 校验和登录限速）
- `internal/ui`（托盘与配置页，平台相关代码用 build tag 分开）
- `cmd/wiregress/main.go`
- 另加 `cmd/wiregress-cli`：无 GUI 版本，用于 macOS/Linux 下测试（读取配置文件并启动）

## 验收
- `go vet ./...`、`go test ./...` 通过
- 交叉编译出 `dist/wiregress.exe`（windows/amd64），并且 `cmd/wiregress-cli` 能在 darwin 上编译
- 集成测试：在同一进程里起两个 wireguard-go netstack 设备互为 peer（走 127.0.0.1 UDP），从对端 netstack 通过 SOCKS5 和 HTTP CONNECT 访问一个本地 httptest 服务器，验证默认放行下认证成功和失败两种情况、不认证模式能连通，以及把目标加入拒绝列表后被 SOCKS5/HTTP 拦截的情况
- 集成测试 `TestEndToEnd` 含 console 子测试：通过 netstack 隧道连接 console 端口（底层是假串口），验证协商字节、双向数据、两个客户端共享会话；`./internal/console` 和 `./internal/service` 用 `-race` 跑一遍
- 同目录配置和远程管理的测试：sidecar（优先级、跳过无效文件、哈希不变不覆盖、内容变化重导入、全部无效 Settings 不变、BOM/CRLF）；config 的 `remote_admin` 默认值、旧配置兼容和端口冲突；认证（任一 peer 的 PSK 登录、错误 PSK、第 6 次 429、锁定期内正确密码也 429、无 PSK 时 403、未登录 401、会话过期、PSK 变化后会话失效、Origin/Host 校验、本机模式仍需 token、state 不回显密钥）；`TestEndToEnd` 新增远程管理子测试，`internal/ui` 的 `TestRemoteAdminOverTunnel` 经隧道走完 未登录 401、登录、改 ACL、读回；`./internal/service` 和 `./internal/ui` 用 `-race` 跑一遍
- HTTP 文件服务和 Telnet Shell 的测试：`internal/httpfiles`（GET/Range/HEAD、目录列表和 301、中文文件名、PUT 201/204、multipart 多文件、中断不留临时文件、409、只读 403、`../` 和 `%2e%2e/` 和符号链接逃逸、`.conf` 隐藏）、`internal/auth`、`internal/shell`（协商字节、PSK 登录成功和失败、3 次错误断开、与远程管理共用 Limiter、无 PSK、认证超时、NAWS 和 Resize、CR 转换、IAC 过滤、输出 0xFF 转义、最大会话数、空闲超时、进程退出、断开时 Kill、日志不含输入）、`internal/config`（默认值、旧配置兼容、各类端口冲突）、`internal/service`（经隧道和本机的 HTTP 上传下载、经隧道连 Shell、只改这两项不重连、关闭后拒绝连接、配置变化时旧会话收到提示）、`internal/ui`（`api/status` 字段、保存读回）；`httpfiles`、`shell`、`auth`、`service`、`ui` 用 `-race` 跑一遍
- `GOOS=windows CGO_ENABLED=0 go vet ./...`、`gofmt -l` 无输出、`make release` 通过
- README.md（英文）和 README-CN.md（中文）：构建方法、使用步骤、中转服务器侧配置示例（peer AllowedIPs、DOCKER-USER 放行、MASQUERADE 可选）、client 使用 socks5h:// 的示例、安全提示
