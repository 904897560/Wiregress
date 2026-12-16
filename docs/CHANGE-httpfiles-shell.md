# 变更：HTTP 文件服务 + Telnet Shell，版本 0.5.0

两项默认关闭；修改其配置走 `Service.Apply` 热更新（先开新监听、成功后关旧的），reconnected=false。

## 1. HTTP 文件服务（internal/httpfiles）
- 配置：`Settings.HTTPFiles{Enabled bool; Port int}`，落盘 `http_files`，默认 `{false, 8000}`，旧配置缺字段填默认值。根目录、监听地址、只读沿用 `ftp` 段的 `root`、`listen`、`read_only`（EffectiveRoot 同 FTP）。
- 校验（enabled 且 ftp.listen 含 tunnel 时）：端口不能与 SOCKS、HTTP 代理、console、remote_admin、FTP 控制端口冲突，也不能落在 FTP 被动端口范围内；FTP 的校验相应也要检查与 http_files 端口冲突。root 存在且为目录（enabled 时）。
- 服务：`http.Server` + 自己的 Handler，所有文件访问通过 `os.OpenRoot`。URL 路径先 `url.PathUnescape`/`path.Clean`，拒绝逃逸。
  - GET/HEAD 文件：`http.ServeContent`（Range、If-Modified-Since）。
  - GET 目录：简单 HTML 列表（名称、大小、修改时间，HTML 转义；目录链接以 / 结尾），页面底部有 multipart 上传表单（只读时不显示）；无 JS。目录 URL 不以 / 结尾时 301 重定向。
  - PUT /路径：上传到该路径。POST 到目录：multipart 表单字段 `file`（可多个）上传到该目录，完成后 303 跳回目录。文件名只取 base，拒绝空名、`.`、`..`、含 `/` 或 `\`。
  - 上传先写同目录临时文件（`.wiregress-upload-*`，列表中隐藏），写完 rename 覆盖；中途出错删除临时文件。父目录不存在 409。PUT 成功新建 201、覆盖 204。
  - 只读模式：PUT/POST 403。其他方法 405。
  - exe 目录（Service.ExeDir）下 `*.conf`（不区分大小写，同 FTP 的判定，包括指向它的链接）不出现在列表，任何访问 404，上传到该名也 403。
  - 不认证，不受 ACL 约束。日志：远端地址、方法、路径、状态码、字节数。
- 监听：和 FTP 一样，tunnel → 每个隧道 IP（netstack），其他地址 → 系统 net。`Status` 增加 `HTTPFiles{Listen []string; LastError string}`。

## 2. 认证抽取（internal/auth）
- 从 `internal/ui/remote.go` 抽出：`PSKSet(wgconfig string) [][]byte`、`VerifyPSK(input string, psks [][]byte) bool`（现有常量时间逻辑）、`Limiter`（按 IP：1 分钟内失败 5 次锁定 5 分钟；`Locked(ip, now) bool`、`Fail(ip, now) (lockedNow bool)`、`Success(ip)`；时间可注入）。
- 远程管理和 Shell 共用同一个 Limiter 实例（由 main/App 创建并注入 Service 和 ui）。远程管理现有测试保持通过。

## 3. Telnet Shell（internal/shell）
- 配置：`Settings.Shell{Enabled bool; Port int; Program string; MaxSessions int; IdleTimeoutMin int}`，落盘 `shell`，默认 `{false, 2323, "powershell", 5, 30}`。Program 只能 powershell/cmd；MaxSessions 1–50；IdleTimeoutMin 1–1440。端口只监听隧道 IP，不能和其他隧道端口（SOCKS、HTTP 代理、console、remote_admin、FTP 控制和被动范围（FTP 监听含 tunnel 时）、http_files（监听含 tunnel 时））冲突。
- 接口：`type Spawner interface{ Spawn(program string, dir string, cols, rows int) (Process, error) }`，`type Process interface{ io.ReadWriteCloser; Resize(cols, rows int) error; Wait() error; Kill() error }`。
- Windows 实现（build tag windows）：ConPTY——创建两对管道，`CreatePseudoConsole`，`InitializeProcThreadAttributeList` + `PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE`，`CreateProcess`（`EXTENDED_STARTUPINFO_PRESENT`，`CREATE_SUSPENDED`），先放入 Job Object（`JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`）再 ResumeThread；命令行 `powershell.exe -NoLogo` 或 `cmd.exe`（用 `%SystemRoot%\System32` 下的绝对路径，PowerShell 路径为 `%SystemRoot%\System32\WindowsPowerShell\v1.0\powershell.exe`）；工作目录 exe 目录；Close 时关闭 ConPTY、管道和 Job 句柄。PowerShell 输出编码：启动参数加 `-NoExit -Command "[Console]::OutputEncoding=[Text.Encoding]::UTF8"`；cmd 加 `/K chcp 65001>nul`。
- 非 Windows：Spawn 返回"仅支持 Windows"。
- 会话流程：
  1. 超过 MaxSessions：发 `\r\nWiregress: 会话数已达上限\r\n` 后断开。
  2. 发送协商：`IAC WILL ECHO`、`WILL SGA`、`DO SGA`、`WILL BINARY`、`DO BINARY`、`DO NAWS`。
  3. 认证（60 秒超时）：Limiter 锁定时提示后断开；配置无 PSK 时发"当前配置没有 PresharedKey，无法登录"后断开；否则提示 `PresharedKey: `，不回显，读到 CR/LF 为止（支持退格），VerifyPSK；失败提示并 Fail（最多重试 3 次再断开，锁定则断开），成功 Success。
  4. Spawn（尺寸用已收到的 NAWS，默认 120x30），桥接：输入经 Telnet 过滤（复用 console 的 IAC 状态机，需扩展以解析 NAWS 子协商 `IAC SB NAWS w1 w0 h1 h0 IAC SE`，回调 Resize），`CR LF` 和 `CR NUL` 都转为 `CR`；输出 0xFF 转义。
  5. 空闲：客户端超过 IdleTimeoutMin 没有输入就发提示并断开（Shell 输出不重置）。进程退出则断开；连接断开则 Kill 进程。
- Server：`Serve(l)`、`Close(msg)`（发提示断开所有会话）、`Status()`（会话数）。日志：登录成功/失败/锁定、会话开始/结束（远端地址、时长）；不记录输入输出和 PSK。
- PSK 来源：Service 每次认证时从当前已应用设置的 WGConfig 取 PSKSet。
- Apply：Shell 配置任何变化时，关闭旧 Server（会话收到"Shell 配置已修改，连接已断开"），按新配置启动（端口相同则复用监听器）。`Status` 增加 `Shell{Listen []string; Sessions int; LastError string}`。

## 4. 界面
- 原"FTP 服务"区块改名"文件服务（FTP / HTTP）"：FTP 开关+端口、HTTP 开关+端口，共用监听地址、根目录、只读、被动端口（标注仅 FTP）。提示补充 HTTP 示例。
- 新增"Telnet Shell"区块：开关、端口、程序（PowerShell/CMD）、最大会话数、空闲超时（分钟），警告文字："能通过认证的人可以以当前 Windows 用户身份执行任意命令。拿到 conf 文件的人知道 PresharedKey。"配置无 PSK 时提示无法登录。
- 状态区和 `api/status` 增加 `http_files`、`shell`。遵守 CSP。

## 5. 文档与版本
- 中英文 README 新增"HTTP 文件服务"（`copy http://<地址>:8000/firmware.bin flash:`、`curl -T file http://<地址>:8000/`、`curl -O`、浏览器上传；明文、匿名读写、.conf 隐藏、防火墙弹窗）和"Telnet Shell"（`telnet <隧道IP> 2323`、PSK 登录、与远程管理共享限速、只监听隧道 IP、以当前用户身份执行任意命令的风险、需要支持 NAWS/UTF-8 的客户端、仅 Windows）两节。
- SPEC、CHANGELOG（`## [0.5.0] - 2026-12-16`）、`VERSION`=0.5.0、两个 winres.json `0.4.0.0`→`0.5.0.0`。

