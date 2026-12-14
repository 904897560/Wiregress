package service

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/curve25519"
	xproxy "golang.org/x/net/proxy"

	"wiregress/internal/config"
	"wiregress/internal/tunnel"
	"wiregress/internal/wgconf"
)

func genKey(t *testing.T) (priv, pub string) {
	t.Helper()
	p := make([]byte, 32)
	if _, err := rand.Read(p); err != nil {
		t.Fatal(err)
	}
	pb, err := curve25519.X25519(p, curve25519.Basepoint)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(p), base64.StdEncoding.EncodeToString(pb)
}

func freeUDPPort(t *testing.T) int {
	t.Helper()
	c, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).Port
}

type ctxDialer struct {
	dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

func (d ctxDialer) Dial(network, addr string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return d.dial(ctx, network, addr)
}

func waitHandshake(t *testing.T, s *Service) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if !s.Status().LastHandshake.IsZero() {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("WireGuard 握手超时")
}

const (
	relayIP = "10.77.0.1"
	proxyIP = "10.77.0.2"
)

// 拓扑：relay(netstack, 10.77.0.1, 监听 UDP) <== WireGuard/127.0.0.1 ==> Wiregress Service(netstack, 10.77.0.2)
// 测试从 relay 的 netstack 内，通过隧道访问 Service 上的 SOCKS5/HTTP 代理，目标是本机 httptest 服务器。
func TestEndToEnd(t *testing.T) {
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "plain-ok")
	}))
	defer plain.Close()
	secure := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "tls-ok")
	}))
	defer secure.Close()

	relayPriv, relayPub := genKey(t)
	proxyPriv, proxyPub := genKey(t)
	relayPort := freeUDPPort(t)

	relayText := fmt.Sprintf("[Interface]\nPrivateKey = %s\nAddress = %s/24\nListenPort = %d\n\n[Peer]\nPublicKey = %s\nAllowedIPs = %s/32\n",
		relayPriv, relayIP, relayPort, proxyPub, proxyIP)
	proxyText := fmt.Sprintf("[Interface]\nPrivateKey = %s\nAddress = %s/24\n\n[Peer]\nPublicKey = %s\nEndpoint = 127.0.0.1:%d\nAllowedIPs = %s/32\nPersistentKeepalive = 1\n",
		proxyPriv, proxyIP, relayPub, relayPort, relayIP)

	relayCfg, err := wgconf.Parse(relayText)
	if err != nil {
		t.Fatal(err)
	}
	relay := tunnel.New(nil)
	if err := relay.Start(context.Background(), relayCfg, nil); err != nil {
		t.Fatal(err)
	}
	defer relay.Stop()
	rnet := relay.Net()

	set := config.Defaults()
	if set.Username != "" || set.Password != "" {
		t.Fatalf("default config must not enable auth: %+v", set)
	}
	set.Username, set.Password = "wguser", "wgpass"
	set.WGConfig = proxyText
	set.ACLAllow = []string{"127.0.0.1"} // 显式放行 httptest 地址
	set.Consoles = []config.ConsoleMapping{
		{Enabled: true, Port: "COM3", TCPPort: 2001, Baud: 115200, DataBits: 7, Parity: "even", StopBits: "2"},
		{Enabled: false, Port: "COM9", TCPPort: 2009, Baud: 9600, DataBits: 8, Parity: "none", StopBits: "1"},
	}
	fakeSerial := &svcFakeSerial{}

	svc := New(nil)
	svc.SerialOpener = fakeSerial.Open
	// 远程管理用一个桩处理器（service 不能依赖 ui；带认证的完整流程在 ui 包的隧道测试里）。
	svc.AdminHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		la, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
		fmt.Fprintf(w, "admin-ok host=%s local=%v", r.Host, la)
	})
	if err := svc.Start(context.Background(), set); err != nil {
		t.Fatal(err)
	}
	defer svc.Stop()
	waitHandshake(t, svc)

	socksAddr := fmt.Sprintf("%s:%d", proxyIP, set.SocksPort)
	httpAddr := fmt.Sprintf("%s:%d", proxyIP, set.HTTPPort)
	viaTunnel := ctxDialer{rnet.DialContext}

	plainHostPort := strings.TrimPrefix(plain.URL, "http://")
	_, plainPort, _ := net.SplitHostPort(plainHostPort)

	socksClient := func(user, pass string) *http.Client {
		var auth *xproxy.Auth
		if user != "" {
			auth = &xproxy.Auth{User: user, Password: pass}
		}
		d, err := xproxy.SOCKS5("tcp", socksAddr, auth, viaTunnel)
		if err != nil {
			t.Fatal(err)
		}
		return &http.Client{
			Timeout: 15 * time.Second,
			Transport: &http.Transport{
				Dial:            d.Dial,
				TLSClientConfig: secure.Client().Transport.(*http.Transport).TLSClientConfig,
			},
		}
	}
	httpClient := func(user, pass string) *http.Client {
		u := &url.URL{Scheme: "http", Host: httpAddr}
		if user != "" {
			u.User = url.UserPassword(user, pass)
		}
		return &http.Client{
			Timeout: 15 * time.Second,
			Transport: &http.Transport{
				Proxy:           http.ProxyURL(u),
				DialContext:     rnet.DialContext,
				TLSClientConfig: secure.Client().Transport.(*http.Transport).TLSClientConfig,
			},
		}
	}
	get := func(c *http.Client, u string) (string, error) {
		resp, err := c.Get(u)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != 200 {
			return string(b), fmt.Errorf("status %d", resp.StatusCode)
		}
		return string(b), nil
	}

	t.Run("socks5 auth ok (ipv4 literal)", func(t *testing.T) {
		body, err := get(socksClient(set.Username, set.Password), plain.URL)
		if err != nil || body != "plain-ok" {
			t.Fatalf("body=%q err=%v", body, err)
		}
	})
	t.Run("socks5 auth ok (domain name resolved on proxy side)", func(t *testing.T) {
		body, err := get(socksClient(set.Username, set.Password), "http://localhost:"+plainPort+"/")
		if err != nil || body != "plain-ok" {
			t.Fatalf("body=%q err=%v", body, err)
		}
	})
	t.Run("socks5 tls target", func(t *testing.T) {
		body, err := get(socksClient(set.Username, set.Password), secure.URL)
		if err != nil || body != "tls-ok" {
			t.Fatalf("body=%q err=%v", body, err)
		}
	})
	t.Run("socks5 wrong password", func(t *testing.T) {
		if _, err := get(socksClient(set.Username, "wrong"), plain.URL); err == nil {
			t.Fatal("expected auth failure")
		}
	})
	t.Run("socks5 no credentials", func(t *testing.T) {
		if _, err := get(socksClient("", ""), plain.URL); err == nil {
			t.Fatal("expected failure without credentials")
		}
	})
	t.Run("http plain forward", func(t *testing.T) {
		body, err := get(httpClient(set.Username, set.Password), plain.URL)
		if err != nil || body != "plain-ok" {
			t.Fatalf("body=%q err=%v", body, err)
		}
	})
	t.Run("http CONNECT to tls target", func(t *testing.T) {
		body, err := get(httpClient(set.Username, set.Password), secure.URL)
		if err != nil || body != "tls-ok" {
			t.Fatalf("body=%q err=%v", body, err)
		}
	})
	t.Run("http wrong password", func(t *testing.T) {
		if _, err := get(httpClient(set.Username, "wrong"), plain.URL); err == nil || !strings.Contains(err.Error(), "407") {
			t.Fatalf("expected 407, got %v", err)
		}
		if _, err := get(httpClient(set.Username, "wrong"), secure.URL); err == nil {
			t.Fatal("expected CONNECT auth failure")
		}
	})

	st := svc.Status()
	if !st.Running || st.RxBytes == 0 || st.TxBytes == 0 || len(st.Listen) != 2 {
		t.Fatalf("status after traffic: %+v", st)
	}

	// ---- Console over Telnet（会 Stop 服务，下面的阶段会重新 Start）----
	consoleSubtests(t, svc, rnet, fakeSerial)

	// ---- 不认证模式：用户名和密码都为空 ----
	svc.Stop()
	if svc.Running() {
		t.Fatal("should be stopped")
	}
	authUser, authPass := set.Username, set.Password
	set.Username, set.Password = "", ""
	if err := svc.Start(context.Background(), set); err != nil {
		t.Fatal(err)
	}
	waitHandshake(t, svc)

	t.Run("no auth: socks5 without credentials", func(t *testing.T) {
		body, err := get(socksClient("", ""), plain.URL)
		if err != nil || body != "plain-ok" {
			t.Fatalf("body=%q err=%v", body, err)
		}
		body, err = get(socksClient("", ""), secure.URL)
		if err != nil || body != "tls-ok" {
			t.Fatalf("tls body=%q err=%v", body, err)
		}
	})
	t.Run("no auth: http without credentials", func(t *testing.T) {
		body, err := get(httpClient("", ""), plain.URL)
		if err != nil || body != "plain-ok" {
			t.Fatalf("body=%q err=%v", body, err)
		}
		body, err = get(httpClient("", ""), secure.URL)
		if err != nil || body != "tls-ok" {
			t.Fatalf("CONNECT body=%q err=%v", body, err)
		}
	})

	// ---- ACL：不放行 loopback，同样的请求必须被拒绝（恢复认证） ----
	svc.Stop()
	if svc.Running() {
		t.Fatal("should be stopped")
	}
	set.Username, set.Password = authUser, authPass
	set.ACLAllow = nil
	if err := svc.Start(context.Background(), set); err != nil {
		t.Fatal(err)
	}
	waitHandshake(t, svc)

	t.Run("acl denies loopback via socks5", func(t *testing.T) {
		_, err := get(socksClient(set.Username, set.Password), plain.URL)
		if err == nil || !strings.Contains(err.Error(), "not allowed by ruleset") {
			t.Fatalf("expected ruleset denial, got %v", err)
		}
		_, err = get(socksClient(set.Username, set.Password), "http://localhost:"+plainPort+"/")
		if err == nil || !strings.Contains(err.Error(), "not allowed by ruleset") {
			t.Fatalf("domain resolving to loopback must be denied, got %v", err)
		}
	})
	t.Run("acl denies loopback via http", func(t *testing.T) {
		if _, err := get(httpClient(set.Username, set.Password), plain.URL); err == nil || !strings.Contains(err.Error(), "403") {
			t.Fatalf("expected 403, got %v", err)
		}
		// CONNECT
		c, err := rnet.DialContext(context.Background(), "tcp", httpAddr)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		cred := base64.StdEncoding.EncodeToString([]byte(set.Username + ":" + set.Password))
		fmt.Fprintf(c, "CONNECT %s HTTP/1.1\r\nHost: %s\r\nProxy-Authorization: Basic %s\r\n\r\n", plainHostPort, plainHostPort, cred)
		resp, err := http.ReadResponse(bufio.NewReader(c), nil)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("CONNECT status=%d, want 403", resp.StatusCode)
		}
	})
	t.Run("explicit deny wins over allow", func(t *testing.T) {
		svc.Stop()
		set.ACLAllow = []string{"127.0.0.0/8"}
		set.ACLDeny = []string{"127.0.0.1"}
		if err := svc.Start(context.Background(), set); err != nil {
			t.Fatal(err)
		}
		waitHandshake(t, svc)
		if _, err := get(socksClient(set.Username, set.Password), plain.URL); err == nil {
			t.Fatal("deny list must win")
		}
	})

	// ---- 远程管理：只在隧道 IP 上监听，不受出站 ACL 约束 ----
	adminAddr := fmt.Sprintf("%s:%d", proxyIP, set.RemoteAdminPort)
	adminClient := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DialContext: rnet.DialContext}}
	t.Run("remote admin reachable through tunnel", func(t *testing.T) {
		svc.Stop()
		set.ACLAllow, set.ACLDeny = nil, []string{"10.0.0.0/8"} // 出站 ACL 不影响远程管理
		if err := svc.Start(context.Background(), set); err != nil {
			t.Fatal(err)
		}
		waitHandshake(t, svc)
		if got := svc.Status().AdminListen; len(got) != 1 || got[0] != "http://"+adminAddr+"/" {
			t.Fatalf("AdminListen = %v", got)
		}
		body, err := get(adminClient, "http://"+adminAddr+"/")
		if err != nil || !strings.Contains(body, "admin-ok") || !strings.Contains(body, "local="+adminAddr) {
			t.Fatalf("body=%q err=%v", body, err)
		}
	})
	t.Run("remote admin disabled refuses connections", func(t *testing.T) {
		svc.Stop()
		if got := svc.Status().AdminListen; len(got) != 0 {
			t.Fatalf("AdminListen after Stop = %v", got)
		}
		set.RemoteAdmin = false
		defer func() { set.RemoteAdmin = true }()
		if err := svc.Start(context.Background(), set); err != nil {
			t.Fatal(err)
		}
		waitHandshake(t, svc)
		if got := svc.Status().AdminListen; len(got) != 0 {
			t.Fatalf("AdminListen = %v, want none", got)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if c, err := rnet.DialContext(ctx, "tcp", adminAddr); err == nil {
			c.Close()
			t.Fatal("remote_admin=false must not listen")
		}
		// 代理仍然可用
		if body, err := get(socksClient(set.Username, set.Password), plain.URL); err != nil && !strings.Contains(err.Error(), "not allowed") {
			t.Fatalf("proxy broken: %q %v", body, err)
		}
	})
	t.Run("no AdminHandler means no listener", func(t *testing.T) {
		svc.Stop()
		h := svc.AdminHandler
		svc.AdminHandler = nil
		defer func() { svc.AdminHandler = h }()
		if err := svc.Start(context.Background(), set); err != nil {
			t.Fatal(err)
		}
		waitHandshake(t, svc)
		if got := svc.Status().AdminListen; len(got) != 0 {
			t.Fatalf("AdminListen = %v", got)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if c, err := rnet.DialContext(ctx, "tcp", adminAddr); err == nil {
			c.Close()
			t.Fatal("nil AdminHandler must not listen")
		}
	})
}
