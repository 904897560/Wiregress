# Wiregress

[English](README.md) | 简体中文

<img src="assets/icon/icon-connected-256.png" width="96" alt="Wiregress 图标">

Windows 托盘程序：用**用户态** WireGuard（wireguard-go + netstack）连到中转服务器，在**隧道 IP** 上监听 SOCKS5 和 HTTP 代理。VPN 内其他 client 通过这两个代理，以这台 Windows 的本机网络作为出口访问目标。

- 不装 wintun 驱动，不需要管理员权限，不改系统路由和网卡
- 无 CGO，可在 macOS/Linux 上交叉编译
- 代理认证可选，默认关闭（用户名和密码都留空）；需要时在配置页同时填写用户名和密码即可开启

```mermaid
sequenceDiagram
    participant C as VPN client<br/>（远端工程师）
    participant R as 中转服务器<br/>（公网 IP，WireGuard）
    participant W as Windows: Wiregress<br/>（现场电脑）
    participant T as 目标<br/>（现场网络）

    Note over C,W: 1. 两端都主动连接中转服务器，现场不需要开放任何入站端口
    W->>R: WireGuard 握手（主动发起 UDP）
    C->>R: WireGuard 握手（主动发起 UDP）

    Note over C,T: 2. client 通过隧道使用 Wiregress 隧道 IP 上的代理
    C->>R: TCP 连接 隧道IP:1080（SOCKS5）/ :8080（HTTP）
    R->>W: 在隧道内转发
    W->>T: Wiregress 从 Windows 本机网络发起连接
    T-->>C: 响应沿原路返回
```

VPN client 和 Wiregress 都是**主动连出**到中转服务器，所以现场不需要公网 IP，也不需要做端口映射。连上之后，client 通过隧道访问 Wiregress 监听在隧道 IP 上的 SOCKS5/HTTP 代理，由 Wiregress 从 Windows 本机网络发起真正的连接。目标看到的来源是这台电脑的本地地址，不需要配置回到 VPN 网段的路由。

## 下载

