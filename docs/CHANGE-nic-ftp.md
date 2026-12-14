# 变更：本机网卡信息卡片 + 匿名 FTP 服务器，版本 0.4.0

## 1. 网卡信息（internal/netinfo）
- 类型 `Interface{Name, Description, MAC, Status("up"/"down"/"other"), SpeedBps uint64, MTU int, DHCP bool, Addrs []string (CIDR), Gateways []string, DNS []string, Loopback bool, Virtual bool}`，函数 `List() ([]Interface, error)`。
- Windows：`golang.org/x/sys/windows.GetAdaptersAddresses`（AF_UNSPEC，含 GAA_FLAG_INCLUDE_GATEWAYS），读取 FriendlyName、Description、PhysicalAddress、OperStatus、TransmitLinkSpeed、Mtu、Dhcpv4Enabled 标志、单播地址+前缀、网关、DNS。IfType 为 software loopback 时 Loopback=true；隧道类（IF_TYPE_TUNNEL、PROP_VIRTUAL 等可判断的）标 Virtual。
- 非 Windows：`net.Interfaces` + `Addrs()` 读取基础字段，网关/DNS/DHCP 留空。build tag 隔离，`CGO_ENABLED=0` 可构建。
- 列表排序：Up 在前，然后按名称。
- `GET api/interfaces` 返回 `{"interfaces":[...]}`，出错时 200 + `error` 字段。远程模式需要登录（走现有未登录 401 逻辑）。App 支持注入假的 lister 供测试。

## 2. 网卡卡片（index.html）
- 新增"本机网卡"卡片，默认折叠，点标题展开时请求 `api/interfaces`，卡片内有"刷新"按钮。
- 每块网卡一行：状态圆点（up 绿色，其他灰色）+ 名称（描述作次要文字），地址列表、网关、DNS、DHCP 是/否、MAC、速率（换算成 Mbps/Gbps）、MTU。
- "显示环回和虚拟接口"复选框，默认不勾选时隐藏 Loopback 和 Virtual。
- 本机和远程页面都显示。遵守现有 CSP。

## 3. FTP 配置（internal/config）
- `Settings.FTP FTPSettings`，落盘 `ftp` 段：`enabled`（默认 false）、`port`（默认 21）、`listen []string`（默认 `["tunnel"]`；取值 `tunnel`、IPv4/IPv6 字面量、`0.0.0.0`、`::`）、`root`（空=exe 目录）、`read_only`（默认 false）、`passive_ports`（字符串 "50000-50100"）。旧配置缺字段时填默认值。
- Validate（仅 enabled 时检查运行相关项，格式类字段始终检查）：
  - port 1–65535；listen 非空且每项合法、不重复。
  - listen 含 `tunnel` 时，port 不能与 SOCKS、HTTP、任何 console TCP 端口、remote_admin_port 冲突。
  - 被动端口范围 `a-b`，1024 ≤ a ≤ b ≤ 65535，b-a ≤ 1000；范围不能包含 FTP 控制端口，也不能（在 listen 含 tunnel 时）与上述其他端口重叠。
  - root 非空时必须存在且是目录（enabled 时检查）。
- 提供 `func (f FTPSettings) EffectiveRoot(exeDir string) string`。

## 4. FTP 服务器（internal/ftpd，自己实现，不引第三方库）
- `type Server struct{ Root string; ReadOnly bool; HiddenDir string /* exe 目录，其中 *.conf 隐藏 */; PassiveMin, PassiveMax int; MaxConns int(默认20); IdleTimeout(默认5min); Log proxy.Logger }`。
- `func (s *Server) Serve(l net.Listener, nw Network) error`，`type Network interface{ Listen(ip netip.Addr, port int) (net.Listener, error); Dial(ctx, raddr netip.AddrPort) (net.Conn, error) }`。每个监听器带自己的 Network：tunnel 用 netstack 的 ListenTCP/DialContext，本机地址用系统 net。PASV/EPSV 的数据监听在控制连接的本地 IP 上、通过同一个 Network 打开，端口在被动范围内随机挑选可用的。PASV 返回控制连接本地 IPv4（IPv6 控制连接时 PASV 返回 425/522 提示用 EPSV）。
- `Close()` 关闭所有监听和连接；`Status()` 返回当前连接数等。
- 登录：USER `anonymous` 或 `ftp`（不区分大小写）→ 331，PASS 任意 → 230；其他用户 530。未登录时除 USER/PASS/QUIT/FEAT/SYST/OPTS/NOOP 外返回 530。
- 命令：USER PASS SYST FEAT OPTS(UTF8 ON) PWD XPWD CWD XCWD CDUP TYPE(A/I，A 也按二进制传，不做换行转换) MODE(S) STRU(F) PASV EPSV PORT EPRT LIST NLST MLSD MLST RETR STOR APPE REST SIZE MDTM DELE MKD XMKD RMD XRMD RNFR RNTO NOOP QUIT ABOR。未知命令 502。
- FEAT 列出 UTF8、EPSV、MLST type*;size*;modify*;、REST STREAM、SIZE、MDTM。
- 文件名一律 UTF-8。LIST 输出 Unix `ls -l` 风格（兼容 Windows 和设备客户端）；MLSD/MLST 按 RFC 3659。
- 安全：
  - 用 `os.OpenRoot(Root)` 打开根目录，所有文件操作都通过 `*os.Root`，路径先做 FTP 路径规范化（`path.Clean`，以 `/` 为根），防止 `../` 和符号链接逃逸。
  - 隐藏规则：如果某路径对应的实际目录等于 HiddenDir（比较规范化后的绝对路径，Windows 下不区分大小写），则该目录里文件名以 `.conf` 结尾（不区分大小写）的文件不出现在 LIST/NLST/MLSD，对它的 RETR/STOR/APPE/DELE/RNFR/RNTO/SIZE/MDTM/MLST 返回 550。
  - 只读模式：STOR/APPE/DELE/MKD/RMD/RNFR/RNTO 返回 550。
  - PORT/EPRT 的目标 IP 必须等于控制连接的远端 IP，否则 500/501 拒绝；端口 < 1024 也拒绝。
  - 超过 MaxConns 时回复 421 并关闭。控制连接空闲超时 IdleTimeout（传输中不算空闲）。数据连接等待 30 秒超时。
  - 日志：登录、下载、上传（含字节数）、删除、改名、建删目录，带远端地址和 FTP 路径。
