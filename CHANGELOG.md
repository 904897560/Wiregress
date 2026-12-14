# 更新日志

本文件格式参考 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/)，版本号遵循[语义化版本](https://semver.org/lang/zh-CN/)。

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