## 6. 测试
- httpfiles（临时目录，127.0.0.1）：GET、Range、HEAD、目录列表、目录 301、中文文件名；PUT 201/204、multipart 多文件、失败不留临时文件（模拟中断的请求体）、父目录不存在 409；只读 403；`../`、`%2e%2e/`、符号链接逃逸无效；.conf 隐藏和 404/403；临时文件不在列表。
- auth：VerifyPSK、Limiter 锁定和恢复（注入时间）。
- shell（假 Spawner，进程用管道模拟 echo）：协商字节；PSK 正确进入、错误拒绝、3 次错误断开；Limiter 与远程管理共享（用同一个实例测试锁定互通）；无 PSK 提示断开；认证超时；NAWS 触发 Resize（包括认证前收到的 NAWS 用于 Spawn 尺寸）；CR 转换；IAC 过滤；输出 0xFF 转义；最大会话数；空闲超时（可注入较短时间）；进程退出断开；断开时 Kill；日志不含输入内容。
- config：默认值、旧配置兼容、各类端口冲突（含 FTP 被动范围、http_files）。
- service：经 netstack 隧道 HTTP 上传下载，同时 127.0.0.1 上传下载；经隧道连 Shell（假 Spawner）完成认证和收发；只改这两项 reconnected=false；关闭后端口拒绝；Shell 配置变化时旧会话收到提示。
- ui：远程管理测试继续通过；`api/status` 含新字段；保存读回。
- `-race`：httpfiles、shell、auth、service、ui。

## 7. 验收
`go vet ./...`、`GOOS=windows CGO_ENABLED=0 go vet ./...`、`go test -count=1 ./...`、`gofmt -l` 无输出、`make release` 通过。最后输出改动的文件、测试结果、已知限制。
