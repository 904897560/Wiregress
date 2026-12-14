package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func ftpOn() *Settings {
	s := Defaults()
	s.FTP.Enabled = true
	return s
}

func wantErr(t *testing.T, s *Settings, substr string) {
	t.Helper()
	err := s.Validate()
	if err == nil {
		t.Fatalf("应该报错（包含 %q）", substr)
	}
	if !strings.Contains(err.Error(), substr) {
		t.Fatalf("错误 %q 不包含 %q", err, substr)
	}
}

func TestFTPDefaults(t *testing.T) {
	s := Defaults()
	f := s.FTP
	if f.Enabled || f.Port != 21 || len(f.Listen) != 1 || f.Listen[0] != "tunnel" || f.Root != "" || f.ReadOnly || f.PassivePorts != "" {
		t.Fatalf("默认值: %+v", f)
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if got := f.EffectiveRoot("/exe/dir"); got != "/exe/dir" {
		t.Errorf("EffectiveRoot 空 = %q", got)
	}
	f.Root = "/srv/ftp"
	if got := f.EffectiveRoot("/exe/dir"); got != "/srv/ftp" {
		t.Errorf("EffectiveRoot = %q", got)
	}
	f.Root = "   "
	if got := f.EffectiveRoot("/exe/dir"); got != "/exe/dir" {
		t.Errorf("EffectiveRoot 空白 = %q", got)
	}
	if got := (FTPSettings{}).EffectiveRoot(""); got != "" {
		t.Errorf("都为空 = %q", got)
	}
}

func TestFTPSaveLoadRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	root := t.TempDir()
	s := Defaults()
	s.FTP = FTPSettings{Enabled: true, Port: 2121, Listen: []string{"tunnel", "0.0.0.0", "::1"}, Root: root, ReadOnly: true, PassivePorts: "50000-50100"}
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	var ftp map[string]any
	if err := json.Unmarshal(m["ftp"], &ftp); err != nil {
		t.Fatalf("没有 ftp 段: %s", raw)
	}
	for _, k := range []string{"enabled", "port", "listen", "root", "read_only", "passive_ports"} {
		if _, ok := ftp[k]; !ok {
			t.Errorf("ftp 段缺少 %q: %v", k, ftp)
		}
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.FTP.Port != 2121 || !got.FTP.Enabled || !got.FTP.ReadOnly || got.FTP.Root != root || got.FTP.PassivePorts != "50000-50100" ||
		strings.Join(got.FTP.Listen, ",") != "tunnel,0.0.0.0,::1" {
		t.Fatalf("读回: %+v", got.FTP)
	}
}

func TestFTPOldConfigGetsDefaults(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	// 0.3.0 的配置：没有 ftp 段。
	old := `{"version":1,"socks_port":1081,"http_port":8081,"username":"","password_enc":"","acl_allow":[],"acl_deny":[],"auto_connect":true,"consoles":[]}`
	if err := os.WriteFile(path, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if s.FTP.Enabled || s.FTP.Port != 21 || len(s.FTP.Listen) != 1 || s.FTP.Listen[0] != "tunnel" {
		t.Fatalf("旧配置的 FTP 默认值: %+v", s.FTP)
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}

	// ftp 段存在但缺字段：填默认值，已有字段保留。
	part := `{"version":1,"socks_port":1081,"http_port":8081,"ftp":{"enabled":true,"read_only":true}}`
	if err := os.WriteFile(path, []byte(part), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !s.FTP.Enabled || !s.FTP.ReadOnly || s.FTP.Port != 21 || len(s.FTP.Listen) != 1 || s.FTP.Listen[0] != "tunnel" {
		t.Fatalf("部分 ftp 段: %+v", s.FTP)
	}
	// 空 listen 也回到默认
	if err := os.WriteFile(path, []byte(`{"version":1,"ftp":{"listen":[],"port":0}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if s, err = Load(path); err != nil || s.FTP.Port != 21 || len(s.FTP.Listen) != 1 {
		t.Fatalf("空 listen: %+v %v", s.FTP, err)
	}
}

func TestFTPValidatePort(t *testing.T) {
	for _, p := range []int{0, -1, 65536} {
		s := Defaults()
		s.FTP.Port = p // 格式类字段，未启用也检查
		wantErr(t, s, "FTP 端口")
	}
	s := Defaults()
	s.FTP.Port = 65535
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestFTPValidateListen(t *testing.T) {
	good := [][]string{
		{"tunnel"}, {"TUNNEL"}, {"127.0.0.1"}, {"0.0.0.0"}, {"::"}, {"::1"}, {"192.168.1.5", "tunnel", "fe80::1"},
	}
	for _, l := range good {
		s := Defaults()
		s.FTP.Listen = l
		if err := s.Validate(); err != nil {
			t.Errorf("%v: %v", l, err)
		}
	}
	for _, l := range [][]string{{"example.com"}, {"1.2.3"}, {"256.1.1.1"}, {""}, {"tunnel", "bogus"}, {"fe80::1%eth0"}, {"1.2.3.4:21"}} {
		s := Defaults()
		s.FTP.Listen = l
		wantErr(t, s, "无效")
	}
	s := Defaults()
	s.FTP.Listen = nil
	wantErr(t, s, "不能为空")
	s.FTP.Listen = []string{}
	wantErr(t, s, "不能为空")
	for _, l := range [][]string{{"tunnel", "tunnel"}, {"tunnel", "TUNNEL"}, {"127.0.0.1", "127.0.0.1"}, {"::ffff:127.0.0.1", "127.0.0.1"}} {
		s := Defaults()
		s.FTP.Listen = l
		wantErr(t, s, "重复")
	}
	// 格式类字段未启用也检查。
	s = Defaults()
	s.FTP.Enabled = false
	s.FTP.Listen = []string{"nope"}
	wantErr(t, s, "无效")
}

func TestFTPPortConflicts(t *testing.T) {
	// 隧道监听时不能与 SOCKS、HTTP、console、远程管理端口冲突。
	cases := []struct {
		name string
		mod  func(*Settings)
		want string
	}{
		{"SOCKS", func(s *Settings) { s.FTP.Port = s.SocksPort }, "SOCKS5"},
		{"HTTP", func(s *Settings) { s.FTP.Port = s.HTTPPort }, "HTTP"},
		{"远程管理", func(s *Settings) { s.FTP.Port = s.RemoteAdminPort }, "远程管理"},
		{"console", func(s *Settings) {
			s.Consoles = []ConsoleMapping{{Enabled: true, Port: "COM3", TCPPort: 2001, Baud: 9600, DataBits: 8, Parity: "none", StopBits: "1"}}
			s.FTP.Port = 2001
		}, "Console"},
		{"停用的 console", func(s *Settings) {
			s.Consoles = []ConsoleMapping{{Enabled: false, Port: "COM3", TCPPort: 2001, Baud: 9600, DataBits: 8, Parity: "none", StopBits: "1"}}
			s.FTP.Port = 2001
		}, "Console"},
	}
	for _, tc := range cases {
		s := ftpOn()
		tc.mod(s)
		wantErr(t, s, tc.want)
	}
	// 不监听隧道时不冲突。
	s := ftpOn()
	s.FTP.Listen = []string{"127.0.0.1"}
	s.FTP.Port = s.SocksPort
	if err := s.Validate(); err != nil {
		t.Errorf("只监听本机地址时不检查端口冲突: %v", err)
	}
	// 未启用时不检查（运行相关项）。
	s = Defaults()
	s.FTP.Port = s.SocksPort
	if err := s.Validate(); err != nil {
		t.Errorf("未启用时不检查冲突: %v", err)
	}
}

func TestFTPPassiveRange(t *testing.T) {
	valid := []string{"", "50000-50100", "1024-1024", "65000-65535", " 50000 - 50100 ", "40000-41000"}
	for _, p := range valid {
		s := ftpOn()
		s.FTP.PassivePorts = p
		if err := s.Validate(); err != nil {
			t.Errorf("%q: %v", p, err)
		}
	}
	invalid := []string{"50000", "a-b", "50000-", "-50000", "1023-2000", "50100-50000", "50000-65536", "40000-41001", "50000-50100-50200", "0-0"}
	for _, p := range invalid {
		s := Defaults() // 格式类字段，未启用也检查
		s.FTP.PassivePorts = p
		wantErr(t, s, "被动端口")
	}
	// 范围不能包含控制端口。
	s := ftpOn()
	s.FTP.Port, s.FTP.PassivePorts = 50050, "50000-50100"
	wantErr(t, s, "不能包含 FTP 控制端口")
	s = Defaults() // 未启用也检查
	s.FTP.Port, s.FTP.PassivePorts = 50000, "50000-50100"
	wantErr(t, s, "不能包含 FTP 控制端口")
	s.FTP.Port = 50101
	if err := s.Validate(); err != nil {
		t.Error(err)
	}
	// 隧道监听时不能与其他端口重叠。
	for name, mod := range map[string]func(*Settings){
		"SOCKS": func(s *Settings) { s.SocksPort = 50010 },
		"HTTP":  func(s *Settings) { s.HTTPPort = 50020 },
		"远程管理":  func(s *Settings) { s.RemoteAdminPort = 50030 },
		"console": func(s *Settings) {
			s.Consoles = []ConsoleMapping{{Enabled: true, Port: "COM3", TCPPort: 50040, Baud: 9600, DataBits: 8, Parity: "none", StopBits: "1"}}
		},
	} {
		s := ftpOn()
		s.FTP.PassivePorts = "50000-50100"
		mod(s)
		wantErr(t, s, "被动端口范围")
		// 不监听隧道时允许。
		s.FTP.Listen = []string{"127.0.0.1"}
		if err := s.Validate(); err != nil {
			t.Errorf("%s 只监听本机地址: %v", name, err)
		}
	}
}

func TestFTPRoot(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "f")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := ftpOn()
	s.FTP.Root = dir
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	s.FTP.Root = filepath.Join(dir, "missing")
	wantErr(t, s, "根目录")
	s.FTP.Root = file
	wantErr(t, s, "不是目录")
	// 未启用时不检查。
	s.FTP.Enabled = false
	if err := s.Validate(); err != nil {
		t.Errorf("未启用时不检查根目录: %v", err)
	}
	// 空根目录（用 exe 目录）总是合法。
	s = ftpOn()
	s.FTP.Root = ""
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestNormalizeListen(t *testing.T) {
	for in, want := range map[string]string{"TUNNEL": "tunnel", " 127.0.0.1 ": "127.0.0.1", "::ffff:10.0.0.1": "10.0.0.1", "FE80::1": "fe80::1", "::": "::", "0.0.0.0": "0.0.0.0"} {
		got, err := NormalizeListen(in)
		if err != nil || got != want {
			t.Errorf("NormalizeListen(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := NormalizeListen("host"); err == nil {
		t.Error("应该报错")
	}
}

func TestParsePassivePorts(t *testing.T) {
	lo, hi, err := ParsePassivePorts("50000-50100")
	if err != nil || lo != 50000 || hi != 50100 {
		t.Fatalf("%d %d %v", lo, hi, err)
	}
	lo, hi, err = ParsePassivePorts("")
	if err != nil || lo != 0 || hi != 0 {
		t.Fatalf("空: %d %d %v", lo, hi, err)
	}
}
