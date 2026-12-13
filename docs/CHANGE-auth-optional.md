# 变更：代理认证改为可选，默认关闭

1. 默认配置的 Username、Password 都为空，代表关闭认证。任何地方都不要自动生成密码：删除 config.Default 里的生成逻辑、Load 时"密码为空就生成"的逻辑和 DefaultUsername 的回填，删除 GeneratePassword、App.RegeneratePassword、/regen-password 接口，以及配置页上的"重新生成密码"按钮。
2. 规则：用户名和密码都为空时不认证；两个都填时开启认证；只填一个时 Validate 报错，提示"用户名和密码需同时填写或同时留空"。原有的长度检查和用户名不能含冒号的检查保留。
3. SOCKS5：不认证时在方法协商阶段接受 0x00（NO AUTH）；认证时只接受 0x02。去掉 Username/Password 为空就拒绝启动的检查。
4. HTTP 代理：不认证时不检查 Proxy-Authorization，也不返回 407。去掉为空就拒绝启动的检查。
5. 显示代理地址时（service.go 里的 socks5h:// 和 http:// URL），没有用户名就不带 `user@`。
6. CLI：没有设置密码时打印"认证: 关闭"；`-show-password` 在没有密码时什么都不打印。
7. 配置页：账号说明改为"留空则不需要认证；开启认证需同时填写用户名和密码"。认证关闭时显示醒目提示："当前未启用认证，VPN 内任何主机都可以使用此代理"。
8. 已有配置文件里保存的账号密码照常加载使用，不要清空。
9. 测试：更新现有测试。新增以下用例：默认配置不含密码；只填一个时校验失败；SOCKS5 和 HTTP 在不认证模式下能连通，包括集成测试 TestEndToEnd 中新增一个不认证的子测试；认证模式下原有的认证成功、失败用例继续通过。
10. 同步更新 SPEC.md（第 7 条）和 README.md，在安全提示里写明：默认不认证，对 VPN 内所有主机开放，建议配合访问控制规则或开启认证。
11. 完成后执行 go vet ./...、GOOS=windows CGO_ENABLED=0 go vet ./...、go test -count=1 ./...，并重新构建 dist/wgproxy.exe（-H windowsgui）和 dist/wgproxy-cli.exe（windows/amd64）。最后输出改动的文件和测试结果。
