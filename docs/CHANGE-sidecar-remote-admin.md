# 变更：exe 同目录配置自动上线 + 带认证的隧道远程管理，版本 0.3.0

## 1. 同目录配置文件（sidecar）
- 新增 `internal/config` 中可测试的函数，例如 `ImportSidecar(exeDir string, s *Settings) (SidecarResult, error)`：
  - 查找顺序：先找 exeDir 下文件名为 `wiregress.conf` 的文件（不区分大小写）。找不到时，把 exeDir 下所有 `*.conf`（不区分大小写，不递归）按文件名排序，用第一个能通过 `wgconf.Parse` 的文件。
  - 读取时去掉 UTF-8 BOM，CRLF 正常处理。
  - 结果里返回：使用的文件路径、被跳过的文件及原因、是否导入、是否找到有效文件。
  - 新增落盘字段 `sidecar_hash`（文件内容 SHA-256 的 hex）。哈希与记录不同时，把文件内容写入 WGConfig 并更新 sidecar_hash，由调用方保存（WGConfig 照常用 platform.Protect 加密）。哈希相同则不覆盖 WGConfig。
  - 所有候选文件都无效时返回错误，Settings 保持不变。
  - 不删除、不修改配置文件。
- `cmd/wiregress` 与 `cmd/wiregress-cli`：使用默认配置路径时（cli 没指定 -config 时），以 `os.Executable()` 解析符号链接后的目录调用它。日志记录使用的文件和跳过的文件（不记录内容）。
- 找到有效文件时：每次启动都自动连接，忽略 AutoConnect；GUI 不在首次运行时自动打开浏览器。
- 所有候选都无效时：日志记错误；托盘弹出提示（systray 不支持气泡就在托盘提示/菜单状态中显示）；`api/status` 增加 `sidecar_error` 字段，配置页状态区显示；然后按原逻辑启动。
- `api/status` 另增加 `sidecar_file`（使用的文件名，仅文件名不含目录）。

## 2. 远程管理监听
- 配置新增 `remote_admin`（bool，默认 true；旧配置文件缺这个字段时按 true）和 `remote_admin_port`（默认 9090）。Validate：端口 1–65535，不能与 SOCKS、HTTP、任何 console 的 TCP 端口冲突（已启用或未启用的 console 都检查）。
- `service.Service` 增加可注入的 `AdminHandler http.Handler`。`Start` 时若 `remote_admin` 为 true 且 AdminHandler 非 nil，通过 `tnet.ListenTCP` 只在隧道 IP 上监听，用 `http.Server`（合理的 ReadHeaderTimeout 等）提供服务；失败时与代理一样整体回滚；`Stop` 关闭。不受出站 ACL 约束。Status 增加远程管理监听地址列表，例如 `http://10.8.0.4:9090/`。

## 3. 远程管理认证（internal/ui）
- `ui.Web` 增加远程模式（同一套路由，独立实例或参数区分），供 AdminHandler 使用。远程模式：
  - 路径不带 token，直接 `/`、`/api/...`、`/favicon.png`。
  - Host 必须等于请求实际到达的本地地址（`r.Context().Value(http.LocalAddrContextKey)` 的 IP:port；IPv6 用方括号形式），否则 403。
  - POST 必须 `Content-Type: application/json`（否则 415），并且必须带 `Origin`，其 host 必须等于 Host（否则 403）。
  - 未登录时只允许 `GET /`、`POST api/login`、`GET favicon.png`、`GET api/auth`（返回 `{"logged_in":bool,"psk_available":bool}`）；其他返回 401。
- 凭据：当前 WGConfig 中任意一个 [Peer] 的 PresharedKey。输入值去空白后 base64 解码为 32 字节，与每个 PSK 做 `subtle.ConstantTimeCompare`（遍历全部，不提前退出）。没有任何 PSK 时 `api/login` 返回 403，`api/auth` 的 psk_available 为 false，首页显示"当前 WireGuard 配置没有 PresharedKey，无法远程登录"，并在远程模式启动或首次请求时记一条日志。
- 会话：登录成功生成 32 字节随机值（hex）作为 cookie `wiregress_session`，属性 `HttpOnly; SameSite=Strict; Path=/`（不设 Secure，因为是 HTTP）。服务端内存保存，空闲 12 小时过期（每次有效请求刷新）。`POST api/logout` 删除会话并清 cookie。时间来源可注入，便于测试过期。
- PSK 变化：保存配置（本机或远程）后，如果 PSK 集合变化，清空所有会话。
- 限速：按远端 IP，1 分钟内失败 5 次后锁定 5 分钟，锁定期间 `api/login` 返回 429（即使密码正确）。成功登录清零该 IP 的失败计数。
- 日志：登录成功、失败、锁定、登出，以及每个修改类请求（save/connect/disconnect 等 POST），记录远端地址和接口名，不记录 PSK 或请求体。
- `api/state` 增加 `remote: true/false`。远程模式下 state 里的密钥同样显示为 `<unchanged>`，不回显。
- 本机配置页保持 127.0.0.1 + token，不需要登录，行为不变。

