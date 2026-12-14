# 变更：Console over Telnet（COM 口映射为隧道内 Telnet 端口），版本 0.2.0

## 目标
在隧道 IP 上为每个启用的 COM 口映射监听一个 TCP 端口，协议用基础 Telnet 协商。远端用普通 telnet、SecureCRT 或 PuTTY 就能登录现场设备的 console。配置页列出 Windows 上的 COM 口供选择，可设置波特率等参数。支持多个映射，同一个口多人共享会话。

## 1. 串口库
- 使用 `go.bug.st/serial`。Windows 上用 `go.bug.st/serial/enumerator.GetDetailedPortsList` 获取端口名、友好名称（Product）、VID/PID、是否 USB；非 Windows 平台用 `serial.GetPortsList`，用 build tag 隔离。
- 所有平台必须保持 `CGO_ENABLED=0` 可构建（darwin 上的 enumerator 依赖 cgo，所以非 Windows 不要 import enumerator）。
- 在 `internal/console` 里定义接口，测试用假端口替换：
  ```go
  type Port interface { io.ReadWriteCloser; Break(time.Duration) error }
  type Opener func(name string, p Params) (Port, error)
  type Lister func() ([]PortInfo, error) // PortInfo{Name, Description, VID, PID string; USB bool}
  ```

## 2. 配置（internal/config）
- `Settings` 新增 `Consoles []ConsoleMapping`，落盘字段 `consoles`：
  - `Enabled bool`、`Port string`（如 `COM3`）、`TCPPort int`
  - `Baud int`：默认 9600，任意正整数，上限 4000000
  - `DataBits int`：5–8，默认 8
  - `Parity string`：none/odd/even/mark/space，默认 none
  - `StopBits string`："1"/"1.5"/"2"，默认 "1"
- 零值字段在加载时填默认值。旧配置文件没有该字段时按空列表处理。
- Validate：对已启用和未启用的映射都检查参数范围；Port 不能为空；TCP 端口 1–65535；不能和 SOCKS/HTTP 端口冲突；映射之间 TCP 端口不重复；同一个 COM 口（不区分大小写）不能出现两次。错误信息用中文，并指出是第几条映射。

## 3. Telnet 层（internal/console）
- 连接建立后服务端发送 `IAC WILL ECHO`、`IAC WILL SGA`、`IAC DO SGA`、`IAC WILL BINARY`、`IAC DO BINARY`。对客户端的 DO/DONT/WILL/WONT 不再回应（避免协商循环），也不必维护选项状态。
- 输入方向（客户端→串口）：用状态机过滤 IAC 命令（含跨读边界的情况）和子协商 `IAC SB ... IAC SE`；`IAC IAC` 还原为 0xFF；`CR NUL` 还原为 CR（`CR LF` 原样保留）；收到 `IAC BRK`（243）时调用 `Port.Break(250ms)`。
- 输出方向（串口→客户端）：0xFF 转义成 `IAC IAC`。
- 不实现 RFC2217。不做换行转换和本地行编辑。

## 4. 会话模型（多人共享）
- 每个映射一个 Hub。第一个远端连接时打开 COM 口，最后一个断开后关闭 COM 口。
- 串口输出广播给所有连接；所有连接的输入都写入串口（串口写入加锁，按块写入）。
- 新连接加入时：先发送协商字节，再回放最近 4 KiB 原始输出（经过转义），然后发送一行提示：`\r\nWiregress: COM3 9600 8N1，当前 2 人在线\r\n`（UTF-8）。
- 每个连接一个有界发送队列（例如 256 块）；队列满了就断开该连接并记日志，不阻塞串口读取和其他连接。
- 打开 COM 口失败：向这个连接发送 `\r\nWiregress: 打开 COM3 失败: <错误>\r\n` 后断开，并记为该映射的最近错误。
- 串口读出错（如 USB 拔出）：向所有连接发送错误提示后全部断开，关闭端口，记最近错误；之后的新连接会重新尝试打开。
- 日志记录连接、断开事件，带远端地址和 COM 口。
- 状态：每个映射提供 `Listen`（监听地址列表）、`Port`、`Open bool`、`Clients int`、`RxBytes`（串口→网络）、`TxBytes`（网络→串口）、`LastError string`。

