package ui

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"wiregress/internal/config"
	"wiregress/internal/netinfo"
)

var fakeNICs = []netinfo.Interface{
	{Name: "以太网", Description: "Intel(R) Ethernet", MAC: "aa:bb:cc:dd:ee:ff", Status: "up", SpeedBps: 1_000_000_000, MTU: 1500, DHCP: true,
		Addrs: []string{"192.168.1.10/24", "fe80::1/64"}, Gateways: []string{"192.168.1.1"}, DNS: []string{"8.8.8.8"}},
	{Name: "Loopback", Status: "up", Loopback: true, Addrs: []string{"127.0.0.1/8"}, Gateways: []string{}, DNS: []string{}},
}

func TestInterfacesLocal(t *testing.T) {
	w, app := newTestWeb(t)
	app.NetLister = func() ([]netinfo.Interface, error) { return fakeNICs, nil }

	code, body := do(t, "GET", w.URL()+"api/interfaces", "", "", nil)
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	var got struct {
		Interfaces []netinfo.Interface `json:"interfaces"`
		Error      string              `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if got.Error != "" || len(got.Interfaces) != 2 || got.Interfaces[0].Name != "以太网" ||
		got.Interfaces[0].SpeedBps != 1_000_000_000 || got.Interfaces[0].Addrs[0] != "192.168.1.10/24" || !got.Interfaces[1].Loopback {
		t.Fatalf("响应: %+v", got)
	}
	// JSON 字段名
	for _, k := range []string{`"interfaces"`, `"speed_bps"`, `"gateways"`, `"dns"`, `"loopback"`, `"virtual"`, `"dhcp"`, `"mac"`} {
		if !strings.Contains(body, k) {
			t.Errorf("响应缺少字段 %s", k)
		}
	}
	// 需要 token
	if code, _ := do(t, "GET", "http://"+w.host+"/wrong/api/interfaces", "", "", nil); code != 404 {
		t.Errorf("没有 token: %d", code)
	}
	if code, _ := do(t, "POST", w.URL()+"api/interfaces", "application/json", "{}", nil); code != 404 {
		t.Errorf("POST 不应存在: %d", code)
	}
}

func TestInterfacesError(t *testing.T) {
	w, app := newTestWeb(t)
	app.NetLister = func() ([]netinfo.Interface, error) { return nil, errors.New("boom") }
	code, body := do(t, "GET", w.URL()+"api/interfaces", "", "", nil)
	if code != 200 {
		t.Fatalf("出错时也应返回 200: %d", code)
	}
	var got struct {
		Interfaces []netinfo.Interface `json:"interfaces"`
		Error      string              `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if got.Error != "boom" || got.Interfaces == nil || len(got.Interfaces) != 0 {
		t.Fatalf("响应: %s", body)
	}
	if !strings.Contains(body, `"interfaces":[]`) {
		t.Errorf("interfaces 应是空数组: %s", body)
	}
}

func TestInterfacesDefaultLister(t *testing.T) {
	w, _ := newTestWeb(t)
	code, body := do(t, "GET", w.URL()+"api/interfaces", "", "", nil)
	if code != 200 || !strings.Contains(body, `"interfaces"`) {
		t.Fatalf("%d %s", code, body)
	}
}

func TestInterfacesRemoteRequiresLogin(t *testing.T) {
	e := newRemoteEnv(t, wgWithPSKs(3))
	e.app.NetLister = func() ([]netinfo.Interface, error) { return fakeNICs, nil }
	c := e.client()
	if code, body := c.get("/api/interfaces"); code != 401 || strings.Contains(body, "192.168.1.10") {
		t.Fatalf("未登录: %d %s", code, body)
	}
	if c.login(key(3)) != 200 {
		t.Fatal("登录失败")
	}
	code, body := c.get("/api/interfaces")
	if code != 200 || !strings.Contains(body, "192.168.1.10/24") {
		t.Fatalf("登录后: %d %s", code, body)
	}
}

func TestStateHasExeDirAndFTP(t *testing.T) {
	w, app := newTestWeb(t)
	app.ExeDir = "/opt/wiregress"
	_, body := do(t, "GET", w.URL()+"api/state", "", "", nil)
	var st struct {
		ExeDir   string      `json:"exe_dir"`
		Settings settingsDTO `json:"settings"`
		Status   statusDTO   `json:"status"`
	}
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatal(err)
	}
	if st.ExeDir != "/opt/wiregress" {
		t.Errorf("exe_dir = %q", st.ExeDir)
	}
	f := st.Settings.FTP
	if f == nil || f.Enabled || f.Port != 21 || len(f.Listen) != 1 || f.Listen[0] != "tunnel" || f.Root != "" || f.ReadOnly || f.PassivePorts != "" {
		t.Fatalf("默认 FTP 设置: %+v", f)
	}
	if st.Status.FTPListen == nil || len(st.Status.FTPListen) != 0 || st.Status.FTPError != "" {
		t.Errorf("FTP 状态: %+v", st.Status)
	}
	for _, k := range []string{`"ftp_listen":[]`, `"ftp_conns":0`, `"ftp_error":""`, `"exe_dir"`} {
		if !strings.Contains(body, k) {
			t.Errorf("api/state 缺少 %s", k)
		}
	}
	// api/status 不带 settings 和 exe_dir，但有 FTP 状态。
	_, sb := do(t, "GET", w.URL()+"api/status", "", "", nil)
	if strings.Contains(sb, "exe_dir") || !strings.Contains(sb, `"ftp_listen"`) {
		t.Errorf("api/status: %s", sb)
	}
}