## 4. 页面（index.html，本机和远程共用）
- 启动时：远程模式（无 token 路径，或先 GET api/auth）未登录则显示登录界面：PSK 输入框（type=password）、登录按钮、错误提示（401/403/429 分别提示）。psk_available=false 时显示提示文字不显示输入框。
- 远程模式登录后：顶部常驻警告"这是远程管理页面。修改 WireGuard 配置或断开连接后，可能失去远程访问，只能请现场恢复。"；点"断开"或保存时 WireGuard 配置有改动则先 `confirm`；增加"退出登录"按钮。
- 保存触发重连：前端请求失败后每 2 秒轮询 `api/status`，最多 60 秒，期间显示"正在重连…"；收到 401 回到登录页；恢复后刷新数据。
- 本机页面新增"远程管理"区块：开关、端口、远程访问地址（来自 status）、配置中是否有 PresharedKey（没有时提示"没有 PresharedKey，远程管理无法登录"）。
- 状态区显示 sidecar_file 和 sidecar_error。
- 遵守现有 CSP，不引入外部资源。

## 5. 托盘
- 菜单增加一行远程管理地址（只显示，连接后才有）；有 sidecar 错误时状态行或提示中体现。

## 6. 文档和版本
- 中英文 README 新增"免配置分发"（把 `wiregress.exe` 和 `wiregress.conf` 放入同一目录/zip 发给现场，双击即上线；查找顺序；哈希不变不覆盖本机修改；有有效文件就自动连接）和"远程管理"（访问 `http://<隧道IP>:9090/`，用 PresharedKey 登录，全部权限，会话 12 小时，限速规则，没有 PSK 无法登录，需要在中转服务器给 peer 配 PresharedKey）两节。英文 README 提到界面文字附中文原文。
- 安全提示补充：conf 文件含明文私钥只发给可信的人；拿到 conf 的人知道 PSK 也能登录远程管理；建议中转服务器防火墙只允许二线工程师地址访问 9090；远程管理是隧道内 HTTP，没有 TLS。
- SPEC.md、CHANGELOG（`## [0.3.0] - 2026-12-14`）、`VERSION`=0.3.0、两个 winres.json 的 `0.2.0.0` 改为 `0.3.0.0`。

## 7. 测试
- sidecar：优先 wiregress.conf（含大小写变体）；无 wiregress.conf 时按名排序选第一个有效文件并跳过无效文件；无 conf 不做事；哈希不变不覆盖本机修改；内容变化重新导入；全部无效时 Settings 不变并返回错误；CRLF 和 BOM。
- config：remote_admin 默认值；旧配置兼容（缺字段时 true/9090）；端口冲突（SOCKS/HTTP/console）。
- 认证：正确 PSK 登录（多 peer 任一）；错误 PSK 失败；第 6 次返回 429；锁定期正确密码也 429；无 PSK 时 login 403 和提示；未登录 401；会话过期（注入时间）；PSK 变化后会话失效；POST 缺 Origin 或错 Origin 403；Host 不匹配 403；本机模式仍需 token；state 不回显密钥。
- 集成：TestEndToEnd 新增子测试，经 netstack 隧道访问远程管理端口：未登录 401、登录、修改 ACL 后读回；remote_admin=false 时连接被拒绝。
- `-race` 跑 `./internal/service` 和 `./internal/ui`。

## 8. 验收
`go vet ./...`、`GOOS=windows CGO_ENABLED=0 go vet ./...`、`go test -count=1 ./...`、`gofmt -l` 无输出、`make release` 通过。最后输出改动的文件、测试结果和已知限制。
