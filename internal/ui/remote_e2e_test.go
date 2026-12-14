package ui

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/curve25519"

	"wiregress/internal/config"
	"wiregress/internal/logx"
	"wiregress/internal/service"
	"wiregress/internal/tunnel"
	"wiregress/internal/wgconf"
)

func e2eKey(t *testing.T) (priv, pub string) {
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

// 拓扑与 service.TestEndToEnd 相同：relay(netstack) <== WireGuard ==> Wiregress(netstack)。
// 两端的 peer 配置了同一个 PresharedKey，relay 一侧经隧道访问 Wiregress 的远程管理页面。
func TestRemoteAdminOverTunnel(t *testing.T) {
	const relayIP, proxyIP = "10.78.0.1", "10.78.0.2"
	relayPriv, relayPub := e2eKey(t)
	proxyPriv, proxyPub := e2eKey(t)
	pskRaw := make([]byte, 32)
	rand.Read(pskRaw)
	psk := base64.StdEncoding.EncodeToString(pskRaw)

	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	relayPort := pc.LocalAddr().(*net.UDPAddr).Port
	pc.Close()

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
	defer relay.Stop()
	rnet := relay.Net()

	logw, _ := logx.New(logx.Options{})
	logger := logw.Logger()
	set := config.Defaults()
	set.WGConfig = proxyText
	svc := service.New(logger)
	app := NewApp(svc, logw, logger, filepath.Join(t.TempDir(), "config.json"), set)
	svc.AdminHandler = NewRemoteWeb(app).Handler()
	if err := app.Connect(); err != nil {
		t.Fatal(err)
	}
	defer svc.Stop()

	base := fmt.Sprintf("http://%s:%d", proxyIP, set.RemoteAdminPort)
	jar, _ := cookiejar.New(nil)
	client := &http.Client{Jar: jar, Timeout: 10 * time.Second, Transport: &http.Transport{DialContext: rnet.DialContext, DisableKeepAlives: true}}
	call := func(method, path, body string) (int, string, error) {
		req, _ := http.NewRequest(method, base+path, strings.NewReader(body))
		if method == "POST" {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", base)
		}
		resp, err := client.Do(req)
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), nil
	}
	// 等握手和监听就绪
	deadline := time.Now().Add(20 * time.Second)
	for {
		code, _, err := call("GET", "/api/auth", "")
		if err == nil && code == 200 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("remote admin not reachable: %v", err)
		}
		time.Sleep(200 * time.Millisecond)
	}

	if got := svc.Status().AdminListen; len(got) != 1 || got[0] != base+"/" {
		t.Fatalf("AdminListen = %v", got)
	}
	if code, _, err := call("GET", "/api/state", ""); err != nil || code != 401 {
		t.Fatalf("unauthenticated state: %d %v", code, err)
	}
	if code, body, _ := call("POST", "/api/login", `{"psk":"`+key(9)+`"}`); code != 401 {
		t.Fatalf("wrong psk: %d %s", code, body)
	}
	if code, body, err := call("POST", "/api/login", `{"psk":"`+psk+`"}`); err != nil || code != 200 {
		t.Fatalf("login: %d %s %v", code, body, err)
	}
	code, body, err := call("GET", "/api/state", "")
	if err != nil || code != 200 {
		t.Fatalf("state: %d %v", code, err)
	}
	if strings.Contains(body, psk) || strings.Contains(body, proxyPriv) {
		t.Fatal("state leaks key material")
	}
	var st struct {
		Remote   bool        `json:"remote"`
		Settings settingsDTO `json:"settings"`
		Status   struct {
			Admin []string `json:"admin_listen"`
		} `json:"status"`
	}
	if err := json.Unmarshal([]byte(body), &st); err != nil || !st.Remote || len(st.Status.Admin) != 1 {
		t.Fatalf("state: %s", body)
	}

	// 修改 ACL 并保存：热更新，不重建隧道，响应能正常返回且 reconnected=false。
	tunBefore := svc.Tunnel()
	st.Settings.ACLAllow = "127.0.0.1\n192.0.2.0/24"
	b, _ := json.Marshal(st.Settings)
	scode, sbody, serr := call("POST", "/api/save", string(b))
	if serr != nil || scode != 200 || !strings.Contains(sbody, `"reconnected":false`) {
		t.Fatalf("save: %d %s %v", scode, sbody, serr)
	}
	if svc.Tunnel() != tunBefore {
		t.Fatal("只改 ACL 不应重建隧道")
	}
	deadline = time.Now().Add(30 * time.Second)
	for {
		code, body, err := call("GET", "/api/state", "")
		if err == nil && code == 200 {
			var got struct{ Settings settingsDTO }
			if json.Unmarshal([]byte(body), &got) == nil && got.Settings.ACLAllow == "127.0.0.1\n192.0.2.0/24" {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("ACL change not visible after save: %d %v", code, err)
		}
		time.Sleep(500 * time.Millisecond)
	}
	if got := app.Settings().ACLAllow; len(got) != 2 {
		t.Fatalf("saved ACL: %v", got)
	}
	// PSK 没变，会话在重建隧道后仍然有效；退出登录后失效
	if code, _, err := call("POST", "/api/logout", "{}"); err != nil || code != 200 {
		t.Fatalf("logout: %d %v", code, err)
	}
	if code, _, _ := call("GET", "/api/state", ""); code != 401 {
		t.Fatalf("after logout: %d", code)
	}
}