- REST 支持 RETR 偏移和 STOR 偏移（从偏移处写入）。
- ABOR 中止当前传输。

## 5. 服务生命周期（internal/service）
- Start：FTP enabled 时创建 ftpd.Server，按 listen 打开监听：`tunnel` → 每个隧道 IP；其他地址 → 系统 `net.Listen`（`0.0.0.0`/`::` 直接监听全部）。HiddenDir 为 exe 目录（由 Service 字段 `ExeDir` 注入，main 设置；为空则不隐藏）。失败整体回滚。
- Stop：关闭 FTP。
- Apply：FTP 配置任一字段变化（不含 WGConfig 变化的整体重连路径）时，热更新：新建一个 Server 和新监听，全部成功后关闭旧 Server；失败则关闭新开的并保持旧的。enabled 从 true 变 false 时直接关闭。按现有 Apply 的"先开新、后关旧"的方式实现；同端口同地址重建的情况：如果只有 root/read_only/passive 变化且监听集合不变，允许原地更新 Server 的这些字段（新会话生效），不必重开监听。
- Status 增加 `FTP struct{ Listen []string; Conns int; LastError string }`。
- 不受 ACL 约束，不认证。

## 6. 页面
- "FTP 服务"区块：开关、端口、监听地址多选（复选框列表：隧道 IP、每个网卡的 IPv4/IPv6（来自 api/interfaces，按网卡分组）、0.0.0.0），根目录输入框（占位文字显示 exe 目录，来自 api/state 新增 `exe_dir`），只读开关，被动端口范围。提示文字："匿名可访问（可读可写时任何能连上的主机都能上传和删除文件）。根目录下的 .conf 文件会被隐藏。监听本机网卡时 Windows 防火墙可能弹窗。"
- 状态区显示 FTP 监听地址、连接数、最近错误。
- 保存后按现有 reconnected 逻辑显示。

## 7. 文档与版本
- 中英文 README 新增"本机网卡信息"和"FTP 服务器"两节，包含示例：交换机 `copy ftp://<地址>/firmware.bin flash:`，远端 `ftp <隧道IP>`；注意事项：防火墙弹窗、匿名读写、.conf 隐藏、被动端口需要在中转服务器防火墙放行（如有）、FTP 只在服务运行时启用、明文 FTP。英文 README 提到界面文字附中文原文。
- SPEC、CHANGELOG（`## [0.4.0] - 2026-12-14`）、`VERSION`=0.4.0、两个 winres.json 的 `0.3.0.0` → `0.4.0.0`。

## 8. 测试
- netinfo：非 Windows 下 List 至少返回一个接口、含 loopback；JSON 字段名稳定。
- ftpd（临时目录作根，系统网络 127.0.0.1）：匿名登录成功，其他用户 530；未登录命令 530；PASV 与 EPSV 下 LIST、MLSD、NLST、RETR、STOR、APPE、REST（下载续传和上传续传）；SIZE、MDTM、MLST；DELE、MKD、RMD、RNFR/RNTO；只读模式写操作 550；`../`、绝对路径、符号链接（指向根外的文件和目录）都无法逃逸；HiddenDir 下 .conf 不出现在列表且各操作 550，子目录里的 .conf 不受影响；PORT 指向其他 IP 被拒；最大连接数 421；空闲超时断开；中文文件名。
- config：默认值、旧配置兼容、端口冲突、被动范围非法/包含控制端口、root 不存在。
- service：集成测试经 netstack 隧道 FTP 上传下载（被动模式数据连接也走隧道）；同时监听 127.0.0.1 从本机上传下载；只改 FTP 配置 reconnected=false 且隧道未重建；关闭 FTP 后端口拒绝；Apply 失败回滚。
- ui：`api/interfaces` 本机可访问、远程未登录 401、注入假 lister；FTP 配置保存后读回；`api/state` 含 exe_dir。
- `-race` 跑 ftpd、service、ui。

## 9. 验收
`go vet ./...`、`GOOS=windows CGO_ENABLED=0 go vet ./...`、`go test -count=1 ./...`、`gofmt -l` 无输出、`make release` 通过。最后输出改动的文件、测试结果和已知限制。
