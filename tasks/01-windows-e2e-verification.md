# 任务 01：Windows 真机端到端验收（v0.5.0）

## 状态
- 待执行（需在真实 Windows 机器 + 真实 WireGuard 中转服务器上实测；按 AGENTS.md，未经用户确认不主动连接远端设备）

## 验收清单
1. **基础运行与托盘**
   - 双击 `dist/wiregress.exe`：单实例互斥生效、无控制台黑窗、桌面与托盘图标无白边。
   - 托盘状态切换（未握手灰色箭头 -> 已握手青色箭头）、开机自启写入 `HKCU\...\Run`、DPAPI 落盘加密与重启恢复。
2. **免配置上线与远程管理**
   - 同目录放 `wiregress.conf` 双击自动上线，不弹浏览器。
   - 远端经隧道访问 `http://<隧道IP>:9090/`，用 `PresharedKey` 登录；修改代理/Console/FTP/HTTP/Shell 验证热更新不重连隧道。
3. **代理与网卡信息**
   - 远端通过 `socks5h://<隧道IP>:1080` 与 HTTP 代理访问现场管理网设备及 Web 页面。
   - 展开配置页"本机网卡"卡片，核对 Up/Down、IP、网关、DNS、DHCP 与 Windows 实际配置一致。
4. **Console over Telnet**
   - 接 USB 转串口线，点击刷新确认列出友好名称与 VID/PID；远端 `telnet <隧道IP> 2001` 登录交换机，测试多人共享、`IAC BRK`、拔线提示与重插恢复。
5. **FTP / HTTP 文件服务**
   - 监听本机网卡与 `tunnel`，记录 Windows 防火墙弹窗行为；交换机用 `copy http://` 和 `copy ftp://` 拉取文件；浏览器上传文件；确认 exe 目录下 `*.conf` 被隐藏。
6. **Telnet Shell**
   - 分别用 PowerShell 和 CMD 连接 `telnet <隧道IP> 2323`，验证 PSK 登录与限速互通、中文输出、窗口缩放（NAWS），断连后在任务管理器确认无残留子进程。

## 关联产物
- 发布包：`dist/wiregress-0.5.0-windows-amd64.zip`（本地构建产物，未入 git）
- GitHub Release：`https://github.com/904897560/Wiregress/releases/tag/v0.5.0`

## 交接备注
- 实测中发现的问题按 `docs/CHANGE-*.md` 流程修复，并在本任务单与 [docs/STATUS.md](/Users/hollis/Documents/ChatGPT/Wiregress/docs/STATUS.md) 更新结论。