## 5. 服务生命周期（internal/service）
- console 监听和代理一样在 `Service.Start` 中通过 `tnet.ListenTCP` 只监听在隧道 IP 上，只启动 `Enabled` 的映射；`Stop` 时关闭监听、断开所有 console 连接并关闭串口。启动失败时和代理一样整体回滚。
- `Service` 增加可注入的 `SerialOpener` 和 `SerialLister`（默认用真实实现），供测试使用。
- console 不受出站 ACL 约束，不做认证。
- 保存配置沿用现有自动重连。

## 6. 界面和接口（internal/ui）
- 新增 `GET api/serial-ports`，返回 `{"ports":[{"name":"COM3","description":"USB Serial Port (COM3)","vid":"0403","pid":"6001","usb":true}]}`；列举失败返回 200 加 `error` 字段和空列表。App/Web 支持注入假的 Lister。
- `api/state` 和 `api/save` 读写 `consoles`。
- `api/status` 增加 `consoles` 数组，字段见第 4 节。
- 配置页新增 "Console 映射" 区块：
  - 映射列表，每行：启用开关、COM 下拉框（使用 `<input list>` + `<datalist>`，允许手填未列出的端口）、"刷新"按钮、TCP 端口、波特率（datalist 常用值 1200/2400/4800/9600/19200/38400/57600/115200，允许手填）、数据位、校验、停止位、删除按钮。
  - "添加映射" 按钮：默认端口从 2001 起取未用的最小值，参数 9600 8N1。
  - 提示文字："未启用认证，VPN 内任何主机都可以连接这些端口。多人同时连接时共享同一会话，输入会互相干扰。"
- 状态区为每个映射显示：监听地址、COM 口是否打开、在线人数、收发字节、最近错误。
- 遵守现有 CSP，不引入外部资源。

## 7. 文档和版本
- 中英文 README：把 Console over Telnet 从"计划中的功能"移到正式功能，增加配置说明和使用示例 `telnet 10.8.0.4 2001`，说明多人共享时输入会互相干扰、发送 break 的方法（telnet 中 `Ctrl+]` 后输入 `send brk`），已知限制里写：不支持流控（RTS/CTS、XON/XOFF）、不支持 RFC2217 远程改参数、实际串口只在 Windows 真机上验证。英文 README 提到界面文字时附中文原文。
- SPEC.md：更新第 13 条（不做的内容）和功能、验收部分。
- `VERSION` 改为 `0.2.0`；两个 winres.json 中的 `0.1.1.0` 改为 `0.2.0.0`。
- CHANGELOG 新增 `## [0.2.0] - 2026-12-14` 条目。
- `scripts/third_party_licenses.sh` 应自动包含新依赖，确认 `go.bug.st/serial` 及其间接依赖都有许可证文件。

## 8. 测试
- console 单元测试：IAC 过滤和转义、跨读边界的 IAC、`CR NUL`、`IAC BRK` 触发 break、子协商被丢弃；用假串口测试广播、多人同时输入、回放缓冲、最后一人离开后关闭串口、打开失败提示、读出错后断开所有连接且下次可重新打开、慢连接被断开不影响其他人。
- config 测试：默认值、旧配置兼容、端口冲突（与代理、映射之间）、重复 COM 口、参数取值范围。
- web 测试：`api/serial-ports` 返回格式（注入假 Lister）、保存 console 配置后能读回、status 包含 consoles。
- 集成测试：`TestEndToEnd` 新增子测试，通过 netstack 隧道连接 console 端口（底层是假串口），验证连接时的协商字节、双向数据、两个客户端共享会话。
- 用 `-race` 跑一遍 `./internal/console` 和 `./internal/service`。

## 9. 验收
`go vet ./...`、`GOOS=windows CGO_ENABLED=0 go vet ./...`、`go test -count=1 ./...`、`gofmt -l` 无输出、`make release` 全部通过。最后输出改动的文件、测试结果和已知限制。
