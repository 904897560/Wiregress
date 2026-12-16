package service

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	xproxy "golang.org/x/net/proxy"

	"wiregress/internal/config"
	"wiregress/internal/console"
	"wiregress/internal/tunnel"
	"wiregress/internal/wgconf"
)

// namedSerial 是按 COM 口名区分的假串口。
type namedSerial struct {
	mu     sync.Mutex
	ports  map[string][]*svcFakePort
	params map[string][]console.Params
}

func (n *namedSerial) Open(name string, p console.Params) (console.Port, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.ports == nil {
		n.ports, n.params = map[string][]*svcFakePort{}, map[string][]console.Params{}
	}
	fp := &svcFakePort{in: make(chan []byte, 64), closed: make(chan struct{})}
	n.ports[name] = append(n.ports[name], fp)
	n.params[name] = append(n.params[name], p)
	return fp, nil
}

// last 返回 name 最近打开的串口和累计打开次数。
func (n *namedSerial) last(name string) (*svcFakePort, int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	l := n.ports[name]
	if len(l) == 0 {
		return nil, 0
	}
	return l[len(l)-1], len(l)
}

func (n *namedSerial) lastParams(name string) console.Params {
	n.mu.Lock()
	defer n.mu.Unlock()
	l := n.params[name]
	return l[len(l)-1]
}

const (
	adminBody = "admin-ok"
	msgChange = "Wiregress: 映射配置已修改，连接已断开"
)

type applyEnv struct {
	t        *testing.T
	svc      *Service
	set      *config.Settings
	rnet     tunnelNet
	echoAddr string // 本机回显服务，ACL 放行时可经代理访问
	serial   *namedSerial
	relay    *tunnel.Tunnel
	psk      string // 两端 WireGuard 配置共用的 PresharedKey
}

func comMap(port string, tcp, baud int) config.ConsoleMapping {
	return config.ConsoleMapping{Enabled: true, Port: port, TCPPort: tcp, Baud: baud, DataBits: 8, Parity: "none", StopBits: "1"}
}

// newApplyEnv 启动 relay 和被测 Service。初始设置：认证 wguser/wgpass，ACL 放行 127.0.0.1，
// Console COM3:2001 和 COM4:2002，远程管理 9090。
func newApplyEnv(t *testing.T) *applyEnv { return newApplyEnvWith(t, nil) }

// newApplyEnvWith 与 newApplyEnv 相同，但 Start 之前先用 mod 调整初始设置，并可以在 mod 里给 svc 设 ExeDir 等字段之前改 set。
func newApplyEnvWith(t *testing.T, mod func(*config.Settings, *Service)) *applyEnv {
	t.Helper()
	relayPriv, relayPub := genKey(t)
	proxyPriv, proxyPub := genKey(t)
	relayPort := freeUDPPort(t)
	psk, _ := genKey(t) // 随机的 32 字节 base64，两端共用，Telnet Shell 用它登录
	relayText := fmt.Sprintf("[Interface]\nPrivateKey = %s\nAddress = %s/24\nListenPort = %d\n\n[Peer]\nPublicKey = %s\nPresharedKey = %s\nAllowedIPs = %s/32\n",
		relayPriv, relayIP, relayPort, proxyPub, psk, proxyIP)
	proxyText := fmt.Sprintf("[Interface]\nPrivateKey = %s\nAddress = %s/24\n\n[Peer]\nPublicKey = %s\nPresharedKey = %s\nEndpoint = 127.0.0.1:%d\nAllowedIPs = %s/32\nPersistentKeepalive = 1\n",
		proxyPriv, proxyIP, relayPub, psk, relayPort, relayIP)

	relayCfg, err := wgconf.Parse(relayText)
	if err != nil {
		t.Fatal(err)
	}
	relay := tunnel.New(nil)
	if err := relay.Start(context.Background(), relayCfg, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relay.Stop)

	echo, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { echo.Close() })
	go func() {
		for {
			c, err := echo.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); io.Copy(c, c) }()
		}
	}()

	set := config.Defaults()
	set.WGConfig = proxyText
	set.Username, set.Password = "wguser", "wgpass"
	set.ACLAllow = []string{"127.0.0.1"}
	set.Consoles = []config.ConsoleMapping{comMap("COM3", 2001, 9600), comMap("COM4", 2002, 9600)}

	serial := &namedSerial{}
	svc := New(nil)
	svc.SerialOpener = serial.Open
	svc.AdminHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, adminBody) })
	if mod != nil {
		mod(set, svc)
	}
	if err := svc.Start(context.Background(), set); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Stop)
	waitHandshake(t, svc)
	return &applyEnv{t: t, svc: svc, set: set, psk: psk, rnet: relay.Net(), echoAddr: echo.Addr().String(), serial: serial, relay: relay}
}

