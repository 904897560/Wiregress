# 变更：保存配置时按需热更新，只有 WireGuard 配置变化才重连（并入 0.3.0）

## 现状
`App.Save` 在运行中会 `Svc.Stop()` 再 `Start()`，即使只改了代理、ACL、Console 或远程管理，也会断开隧道和所有连接。

## 目标
运行中保存配置时：
- `WGConfig` 内容变化（按 `wgconf.Parse` 后的规范化结果或原文比较均可，原文去 BOM/首尾空白后比较即可）→ 和现在一样整体重连。
- 否则不重启隧道，只更新受影响的部分。

## 1. Service.Apply
新增 `func (s *Service) Apply(ctx context.Context, set *config.Settings) (reconnected bool, err error)`：
- 未运行：返回 (false, nil)，不做事。
- WGConfig 变化：Stop + Start，返回 (true, err)。
- 否则按组件比较新旧设置（Service 内部保存上次应用的 Settings 副本）：
  1. **ACL**：变化时原地替换（`acl.Dialer` 持有的规则用 `atomic.Pointer` 或加锁替换）。只影响之后新建的出站连接，已有连接不断开。
  2. **代理认证**（用户名/密码）：变化时原地替换 socks5.Server 和 httpproxy.Server 的凭据（加锁或 atomic），只影响新连接。
  3. **代理端口**：SOCKS 或 HTTP 端口变化时，只关闭该代理在旧端口上的监听器（不关闭已建立的代理连接），在新端口上监听。为此代理服务器需要支持"关闭某个监听器而不关闭整个服务"：Service 自己持有每个监听器，按端口关闭监听器即可，不要调用 Server.Close()。
  4. **Console 映射**：以映射的全部字段（Port、TCPPort、Baud、DataBits、Parity、StopBits、Enabled）作为键比较。完全相同的映射保留原 Hub 和其上的会话；被删除、被禁用或任一字段变化的映射，关闭其监听器和 Hub（断开该映射的会话，提示用户：`\r\nWiregress: 映射配置已修改，连接已断开\r\n`）；新增或变化后的映射新建 Hub 并监听。
  5. **远程管理**：`remote_admin` 或 `remote_admin_port` 变化时，关闭旧监听器并按新设置监听（关闭后服务器可以复用，或新建 http.Server）。远程管理会话（cookie）由 ui 保存，不受影响。
  6. 其他字段（AutoConnect、sidecar_hash 等）不触发任何动作。
- 顺序与失败处理：先关闭需要变化的旧监听器，再打开新监听器。任何一个新监听器打开失败：关闭本次新开的监听器，按旧设置重新打开刚才关闭的监听器（Console 变化的映射重建 Hub），ACL 和认证也恢复旧值，返回错误；如果恢复也失败，记日志并返回两个错误。Service 内部保存的"已应用设置"只在全部成功后更新。
- Status 的 Listen、Consoles、AdminListen 随之更新。日志记录每项变化，例如"已热更新: SOCKS 端口 1080→1081、ACL、Console COM3（重建）"，不记录密码。
- 需要加锁：Apply、Stop、Start 互斥；Status 读取期间不能看到半更新的状态。

## 2. App.Save
- 运行中时调用 `Svc.Apply` 替换现在的 Stop+connectLocked。返回值增加是否重连，例如 `Save(s) (reconnected bool, err error)`，调用方相应修改。
- 配置照常先写盘；Apply 失败时返回错误（配置已保存，界面提示"已保存，但应用失败: …"）。

## 3. 接口与页面
- `api/save` 响应增加 `reconnected: bool`。
- 前端：`reconnected=false` 时提示"已保存，已应用（未重连）"，不进入重连轮询；`reconnected=true` 时保持现有逻辑（提示重连，2 秒轮询，最多 60 秒）。
- 远程页面修改远程管理端口或关闭远程管理时：保存前 `confirm` 提示"保存后当前远程页面将无法访问，需要用新地址访问"（关闭时提示只能现场恢复）；保存成功后，如果端口变了，页面显示新地址链接（Host 用当前 hostname + 新端口）。
- 远程页面保存时只有 WireGuard 配置有改动才弹出现有的重连确认。

## 4. 文档
- 中英文 README 的配置页/远程管理部分说明：只有修改 WireGuard 配置才会重连；修改代理、ACL、认证不影响已建立的连接；修改某个 Console 映射只断开该映射的会话。
- CHANGELOG 的 0.3.0 条目增加一条。SPEC 同步。版本号保持 0.3.0。

## 5. 测试
- service：
  - 运行中只改 ACL：隧道和代理监听器是同一对象（未重建），已有代理连接不断开，新连接按新 ACL 判定。
  - 只改代理认证：已有连接不断开，新连接需要新密码。
  - 改 SOCKS 端口：旧端口拒绝新连接，新端口可用，旧端口上已建立的代理连接继续工作。
  - Console：未变的映射会话保持（假串口上的客户端不断开）；变化的映射会话被断开并收到提示，新映射可连接；删除映射后端口拒绝连接。
  - 远程管理端口变化后新端口可访问、旧端口拒绝；关闭远程管理后端口拒绝。
  - 改 WGConfig 时 reconnected=true 且隧道是新对象。
  - 失败回滚：让新端口的监听失败（例如通过注入的监听函数，或占用端口），验证旧监听器恢复、Status 不变、返回错误。
  - 未运行时 Apply 不做事。
  - `-race` 跑 service 包，包括 Apply 与并发 Status、并发代理连接。
- ui：`api/save` 返回 reconnected 字段；本机与远程模式都覆盖。
- 前端 JS 用 `node --check` 检查（如果环境不允许，就说明）。

## 6. 验收
`go vet ./...`、`GOOS=windows CGO_ENABLED=0 go vet ./...`、`go test -count=1 ./...`、`gofmt -l` 无输出、`make release` 通过。最后输出改动的文件、测试结果和已知限制。
