# Wiregress 当前状态

最后更新：2026-12-21

## 当前版本与仓库状态
- 当前版本：`0.5.1`（[VERSION](../VERSION)），已包含 Linux x86_64 静态构建与容器化部署支持。
- 已发布 GitHub Releases：
  - `v0.5.1`（Latest）：Linux x86_64 静态构建、Docker 镜像与 `docker-compose.yml`（公开镜像托管于华为云 SWR）。
  - `v0.5.0`：HTTP 文件服务 + Telnet Shell（ConPTY + PSK 认证）。
  - `v0.4.0`：本机网卡信息卡片 + 匿名 FTP 服务器。
  - `v0.3.0`：Sidecar 自动上线 + PSK 远程管理 + 保存按需热更新。
  - `v0.2.0`：Console over Telnet。
  - `v0.1.1`：首个正式版（Apache-2.0），取代已撤回的 `v0.1.0`。
- 变更规格记录：`docs/CHANGE-*.md` 共 9 份，均已实现并合入 `main`。

## 已验证项
- macOS 交叉编译 `windows/amd64`、`linux/amd64`（`CGO_ENABLED=0`）与 `go vet`（本机 + Windows + Linux 目标）全部通过。
- `linux/amd64` Docker 镜像构建并通过容器内 `-version` 冒烟与 `docker compose config -q` 校验；华为云 SWR 仓库 `swr.cn-north-4.myhuaweicloud.com/infrawaves/wiregress` 已验证支持匿名公开拉取（HTTP 200）。
- 全量单元测试、netstack 双端集成测试、`httpfiles`/`shell`/`auth`/`ftpd`/`console`/`service`/`ui` 的 `-race` 测试均已通过。
- 配置页前端脚本已通过 `node --check`。
- 图标在 Figma 中已改为 224 圆角裁剪导出，透明背景无白边。

## 未验证项与已知风险
- **Windows 真机尚未完整实测**：以下 Windows 专有能力目前仅通过交叉编译与 `go vet`，需要真机验证：
  - 托盘菜单与状态图标切换、DPAPI 加解密、开机自启注册表写入、单实例互斥量、旧版 `wgproxy` 配置迁移。
  - 真实 USB 转串口 COM 口枚举、串口读写、`IAC BRK`、拔线重连。
  - `GetAdaptersAddresses` 网卡详情展示、FTP/HTTP 监听本机网卡时的 Windows 防火墙弹窗。
  - ConPTY + Job Object 启动 PowerShell/CMD、UTF-8 中文输出、NAWS 窗口缩放与断连清理进程树。
  - 现场交换机实际经 HTTP/FTP 拉取镜像与上传文件。
- **发布方式**：目前所有 Release zip 均在本机打包上传，尚未配置 GitHub Actions 自动构建发布。
- **已知限制**：详见 [CHANGELOG.md](../CHANGELOG.md) 各版本小节（无 UDP ASSOCIATE、远程管理/FTP/HTTP/Telnet 均为明文、热更新不能单次保存对调端口等）。

## 下一步待办
- 在真实 Windows 机器与中转服务器上做一轮端到端实测，见 [tasks/01-windows-e2e-verification.md](../tasks/01-windows-e2e-verification.md)。
- 按需评估后续增强：GitHub Actions 自动构建发布、Endpoint 域名重解析、连接空闲超时等。