// next 返回设置的副本，用来构造下一次 Apply 的输入。
func (e *applyEnv) next() *config.Settings { return cloneSettings(e.set) }

// apply 应用设置；成功后把它记为当前设置。
func (e *applyEnv) apply(s *config.Settings) (bool, error) {
	e.t.Helper()
	re, err := e.svc.Apply(context.Background(), s)
	if err == nil {
		e.set = s
	}
	return re, err
}

func (e *applyEnv) mustApply(s *config.Settings) {
	e.t.Helper()
	re, err := e.apply(s)
	if err != nil || re {
		e.t.Fatalf("Apply: reconnected=%v err=%v", re, err)
	}
}

func (e *applyEnv) dial(addr string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return e.rnet.DialContext(ctx, "tcp", addr)
}

func (e *applyEnv) socksAddr(port int) string { return fmt.Sprintf("%s:%d", proxyIP, port) }

// socksEcho 经 SOCKS5 连到本机回显服务。
func (e *applyEnv) socksEcho(port int, user, pass string) (net.Conn, error) {
	var auth *xproxy.Auth
	if user != "" {
		auth = &xproxy.Auth{User: user, Password: pass}
	}
	d, err := xproxy.SOCKS5("tcp", e.socksAddr(port), auth, ctxDialer{e.rnet.DialContext})
	if err != nil {
		return nil, err
	}
	return d.Dial("tcp", e.echoAddr)
}

// httpEcho 经 HTTP 代理 CONNECT 到本机回显服务，返回状态码和（成功时）连接。
func (e *applyEnv) httpEcho(port int, user, pass string) (int, net.Conn) {
	e.t.Helper()
	c, err := e.dial(e.socksAddr(port))
	if err != nil {
		e.t.Fatalf("连接 HTTP 代理失败: %v", err)
	}
	req := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n", e.echoAddr, e.echoAddr)
	if user != "" {
		req += "Proxy-Authorization: Basic " + b64(user+":"+pass) + "\r\n"
	}
	io.WriteString(c, req+"\r\n")
	c.SetReadDeadline(time.Now().Add(10 * time.Second))
	line := readLine(c)
	var code int
	fmt.Sscanf(line, "HTTP/1.1 %d", &code)
	if code != 200 {
		c.Close()
		return code, nil
	}
	// 读完响应头
	for readLine(c) != "" {
	}
	c.SetReadDeadline(time.Time{})
	return code, c
}

func readLine(c net.Conn) string {
	var b []byte
	one := make([]byte, 1)
	for {
		if _, err := c.Read(one); err != nil {
			return string(b)
		}
		if one[0] == '\n' {
			return strings.TrimRight(string(b), "\r")
		}
		b = append(b, one[0])
	}
}

func b64(s string) string {
	const tbl = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	var out []byte
	for i := 0; i < len(s); i += 3 {
		var n uint32
		var k int
		for j := 0; j < 3; j++ {
			n <<= 8
			if i+j < len(s) {
				n |= uint32(s[i+j])
				k++
			}
		}
		for j := 0; j < 4; j++ {
			if j <= k {
				out = append(out, tbl[(n>>(18-6*uint(j)))&63])
			} else {
				out = append(out, '=')
			}
		}
	}
	return string(out)
}