在 [Releases](https://github.com/904897560/Wiregress/releases) 下载 `wiregress-<版本>-windows-amd64.zip`（Windows）或 `wiregress-<版本>-linux-amd64.tar.gz`（Linux x86_64 命令行版 + `docker-compose.yml`）。Windows 解压后直接运行 `wiregress.exe`，不需要安装，也不需要管理员权限；Linux 容器部署可直接拉取华为云公开镜像 `swr.cn-north-4.myhuaweicloud.com/infrawaves/wiregress:0.5.2`（或 `:latest`）并配合 [docker-compose.yml](docker-compose.yml) 启动。当前版本是 0.5.2，Windows 上的托盘、开机自启等功能尚未经过充分的实机测试，欢迎提交 issue。

## 典型场景：二线工程师远程接入现场管理网

做交付和运维时经常遇到这样的现场：一线工程师的 Windows 笔记本用 Wi-Fi 上互联网，有线网卡接在交付中的管理网上（交换机、防火墙、服务器 IPMI 都在这张网里）。二线工程师在远端，需要访问这张管理网。

```
二线工程师（macOS/Linux/Windows）
        │ WireGuard
        ▼
   中转服务器（公网）
        ▲ WireGuard（由现场主动连出）
        │
一线 Windows 笔记本 ──Wi-Fi──> 互联网
   运行 Wiregress
        │ 有线网卡
        ▼
   现场管理网：交换机 / 防火墙 / IPMI
```

一线工程师打开 Wiregress、点"连接"，二线工程师就能通过 `socks5h://` 或 HTTP 代理，以这台笔记本为出口访问管理网。

### 为什么不用 ToDesk 这类远程桌面

- **键盘不兼容**：二线用 macOS、现场是 Windows 时，按键映射不一致，用着别扭。
- **只能一个人操作**：同一时间只有一个人能控制这台电脑，多人协作会互相抢鼠标。
- **对网络要求高**：远程画面需要稳定带宽，现场网络一般就会卡顿，效率也不如在自己电脑上用 CLI。
- **受现场电脑性能拖累**：现场笔记本配置低时，远程桌面会更卡。

用 Wiregress，二线工程师在自己的电脑上用自己的终端、SSH 客户端和浏览器工作，多人可以同时使用，互不干扰。现场电脑只转发 TCP 流量，负载很低。

### 为什么是"反向隧道 + 正向代理"

- **反向隧道**：现场网络大多没有固定公网 IP。即使有，也要现场网络工程师配置端口映射，往往还要走审批流程。Wiregress 由现场主动连到中转服务器，现场不需要开放任何入站端口。
- **正向代理**：即使隧道通了，管理网里的设备也没有回到 VPN 网段的路由，也不可能为了一次交付去改现场路由。Wiregress 在现场电脑上做正向代理，设备看到的访问来源是这台笔记本在管理网里的地址，不需要改任何路由。
- **Web 管理页面同样适用**：防火墙、服务器 IPMI 这类需要浏览器登录的设备，在浏览器或系统里配置代理就能直接打开。

### 其他特点

- **使用标准 WireGuard 协议**：可以直接接入已有的 WireGuard 服务器，不需要部署专用服务端。
- **免费，开销小**：这是做这个工具的初衷。它相当于把一线电脑所在的网络直接映射给二线团队，提高交付和运维效率。

- **Console over Telnet**：现场把 console 线（USB 转串口）接到这台电脑并打开 Wiregress，程序把串口映射成隧道内的一个 Telnet 端口，二线工程师可以用普通 `telnet`、SecureCRT 或 PuTTY 远程登录交换机的 console。适合设备还没有管理 IP、或者管理网本身出了问题的情况。详见 [Console over Telnet](#console-over-telnet)。

### 使用前请确认

把现场电脑接入的网络开放给远端，需要先得到现场网络管理方的同意。建议在配置页的访问控制规则里只放行本次交付涉及的管理网段，或者开启代理认证。交付结束后断开连接或退出程序。

## 构建

需要 Go（本项目用 go 1.27 构建）。

```sh
# Windows 托盘程序（隐藏控制台）
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 \
  go build -trimpath -ldflags "-H windowsgui -s -w" -o dist/wiregress.exe ./cmd/wiregress

# 无 GUI 版本（macOS / Linux 测试用）
CGO_ENABLED=0 go build -o dist/wiregress-cli ./cmd/wiregress-cli

# Linux x86_64 静态可执行文件与 Docker 镜像
make linux
make docker

# 检查与测试
go vet ./...
go test ./...
```

### Docker 部署（Linux x86_64）

已发布公开 `linux/amd64` 镜像：`swr.cn-north-4.myhuaweicloud.com/infrawaves/wiregress:0.5.2`（同时提供 `:latest` 标签）。将 `wiregress.conf` 放在 [docker-compose.yml](docker-compose.yml) 同目录后启动：

```sh
docker compose up -d
```

编排文件默认使用 `network_mode: host`，使代理出站直接沿宿主机路由访问目标内网，且 FTP/HTTP 文件服务监听宿主机网卡地址时无需额外映射端口。Linux 下 `config.json` 以 `plain:`（base64，非加密）保存敏感字段，Telnet Shell 不可用（仅支持 Windows ConPTY）。

### GitHub Actions 自动构建与发布

- [`.github/workflows/ci.yml`](.github/workflows/ci.yml)：推送或提交 PR 到 `main` 时自动运行，包含 `gofmt` 检查、`make test`（本机/Windows/Linux `go vet` + 全部测试）、`-race` 测试、配置页 JS 语法检查，以及 Windows 和 Linux 交叉编译验证。
- [`.github/workflows/release.yml`](.github/workflows/release.yml)：推送 `v*` 标签时自动触发。会校验标签版本与 `VERSION` 一致，运行测试后执行 `make release` 构建 `wiregress-<版本>-windows-amd64.zip`、`wiregress-<版本>-linux-amd64.tar.gz`、`docker-compose.yml` 与 `SHA256SUMS`，并自动创建/更新 GitHub Release（版本号带 `-` 时自动标为预发布）。
- 华为云 SWR 镜像推送（可选）：在仓库 Settings → Secrets and variables → Actions 中配置 Secrets `SWR_USERNAME`、`SWR_PASSWORD`（以及可选 Variables `SWR_REGISTRY`、`SWR_IMAGE`）后，发版时会自动构建并推送 `linux/amd64` 镜像；未配置时自动跳过镜像推送步骤。

## 使用步骤

1. 把 `wiregress.exe` 放到固定位置（开机自启记录的是当前 exe 路径）并双击运行。同一时间只允许一个实例。
2. 首次运行没有配置，会自动用默认浏览器打开配置页。之后点托盘菜单"打开配置"。配置页只监听 `127.0.0.1` 的随机端口，URL 带随机 token，只对本机浏览器可用。
3. 在配置页粘贴 wg-quick 配置（或选择 `.conf` 文件），保存。代理认证默认关闭，此时 VPN 内任何主机都可以使用代理（配置页会有醒目提示）。要开启认证，请同时填写用户名和密码；只填一个会保存失败。
4. 点"连接"（或托盘菜单"连接"）。托盘图标：青色箭头表示隧道已握手，灰色箭头表示未连接或尚未握手。
5. 托盘菜单还有：状态与最近握手时间、开机自启（写入 `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`，不需要管理员权限）、退出。

### 支持的 wg-quick 字段

- `[Interface]`：`PrivateKey`、`Address`（可多个，含 IPv6）、`DNS`、`MTU`（默认 1420）、`ListenPort`
- `[Peer]`：`PublicKey`、`PresharedKey`、`Endpoint`（域名会在连接前用 Windows 解析）、`AllowedIPs`、`PersistentKeepalive`
- `PostUp`、`Table` 等 wg-quick 脚本类字段会被忽略（用户态实现不需要）。

### 配置页

| 区域 | 内容 |
| --- | --- |
| 运行状态 | 连接状态、最近握手、收发字节、当前连接数、监听地址 |
| WireGuard 配置 | 粘贴文本或选择文件。已保存的 PrivateKey/PresharedKey 回显为 `<unchanged>`，原样保存即沿用旧值 |
| 代理 | SOCKS5 端口（默认 1080）、HTTP 端口（默认 8080）、用户名、密码（都留空则不认证） |
| Console 映射 | 每个映射一行：启用开关、COM 口、TCP 端口、波特率、数据位、校验、停止位。详见 [Console over Telnet](#console-over-telnet) |
| 远程管理 | 开关、端口、远程访问地址（来自状态）、WireGuard 配置里是否有 PresharedKey。详见[远程管理](#远程管理) |
| ACL | 允许、拒绝两个 CIDR 列表 |
| 最近日志 | 最近 200 行 |

运行中保存配置时，只有修改了 WireGuard 配置才会重连。其他修改直接生效、不重连：修改代理端口、ACL、代理认证只影响之后的新连接，已建立的连接不断开（改端口时旧端口停止接受新连接）；修改某个 Console 映射只断开该映射的会话，其他映射不受影响；修改远程管理端口或开关只重建远程管理的监听。新端口监听失败时，旧设置保持不变并提示错误。已知限制：不能在同一次保存里把某个端口改成本次正在释放的旧端口（例如对调 SOCKS 与 HTTP 端口），需要分两次保存。

### 出站访问控制（ACL）

判定顺序：**拒绝列表 > 允许列表 > 默认规则**。

- 默认规则拒绝：loopback（`127.0.0.0/8`、`::1`）、未指定地址、link-local（`169.254.0.0/16`、`fe80::/10`）、组播、以及 Windows 本机网卡上的地址。
- "允许"列表用来放行默认被拒绝的地址，例如 `127.0.0.1`。它不是白名单：不在列表里的公网地址照常允许。
- 要限制到只能访问某些网段，把其余网段写进"拒绝"列表（如 `10.0.0.0/8`、`192.168.0.0/16`）。
- 域名由 Windows 本机解析，**每个解析结果**都要过 ACL，然后用通过检查的 IP 直接拨号，避免二次解析绕过。`::ffff:127.0.0.1` 这类 IPv4-mapped 地址会先还原再检查。

## Console over Telnet

Wiregress 可以把 Windows 上的 COM 口映射成隧道 IP 上的 TCP 端口，协议是基础 Telnet 协商。远端工程师用普通 `telnet`、SecureCRT 或 PuTTY 就能登录现场设备的 console。

### 配置

在配置页的 "Console 映射" 区块点 "添加映射"，填写：

| 字段 | 说明 |
| --- | --- |
| 启用 | 只有启用的映射才会监听。未启用的行会保留，但仍会校验 |
| COM 口 | 从本机 COM 口列表选择（USB 设备显示友好名称），也可以手填未列出的端口。"刷新" 按钮重新列出 |
| TCP 端口 | 在隧道 IP 上监听的端口。新增的行取 2001 起未被占用的最小值。不能和 SOCKS5、HTTP 端口以及其他映射重复 |
| 波特率 | 默认 9600，任意不超过 4000000 的正整数，下拉里有常用值 |
| 数据位 | 5–8，默认 8 |
| 校验 | none / odd / even / mark / space，默认 none |
| 停止位 | 1 / 1.5 / 2，默认 1 |

同一个 COM 口（不区分大小写）不能出现两次。连接状态下保存时，只有被修改的映射会断开会话（客户端会收到"映射配置已修改，连接已断开"的提示），未修改的映射保持不变。状态区为每个映射显示监听地址、COM 口是否打开、在线人数、收发字节和最近错误。

### 使用

第一个客户端连接时打开 COM 口，最后一个断开后关闭。

```sh
# Windows 上的 Wiregress 是 10.8.0.4，COM3 映射到 TCP 端口 2001
telnet 10.8.0.4 2001
```

连接后服务端先发 Telnet 协商，回放最近 4 KiB 的串口输出，再显示一行提示，例如 `Wiregress: COM3 9600 8N1，当前 2 人在线`。

- **多人共享同一个会话。** 串口输出会发给所有连接，所有连接的输入都会写进串口，所以多人同时输入时内容会互相穿插、互相干扰。
- **发送 break**：在 `telnet` 中按 `Ctrl+]` 进入 `telnet>` 提示符，输入 `send brk`。Wiregress 会在串口上发送 250 ms 的 break。
- 接收太慢的连接会被断开，不影响其他人。串口出错（例如 USB 转串口被拔出）时，所有连接都会收到提示并被断开，之后的新连接会重新尝试打开。打不开串口时，客户端会收到错误提示并被断开。
- **Console 端口没有认证**，也不受出站 ACL 约束，VPN 内任何主机都可以连接。请用中转服务器的防火墙限制访问。

## 免配置分发

把 `wiregress.exe` 和 WireGuard 配置文件放进同一个目录（或同一个 zip）发给现场的同事，对方双击 `wiregress.exe` 即可上线，不需要粘贴配置，也不需要点"连接"。

- 查找顺序：先找 exe 同目录下名为 `wiregress.conf` 的文件（不区分大小写）；没有时，把该目录下所有 `*.conf`（不区分大小写，不递归）按文件名排序，用第一个能通过 wg-quick 解析的文件。存在 `wiregress.conf` 但内容无效时按错误处理，不会退回去用其他 `.conf`。文件带 UTF-8 BOM、使用 CRLF 换行都没有问题。
- 文件内容的 SHA-256 记在 `config.json` 的 `sidecar_hash` 里：只有哈希与记录不同才导入。文件没变时，下次启动**不会**覆盖本机在配置页里做的修改；要下发新配置，替换这个文件即可。
- 找到有效文件时，**每次**启动都自动连接，忽略"启动程序后自动连接"开关，首次运行也不会自动打开浏览器。程序不会修改或删除这个文件。
- 所有候选文件都无效时：写日志，在托盘菜单和托盘提示中显示错误（托盘库不支持气泡通知），配置页状态区显示 `sidecar_error`（同时出现在 `api/status`），然后按原逻辑启动。`api/status` 还有 `sidecar_file`，是使用的文件名（只含文件名，不含目录）。
- `wiregress-cli` 在没有指定 `-config` 时行为相同。

## 远程管理

连接成功后，Wiregress 还会在隧道 IP 上提供同一个配置页，二线工程师不需要现场配合就能查看和修改设置。

- 地址：`http://<隧道IP>:9090/`，例如 `http://10.8.0.4:9090/`。地址显示在托盘菜单和本机配置页的"远程管理"区块里。端口是 `remote_admin_port`（默认 9090），默认开启（`remote_admin`），可在同一区块关闭。只监听隧道 IP，不受出站 ACL 约束。
- 登录：用 Wiregress 当前 WireGuard 配置里**任意一个 `[Peer]` 的 PresharedKey**。输入会去掉空白，并与每个 PSK 做常数时间比较。**没有 PresharedKey 就无法登录**，页面会提示"当前 WireGuard 配置没有 PresharedKey，无法远程登录"。需要在中转服务器上给这个 peer 配置 PresharedKey（`wg genpsk` 生成，服务器 `[Peer]` 和 Wiregress 配置里都写 `PresharedKey = ...`）。
- 登录后拥有全部权限：本机配置页能做的事都能做，包括修改 WireGuard 配置和断开连接。密钥和代理密码不会回显，显示为 `<unchanged>`。
- 会话：随机 cookie（`HttpOnly; SameSite=Strict`），空闲 12 小时失效。保存配置后如果 PresharedKey 集合变化，所有会话失效。页面有"退出登录"按钮。
- 限速：同一远端 IP 在 1 分钟内失败 5 次后锁定 5 分钟（返回 429，密码正确也一样）。登录成功、失败、锁定、登出和每个修改类请求都会写日志，记录远端地址和接口名，不记录 PSK 和请求体。
- 请求检查：`Host` 必须等于请求实际到达的本地地址；`POST` 必须是 `application/json`，并带同源的 `Origin`。
- 断开连接，或保存修改过的 WireGuard 配置，可能让你自己失去远程访问，只能请现场恢复。页面顶部常驻警告，并在这些操作前要求确认。只有修改 WireGuard 配置才会重连并弹出重连确认；保存导致重连后，页面显示"正在重连…"，每 2 秒轮询一次，最多 60 秒。修改代理、ACL、认证不重连，不影响已建立的连接。
- 修改远程管理端口或关闭远程管理：保存前会提示"保存后当前远程页面将无法访问"（关闭后只能请现场恢复）。端口修改成功后，页面显示新地址的链接。

## 本机网卡信息

配置页（本机和远程都有）的"本机网卡"卡片列出这台 Windows 的网卡，方便远程排查现场网络：默认折叠，点标题展开时才读取，卡片里有"刷新"按钮。每块网卡一行：状态圆点（绿色为 up，其他为灰色）、名称（描述作次要文字）、地址（CIDR）、网关、DNS、DHCP 是/否、MAC、速率（Mbps/Gbps）、MTU。环回和虚拟接口（隧道、Hyper-V、VMware、TAP/Wintun 等）默认隐藏，勾选"显示环回和虚拟接口"后显示。

- 接口：`GET api/interfaces`，返回 `{"interfaces":[...]}`；读取失败时仍是 200，带 `error` 字段。远程页面需要先登录（未登录 401）。
- Windows 用 `GetAdaptersAddresses` 读取全部信息；macOS/Linux（`wiregress-cli`）只读基础字段，网关、DNS、DHCP 为空。
- 这些信息和 FTP 服务的"监听地址"选择共用：监听地址列表按网卡分组列出每块网卡的 IPv4/IPv6。

## FTP 服务器

Wiregress 内置一个匿名 FTP 服务器（自己实现，不依赖第三方库），用来在隧道里传文件：二线工程师把固件放到现场这台 Windows 的目录里，现场交换机、路由器、AP 用自带的 FTP 客户端拉取；或者反过来，设备把配置、日志推到这台机器上，远端再取走。

- 在配置页的"文件服务（FTP / HTTP）"区块开启。默认关闭（`ftp.enabled`）。设置保存在 `config.json` 的 `ftp` 段：`enabled`、`port`（默认 21）、`listen`、`root`、`read_only`、`passive_ports`。
- **监听地址**（`listen`，默认 `["tunnel"]`）：`tunnel` 表示每个隧道 IP；也可以写本机的 IPv4/IPv6 地址，或 `0.0.0.0`、`::`。页面上以复选框列出隧道 IP 和每块网卡的地址（来自"本机网卡"）。监听本机地址（局域网可达）时，Windows 防火墙可能弹窗。
- **根目录**（`root`）：留空表示 exe 所在目录。所有操作限制在根目录内：`../`、绝对路径、符号链接都不能逃出根目录（用 `os.OpenRoot` 实现）。
- **`.conf` 隐藏**：exe 所在目录里以 `.conf`（不区分大小写）结尾的文件，不会出现在 `LIST`/`NLST`/`MLSD` 里，对它们的下载、上传、删除、改名、`SIZE`、`MDTM`、`MLST` 一律返回 550。免配置分发用的 `wiregress.conf` 含有私钥，不会被 FTP 取走。子目录里的 `.conf` 不受影响；如果把根目录设成别的目录，只有 exe 目录隐藏。
- **只读**（`read_only`）：`STOR`、`APPE`、`DELE`、`MKD`、`RMD`、`RNFR`、`RNTO` 都返回 550。
- **被动端口**（`passive_ports`，如 `50000-50100`）：被动模式的数据连接在这个范围内随机挑选端口，范围最多 1001 个端口，不能包含 FTP 端口。留空由系统挑选。数据连接和控制连接走同一个网络：控制连接在隧道里，数据连接也在隧道里。
- 协议：`USER`（`anonymous` 或 `ftp`，其他用户 530）、`PASS`（任意）、`PWD`、`CWD`、`CDUP`、`TYPE`、`PASV`、`EPSV`、`PORT`、`EPRT`、`LIST`、`NLST`、`MLSD`、`MLST`、`RETR`、`STOR`、`APPE`、`REST`（下载和上传都能续传）、`SIZE`、`MDTM`、`DELE`、`MKD`、`RMD`、`RNFR`/`RNTO`、`ABOR`、`FEAT`、`OPTS UTF8 ON` 等。文件名一律 UTF-8；`LIST` 输出 Unix `ls -l` 风格，兼容 Windows 自带客户端和设备客户端；`TYPE A` 不做换行转换。
- 限制：最多 20 个同时连接（超过回复 421）；控制连接空闲 5 分钟断开（传输中不算）；数据连接等待 30 秒；`PORT`/`EPRT` 的目标地址必须等于控制连接的对端地址，端口不能小于 1024。登录、下载、上传（含字节数）、删除、改名、建删目录都写日志，带远端地址和路径。
- 配置页状态区显示 FTP 监听地址、连接数和最近的错误（`api/status` 的 `ftp_listen`、`ftp_conns`、`ftp_error`）。
- 保存时热更新：只改根目录、只读或被动端口时就地更新，新会话生效，不重开监听；改端口或监听地址时，只打开新增的监听，成功后才关闭多余的。不重连隧道（`reconnected=false`）。
- FTP 不受出站 ACL 约束，也没有认证。**只在服务运行（已连接）时启用**；断开连接时 FTP 也随之停止，包括本机地址上的监听。

示例：

```bash
# 交换机从 Wiregress 所在机器拉取固件（Wiregress 的隧道 IP 是 10.8.0.4，固件放在 exe 目录里）
switch# copy ftp://10.8.0.4/firmware.bin flash:

# 远端（二线工程师）用命令行客户端，用户名 anonymous，密码任意
ftp 10.8.0.4
ftp> binary
ftp> get firmware.bin
ftp> put switch-backup.cfg
```

注意事项：

- **匿名，且默认可读可写。** 任何能连上监听地址的主机都能下载、上传、删除文件。只需要下载时勾选"只读"；监听 `0.0.0.0` 或本机网卡地址会向整个局域网开放。
- **明文 FTP。** 用户名、数据和文件名都没有加密。隧道内由 WireGuard 加密，监听本机网卡地址时则没有保护。
- **Windows 防火墙**：监听本机网卡地址时，首次监听可能弹出 Windows 防火墙的放行提示；只监听隧道 IP 一般不会。
- **被动端口**：如果客户端和 Wiregress 之间还隔着中转服务器的防火墙（例如 client 在中转服务器另一侧，经转发访问），需要在中转服务器上放行 FTP 控制端口和被动端口范围（所以建议显式设置 `passive_ports`，不要用系统随机端口）。
- `.conf` 隐藏只针对 exe 所在目录里的文件；如果把别的目录的 `.conf` 放进 FTP 根目录（不是 exe 目录），它们是可见的。

## HTTP 文件服务

很多设备能用 HTTP 取文件但不支持 FTP，`curl` 和浏览器也比 FTP 客户端方便。Wiregress 可以把同一个根目录再通过 HTTP 提供出来（基于 `net/http` 自己实现），默认关闭。

- 在配置页的"文件服务（FTP / HTTP）"区块开启。设置保存在 `config.json` 的 `http_files` 段：`enabled`（默认 false）、`port`（默认 8000）。**根目录、监听地址和只读沿用 `ftp` 段的 `root`、`listen`、`read_only`**，所以 FTP 和 HTTP 看到的永远是同一个目录；被动端口只对 FTP 有效。
- 下载：文件支持 `GET`/`HEAD`、`Range` 和 `If-Modified-Since`；`GET` 目录返回简单的 HTML 列表（名称、大小、修改时间，没有 JavaScript），底部有上传表单（只读时不显示）；目录 URL 不以 `/` 结尾时 301 跳转。
- 上传：`PUT /路径/文件` 新建（201）或覆盖（204），父目录必须存在（否则 409）；对目录 `POST` 一个 `multipart/form-data` 表单，字段 `file`（可多个）上传到该目录，完成后 303 跳回。上传的文件名只取 base，空名、`.`、`..`、含 `\` 的名字会被拒绝。上传先写到目标目录里的临时文件（`.wiregress-upload-*`，列表里不显示），写完再 rename 覆盖目标，所以传输中断不会留下残缺文件，也不会损坏已有文件。
- 只读模式：`PUT`、`POST` 返回 403，其他方法返回 405。
- 限制在根目录内：所有文件访问都经 `os.OpenRoot`，`../`、`%2e%2e/` 和符号链接都不能逃出根目录。exe 所在目录里的 `.conf`（不区分大小写，包括指向它们的链接）不出现在列表里，访问返回 404，向该名字上传返回 403，规则与 FTP 相同。
- 日志记录远端地址、方法、路径、状态码和字节数。
- 与 FTP 一样：**匿名、明文、不受 ACL 约束、默认可读可写**，只在服务运行时可用；监听本机地址时 Windows 防火墙可能弹窗。保存时热更新：先打开新监听，成功后才关闭旧的，不重连隧道。
- 隧道 IP 上的端口不能与 SOCKS5、HTTP 代理、Console、远程管理和 FTP 的端口（含 FTP 被动端口范围）冲突，配置校验会指出是哪一个。

```bash
# 交换机拉取固件（隧道 IP 是 10.8.0.4，固件在 exe 目录里）
switch# copy http://10.8.0.4:8000/firmware.bin flash:

# 远端
curl -T switch-backup.cfg http://10.8.0.4:8000/
curl -O http://10.8.0.4:8000/firmware.bin
# 或者用浏览器打开 http://10.8.0.4:8000/，用页面底部的表单上传
```

## Telnet Shell

有时二线工程师需要在现场这台 Windows 上敲命令（查路由表、ping 设备、重启服务）。Telnet Shell 在隧道里提供一个 Telnet 登录的 PowerShell 或 cmd 会话。默认关闭，**仅 Windows**。

- 在配置页的"Telnet Shell"区块开启。设置保存在 `config.json` 的 `shell` 段：`enabled`（默认 false）、`port`（默认 2323）、`program`（`powershell` 或 `cmd`）、`max_sessions`（1–50，默认 5）、`idle_timeout_min`（1–1440，默认 30）。
- 连接：`telnet <隧道IP> 2323`，例如 `telnet 10.8.0.4 2323`。需要支持 **NAWS（窗口大小）和 UTF-8** 的客户端，例如 Telnet 模式下的 PuTTY、SecureCRT；窗口大小会应用到控制台，拖动窗口时同步变化。
- 登录：提示 `PresharedKey: `（不回显，支持退格），粘贴当前 WireGuard 配置里任意一个 `[Peer]` 的 **PresharedKey**，与登录远程管理用的是同一个密钥。错 3 次断开。配置里没有 PresharedKey 时无法登录（提示"当前配置没有 PresharedKey，无法登录"）。
- 限速：与远程管理**共用同一个限速器**：同一远端 IP 1 分钟内失败 5 次锁定 5 分钟，在一边触发的锁定对另一边同样生效。
- 只监听隧道 IP，不监听本机地址，不受出站 ACL 约束。
- Shell 是真正的控制台（ConPTY），工作目录是 exe 所在目录，进程树放在 Job Object 里，会话结束时一并杀掉。PowerShell 和 cmd 启动时都设为 UTF-8 输出。连接数（含还没登录完的）达到 `max_sessions` 后拒绝新连接；客户端超过 `idle_timeout_min` 分钟没有输入就断开（Shell 的输出不算活动）；Shell 退出或连接断开时，另一端随之关闭。
- 热更新：Shell 设置有任何变化，旧会话会收到"Shell 配置已修改，连接已断开"并断开，新设置立即生效，不重连隧道。日志记录登录成功、失败、锁定，以及会话的开始和结束（远端地址、时长），不记录输入输出内容，也不记录密钥。

**风险：通过登录的人可以以运行 Wiregress 的 Windows 用户身份执行任意命令。** 拿到 conf 文件的人就知道 PresharedKey。会话是 WireGuard 隧道内的明文 Telnet。非必要请保持关闭，并用中转服务器的防火墙限制谁能访问这个端口。

```bash
telnet 10.8.0.4 2323
PresharedKey: <粘贴 PresharedKey>
PS C:\wiregress> ipconfig /all
```

## 中转服务器侧配置示例

假设中转服务器的 `wg0` 地址为 `10.8.0.1/24`，Windows 上的 Wiregress 是 `10.8.0.2`，另有 client `10.8.0.3`。

`/etc/wireguard/wg0.conf`（中转服务器）：

```ini
[Interface]
Address = 10.8.0.1/24
ListenPort = 51820
PrivateKey = <服务器私钥>

# Windows 上的 Wiregress
[Peer]
PublicKey = <Wiregress 公钥>
AllowedIPs = 10.8.0.2/32

# 普通 client
[Peer]
PublicKey = <client 公钥>
AllowedIPs = 10.8.0.3/32
```

Windows 上 Wiregress 导入的配置：

```ini
[Interface]
PrivateKey = <Wiregress 私钥>
Address = 10.8.0.2/32
# MTU = 1420

[Peer]
PublicKey = <服务器公钥>
Endpoint = vpn.example.com:51820
AllowedIPs = 10.8.0.0/24      # 只需要回包到 VPN 网段
PersistentKeepalive = 25      # Windows 在 NAT 后面，必须设置，否则服务器无法主动连进来
```

### 放行与转发

Wiregress 的代理监听在隧道 IP 上，client 到 `10.8.0.2` 的流量是 wg0 内部的 peer 间转发，需要服务器开启转发并放行：

```sh
sysctl -w net.ipv4.ip_forward=1        # 持久化请写入 /etc/sysctl.d/

# 以 Docker 主机为例：Docker 会把 FORWARD 默认策略改成 DROP，
# 自定义规则要放在 DOCKER-USER 链里（它在 Docker 自己的规则之前执行，重启后不会被清掉）
iptables -I DOCKER-USER -i wg0 -o wg0 -j ACCEPT
# 只放行 client -> Wiregress 的代理端口（更严格，推荐）：
iptables -I DOCKER-USER -i wg0 -o wg0 -s 10.8.0.3 -d 10.8.0.2 -p tcp -m multiport --dports 1080,8080 -j ACCEPT
iptables -I DOCKER-USER -i wg0 -o wg0 -m conntrack --ctstate ESTABLISHED,RELATED -j ACCEPT
```

没有 Docker 的主机，把 `DOCKER-USER` 换成 `FORWARD` 即可。

**MASQUERADE 是可选的。** Wiregress 的代理用的是隧道 IP，回包按目的地址 `10.8.0.x` 走 wg0，client 与 Wiregress 同在 wg0 子网内，不需要 NAT。只有当你还希望 VPN client 经服务器访问外网时，才需要：

```sh
iptables -t nat -A POSTROUTING -s 10.8.0.0/24 -o eth0 -j MASQUERADE
```

如果 client 的 `AllowedIPs` 只写了 `10.8.0.0/24`，client 只会把 VPN 网段的流量送进隧道，代理地址 `10.8.0.2` 正好在内。

## client 使用示例

```sh
# 域名在 Windows 侧解析，务必用 socks5h（h = 由代理解析域名）
curl -x socks5h://10.8.0.2:1080 https://example.com/

# HTTP 代理
curl -x http://10.8.0.2:8080 https://example.com/

# 环境变量
export ALL_PROXY=socks5h://10.8.0.2:1080
export https_proxy=http://10.8.0.2:8080

# git、ssh（ProxyCommand）
git config --global http.proxy socks5h://10.8.0.2:1080
ssh -o ProxyCommand='nc -X 5 -x 10.8.0.2:1080 %h %p' host

# 开启认证后，在地址前加上 用户名:密码@，例如
curl -x socks5h://用户名:密码@10.8.0.2:1080 https://example.com/
# nc 不支持 SOCKS5 认证时改用 ncat --proxy-auth
```

开启认证后，密码里含 `@ : / %` 等字符时，URL 里需要百分号转义。

注意：只支持 `CONNECT`，**不支持 UDP ASSOCIATE**，所以 DNS-over-UDP、QUIC/HTTP3 无法经 SOCKS5 转发。

## 数据位置

| 文件 | 说明 |
| --- | --- |
| `%APPDATA%\Wiregress\config.json` | 配置。WireGuard 配置全文（含私钥、PresharedKey）和代理密码用 Windows DPAPI（`CryptProtectData`，当前用户）加密后写入 |
| `%APPDATA%\Wiregress\wiregress.log` | 日志。单文件 1 MiB 轮转，保留 3 个历史文件 |

非 Windows 平台（仅用于开发测试）使用 `plain:` 前缀，只是 base64，**不是加密**。DPAPI 密文只能由同一 Windows 用户解开，换机器或换用户后需要重新导入配置。

日志会对代理密码、base64 与 hex 形式的 32 字节密钥做脱敏。

## 命令行版本

```sh
./wiregress-cli -import wg0.conf              # 首次：导入配置并启动
./wiregress-cli                               # 之后直接读取已保存的配置
./wiregress-cli -web                          # 同时启动配置页并打印 URL
./wiregress-cli -config ./my.json -show-password -log ./wiregress.log
```

默认配置路径：macOS `~/Library/Application Support/Wiregress/config.json`，Linux `~/.config/Wiregress/config.json`。

## 目录结构

```
cmd/wiregress       托盘程序入口
cmd/wiregress-cli   无 GUI 版本
internal/wgconf     wg-quick 解析、IpcSet 生成、密钥脱敏/还原
internal/tunnel     wireguard-go + netstack 生命周期与状态
internal/proxy      公共工具；socks5/、httpproxy/ 两个代理
internal/acl        出站 ACL 与带检查的 Dialer
internal/console    COM 口到 Telnet 的映射（Telnet 协商、共享会话、串口枚举）
internal/ftpd       匿名 FTP 服务器（os.Root 限制在根目录内，.conf 隐藏）
internal/httpfiles  匿名 HTTP 文件服务（与 FTP 共用根目录和隐藏规则；上传先写临时文件再 rename）
internal/shell      Telnet Shell（PresharedKey 登录，Windows 上用 ConPTY）
internal/auth       远程管理和 Telnet Shell 共用的 PresharedKey 校验与登录失败限速
internal/netinfo    本机网卡信息（Windows 用 GetAdaptersAddresses）
internal/service    把隧道与代理、Console 映射组合起来；含端到端集成测试
internal/config     config.json 读写（加密）
internal/logx       轮转、脱敏、内存环形缓冲
internal/platform   DPAPI、开机自启、单实例、打开浏览器（build tag 分平台）
internal/ui         配置页（HTTP）与托盘（仅 Windows）
```

## 安全提示

- **默认不认证，对 VPN 内所有主机开放。** 建议配合访问控制规则（ACL 与中转服务器防火墙）或开启认证使用。
- **Console 端口同样没有认证。** VPN 内能连上映射 TCP 端口的人都可以向设备的 console 输入内容，ACL 对它们不生效。只映射需要的 COM 口，并用中转服务器的防火墙限制访问。
- **代理只应暴露给 VPN 内你信任的 client。** 它能让能连上代理的人（开启认证时为持有密码的人）以这台 Windows 的网络身份访问内网（`10.x`、`192.168.x` 等默认是允许的）。如果这台机器所在内网里有敏感服务，请把这些网段加进 ACL 拒绝列表。
- 在中转服务器上用防火墙限制哪些 client 能访问 `Wiregress` 的 `1080/8080`（见上文 `iptables` 示例）。
- 开启认证后，用的是明文 Basic / RFC1929 用户名密码。它们在 WireGuard 隧道里传输，所以链路本身是加密的；不要把这两个端口映射到公网。
- 程序不会自动生成密码；开启认证时请自己设置足够长的随机密码。程序没有对代理的登录失败做限速（远程管理有限速，见上文）。
- 默认拒绝 loopback、本机地址和 link-local，是为了防止 client 借代理访问这台 Windows 上的本地服务（含配置页）。放行 `127.0.0.0/8` 之前请想清楚。
- 配置页的防护：仅监听 `127.0.0.1`、URL 含 192 位随机 token、校验 `Host`（防 DNS rebinding）、写操作要求 `application/json` 且校验 `Origin`（防 CSRF）。同一台机器上的其他用户仍可能通过进程列表或浏览器历史看到 URL，请在多用户机器上谨慎使用。
- 私钥通过 DPAPI 绑定到当前 Windows 用户，但同一用户下运行的恶意程序同样可以解密。
- **`wiregress.conf` 里是明文私钥。** 只发给可信的人，任务结束后删除副本。
- **FTP 是匿名、明文的，默认可读可写。** 能连上监听地址的主机都能上传和删除根目录里的文件，ACL 对它不生效。只需要下载就勾选"只读"，非必要不要监听 `0.0.0.0` 或本机网卡地址。
- **HTTP 文件服务同样是匿名、明文的，默认可读可写**，并且与 FTP 共用根目录、监听地址和只读设置。能连上的主机都能上传并覆盖根目录里的文件。
- **拿到 conf 文件的人也就知道了 PresharedKey，同样可以登录远程管理和 Telnet Shell**（配置里有 PresharedKey，且对方能通过隧道访问 9090 / 2323 端口时）。
- **通过 PresharedKey 登录 Telnet Shell 的人，可以以运行 Wiregress 的 Windows 用户身份执行任意命令。** 它是隧道内的明文 Telnet，和远程管理共用登录限速。非必要不要开启，并用中转服务器的防火墙只允许二线工程师的地址访问它的端口。
- 远程管理拥有对 Wiregress 的全部控制权。建议在中转服务器的防火墙上只允许二线工程师的地址访问 Wiregress 隧道 IP 的 9090 端口。
- **远程管理是隧道内的明文 HTTP，没有 TLS。** 链路由 WireGuard 加密，但中转服务器和隧道两端能看到流量的人都需要是可信的。

## 已知限制

- 只支持 TCP `CONNECT`，没有 UDP ASSOCIATE，也没有 SOCKS5 BIND。
- Endpoint 域名只在连接时解析一次；服务器 IP 变化后需要断开重连。
- 一个 WireGuard 配置，一个 `[Interface]`。
- 托盘只在 Windows 上可用（`wiregress.exe`）；macOS/Linux 请用 `wiregress-cli`。
- 普通 HTTP 转发只处理 `http://` 绝对 URI，不转发 WebSocket 等 `Upgrade` 请求；需要时请使用 `CONNECT`。
- 转发连接没有空闲超时：一方半关闭后，另一方可以一直保持。
- Console over Telnet：不支持流控（RTS/CTS、XON/XOFF），不支持 RFC2217，远端不能修改串口参数。多人同时连接时共享同一会话，输入会互相干扰。
- 实际串口目前只用假串口测试过，尚未在真实 Windows 和真实硬件上验证。
- 免配置分发：存在 `wiregress.conf` 时只使用它，它无效也不会退回到其他 `.conf`；哈希没变时不会覆盖本机修改。
- 远程管理：只有 HTTP，没有 TLS；会话和登录限速计数只在内存里，程序重启后清空；WireGuard 配置里没有 PresharedKey 时无法使用。
- FTP：只有明文匿名，没有 FTPS/SFTP，也没有用户和权限；`PASV` 只支持 IPv4 控制连接（IPv6 请用 `EPSV`）；上传直接写目标文件，没有临时文件，传输中断会留下不完整的文件；`.conf` 隐藏只针对 exe 所在目录。重新启用或换回刚关闭的隧道端口时，netstack 可能因端口上还有旧连接而拒绝监听，稍后再保存即可。
- HTTP 文件服务：只有明文匿名 HTTP，没有 HTTPS 和认证，不支持 `DELETE`/`MKCOL`/WebDAV（其他方法返回 405）；上传没有大小限制，磁盘写满时返回 500；不能创建目录，只能上传到已存在的目录。
- Telnet Shell：仅 Windows（其他系统回复"仅支持 Windows"并断开）；需要支持 NAWS 和 UTF-8 的 Telnet 客户端，不支持 NAWS 的客户端使用 120x30；PresharedKey 在隧道内以明文 Telnet 输入；ConPTY、Job Object 和 PowerShell/cmd 的启动代码只经过交叉编译和 vet，没有在真实 Windows 上运行过，会话逻辑用假进程测试；登录失败计数只在内存里，程序重启后清空。
- 本机网卡信息：非 Windows 上只有基础字段（没有网关、DNS、DHCP）；"虚拟接口"是按接口类型和名称/描述里的关键字推测的，可能不准。
- 同目录配置文件无效时，托盘只在菜单行和提示里显示（托盘库不支持气泡通知）。托盘新增的菜单行只经过交叉编译和 vet，尚未在真实 Windows 上运行。

## 许可证

[Apache-2.0](LICENSE)。依赖 wireguard-go（MIT）、gVisor（Apache-2.0）、fyne.io/systray（Apache-2.0）、go.bug.st/serial（BSD-3-Clause）、golang.org/x/*（BSD-3-Clause）。

WireGuard 是 Jason A. Donenfeld 的注册商标。本项目与 WireGuard 官方无关，只是实现了兼容的协议客户端。
