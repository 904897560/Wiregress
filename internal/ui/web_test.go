package ui

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wiregress/internal/config"
	"wiregress/internal/logx"
	"wiregress/internal/service"
	"wiregress/internal/version"
	"wiregress/internal/wgconf"
)

func key(b byte) string {
	k := make([]byte, 32)
	for i := range k {
		k[i] = b
	}
	return base64.StdEncoding.EncodeToString(k)
}

func newTestWeb(t *testing.T) (*Web, *App) {
	t.Helper()
	logw, _ := logx.New(logx.Options{})
	set := config.Defaults()
	logger := logw.Logger()
	app := NewApp(service.New(logger), logw, logger, filepath.Join(t.TempDir(), "config.json"), set)
	w, err := NewWeb(app)
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Close)
	return w, app
}

func do(t *testing.T, method, url, ctype, body string, hdr map[string]string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, url, strings.NewReader(body))
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestWebAccessControl(t *testing.T) {
	w, _ := newTestWeb(t)
	base := "http://" + w.host

	if !strings.HasPrefix(w.host, "127.0.0.1:") {
		t.Fatalf("must bind loopback only: %s", w.host)
	}
	if code, _ := do(t, "GET", w.URL(), "", "", nil); code != 200 {
		t.Fatalf("page: %d", code)
	}
	for _, p := range []string{"/", "/wrongtoken/", "/wrongtoken/api/state", "/" + w.token[:10] + "/api/state"} {
		if code, _ := do(t, "GET", base+p, "", "", nil); code != 404 {
			t.Errorf("%s: %d, want 404", p, code)
		}
	}
	// DNS rebinding：Host 不对
	if code, _ := do(t, "GET", w.URL()+"api/state", "", "", map[string]string{"Host": "evil.example:80"}); code != 403 {
		t.Errorf("bad host: %d", code)
	}
	// CSRF：非 JSON / 外部 Origin
	if code, _ := do(t, "POST", w.URL()+"api/disconnect", "application/x-www-form-urlencoded", "a=b", nil); code != 415 {
		t.Errorf("form post: %d", code)
	}
	if code, _ := do(t, "POST", w.URL()+"api/disconnect", "application/json", "{}", map[string]string{"Origin": "http://evil.example"}); code != 403 {
		t.Errorf("bad origin: %d", code)
	}
	if code, _ := do(t, "POST", w.URL()+"api/disconnect", "application/json", "{}", map[string]string{"Origin": "http://" + w.host}); code != 200 {
		t.Errorf("good origin: %d", code)
	}
}

func TestWebFaviconAndTitle(t *testing.T) {
	w, _ := newTestWeb(t)
	code, page := do(t, "GET", w.URL(), "", "", nil)
	if code != 200 || !strings.Contains(page, `href="favicon.png"`) || !strings.Contains(page, "<title>Wiregress") {
		t.Fatalf("页面缺少 favicon 或标题: %d", code)
	}
	code, body := do(t, "GET", w.URL()+"favicon.png", "", "", nil)
	if code != 200 || !strings.HasPrefix(body, "\x89PNG\r\n\x1a\n") {
		t.Fatalf("favicon: %d", code)
	}
	if code, _ := do(t, "GET", "http://"+w.host+"/wrong/favicon.png", "", "", nil); code != 404 {
		t.Fatalf("没有 token 不应能取 favicon: %d", code)
	}
}

func TestWebStatusIncludesVersion(t *testing.T) {
	oldV, oldC := version.Version, version.Commit
	t.Cleanup(func() { version.Version, version.Commit = oldV, oldC })
	version.Version, version.Commit = "9.9.9", "abc1234"

	w, _ := newTestWeb(t)
	for _, path := range []string{"api/status", "api/state"} {
		code, body := do(t, "GET", w.URL()+path, "", "", nil)
		if code != 200 {
			t.Fatalf("%s: %d", path, code)
		}
		var got struct {
			Version string `json:"version"`
		}
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatal(err)
		}
		if got.Version != "9.9.9 (abc1234)" {
			t.Errorf("%s: version = %q", path, got.Version)
		}
	}
}