// echoOK 在已建立的代理连接上做一次往返。
func echoOK(c net.Conn) error {
	c.SetDeadline(time.Now().Add(10 * time.Second))
	defer c.SetDeadline(time.Time{})
	if _, err := c.Write([]byte("ping")); err != nil {
		return err
	}
	buf := make([]byte, 4)
	if _, err := io.ReadFull(c, buf); err != nil {
		return err
	}
	if string(buf) != "ping" {
		return fmt.Errorf("回显内容 %q", buf)
	}
	return nil
}

func (e *applyEnv) mustRefuse(addr string) {
	e.t.Helper()
	if c, err := e.dial(addr); err == nil {
		c.Close()
		e.t.Fatalf("%s 应拒绝连接", addr)
	}
}

func (e *applyEnv) adminGet(port int) (string, error) {
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{DialContext: e.rnet.DialContext, DisableKeepAlives: true}}
	resp, err := c.Get(fmt.Sprintf("http://%s:%d/", proxyIP, port))
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b), nil
}

// consoleClient 连接 console 端口并读完提示行。
func (e *applyEnv) consoleClient(port int, online int) net.Conn {
	e.t.Helper()
	c, err := e.dial(fmt.Sprintf("%s:%d", proxyIP, port))
	if err != nil {
		e.t.Fatalf("连接 console %d: %v", port, err)
	}
	readUntil(e.t, c, fmt.Sprintf("当前 %d 人在线\r\n", online))
	return c
}

func (e *applyEnv) lockedState(f func()) {
	e.svc.mu.Lock()
	defer e.svc.mu.Unlock()
	f()
}

func TestApplyNotRunningDoesNothing(t *testing.T) {
	svc := New(nil)
	set := config.Defaults()
	set.WGConfig = "not even parsed"
	re, err := svc.Apply(context.Background(), set)
	if re || err != nil || svc.Running() {
		t.Fatalf("reconnected=%v err=%v running=%v", re, err, svc.Running())
	}
}

func TestApplyACLOnly(t *testing.T) {
	e := newApplyEnv(t)
	tun := e.svc.Tunnel()
	var socksL, httpL *listener
	e.lockedState(func() { socksL, httpL = e.svc.socksLs[0], e.svc.httpLs[0] })

	old, err := e.socksEcho(e.set.SocksPort, "wguser", "wgpass")
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	if err := echoOK(old); err != nil {
		t.Fatal(err)
	}

	s := e.next()
	s.ACLAllow = nil // 不再放行 127.0.0.1
	e.mustApply(s)

	if e.svc.Tunnel() != tun {
		t.Fatal("隧道被重建")
	}
	e.lockedState(func() {
		if e.svc.socksLs[0] != socksL || e.svc.httpLs[0] != httpL {
			t.Fatal("代理监听器被重建")
		}
	})
	if err := echoOK(old); err != nil {
		t.Fatalf("已有连接应保持: %v", err)
	}
	if c, err := e.socksEcho(e.set.SocksPort, "wguser", "wgpass"); err == nil {
		c.Close()
		t.Fatal("新连接应按新 ACL 被拒绝")
	}
	if code, c := e.httpEcho(e.set.HTTPPort, "wguser", "wgpass"); code != 403 {
		if c != nil {
			c.Close()
		}
		t.Fatalf("HTTP CONNECT 状态 %d，应为 403", code)
	}

	// 放行后新连接可用
	s = e.next()
	s.ACLAllow = []string{"127.0.0.1"}
	e.mustApply(s)
	c, err := e.socksEcho(e.set.SocksPort, "wguser", "wgpass")
	if err != nil {
		t.Fatalf("恢复放行后应可连接: %v", err)
	}
	c.Close()
}

