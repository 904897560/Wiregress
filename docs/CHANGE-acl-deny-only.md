# 变更：出站访问控制改为默认全放行，仅保留拒绝列表

## 目标
移除出站访问控制（ACL）的默认拒绝规则（loopback、本机网卡地址、link-local、组播、未指定地址）以及“允许列表”配置，改为默认放行所有合法目标地址，仅按拒绝列表（`acl_deny`）拦截。

## 1. ACL 判定（`internal/acl`）
- `acl.New(deny []netip.Prefix) *ACL` 仅接收拒绝前缀列表，移除 `allow` 字段及本机网卡地址扫描逻辑（`LocalAddrs`、`systemLocalAddrs`、`isLocal`）。
- `ACL.Check(ip)` 先对 IPv4-mapped IPv6 做 `Unmap` 并清除 zone：非法地址返回 `ErrDenied`，命中 `deny` 列表返回 `ErrDenied`，其余所有合法地址返回 `nil`。
- `Dialer.DialContext` 保留域名先在本机解析、逐个解析结果过 ACL、再用通过检查的 IP 字面量直连的机制，防止域名解析或 IPv4-mapped IPv6 绕过拒绝列表。

## 2. 配置与热更新（`internal/config`、`internal/service`）
- 从 `Settings` 和落盘格式中移除 `ACLAllow` / `acl_allow`，只保留 `ACLDeny` / `acl_deny`。
- 旧 `config.json` 中若包含 `acl_allow`，反序列化时自动忽略，下次保存后不再写出。
- `Validate()` 仅校验 `ACLDeny`；`Service.Apply` 仅比较 `ACLDeny` 变化并原地替换 `acl.Dialer` 规则，不触发隧道重连。

## 3. Web 配置页与接口（`internal/ui`）
- `settingsDTO` 移除 `acl_allow`，仅读写 `acl_deny`（旧请求体携带的 `acl_allow` 自动忽略）。
- 配置页（`internal/ui/index.html`）的“出站访问控制（ACL）”区块移除“允许”输入框，只保留“拒绝”多行文本框，提示改为默认放行所有出站目标（含本机地址与 loopback），命中拒绝列表的目标将被拦截。

## 4. 测试与文档
- 更新 `acl`、`config`、`service`、`ui` 单元测试与集成测试，覆盖默认放行本机与 loopback、拒绝列表拦截 IP/CIDR/IPv4-mapped/域名、旧配置 `acl_allow` 兼容加载、热更新与回滚。
- 同步更新 `SPEC.md`、`README.md`、`README-CN.md`、`docs/OVERVIEW.md`、`docs/DECISIONS.md`。