func TestWebSaveMasksSecrets(t *testing.T) {
	w, app := newTestWeb(t)
	wg := "[Interface]\nPrivateKey = " + key(1) + "\nAddress = 10.0.0.2/32\n[Peer]\nPublicKey = " + key(2) +
		"\nPresharedKey = " + key(3) + "\nEndpoint = 1.2.3.4:51820\nAllowedIPs = 10.0.0.0/24\n"
	save := func(d settingsDTO) (int, string) {
		b, _ := json.Marshal(d)
		return do(t, "POST", w.URL()+"api/save", "application/json", string(b), nil)
	}
	dto := settingsDTO{WGConfig: wg, SocksPort: 1081, HTTPPort: 8081, Username: "bob", Password: "pw", ACLAllow: "127.0.0.1\n\n# c", AutoConnect: true}
	if code, body := save(dto); code != 200 {
		t.Fatalf("save: %d %s", code, body)
	}

	// 回显不能包含密钥
	_, body := do(t, "GET", w.URL()+"api/state", "", "", nil)
	if strings.Contains(body, key(1)) || strings.Contains(body, key(3)) {
		t.Fatalf("state leaks key material: %s", body)
	}
	var st struct{ Settings settingsDTO }
	json.Unmarshal([]byte(body), &st)
	if st.Settings.SocksPort != 1081 || st.Settings.Username != "bob" || st.Settings.ACLAllow != "127.0.0.1\n# c" { // 空行被丢弃，注释行保留
		t.Fatalf("settings: %+v", st.Settings)
	}

	// 原样提交回显的文本，真实密钥必须保留
	dto.WGConfig = st.Settings.WGConfig
	if code, body := save(dto); code != 200 {
		t.Fatalf("resave: %d %s", code, body)
	}
	got := app.Settings().WGConfig
	if !strings.Contains(got, key(1)) || !strings.Contains(got, key(3)) {
		t.Fatalf("secrets lost after masked resave:\n%s", got)
	}

	// 校验失败要返回 400，且不改动已保存配置
	dto.SocksPort = 99999
	if code, _ := save(dto); code != 400 {
		t.Fatalf("invalid port: %d", code)
	}
	if app.Settings().SocksPort != 1081 {
		t.Fatal("invalid save must not apply")
	}
	dto.SocksPort = 1081
	dto.WGConfig = "[Interface]\nPrivateKey = " + wgconf.Unchanged + "\n"
	if code, _ := save(dto); code != 400 {
		t.Fatalf("broken wg config: %d", code)
	}

	// 只填用户名或只填密码要被拒绝；两者都留空则关闭认证
	dto.WGConfig = st.Settings.WGConfig
	dto.Password = ""
	if code, body := save(dto); code != 400 || !strings.Contains(body, "同时填写或同时留空") {
		t.Fatalf("username only: %d %s", code, body)
	}
	dto.Username, dto.Password = "", "pw"
	if code, _ := save(dto); code != 400 {
		t.Fatalf("password only: %d", code)
	}
	dto.Username, dto.Password = "", ""
	if code, body := save(dto); code != 200 {
		t.Fatalf("auth off: %d %s", code, body)
	}
	if s := app.Settings(); s.AuthEnabled() || s.Username != "" || s.Password != "" {
		t.Fatalf("auth should be off: %+v", s)
	}

	// 重新生成密码的接口已删除
	if code, _ := do(t, "POST", w.URL()+"api/regen-password", "application/json", "{}", nil); code != 404 {
		t.Fatalf("regen-password should be gone: %d", code)
	}
}

func TestDescribe(t *testing.T) {
	now := time.Now()
	if cs := Describe(service.Status{}, now); cs.Running || cs.Text != "未连接" {
		t.Fatalf("%+v", cs)
	}
	if cs := Describe(service.Status{Running: true}, now); cs.Handshake || !strings.Contains(cs.Text, "等待") {
		t.Fatalf("%+v", cs)
	}
	cs := Describe(service.Status{Running: true, LastHandshake: now.Add(-30 * time.Second)}, now)
	if !cs.Handshake || cs.Text != "已连接" || !strings.Contains(cs.Last, "30 秒前") {
		t.Fatalf("%+v", cs)
	}
}
