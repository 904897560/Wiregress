package ui

import (
	"encoding/json"
	"strings"
	"testing"

	"wiregress/internal/auth"
	"wiregress/internal/config"
)

type stateDTO struct {
	Settings settingsDTO `json:"settings"`
	Status   statusDTO   `json:"status"`
}

func getState(t *testing.T, w *Web) (stateDTO, string) {
	t.Helper()
	code, body := do(t, "GET", w.URL()+"api/state", "", "", nil)
	if code != 200 {
		t.Fatalf("api/state: %d %s", code, body)
	}
	var st stateDTO
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatal(err)
	}
	return st, body
}

func TestStateHasHTTPFilesAndShell(t *testing.T) {
	w, _ := newTestWeb(t)
	st, body := getState(t, w)
	if h := st.Settings.HTTPFiles; h == nil || h.Enabled || h.Port != 8000 {
		t.Fatalf("默认 http_files: %+v", h)
	}
	if s := st.Settings.Shell; s == nil || *s != (config.ShellSettings{Port: 2323, Program: "powershell", MaxSessions: 5, IdleTimeoutMin: 30}) {
		t.Fatalf("默认 shell: %+v", s)
	}
	for _, k := range []string{`"http_files":{"listen":[],"last_error":""}`, `"shell":{"listen":[],"sessions":0,"last_error":""}`} {
		if !strings.Contains(body, k) {
			t.Errorf("api/state 缺少 %s\n%s", k, body)
		}
	}
	// api/status 同样带状态字段，不带设置。
	_, sb := do(t, "GET", w.URL()+"api/status", "", "", nil)
	if !strings.Contains(sb, `"http_files":{"listen":[]`) || !strings.Contains(sb, `"shell":{"listen":[]`) || strings.Contains(sb, `"settings"`) {
		t.Errorf("api/status: %s", sb)
	}
}

func TestSaveHTTPFilesAndShellRoundTrip(t *testing.T) {
	w, app := newTestWeb(t)
	save := func(d settingsDTO) (int, string) {
		d.SocksPort, d.HTTPPort, d.RemoteAdmin = 1081, 8081, true
		b, _ := json.Marshal(d)
		return do(t, "POST", w.URL()+"api/save", "application/json", string(b), nil)
	}
	hf := config.HTTPFilesSettings{Enabled: true, Port: 8100}
	sh := config.ShellSettings{Enabled: true, Port: 2424, Program: "cmd", MaxSessions: 9, IdleTimeoutMin: 120}
	if code, body := save(settingsDTO{HTTPFiles: &hf, Shell: &sh}); code != 200 {
		t.Fatalf("保存: %d %s", code, body)
	}
	st, _ := getState(t, w)
	if *st.Settings.HTTPFiles != hf || *st.Settings.Shell != sh {
		t.Fatalf("读回: %+v %+v", st.Settings.HTTPFiles, st.Settings.Shell)
	}
	loaded, err := config.Load(app.CfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.HTTPFiles != hf || loaded.Shell != sh {
		t.Fatalf("落盘内容: %+v %+v", loaded.HTTPFiles, loaded.Shell)
	}

	// 缺省（旧页面）沿用原设置。
	if code, body := save(settingsDTO{}); code != 200 {
		t.Fatalf("省略字段: %d %s", code, body)
	}
	if s := app.Settings(); s.HTTPFiles != hf || s.Shell != sh {
		t.Fatalf("省略字段不应改动设置: %+v %+v", s.HTTPFiles, s.Shell)
	}

	// 程序名大小写和空白被规范化。
	sh2 := sh
	sh2.Program = "  PowerShell "
	if code, body := save(settingsDTO{Shell: &sh2}); code != 200 {
		t.Fatalf("规范化: %d %s", code, body)
	}
	if s := app.Settings(); s.Shell.Program != "powershell" {
		t.Fatalf("Program = %q", s.Shell.Program)
	}
}

func TestSaveHTTPFilesAndShellValidation(t *testing.T) {
	w, app := newTestWeb(t)
	cases := []struct {
		name string
		dto  settingsDTO
		want string
	}{
		{"http port", settingsDTO{HTTPFiles: &config.HTTPFilesSettings{Enabled: true, Port: 70000}}, "HTTP 文件服务端口"},
		{"http port conflicts with socks", settingsDTO{HTTPFiles: &config.HTTPFilesSettings{Enabled: true, Port: 1081}}, "SOCKS5"},
		{"shell program", settingsDTO{Shell: &config.ShellSettings{Enabled: true, Port: 2323, Program: "bash", MaxSessions: 5, IdleTimeoutMin: 30}}, "程序"},
		{"shell sessions", settingsDTO{Shell: &config.ShellSettings{Enabled: true, Port: 2323, Program: "cmd", MaxSessions: 51, IdleTimeoutMin: 30}}, "最大会话数"},
		{"shell idle", settingsDTO{Shell: &config.ShellSettings{Enabled: true, Port: 2323, Program: "cmd", MaxSessions: 5, IdleTimeoutMin: 0}}, "空闲超时"},
		{"shell port conflicts with remote admin", settingsDTO{Shell: &config.ShellSettings{Enabled: true, Port: 9090, Program: "cmd", MaxSessions: 5, IdleTimeoutMin: 30}}, "远程管理"},
	}
	for _, tc := range cases {
		d := tc.dto
		d.SocksPort, d.HTTPPort, d.RemoteAdmin = 1081, 8081, true
		b, _ := json.Marshal(d)
		code, body := do(t, "POST", w.URL()+"api/save", "application/json", string(b), nil)
		if code != 400 || !strings.Contains(body, tc.want) {
			t.Errorf("%s: %d %s（期望包含 %q）", tc.name, code, body, tc.want)
		}
	}
	if s := app.Settings(); s.HTTPFiles.Enabled || s.Shell.Enabled {
		t.Error("校验失败的保存不应改动设置")
	}
}

func TestPageHasHTTPFilesAndShellSections(t *testing.T) {
	w, _ := newTestWeb(t)
	_, page := do(t, "GET", w.URL(), "", "", nil)
	for _, want := range []string{
		"文件服务（FTP / HTTP）", `id="hf-enable"`, `id="hf-port"`, "curl -T file", "copy http://",
		"Telnet Shell", `id="sh-enable"`, `id="sh-port"`, `id="sh-program"`, `id="sh-max"`, `id="sh-idle"`, `id="sh-nopsk"`,
		"能通过认证的人可以以当前 Windows 用户身份执行任意命令。拿到 conf 文件的人知道 PresharedKey。",
		`id="st-hf-listen"`, `id="st-hf-err"`, `id="st-sh-listen"`, `id="st-sh-sessions"`, `id="st-sh-err"`,
		"collectHttpFiles", "collectShell",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("页面缺少 %q", want)
		}
	}
}

