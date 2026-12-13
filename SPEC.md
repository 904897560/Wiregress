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
13. 不做：UDP ASSOCIATE、IPv6 隧道地址可选支持

## 代码结构建议
- `internal/wgconf` 解析 wg-quick 配置（带单元测试）
- `internal/tunnel` 管理 wireguard-go 加 netstack 的生命周期和状态
- `internal/proxy/socks5`、`internal/proxy/httpproxy`、`internal/acl`（带单元测试）
- `internal/ui`（托盘与配置页，平台相关代码用 build tag 分开）
- `cmd/wiregress/main.go`
- 另加 `cmd/wiregress-cli`：无 GUI 版本，用于 macOS/Linux 下测试（读取配置文件并启动）

## 验收
- `go vet ./...`、`go test ./...` 通过
- 交叉编译出 `dist/wiregress.exe`（windows/amd64），并且 `cmd/wiregress-cli` 能在 darwin 上编译
- 集成测试：在同一进程里起两个 wireguard-go netstack 设备互为 peer（走 127.0.0.1 UDP），从对端 netstack 通过 SOCKS5 和 HTTP CONNECT 访问一个本地 httptest 服务器，验证认证成功和失败两种情况、不认证模式能连通，以及 ACL 拒绝 loopback 的情况（测试里通过配置显式放行 httptest 地址）
- README.md（英文）和 README-CN.md（中文）：构建方法、使用步骤、中转服务器侧配置示例（peer AllowedIPs、DOCKER-USER 放行、MASQUERADE 可选）、client 使用 socks5h:// 的示例、安全提示
