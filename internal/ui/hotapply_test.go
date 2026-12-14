package ui

import (
	"encoding/json"
	"net"
	"slices"
	"strings"
	"testing"
)

type saveResp struct {
	OK          bool   `json:"ok"`
	Error       string `json:"error"`
	Reconnected *bool  `json:"reconnected"`
}

func parseSave(t *testing.T, body string) saveResp {
	t.Helper()
	var r saveResp
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatalf("响应不是 JSON: %q", body)
	}
	if r.Reconnected == nil {
		t.Fatalf("响应缺少 reconnected 字段: %s", body)
	}
	return r
}

func stateSettings(t *testing.T, body string) settingsDTO {
	t.Helper()
	var st struct{ Settings settingsDTO }
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatal(err)
	}
	return st.Settings
}

// 本机模式：未运行、运行中只改非 WireGuard 项、运行中改 WireGuard 配置，三种情况的 reconnected。
func TestWebSaveReportsReconnected(t *testing.T) {
	w, app := newTestWeb(t)
	wg := wgWithPSKs(3)
	set := app.Settings()
	set.WGConfig = wg
	if _, err := app.Save(&set); err != nil {
		t.Fatal(err)
	}
	save := func(d settingsDTO) (int, saveResp) {
		b, _ := json.Marshal(d)
		code, body := do(t, "POST", w.URL()+"api/save", "application/json", string(b), nil)
		return code, parseSave(t, body)
	}
	state := func() settingsDTO {
		_, body := do(t, "GET", w.URL()+"api/state", "", "", nil)
		return stateSettings(t, body)
	}

	// 未运行
	d := state()
	d.SocksPort = 1090
	if code, r := save(d); code != 200 || !r.OK || *r.Reconnected {
		t.Fatalf("未运行: %d %+v", code, r)
	}

	if err := app.Connect(); err != nil {
		t.Fatal(err)
	}
	defer app.Disconnect()
	tun := app.Svc.Tunnel()

	// 运行中只改代理端口和 ACL：不重连
	d = state()
	d.SocksPort = 1091
	d.ACLAllow = "192.0.2.0/24"
	if code, r := save(d); code != 200 || !r.OK || *r.Reconnected {
		t.Fatalf("热更新: %d %+v", code, r)
	}
	if app.Svc.Tunnel() != tun {
		t.Fatal("隧道不应被重建")
	}
	if got := app.Svc.Status().Listen; len(got) != 2 || !strings.Contains(got[0], ":1091 ") {
		t.Fatalf("Listen = %v", got)
	}

	// 改 WireGuard 配置：重连
	d = state()
	d.WGConfig = strings.Replace(d.WGConfig, "1.2.3.1:51820", "1.2.3.1:51821", 1)
	if code, r := save(d); code != 200 || !r.OK || !*r.Reconnected {
		t.Fatalf("重连: %d %+v", code, r)
	}
	if app.Svc.Tunnel() == tun || !app.Svc.Running() {
		t.Fatal("应是新的隧道")
	}

	// 校验失败：错误响应也带 reconnected=false，配置不变
	d = state()
	d.SocksPort = 99999
	if code, r := save(d); code != 400 || r.OK || *r.Reconnected || r.Error == "" {
		t.Fatalf("校验失败: %d %+v", code, r)
	}
}

// 应用失败：配置已保存，错误以“已保存，但应用失败”开头，旧监听器保持。
func TestAppSaveApplyFailureKeepsConfig(t *testing.T) {
	_, app := newTestWeb(t)
	set := app.Settings()
	set.WGConfig = wgWithPSKs(3)
	if _, err := app.Save(&set); err != nil {
		t.Fatal(err)
	}
	if err := app.Connect(); err != nil {
		t.Fatal(err)
	}
	defer app.Disconnect()
	// 在隧道的 netstack 里占用新的 SOCKS 端口，让热更新失败。
	const occupied = 1099
	l, err := app.Svc.Tunnel().Net().ListenTCP(&net.TCPAddr{IP: net.ParseIP("10.0.0.2"), Port: occupied})
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	before := app.Svc.Status().Listen

	s := app.Settings()
	s.SocksPort = occupied
	re, err := app.Save(&s)
	if err == nil || re || !strings.HasPrefix(err.Error(), "已保存，但应用失败") {
		t.Fatalf("reconnected=%v err=%v", re, err)
	}
	if app.Settings().SocksPort != occupied {
		t.Fatal("配置应已保存")
	}
	if got := app.Svc.Status().Listen; !slices.Equal(got, before) {
		t.Fatalf("旧监听器应保持: %v -> %v", before, got)
	}
}

// 远程模式：同样返回 reconnected。
func TestRemoteSaveReportsReconnected(t *testing.T) {
	e := newRemoteEnv(t, wgWithPSKs(3))
	if err := e.app.Connect(); err != nil {
		t.Fatal(err)
	}
	defer e.app.Disconnect()
	tun := e.app.Svc.Tunnel()
	c := e.client()
	if code := c.login(key(3)); code != 200 {
		t.Fatalf("login %d", code)
	}
	state := func() settingsDTO {
		code, body := c.get("/api/state")
		if code != 200 {
			t.Fatalf("state %d", code)
		}
		return stateSettings(t, body)
	}
	save := func(d settingsDTO) saveResp {
		b, _ := json.Marshal(d)
		code, body := c.post("/api/save", string(b))
		if code != 200 {
			t.Fatalf("save %d %s", code, body)
		}
		return parseSave(t, body)
	}

	d := state()
	d.HTTPPort = 8099
	d.Password = "newpw"
	d.Username = "u"
	if r := save(d); !r.OK || *r.Reconnected {
		t.Fatalf("热更新: %+v", r)
	}
	if e.app.Svc.Tunnel() != tun {
		t.Fatal("隧道不应被重建")
	}

	d = state()
	d.WGConfig = strings.Replace(d.WGConfig, "1.2.3.1:51820", "1.2.3.1:51821", 1)
	if r := save(d); !r.OK || !*r.Reconnected {
		t.Fatalf("重连: %+v", r)
	}
	if e.app.Svc.Tunnel() == tun {
		t.Fatal("应是新的隧道")
	}
}
