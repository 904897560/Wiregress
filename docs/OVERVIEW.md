# Wiregress 项目概览

## 项目定位
- 仓库：`https://github.com/904897560/Wiregress`（Apache-2.0，当前已发布版本 `v0.5.2`）。
- 目标：免安装、无需管理员权限的 Windows 托盘程序。通过用户态 WireGuard（`wireguard-go` + gVisor `netstack`）反向连入中转服务器，在不改 Windows 路由表和网卡的前提下，为远端工程师提供现场网络接入与运维能力。
- 典型场景：一线工程师的 Windows 电脑通过 Wi-Fi 连外网、有线口接现场管理网，二线工程师经中转服务器使用代理、Console、文件服务和终端操作现场设备，避免远程桌面卡顿、单人独占和键位冲突。

## 当前核心能力（v0.5.2）
- **SOCKS5 / HTTP 代理**：只监听隧道 IP（默认 `1080` / `8080`），出站走 Windows 本机网络，支持域名在 Windows 侧解析（`socks5h://`），认证可选（默认关闭），带出站 ACL（先解析域名再按 IP 检查，默认拒绝 loopback/本机/link-local）。
- **Console over Telnet**：列出 Windows COM 口与 USB 友好名称，将多个 COM 口映射为隧道 IP 上的 Telnet 端口（默认 `2001` 起），支持基础 Telnet 协商、`IAC BRK`、多人共享会话与 4 KiB 回放，首个连接打开串口、最后一个关闭。
- **免配置上线（Sidecar）**：优先读取 exe 同目录 `wiregress.conf`，否则按文件名顺序取首个有效 `*.conf`；按文件内容 SHA-256 去重导入，找到有效配置即自动连接。
- **隧道远程管理**：默认监听隧道 IP `9090`，复用本机配置页，使用 WireGuard 配置中的任意 `[Peer]` `PresharedKey` 登录，带内存会话（12h 空闲过期）与 IP 失败限速（1 分钟 5 次锁 5 分钟）。
- **按需热更新**：保存配置时仅 `WGConfig` 变化才重连隧道，代理、ACL、Console、远程管理、文件服务、Shell 均走就地热更新。
- **本机网卡卡片**：在配置页展示 Windows 网卡 Up/Down 状态、IP/掩码、网关、DNS、DHCP、MAC、速率与 MTU（Windows 用 `GetAdaptersAddresses`）。
- **文件服务（FTP / HTTP）**：默认关闭，共用根目录（默认 exe 目录）、监听地址（可选 `tunnel`、本机网卡 IP、`0.0.0.0`）与只读开关，exe 目录下 `*.conf` 一律隐藏；HTTP 支持 Range 下载、目录页上传与 `PUT` 上传，FTP 支持匿名读写与 `PASV`/`EPSV`/`PORT`/`EPRT`。
- **Telnet Shell**：默认关闭，只监听隧道 IP（默认 `2323`），与远程管理共用 PSK 认证与限速器；Windows 下通过 ConPTY + Job Object 启动 PowerShell 或 CMD（UTF-8，支持 NAWS）。
- **Linux x86_64 与容器化部署**：提供静态 `wiregress-linux-amd64` 二进制、`Dockerfile` 与 `docker-compose.yml`（公开镜像托管于 `swr.cn-north-4.myhuaweicloud.com/infrawaves/wiregress`）。

## 关键目录与入口
- [SPEC.md](../SPEC.md)：完整需求与验收规格。
- [README.md](../README.md) / [README-CN.md](../README-CN.md)：英文默认文档与中文文档。
- [CHANGELOG.md](../CHANGELOG.md)：各版本变更与已知限制。
- `cmd/wiregress` / `cmd/wiregress-cli`：Windows GUI 托盘入口与无 GUI 测试 CLI。
- `internal/`：`wgconf`、`tunnel`、`acl`、`proxy`、`console`、`netinfo`、`ftpd`、`httpfiles`、`auth`、`shell`、`service`、`config`、`platform`、`logx`、`ui`、`version`。
- `assets/icon/`：Figma 导出的双状态图标（青色已连接、灰色未连接）及打包 `.ico`。
- `docs/`：协作总览与变更规格（`CHANGE-*.md`），`docs/references/` 存放只读参考输入。
- `tasks/`：子任务单与交接记录。
- `work/`：按任务隔离的中间脚本与草稿（已加入 `.gitignore`，不入库）。
- `dist/`：构建与发布产物（已加入 `.gitignore`，不入库）。

## 构建与发布
- 云端构建与发布：由 GitHub Actions 执行（`.github/workflows/ci.yml` 负责推送/PR 检查，`.github/workflows/release.yml` 负责 `v*` 标签自动构建、发布 GitHub Release 与推送华为云 SWR 镜像）；本机不再保留 `.toolchain/` 与 `dist/`。
- 构建目标（在有 Go 环境的 Runner/本机上）：`make` 构建 Windows 产物、`make linux` 构建 Linux 产物、`make release` 生成 Windows zip、Linux tar.gz、`docker-compose.yml` 与 `SHA256SUMS`。
- 验收基线：`make test`（本机/Windows/Linux `go vet` + 全量 `go test`）、`-race` 测试、`gofmt -l` 无输出、配置页 JS 通过 `node --check`。