func TestApplyAuthOnly(t *testing.T) {
	e := newApplyEnv(t)
	tun := e.svc.Tunnel()
	oldSocks, err := e.socksEcho(e.set.SocksPort, "wguser", "wgpass")
	if err != nil {
		t.Fatal(err)
	}
	defer oldSocks.Close()
	code, oldHTTP := e.httpEcho(e.set.HTTPPort, "wguser", "wgpass")
	if code != 200 {
		t.Fatalf("CONNECT %d", code)
	}
	defer oldHTTP.Close()

	s := e.next()
	s.Password = "newpass"
	e.mustApply(s)
	if e.svc.Tunnel() != tun {
		t.Fatal("隧道被重建")
	}
	if err := echoOK(oldSocks); err != nil {
		t.Fatalf("已有 SOCKS 连接应保持: %v", err)
	}
	if err := echoOK(oldHTTP); err != nil {
		t.Fatalf("已有 HTTP 隧道应保持: %v", err)
	}
	if c, err := e.socksEcho(e.set.SocksPort, "wguser", "wgpass"); err == nil {
		c.Close()
		t.Fatal("旧密码不应再能认证")
	}
	if code, c := e.httpEcho(e.set.HTTPPort, "wguser", "wgpass"); code != 407 {
		if c != nil {
			c.Close()
		}
		t.Fatalf("旧密码 HTTP 状态 %d，应为 407", code)
	}
	c, err := e.socksEcho(e.set.SocksPort, "wguser", "newpass")
	if err != nil {
		t.Fatalf("新密码应可用: %v", err)
	}
	c.Close()
	code, hc := e.httpEcho(e.set.HTTPPort, "wguser", "newpass")
	if code != 200 {
		t.Fatalf("新密码 HTTP 状态 %d", code)
	}
	hc.Close()

	// 关闭认证
	s = e.next()
	s.Username, s.Password = "", ""
	e.mustApply(s)
	c, err = e.socksEcho(e.set.SocksPort, "", "")
	if err != nil {
		t.Fatalf("关闭认证后应可无认证连接: %v", err)
	}
	c.Close()
}

func TestApplySocksPort(t *testing.T) {
	e := newApplyEnv(t)
	tun := e.svc.Tunnel()
	var httpL *listener
	e.lockedState(func() { httpL = e.svc.httpLs[0] })
	oldPort := e.set.SocksPort

	old, err := e.socksEcho(oldPort, "wguser", "wgpass")
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()

	s := e.next()
	s.SocksPort = 1081
	e.mustApply(s)

	if e.svc.Tunnel() != tun {
		t.Fatal("隧道被重建")
	}
	e.lockedState(func() {
		if e.svc.httpLs[0] != httpL {
			t.Fatal("HTTP 监听器不应被重建")
		}
	})
	e.mustRefuse(e.socksAddr(oldPort))
	c, err := e.socksEcho(1081, "wguser", "wgpass")
	if err != nil {
		t.Fatalf("新端口应可用: %v", err)
	}
	c.Close()
	if err := echoOK(old); err != nil {
		t.Fatalf("旧端口上已建立的连接应继续工作: %v", err)
	}
	if got := e.svc.Status().Listen; !slices.Equal(got, []string{proxyIP + ":1081 (SOCKS5)", proxyIP + ":8080 (HTTP)"}) {
		t.Fatalf("Listen = %v", got)
	}

	// 与 HTTP 端口对调：同一次保存里复用正在释放的端口会被拒绝，且什么都不改
	s = e.next()
	s.SocksPort, s.HTTPPort = 8080, 1081
	s.Password = "swapped"
	if _, err := e.apply(s); err == nil || !strings.Contains(err.Error(), "分两次保存") {
		t.Fatalf("对调端口应被拒绝: %v", err)
	}
	if got := e.svc.Status().Listen; !slices.Equal(got, []string{proxyIP + ":1081 (SOCKS5)", proxyIP + ":8080 (HTTP)"}) {
		t.Fatalf("Listen = %v", got)
	}
	if c, err := e.socksEcho(1081, "wguser", "wgpass"); err != nil { // 密码也没有被改
		t.Fatalf("被拒绝的修改不应生效: %v", err)
	} else {
		c.Close()
	}

	// 分两次保存即可
	s = e.next()
	s.HTTPPort = 9000
	e.mustApply(s)
	s = e.next()
	s.SocksPort = 8080
	e.mustApply(s)
	c, err = e.socksEcho(8080, "wguser", "wgpass")
	if err != nil {
		t.Fatalf("SOCKS 新端口: %v", err)
	}
	c.Close()
	code, hc := e.httpEcho(9000, "wguser", "wgpass")
	if code != 200 {
		t.Fatalf("HTTP 新端口: %d", code)
	}
	hc.Close()
}