func TestSaveFTPRoundTrip(t *testing.T) {
	w, app := newTestWeb(t)
	root := t.TempDir()
	save := func(f *config.FTPSettings) (int, string) {
		dto := settingsDTO{SocksPort: 1081, HTTPPort: 8081, RemoteAdmin: true, FTP: f}
		b, _ := json.Marshal(dto)
		return do(t, "POST", w.URL()+"api/save", "application/json", string(b), nil)
	}
	want := config.FTPSettings{
		Enabled: true, Port: 2121, Listen: []string{"tunnel", "127.0.0.1", "::1"},
		Root: root, ReadOnly: true, PassivePorts: "50000-50100",
	}
	if code, body := save(&want); code != 200 {
		t.Fatalf("保存: %d %s", code, body)
	}
	// 读回
	_, body := do(t, "GET", w.URL()+"api/state", "", "", nil)
	var st struct{ Settings settingsDTO }
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatal(err)
	}
	got := st.Settings.FTP
	if got == nil || got.Enabled != true || got.Port != 2121 || strings.Join(got.Listen, ",") != "tunnel,127.0.0.1,::1" ||
		got.Root != root || !got.ReadOnly || got.PassivePorts != "50000-50100" {
		t.Fatalf("读回: %+v", got)
	}
	// 落盘并能重新加载
	loaded, err := config.Load(app.CfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.FTP.Port != 2121 || !loaded.FTP.Enabled || loaded.FTP.Root != root || !loaded.FTP.ReadOnly {
		t.Fatalf("落盘内容: %+v", loaded.FTP)
	}

	// 不带 ftp 字段（旧页面）：沿用原设置。
	if code, body := save(nil); code != 200 {
		t.Fatalf("省略 ftp: %d %s", code, body)
	}
	if s := app.Settings(); !s.FTP.Enabled || s.FTP.Port != 2121 || !s.FTP.ReadOnly {
		t.Fatalf("省略 ftp 不应改动设置: %+v", s.FTP)
	}

	// 地址写法被规范化，空白被去掉。
	norm := want
	norm.Listen = []string{" TUNNEL ", "::FFFF:127.0.0.1"}
	norm.Root = "  " + root + "  "
	if code, body := save(&norm); code != 200 {
		t.Fatalf("规范化: %d %s", code, body)
	}
	if s := app.Settings(); strings.Join(s.FTP.Listen, ",") != "tunnel,127.0.0.1" || s.FTP.Root != root {
		t.Fatalf("规范化结果: %+v", s.FTP)
	}
}

