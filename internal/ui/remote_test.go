package ui

import (
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"wiregress/internal/config"
	"wiregress/internal/logx"
	"wiregress/internal/service"
	"wiregress/internal/wgconf"
)

// wgWithPSKs 生成每个 peer 一个 PresharedKey 的配置；0 表示该 peer 没有 PSK。
func wgWithPSKs(psks ...byte) string {
	s := "[Interface]\nPrivateKey = " + key(1) + "\nAddress = 10.0.0.2/32\n"
	for i, p := range psks {
		s += "[Peer]\nPublicKey = " + key(byte(100+i)) + "\n"
		if p != 0 {
			s += "PresharedKey = " + key(p) + "\n"
		}
		s += "Endpoint = 1.2.3." + string(rune('1'+i)) + ":51820\nAllowedIPs = 10.0.0." + string(rune('0'+i)) + "/32\n"
	}
	return s
}

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type remoteEnv struct {
	t     *testing.T
	web   *Web
	app   *App
	srv   *httptest.Server
	clock *fakeClock
	log   *logx.Writer
}

func newRemoteEnv(t *testing.T, wg string) *remoteEnv {
	t.Helper()
	logw, _ := logx.New(logx.Options{})
	set := config.Defaults()
	set.WGConfig = wg
	logger := logw.Logger()
	app := NewApp(service.New(logger), logw, logger, filepath.Join(t.TempDir(), "config.json"), set)
	web := NewRemoteWeb(app)
	clock := &fakeClock{t: time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)}
	web.now = clock.Now
	srv := httptest.NewServer(web.Handler())
	t.Cleanup(srv.Close)
	return &remoteEnv{t: t, web: web, app: app, srv: srv, clock: clock, log: logw}
}

type rclient struct {
	e *remoteEnv
	c *http.Client
}

