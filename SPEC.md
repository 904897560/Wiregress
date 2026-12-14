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
14. 不做：UDP ASSOCIATE、IPv6 隧道地址可选支持、RFC2217、串口流控

## 代码结构建议
- `internal/wgconf` 解析 wg-quick 配置（带单元测试）
- `internal/tunnel` 管理 wireguard-go 加 netstack 的生命周期和状态
- `internal/proxy/socks5`、`internal/proxy/httpproxy`、`internal/acl`（带单元测试）
- `internal/console`（串口到 Telnet 的映射，带单元测试；用假串口测试）
- `internal/ui`（托盘与配置页，平台相关代码用 build tag 分开）
- `cmd/wiregress/main.go`
- 另加 `cmd/wiregress-cli`：无 GUI 版本，用于 macOS/Linux 下测试（读取配置文件并启动）

## 验收
- `go vet ./...`、`go test ./...` 通过
- 交叉编译出 `dist/wiregress.exe`（windows/amd64），并且 `cmd/wiregress-cli` 能在 darwin 上编译
- 集成测试：在同一进程里起两个 wireguard-go netstack 设备互为 peer（走 127.0.0.1 UDP），从对端 netstack 通过 SOCKS5 和 HTTP CONNECT 访问一个本地 httptest 服务器，验证认证成功和失败两种情况、不认证模式能连通，以及 ACL 拒绝 loopback 的情况（测试里通过配置显式放行 httptest 地址）
- 集成测试 `TestEndToEnd` 含 console 子测试：通过 netstack 隧道连接 console 端口（底层是假串口），验证协商字节、双向数据、两个客户端共享会话；`./internal/console` 和 `./internal/service` 用 `-race` 跑一遍
- `GOOS=windows CGO_ENABLED=0 go vet ./...`、`gofmt -l` 无输出、`make release` 通过
- README.md（英文）和 README-CN.md（中文）：构建方法、使用步骤、中转服务器侧配置示例（peer AllowedIPs、DOCKER-USER 放行、MASQUERADE 可选）、client 使用 socks5h:// 的示例、安全提示