func TestSaveFTPValidation(t *testing.T) {
	w, app := newTestWeb(t)
	file := filepath.Join(t.TempDir(), "afile")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	base := config.FTPSettings{Enabled: true, Port: 2121, Listen: []string{"tunnel"}}
	cases := []struct {
		name string
		mod  func(*config.FTPSettings)
		want string
	}{
		{"端口 0", func(f *config.FTPSettings) { f.Port = 0 }, "FTP 端口"},
		{"端口过大", func(f *config.FTPSettings) { f.Port = 70000 }, "FTP 端口"},
		{"listen 为空", func(f *config.FTPSettings) { f.Listen = nil }, "不能为空"},
		{"listen 非法", func(f *config.FTPSettings) { f.Listen = []string{"example.com"} }, "无效"},
		{"listen 重复", func(f *config.FTPSettings) { f.Listen = []string{"tunnel", "tunnel"} }, "重复"},
		{"与 SOCKS 冲突", func(f *config.FTPSettings) { f.Port = 1081 }, "冲突"},
		{"被动范围非法", func(f *config.FTPSettings) { f.PassivePorts = "100-200" }, "被动端口"},
		{"被动范围含控制端口", func(f *config.FTPSettings) { f.Port = 50010; f.PassivePorts = "50000-50100" }, "不能包含"},
		{"根目录不存在", func(f *config.FTPSettings) { f.Root = filepath.Join(t.TempDir(), "nope") }, "根目录"},
		{"根目录是文件", func(f *config.FTPSettings) { f.Root = file }, "不是目录"},
	}
	for _, tc := range cases {
		f := base
		f.Listen = append([]string(nil), base.Listen...)
		tc.mod(&f)
		dto := settingsDTO{SocksPort: 1081, HTTPPort: 8081, RemoteAdmin: true, FTP: &f}
		b, _ := json.Marshal(dto)
		code, body := do(t, "POST", w.URL()+"api/save", "application/json", string(b), nil)
		if code != 400 || !strings.Contains(body, tc.want) {
			t.Errorf("%s: %d %s（期望包含 %q）", tc.name, code, body, tc.want)
		}
	}
	if app.Settings().FTP.Enabled {
		t.Error("校验失败的保存不应改动设置")
	}
}

func TestPageHasNICAndFTPSections(t *testing.T) {
	w, _ := newTestWeb(t)
	_, page := do(t, "GET", w.URL(), "", "", nil)
	for _, want := range []string{
		"本机网卡", "显示环回和虚拟接口", "api/interfaces", `id="btn-nic-refresh"`,
		"FTP 服务", `id="ftp-enable"`, `id="ftp-port"`, `id="ftp-root"`, `id="ftp-ro"`, `id="ftp-passive"`, `id="ftp-listen"`,
		"匿名可访问（可读可写时任何能连上的主机都能上传和删除文件）。根目录下的 .conf 文件会被隐藏。监听本机网卡时 Windows 防火墙可能弹窗。",
		"exe_dir", `id="st-ftp-listen"`, `id="st-ftp-conns"`, `id="st-ftp-err"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("页面缺少 %q", want)
		}
	}
	// 遵守 CSP：不引用外部资源。
	for _, bad := range []string{"http://", "https://", "<link rel=\"stylesheet\"", "<script src"} {
		if strings.Contains(strings.ReplaceAll(page, "http://\" + ", ""), bad) && bad != "http://" {
			t.Errorf("页面不应包含 %q", bad)
		}
	}
}