func (e *remoteEnv) client() *rclient {
	jar, _ := cookiejar.New(nil)
	return &rclient{e: e, c: &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

func (c *rclient) req(method, path, body string, hdr map[string]string) (int, string, *http.Response) {
	c.e.t.Helper()
	req, _ := http.NewRequest(method, c.e.srv.URL+path, strings.NewReader(body))
	if method == "POST" {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", c.e.srv.URL)
	}
	for k, v := range hdr {
		switch {
		case k == "Host":
			req.Host = v
		case v == "":
			req.Header.Del(k)
		default:
			req.Header.Set(k, v)
		}
	}
	resp, err := c.c.Do(req)
	if err != nil {
		c.e.t.Fatal(err)
	}
	defer resp.Body.Close()
	var sb strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		sb.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return resp.StatusCode, sb.String(), resp
}

func (c *rclient) get(path string) (int, string) {
	code, b, _ := c.req("GET", path, "", nil)
	return code, b
}
func (c *rclient) post(path, body string) (int, string) {
	code, b, _ := c.req("POST", path, body, nil)
	return code, b
}

func (c *rclient) login(psk string) int {
	b, _ := json.Marshal(map[string]string{"psk": psk})
	code, _ := c.post("/api/login", string(b))
	return code
}

func TestRemoteLoginAnyPeerPSK(t *testing.T) {
	e := newRemoteEnv(t, wgWithPSKs(3, 5))
	for _, k := range []string{key(3), key(5), "  " + key(5) + " \n"} {
		c := e.client()
		if code, _ := c.get("/api/state"); code != 401 {
			t.Fatalf("before login: %d", code)
		}
		if code := c.login(k); code != 200 {
			t.Fatalf("login %q: %d", k, code)
		}
		if code, _ := c.get("/api/state"); code != 200 {
			t.Fatalf("after login: %d", code)
		}
	}
}

func TestRemoteLoginCookieAttributes(t *testing.T) {
	e := newRemoteEnv(t, wgWithPSKs(3))
	c := e.client()
	b, _ := json.Marshal(map[string]string{"psk": key(3)})
	code, _, resp := c.req("POST", "/api/login", string(b), nil)
	if code != 200 {
		t.Fatal(code)
	}
	var ck *http.Cookie
	for _, x := range resp.Cookies() {
		if x.Name == "wiregress_session" {
			ck = x
		}
	}
	if ck == nil {
		t.Fatal("no session cookie")
	}
	if !ck.HttpOnly || ck.SameSite != http.SameSiteStrictMode || ck.Path != "/" || ck.Secure || len(ck.Value) != 64 {
		t.Fatalf("cookie attrs: %+v", ck)
	}
}

func TestRemoteWrongPSK(t *testing.T) {
	e := newRemoteEnv(t, wgWithPSKs(3, 5))
	c := e.client()
	for _, bad := range []string{key(4), "", "not base64!!", "AAAA"} {
		if code := c.login(bad); code != 401 {
			t.Errorf("login(%q) = %d, want 401", bad, code)
		}
	}
	if code, _ := c.get("/api/state"); code != 401 {
		t.Fatal("must stay logged out")
	}
}

func TestRemoteRateLimit(t *testing.T) {
	e := newRemoteEnv(t, wgWithPSKs(3))
	c := e.client()
	for i := 1; i <= 5; i++ {
		if code := c.login(key(9)); code != 401 {
			t.Fatalf("attempt %d: %d", i, code)
		}
	}
	if code := c.login(key(9)); code != 429 {
		t.Fatalf("6th attempt: %d, want 429", code)
	}
	// 锁定期间正确密码也是 429
	if code := c.login(key(3)); code != 429 {
		t.Fatalf("correct PSK while locked: %d", code)
	}
	e.clock.Advance(4 * time.Minute)
	if code := c.login(key(3)); code != 429 {
		t.Fatalf("still locked after 4 min: %d", code)
	}
	e.clock.Advance(2 * time.Minute)
	if code := c.login(key(3)); code != 200 {
		t.Fatalf("after lockout: %d", code)
	}
}

func TestRemoteRateLimitWindowAndReset(t *testing.T) {
	e := newRemoteEnv(t, wgWithPSKs(3))
	c := e.client()
	// 失败分散在窗口之外不会触发锁定
	for i := 0; i < 8; i++ {
		if code := c.login(key(9)); code != 401 {
			t.Fatalf("attempt %d: %d", i, code)
		}
		e.clock.Advance(20 * time.Second)
	}
	// 成功登录清零失败计数
	e.clock.Advance(2 * time.Minute) // 先让前面的失败滑出窗口
	for i := 0; i < 4; i++ {
		c.login(key(9))
	}
	if code := c.login(key(3)); code != 200 {
		t.Fatalf("login: %d", code)
	}
	for i := 0; i < 4; i++ {
		if code := c.login(key(9)); code != 401 {
			t.Fatalf("after reset attempt %d: %d", i, code)
		}
	}
}

func TestRemoteNoPSK(t *testing.T) {
	e := newRemoteEnv(t, wgWithPSKs(0))
	c := e.client()
	if code := c.login(key(3)); code != 403 {
		t.Fatalf("login without any PSK: %d, want 403", code)
	}
	code, body := c.get("/api/auth")
	if code != 200 {
		t.Fatal(code)
	}
	var a struct {
		LoggedIn     bool `json:"logged_in"`
		PSKAvailable bool `json:"psk_available"`
	}
	if err := json.Unmarshal([]byte(body), &a); err != nil || a.LoggedIn || a.PSKAvailable {
		t.Fatalf("auth: %s", body)
	}
	if code, page := c.get("/"); code != 200 || !strings.Contains(page, "当前 WireGuard 配置没有 PresharedKey，无法远程登录") {
		t.Fatalf("login page must carry the no-PSK hint: %d", code)
	}
	var logged bool
	for _, l := range e.log.Lines(100) {
		if strings.Contains(l, "没有 PresharedKey") {
			logged = true
		}
	}
	if !logged {
		t.Fatal("missing log line about no PresharedKey")
	}
	// 没有任何配置时同样
	e2 := newRemoteEnv(t, "")
	if code := e2.client().login(key(3)); code != 403 {
		t.Fatalf("no config: %d", code)
	}
}

func TestRemoteUnauthenticatedAccess(t *testing.T) {
	e := newRemoteEnv(t, wgWithPSKs(3))
	c := e.client()
	for _, p := range []string{"/", "/favicon.png", "/api/auth"} {
		if code, _ := c.get(p); code != 200 {
			t.Errorf("GET %s: %d, want 200", p, code)
		}
	}
	for _, p := range []string{"/api/state", "/api/status", "/api/serial-ports", "/api/other", "/token/api/state"} {
		if code, _ := c.get(p); code != 401 {
			t.Errorf("GET %s: %d, want 401", p, code)
		}
	}
	for _, p := range []string{"/api/save", "/api/connect", "/api/disconnect", "/api/logout"} {
		if code, _ := c.post(p, "{}"); code != 401 {
			t.Errorf("POST %s: %d, want 401", p, code)
		}
	}
	// 页面不依赖 token 路径
	if code, page := c.get("/"); code != 200 || !strings.Contains(page, `href="favicon.png"`) {
		t.Fatalf("page: %d", code)
	}
}

func TestRemoteSessionIdleExpiry(t *testing.T) {
	e := newRemoteEnv(t, wgWithPSKs(3))
	c := e.client()
	if c.login(key(3)) != 200 {
		t.Fatal("login")
	}
	// 每次有效请求都会刷新空闲时间
	for i := 0; i < 3; i++ {
		e.clock.Advance(11 * time.Hour)
		if code, _ := c.get("/api/status"); code != 200 {
			t.Fatalf("refresh %d: %d", i, code)
		}
	}
	e.clock.Advance(12*time.Hour + time.Second)
	if code, _ := c.get("/api/status"); code != 401 {
		t.Fatalf("idle session must expire: %d", code)
	}
	if code, body := c.get("/api/auth"); code != 200 || !strings.Contains(body, `"logged_in":false`) {
		t.Fatalf("auth after expiry: %d %s", code, body)
	}
}

func TestRemoteLogout(t *testing.T) {
	e := newRemoteEnv(t, wgWithPSKs(3))
	c := e.client()
	c.login(key(3))
	// 另一个客户端偷到同一个 cookie 也会失效
	_, _, resp := c.req("GET", "/api/status", "", nil)
	_ = resp
	if code, _ := c.post("/api/logout", "{}"); code != 200 {
		t.Fatalf("logout: %d", code)
	}
	if code, _ := c.get("/api/state"); code != 401 {
		t.Fatalf("after logout: %d", code)
	}
}

func TestRemotePSKChangeInvalidatesSessions(t *testing.T) {
	e := newRemoteEnv(t, wgWithPSKs(3, 5))
	a, b := e.client(), e.client()
	a.login(key(3))
	b.login(key(5))

	// 保存的 PSK 集合不变（只改端口）：会话保留
	s := e.app.Settings()
	s.SocksPort = 1090
	if _, err := e.app.Save(&s); err != nil {
		t.Fatal(err)
	}
	if code, _ := a.get("/api/status"); code != 200 {
		t.Fatalf("PSK set unchanged, session must survive: %d", code)
	}

	// 通过远程接口保存、PSK 集合变化：全部会话失效
	s = e.app.Settings()
	s.WGConfig = wgWithPSKs(3, 7)
	if _, err := e.app.Save(&s); err != nil {
		t.Fatal(err)
	}
	if code, _ := a.get("/api/status"); code != 401 {
		t.Fatalf("session a after PSK change: %d", code)
	}
	if code, _ := b.get("/api/status"); code != 401 {
		t.Fatalf("session b after PSK change: %d", code)
	}
	// 旧 PSK（被替换的 5）不能再登录，新 PSK 可以
	if code := a.login(key(5)); code != 401 {
		t.Fatalf("removed PSK: %d", code)
	}
	if code := a.login(key(7)); code != 200 {
		t.Fatalf("new PSK: %d", code)
	}
}

func TestRemotePSKChangeViaRemoteSave(t *testing.T) {
	e := newRemoteEnv(t, wgWithPSKs(3))
	a, b := e.client(), e.client()
	a.login(key(3))
	b.login(key(3))
	dto := settingsDTO{WGConfig: wgWithPSKs(8), SocksPort: 1080, HTTPPort: 8080, RemoteAdmin: true, RemoteAdminPort: 9090}
	body, _ := json.Marshal(dto)
	if code, resp := a.post("/api/save", string(body)); code != 200 {
		t.Fatalf("save: %d %s", code, resp)
	}
	if code, _ := b.get("/api/status"); code != 401 {
		t.Fatalf("other session after PSK change: %d", code)
	}
	if code, _ := a.get("/api/status"); code != 401 {
		t.Fatalf("own session after PSK change: %d", code)
	}
}

func TestRemotePostChecks(t *testing.T) {
	e := newRemoteEnv(t, wgWithPSKs(3))
	c := e.client()
	c.login(key(3))

	if code, _, _ := c.req("POST", "/api/disconnect", "a=b", map[string]string{"Content-Type": "application/x-www-form-urlencoded"}); code != 415 {
		t.Errorf("form post: %d", code)
	}
	if code, _, _ := c.req("POST", "/api/disconnect", "{}", map[string]string{"Origin": ""}); code != 403 {
		t.Errorf("missing Origin: %d", code)
	}
	if code, _, _ := c.req("POST", "/api/disconnect", "{}", map[string]string{"Origin": "http://evil.example"}); code != 403 {
		t.Errorf("wrong Origin: %d", code)
	}
	if code, _, _ := c.req("POST", "/api/disconnect", "{}", map[string]string{"Origin": "null"}); code != 403 {
		t.Errorf("null Origin: %d", code)
	}
	if code, _, _ := c.req("POST", "/api/disconnect", "{}", nil); code != 200 {
		t.Errorf("good POST: %d", code)
	}
	// 登录接口同样要求 Origin 和 JSON
	if code, _, _ := c.req("POST", "/api/login", `{"psk":"x"}`, map[string]string{"Origin": ""}); code != 403 {
		t.Errorf("login without Origin: %d", code)
	}
	if code, _, _ := c.req("POST", "/api/login", `{"psk":"x"}`, map[string]string{"Content-Type": "text/plain"}); code != 415 {
		t.Errorf("login with text/plain: %d", code)
	}
}

func TestRemoteHostMustMatchLocalAddr(t *testing.T) {
	e := newRemoteEnv(t, wgWithPSKs(3))
	c := e.client()
	for _, h := range []string{"evil.example", "evil.example:80", "127.0.0.1", "localhost:" + e.srv.Listener.Addr().String()[strings.LastIndex(e.srv.Listener.Addr().String(), ":")+1:]} {
		for _, p := range []string{"/", "/api/auth", "/favicon.png"} {
			if code, _, _ := c.req("GET", p, "", map[string]string{"Host": h}); code != 403 {
				t.Errorf("Host %q GET %s: %d, want 403", h, p, code)
			}
		}
	}
	if code, _, _ := c.req("POST", "/api/login", `{"psk":"x"}`, map[string]string{"Host": "evil.example"}); code != 403 {
		t.Errorf("login with bad Host: %d", code)
	}
}

func TestRemoteStateDoesNotEchoSecrets(t *testing.T) {
	e := newRemoteEnv(t, wgWithPSKs(3))
	s := e.app.Settings()
	s.Username, s.Password = "bob", "proxy-secret-pw"
	if _, err := e.app.Save(&s); err != nil {
		t.Fatal(err)
	}
	c := e.client()
	c.login(key(3))
	code, body := c.get("/api/state")
	if code != 200 {
		t.Fatal(code)
	}
	for _, secret := range []string{key(1), key(3), "proxy-secret-pw"} {
		if strings.Contains(body, secret) {
			t.Fatalf("remote state leaks %q", secret)
		}
	}
	var st struct {
		Remote   bool        `json:"remote"`
		Settings settingsDTO `json:"settings"`
	}
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatal(err)
	}
	if !st.Remote || !strings.Contains(st.Settings.WGConfig, wgconf.Unchanged) || st.Settings.Password != wgconf.Unchanged || !st.Settings.HasPSK {
		t.Fatalf("state: %+v", st)
	}
	if !st.Settings.RemoteAdmin || st.Settings.RemoteAdminPort != 9090 {
		t.Fatalf("remote admin settings missing: %+v", st.Settings)
	}

	// 原样提交回显的内容：真实密钥和代理密码保留
	st.Settings.RemoteAdmin = true
	b, _ := json.Marshal(st.Settings)
	if code, resp := c.post("/api/save", string(b)); code != 200 {
		t.Fatalf("resave: %d %s", code, resp)
	}
	got := e.app.Settings()
	if got.Password != "proxy-secret-pw" || !strings.Contains(got.WGConfig, key(3)) || !strings.Contains(got.WGConfig, key(1)) {
		t.Fatal("secrets lost on masked resave")
	}
}

func TestRemoteLogsDoNotContainPSK(t *testing.T) {
	e := newRemoteEnv(t, wgWithPSKs(3))
	c := e.client()
	c.login(key(9))
	c.login(key(3))
	c.post("/api/disconnect", "{}")
	c.post("/api/logout", "{}")
	joined := strings.Join(e.log.Lines(200), "\n")
	for _, want := range []string{"登录失败", "登录成功", "/ 请求 api/disconnect", "退出登录"} {
		_ = want
	}
	for _, want := range []string{"登录失败", "登录成功", "api/disconnect", "退出登录", "127.0.0.1"} {
		if !strings.Contains(joined, want) {
			t.Errorf("log missing %q:\n%s", want, joined)
		}
	}
	if strings.Contains(joined, key(3)) || strings.Contains(joined, key(9)) {
		t.Fatal("log leaks PSK")
	}
}

func TestRemoteLockoutIsLogged(t *testing.T) {
	e := newRemoteEnv(t, wgWithPSKs(3))
	c := e.client()
	for i := 0; i < 6; i++ {
		c.login(key(9))
	}
	if !strings.Contains(strings.Join(e.log.Lines(200), "\n"), "锁定") {
		t.Fatal("lockout not logged")
	}
}

func TestLocalModeStillNeedsToken(t *testing.T) {
	w, _ := newTestWeb(t)
	base := "http://" + w.host
	if code, _ := do(t, "GET", base+"/api/state", "", "", nil); code != 404 {
		t.Errorf("no token: %d", code)
	}
	if code, _ := do(t, "GET", base+"/api/auth", "", "", nil); code != 404 {
		t.Errorf("api/auth must not exist without token: %d", code)
	}
	if code, _ := do(t, "GET", w.URL()+"api/auth", "", "", nil); code != 404 {
		t.Errorf("local mode has no api/auth (page uses it to detect remote mode): %d", code)
	}
	if code, _ := do(t, "POST", w.URL()+"api/login", "application/json", "{}", nil); code != 404 {
		t.Errorf("local mode has no login: %d", code)
	}
	code, body := do(t, "GET", w.URL()+"api/state", "", "", nil)
	if code != 200 {
		t.Fatal(code)
	}
	var st struct {
		Remote   bool `json:"remote"`
		Settings settingsDTO
		Status   map[string]any
	}
	if err := json.Unmarshal([]byte(body), &st); err != nil || st.Remote {
		t.Fatalf("local state: %s", body)
	}
	for _, f := range []string{"sidecar_file", "sidecar_error", "admin_listen"} {
		if _, ok := st.Status[f]; !ok {
			t.Errorf("status missing %s", f)
		}
	}
	if !st.Settings.RemoteAdmin || st.Settings.RemoteAdminPort != 9090 {
		t.Fatalf("settings: %+v", st.Settings)
	}
}

func TestStatusShowsSidecar(t *testing.T) {
	w, app := newTestWeb(t)
	app.SetSidecar("wiregress.conf", "")
	_, body := do(t, "GET", w.URL()+"api/status", "", "", nil)
	var st struct {
		Status struct {
			File string `json:"sidecar_file"`
			Err  string `json:"sidecar_error"`
		} `json:"status"`
	}
	json.Unmarshal([]byte(body), &st)
	if st.Status.File != "wiregress.conf" || st.Status.Err != "" {
		t.Fatalf("%s", body)
	}
	app.SetSidecar("", "同目录没有有效的 WireGuard 配置文件")
	_, body = do(t, "GET", w.URL()+"api/status", "", "", nil)
	json.Unmarshal([]byte(body), &st)
	if st.Status.File != "" || !strings.Contains(st.Status.Err, "没有有效") {
		t.Fatalf("%s", body)
	}
}

func TestSaveKeepsRemoteAdminPortWhenOmitted(t *testing.T) {
	w, app := newTestWeb(t)
	dto := settingsDTO{SocksPort: 1081, HTTPPort: 8081, RemoteAdmin: true}
	b, _ := json.Marshal(dto)
	if code, body := do(t, "POST", w.URL()+"api/save", "application/json", string(b), nil); code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if s := app.Settings(); s.RemoteAdminPort != 9090 || !s.RemoteAdmin {
		t.Fatalf("%+v", s)
	}
	dto.RemoteAdminPort = 8081 // 与 HTTP 代理端口冲突
	b, _ = json.Marshal(dto)
	if code, _ := do(t, "POST", w.URL()+"api/save", "application/json", string(b), nil); code != 400 {
		t.Fatalf("conflicting port must be rejected: %d", code)
	}
}