func TestApplyConsole(t *testing.T) {
	e := newApplyEnv(t)
	a := e.consoleClient(2001, 1) // COM3，保持不变
	defer a.Close()
	b := e.consoleClient(2002, 1) // COM4，将被修改
	defer b.Close()
	portA, _ := e.serial.last("COM3")
	portB, _ := e.serial.last("COM4")

	s := e.next()
	s.Consoles = []config.ConsoleMapping{comMap("COM3", 2001, 9600), comMap("COM4", 2002, 115200), comMap("COM5", 2003, 9600)}
	e.mustApply(s)

	// COM3 的会话保持
	portA.in <- []byte("still-here")
	readUntil(t, a, "still-here")
	if p, n := e.serial.last("COM3"); p != portA || n != 1 {
		t.Fatalf("COM3 的 Hub 不应重建: opens=%d", n)
	}
	// COM4 的会话被断开并收到提示
	got := readUntil(t, b, msgChange)
	if !strings.Contains(got, "\r\n"+msgChange+"\r\n") {
		t.Fatalf("提示: %q", got)
	}
	b.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.Copy(io.Discard, b); err != nil {
		t.Fatalf("COM4 连接应被正常关闭: %v", err)
	}
	waitUntil(t, "COM4 旧串口关闭", func() bool { return portB.isClosed() })
	// COM4 用新参数重新可连
	b2 := e.consoleClient(2002, 1)
	defer b2.Close()
	if p := e.serial.lastParams("COM4"); p.Baud != 115200 {
		t.Fatalf("COM4 参数 %+v", p)
	}
	// 新增的 COM5 可连
	c5 := e.consoleClient(2003, 1)
	c5.Close()
	st := e.svc.Status()
	if len(st.Consoles) != 3 || st.Consoles[0].Port != "COM3" || st.Consoles[1].Port != "COM4" || st.Consoles[2].Port != "COM5" ||
		st.Consoles[2].Listen[0] != proxyIP+":2003" {
		t.Fatalf("Status.Consoles = %+v", st.Consoles)
	}

	// 删除 COM5：端口拒绝连接
	s = e.next()
	s.Consoles = []config.ConsoleMapping{comMap("COM3", 2001, 9600), comMap("COM4", 2002, 115200)}
	e.mustApply(s)
	e.mustRefuse(proxyIP + ":2003")
	if n := len(e.svc.Status().Consoles); n != 2 {
		t.Fatalf("consoles = %d", n)
	}

	// 禁用 COM3：会话被断开，端口拒绝
	s = e.next()
	s.Consoles = []config.ConsoleMapping{comMap("COM3", 2001, 9600), comMap("COM4", 2002, 115200)}
	s.Consoles[0].Enabled = false
	e.mustApply(s)
	readUntil(t, a, msgChange)
	e.mustRefuse(proxyIP + ":2001")
	// COM4 未变，会话保持
	portB2, _ := e.serial.last("COM4")
	portB2.in <- []byte("b2-alive")
	readUntil(t, b2, "b2-alive")
}