func TestRemoteSaveHTTPFilesAndShell(t *testing.T) {
	e := newRemoteEnv(t, wgWithPSKs(3))
	c := e.client()
	if c.login(key(3)) != 200 {
		t.Fatal("登录失败")
	}
	_, body := c.get("/api/state")
	if !strings.Contains(body, `"http_files":{"enabled":false,"port":8000}`) || !strings.Contains(body, `"shell":{"enabled":false,"port":2323,"program":"powershell","max_sessions":5,"idle_timeout_min":30}`) {
		t.Fatalf("远程 api/state 缺少新设置: %s", body)
	}
	if !strings.Contains(body, `"http_files":{"listen":[]`) || !strings.Contains(body, `"shell":{"listen":[]`) {
		t.Fatalf("远程 api/state 缺少新状态: %s", body)
	}
	code, resp := c.post("/api/save", `{"socks_port":1080,"http_port":8080,"remote_admin":true,"remote_admin_port":9090,"http_files":{"enabled":true,"port":8123},"shell":{"enabled":true,"port":2400,"program":"cmd","max_sessions":3,"idle_timeout_min":10}}`)
	if code != 200 {
		t.Fatalf("远程保存: %d %s", code, resp)
	}
	s := e.app.Settings()
	if !s.HTTPFiles.Enabled || s.HTTPFiles.Port != 8123 || !s.Shell.Enabled || s.Shell.Port != 2400 || s.Shell.Program != "cmd" || s.Shell.MaxSessions != 3 || s.Shell.IdleTimeoutMin != 10 {
		t.Fatalf("设置: %+v %+v", s.HTTPFiles, s.Shell)
	}
}

func TestRemoteLoginSharesLimiterWithApp(t *testing.T) {
	e := newRemoteEnv(t, wgWithPSKs(3))
	if e.app.Limiter == nil {
		t.Fatal("App 应创建 Limiter")
	}
	// 远程管理登录失败累计到共享的 Limiter（Telnet Shell 用同一个实例）。
	c := e.client()
	for i := 0; i < auth.MaxFails; i++ {
		if code := c.login(key(9)); code != 401 && code != 429 {
			t.Fatalf("第 %d 次错误登录: %d", i+1, code)
		}
	}
	if !e.app.Limiter.Locked("127.0.0.1", e.clock.Now()) {
		t.Fatal("5 次失败后共享 Limiter 应锁定该 IP")
	}
	if code := c.login(key(3)); code != 429 {
		t.Fatalf("锁定期间正确的 PSK 也应被拒绝: %d", code)
	}

	// 反方向：Shell 一侧让 Limiter 锁定后，远程管理登录被拒绝。
	e2 := newRemoteEnv(t, wgWithPSKs(3))
	for i := 0; i < auth.MaxFails; i++ {
		e2.app.Limiter.Fail("127.0.0.1", e2.clock.Now())
	}
	if code := e2.client().login(key(3)); code != 429 {
		t.Fatalf("Shell 一侧锁定后远程登录应被拒绝: %d", code)
	}
	e2.clock.Advance(auth.Lockout + 1)
	if code := e2.client().login(key(3)); code != 200 {
		t.Fatalf("锁定期满后应可登录: %d", code)
	}
}
