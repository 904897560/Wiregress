# Wiregress 关键决策记录

本文件汇总项目长期口径；早期背景另见 [docs/设计记录.md](/Users/hollis/Documents/ChatGPT/Wiregress/docs/设计记录.md)。

| 序号 | 决策 | 结论与理由 | 来源 |
|---|---|---|---|
| D01 | 技术栈与无驱动路线 | Go + `wireguard-go` + gVisor `netstack`，`CGO_ENABLED=0` 交叉编译 Windows GUI；不装 wintun、不需要管理员权限、不改系统路由。 | [SPEC.md](/Users/hollis/Documents/ChatGPT/Wiregress/SPEC.md) |
| D02 | 协作开发流程 | 需求与变更先写 `docs/CHANGE-*.md`，交给 Claude Code 实现，再由 Codex 独立复核测试与代码后提交。 | [AGENTS.md](/Users/hollis/Documents/ChatGPT/Wiregress/AGENTS.md) |
| D03 | 工具链隔离 | 便携版 Go 1.27.5 与缓存放在项目内 `.toolchain/`（`.gitignore` 忽略），通过 `source scripts/env.sh` 启用，不污染系统环境。 | `3e03c3f` |
| D04 | 命名与许可证 | 项目定名 `Wiregress`（避开已有 `wgproxy`/`wiregate` 及 WireGuard 商标）；开源许可证采用 `Apache-2.0`，发布包附带 `LICENSE`、`NOTICE`、`THIRD_PARTY_LICENSES.txt`。 | `0388741`, `eb17b65`, `60d640f` |
| D05 | 文档语言 | 仓库根目录 `README.md` 默认英文，中文版为 `README-CN.md`，顶部互相链接；界面文案仍为中文，英文文档括注中文原文。 | `34ba6d4` |
| D06 | 代理认证默认关闭 | 代理用户名与密码默认留空（不认证，不自动生成密码）；必须同时填写或同时留空。 | [docs/CHANGE-auth-optional.md](/Users/hollis/Documents/ChatGPT/Wiregress/docs/CHANGE-auth-optional.md) |
| D07 | Console 协议与会话 | 基础 Telnet 协商 + `IAC BRK`，不做 RFC2217 与流控；支持多 COM 口映射，同口多人共享会话（带 4 KiB 回放），首连打开、末断关闭。 | [docs/CHANGE-console.md](/Users/hollis/Documents/ChatGPT/Wiregress/docs/CHANGE-console.md) |
| D08 | Sidecar 优先级 | 优先读取 exe 同目录 `wiregress.conf`；若存在但无效直接报错，不静默回退到其他 `*.conf`。仅在不存在 `wiregress.conf` 时按文件名排序取首个有效 `*.conf`。有效配置启动即自动连接。 | [docs/CHANGE-sidecar-remote-admin.md](/Users/hollis/Documents/ChatGPT/Wiregress/docs/CHANGE-sidecar-remote-admin.md) |
| D09 | 远程管理与 Shell 认证 | 复用 WireGuard 配置中任意 `[Peer]` 的 `PresharedKey` 作为凭据；认证逻辑统一在 `internal/auth`，远程管理与 Telnet Shell 共用同一 IP 失败限速器（1 分钟 5 次锁 5 分钟）。 | [docs/CHANGE-sidecar-remote-admin.md](/Users/hollis/Documents/ChatGPT/Wiregress/docs/CHANGE-sidecar-remote-admin.md), [docs/CHANGE-httpfiles-shell.md](/Users/hollis/Documents/ChatGPT/Wiregress/docs/CHANGE-httpfiles-shell.md) |
| D10 | 热更新顺序 | 仅 `WGConfig` 变化时重连隧道；其余端口/监听变更一律"先开新监听、全部成功再关旧监听"，规避 gVisor `netstack` 端口占用无法回滚的问题（代价是不能单次保存对调端口）。 | [docs/CHANGE-hot-apply.md](/Users/hollis/Documents/ChatGPT/Wiregress/docs/CHANGE-hot-apply.md) |
| D11 | 文件服务安全边界 | FTP 与 HTTP 文件服务默认关闭，共用根目录/监听地址/只读开关；统一通过 `os.OpenRoot` 防路径穿越，且 exe 目录下 `*.conf`（含链接）一律隐藏拒绝访问，避免泄露明文私钥。 | [docs/CHANGE-nic-ftp.md](/Users/hollis/Documents/ChatGPT/Wiregress/docs/CHANGE-nic-ftp.md), [docs/CHANGE-httpfiles-shell.md](/Users/hollis/Documents/ChatGPT/Wiregress/docs/CHANGE-httpfiles-shell.md) |
| D12 | 图标源文件 | 图标以 Figma 组件（224 圆角裁剪透明导出）为唯一真源，PNG/SVG/`.ico`/`.syso` 由其派生。 | `db4d738` |