func TestApplyRemoteAdmin(t *testing.T) {
	e := newApplyEnv(t)
	oldPort := e.set.RemoteAdminPort
	if body, err := e.adminGet(oldPort); err != nil || body != adminBody {
		t.Fatalf("初始: %q %v", body, err)
	}
	// 一个旧端口上的保持连接
	kc := &http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DialContext: e.rnet.DialContext}}
	if resp, err := kc.Get(fmt.Sprintf("http://%s:%d/", proxyIP, oldPort)); err != nil {
		t.Fatal(err)
	} else {
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
	}

	s := e.next()
	s.RemoteAdminPort = 9091
	e.mustApply(s)
	if body, err := e.adminGet(9091); err != nil || body != adminBody {
		t.Fatalf("新端口: %q %v", body, err)
	}
	e.mustRefuse(e.socksAddr(oldPort))
	if got := e.svc.Status().AdminListen; !slices.Equal(got, []string{"http://" + proxyIP + ":9091/"}) {
		t.Fatalf("AdminListen = %v", got)
	}
	// 旧服务器被关闭，旧端口上的空闲保持连接不能再使用
	waitUntil(t, "旧端口的保持连接被关闭", func() bool {
		resp, err := kc.Get(fmt.Sprintf("http://%s:%d/", proxyIP, oldPort))
		if err == nil {
			resp.Body.Close()
			return false
		}
		return true
	})

	// 关闭远程管理
	s = e.next()
	s.RemoteAdmin = false
	e.mustApply(s)
	e.mustRefuse(e.socksAddr(9091))
	if got := e.svc.Status().AdminListen; len(got) != 0 {
		t.Fatalf("AdminListen = %v", got)
	}
	// 代理不受影响
	if c, err := e.socksEcho(e.set.SocksPort, "wguser", "wgpass"); err != nil {
		t.Fatal(err)
	} else {
		c.Close()
	}

	// 重新开启
	s = e.next()
	s.RemoteAdmin, s.RemoteAdminPort = true, 9092
	e.mustApply(s)
	if body, err := e.adminGet(9092); err != nil || body != adminBody {
		t.Fatalf("重新开启: %q %v", body, err)
	}
}

func TestApplyWireGuardChangeReconnects(t *testing.T) {
	e := newApplyEnv(t)
	tun := e.svc.Tunnel()

	// 首尾空白和换行风格不算变化
	s := e.next()
	s.WGConfig = "\n\n" + strings.ReplaceAll(e.set.WGConfig, "\n", "\r\n") + "\n\n"
	e.mustApply(s)
	if e.svc.Tunnel() != tun {
		t.Fatal("空白差异不应重连")
	}

	s = e.next()
	s.WGConfig = strings.Replace(e.set.WGConfig, "PersistentKeepalive = 1", "PersistentKeepalive = 2", 1)
	re, err := e.apply(s)
	if err != nil || !re {
		t.Fatalf("reconnected=%v err=%v", re, err)
	}
	if e.svc.Tunnel() == tun || e.svc.Tunnel() == nil {
		t.Fatal("应是新的隧道对象")
	}
	waitHandshake(t, e.svc)
	c, err := e.socksEcho(e.set.SocksPort, "wguser", "wgpass")
	if err != nil {
		t.Fatalf("重连后代理应可用: %v", err)
	}
	c.Close()
}

// 让新端口监听失败：先在服务的 netstack 里占用端口。
func (e *applyEnv) occupy(port int) {
	e.t.Helper()
	l, err := e.svc.Tunnel().Net().ListenTCP(&net.TCPAddr{IP: net.ParseIP(proxyIP), Port: port})
	if err != nil {
		e.t.Fatalf("占用端口 %d: %v", port, err)
	}
	e.t.Cleanup(func() { l.Close() })
}

func TestApplyRollback(t *testing.T) {
	cases := []struct {
		name   string
		change func(s *config.Settings) // 除失败项外还会改变的内容
		fail   func(s *config.Settings, occupied int)
		port   int
		want   string
	}{
		{"HTTP 端口被占用", func(s *config.Settings) { s.SocksPort = 1081 }, func(s *config.Settings, p int) { s.HTTPPort = p }, 8090, "HTTP"},
		{"新增 Console 端口被占用", func(s *config.Settings) { s.SocksPort = 1081; s.RemoteAdminPort = 9091 },
			func(s *config.Settings, p int) { s.Consoles = append(s.Consoles, comMap("COM9", p, 9600)) }, 2009, "Console COM9"},
		{"远程管理端口被占用", func(s *config.Settings) { s.HTTPPort = 8081 }, func(s *config.Settings, p int) { s.RemoteAdminPort = p }, 9099, "远程管理"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newApplyEnv(t)
			tun := e.svc.Tunnel()
			before := e.svc.Status()
			e.occupy(tc.port)

			// 旧连接，用来确认回滚没有影响它们
			old, err := e.socksEcho(e.set.SocksPort, "wguser", "wgpass")
			if err != nil {
				t.Fatal(err)
			}
			defer old.Close()
			a := e.consoleClient(2001, 1)
			defer a.Close()

			s := e.next()
			s.Password = "other"
			s.ACLAllow = nil
			s.Consoles = []config.ConsoleMapping{comMap("COM3", 2001, 115200), comMap("COM4", 2002, 9600)} // COM3 将被重建
			tc.change(s)
			tc.fail(s, tc.port)
			re, err := e.svc.Apply(context.Background(), s)
			if err == nil || re {
				t.Fatalf("应失败: reconnected=%v err=%v", re, err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("错误信息 %q 应包含 %q", err, tc.want)
			}

			if e.svc.Tunnel() != tun {
				t.Fatal("隧道被重建")
			}
			after := e.svc.Status()
			if !slices.Equal(before.Listen, after.Listen) || !slices.Equal(before.AdminListen, after.AdminListen) || len(after.Consoles) != 2 {
				t.Fatalf("Status 变了:\n前 %+v\n后 %+v", before, after)
			}
			for i := range after.Consoles {
				if after.Consoles[i].Port != before.Consoles[i].Port || !slices.Equal(after.Consoles[i].Listen, before.Consoles[i].Listen) {
					t.Fatalf("Console 状态变了: %+v -> %+v", before.Consoles[i], after.Consoles[i])
				}
			}
			e.lockedState(func() {
				if e.svc.applied.Password != "wgpass" || e.svc.applied.SocksPort != 1080 {
					t.Fatalf("已应用设置被改动: %+v", e.svc.applied)
				}
			})

			// 旧设置的行为全部保持
			if err := echoOK(old); err != nil {
				t.Fatalf("已有代理连接应保持: %v", err)
			}
			c, err := e.socksEcho(1080, "wguser", "wgpass")
			if err != nil {
				t.Fatalf("旧端口/旧密码/旧 ACL 应恢复: %v", err)
			}
			c.Close()
			if c, err := e.socksEcho(1080, "wguser", "other"); err == nil {
				c.Close()
				t.Fatal("新密码不应生效")
			}
			e.mustRefuse(e.socksAddr(1081))
			e.mustRefuse(e.socksAddr(8081))
			if body, err := e.adminGet(9090); err != nil || body != adminBody {
				t.Fatalf("旧远程管理端口应恢复: %q %v", body, err)
			}
			e.mustRefuse(e.socksAddr(9091))
			// 失败时旧 Hub 完全没动：COM3 的会话保持，参数仍是旧的
			portA, n := e.serial.last("COM3")
			portA.in <- []byte("alive")
			readUntil(t, a, "alive")
			if n != 1 || e.serial.lastParams("COM3").Baud != 9600 {
				t.Fatalf("COM3 的 Hub 不应被重建: opens=%d params=%+v", n, e.serial.lastParams("COM3"))
			}
			b := e.consoleClient(2002, 1)
			b.Close()
		})
	}
}

// 配合 -race：Apply 与并发 Status、并发代理连接。
func TestApplyConcurrent(t *testing.T) {
	e := newApplyEnv(t)
	stop := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	port, user, pass := 1080, "wguser", "wgpass"
	cur := func() (int, string, string) { mu.Lock(); defer mu.Unlock(); return port, user, pass }

	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				st := e.svc.Status()
				if !st.Running || len(st.Listen) != 2 {
					t.Errorf("Status 看到了异常状态: %+v", st)
					return
				}
			}
		}()
	}
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				p, u, pw := cur()
				if c, err := e.socksEcho(p, u, pw); err == nil {
					echoOK(c)
					c.Close()
				}
			}
		}()
	}

	for i := 0; i < 8; i++ {
		s := e.next()
		if i%2 == 0 {
			s.ACLAllow = nil
			s.Password = fmt.Sprintf("pw%d", i)
		} else {
			s.ACLAllow = []string{"127.0.0.1"}
		}
		s.SocksPort = 1080 + i%3
		s.Consoles[1].Baud = 9600 + i
		mu.Lock()
		port, user, pass = s.SocksPort, s.Username, s.Password
		mu.Unlock()
		e.mustApply(s)
	}
	close(stop)
	wg.Wait()
}
