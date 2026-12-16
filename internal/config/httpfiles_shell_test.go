package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHTTPFilesAndShellDefaults(t *testing.T) {
	s := Defaults()
	if s.HTTPFiles != (HTTPFilesSettings{Enabled: false, Port: 8000}) {
		t.Fatalf("HTTPFiles 默认值: %+v", s.HTTPFiles)
	}
	want := ShellSettings{Enabled: false, Port: 2323, Program: "powershell", MaxSessions: 5, IdleTimeoutMin: 30}
	if s.Shell != want {
		t.Fatalf("Shell 默认值: %+v", s.Shell)
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestHTTPFilesAndShellSaveLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	s := Defaults()
	s.HTTPFiles = HTTPFilesSettings{Enabled: true, Port: 8100}
	s.Shell = ShellSettings{Enabled: true, Port: 2424, Program: "cmd", MaxSessions: 9, IdleTimeoutMin: 120}
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for seg, keys := range map[string][]string{
		"http_files": {"enabled", "port"},
		"shell":      {"enabled", "port", "program", "max_sessions", "idle_timeout_min"},
	} {
		var obj map[string]any
		if err := json.Unmarshal(m[seg], &obj); err != nil {
			t.Fatalf("没有 %s 段: %s", seg, raw)
		}
		for _, k := range keys {
			if _, ok := obj[k]; !ok {
				t.Errorf("%s 段缺少 %q: %v", seg, k, obj)
			}
		}
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.HTTPFiles != s.HTTPFiles || got.Shell != s.Shell {
		t.Fatalf("读回: %+v %+v", got.HTTPFiles, got.Shell)
	}
}

func TestHTTPFilesAndShellLegacyConfig(t *testing.T) {
	dir := t.TempDir()
	write := func(body string) *Settings {
		t.Helper()
		p := filepath.Join(dir, "config.json")
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := Load(p)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	// 旧配置：没有这两段。
	s := write(`{"version":1,"socks_port":1080,"http_port":8080}`)
	if s.HTTPFiles != DefaultHTTPFiles() || s.Shell != DefaultShell() {
		t.Fatalf("旧配置应填默认值: %+v %+v", s.HTTPFiles, s.Shell)
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	// 段存在但缺字段。
	s = write(`{"version":1,"socks_port":1080,"http_port":8080,"http_files":{"enabled":true},"shell":{"enabled":true,"program":"cmd"}}`)
	if !s.HTTPFiles.Enabled || s.HTTPFiles.Port != 8000 {
		t.Fatalf("http_files 缺字段: %+v", s.HTTPFiles)
	}
	want := ShellSettings{Enabled: true, Port: 2323, Program: "cmd", MaxSessions: 5, IdleTimeoutMin: 30}
	if s.Shell != want {
		t.Fatalf("shell 缺字段: %+v", s.Shell)
	}
	// 空段。
	s = write(`{"version":1,"http_files":{},"shell":{}}`)
	if s.HTTPFiles != DefaultHTTPFiles() || s.Shell != DefaultShell() {
		t.Fatalf("空段: %+v %+v", s.HTTPFiles, s.Shell)
	}
}

func TestHTTPFilesValidation(t *testing.T) {
	for _, port := range []int{0, -1, 65536} {
		s := Defaults()
		s.HTTPFiles.Port = port
		wantErr(t, s, "HTTP 文件服务端口")
	}
	s := Defaults()
	s.HTTPFiles.Port = 8000
	s.HTTPFiles.Enabled = true
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}

	// 与其他隧道端口冲突（enabled 且 ftp.listen 含 tunnel）。
	type tc struct {
		name string
		mod  func(*Settings)
		want string
	}
	for _, c := range []tc{
		{"socks", func(s *Settings) { s.HTTPFiles.Port = s.SocksPort }, "SOCKS5"},
		{"http proxy", func(s *Settings) { s.HTTPFiles.Port = s.HTTPPort }, "HTTP 代理"},
		{"remote admin", func(s *Settings) { s.HTTPFiles.Port = s.RemoteAdminPort }, "远程管理"},
		{"console", func(s *Settings) {
			s.Consoles = []ConsoleMapping{{Port: "COM3", TCPPort: 2001, Baud: 9600, DataBits: 8, Parity: "none", StopBits: "1"}}
			s.HTTPFiles.Port = 2001
		}, "Console"},
		{"ftp control", func(s *Settings) { s.FTP.Enabled = true; s.FTP.Port = 2121; s.HTTPFiles.Port = 2121 }, "FTP"},
		{"ftp passive range", func(s *Settings) {
			s.FTP.Enabled = true
			s.FTP.PassivePorts = "50000-50100"
			s.HTTPFiles.Port = 50050
		}, "被动端口"},
		{"shell", func(s *Settings) { s.Shell.Enabled = true; s.Shell.Port = 2323; s.HTTPFiles.Port = 2323 }, "Shell"},
	} {
		s := Defaults()
		s.HTTPFiles.Enabled = true
		c.mod(s)
		t.Run(c.name, func(t *testing.T) { wantErr(t, s, c.want) })
	}

	// 不冲突的情况：未启用、监听不含 tunnel、FTP 未启用时的被动范围。
	s = Defaults()
	s.HTTPFiles.Port = s.SocksPort // 未启用时不检查冲突
	if err := s.Validate(); err != nil {
		t.Fatalf("未启用不检查冲突: %v", err)
	}
	s = Defaults()
	s.HTTPFiles.Enabled = true
	s.HTTPFiles.Port = s.SocksPort
	s.FTP.Listen = []string{"127.0.0.1"}
	if err := s.Validate(); err != nil {
		t.Fatalf("不监听隧道时不检查隧道端口冲突: %v", err)
	}
	s = Defaults()
	s.HTTPFiles.Enabled = true
	s.HTTPFiles.Port = 50050
	s.FTP.PassivePorts = "50000-50100" // FTP 未启用
	if err := s.Validate(); err != nil {
		t.Fatalf("FTP 未启用时被动范围不占端口: %v", err)
	}
}

func TestHTTPFilesRootValidation(t *testing.T) {
	s := Defaults()
	s.HTTPFiles.Enabled = true
	s.FTP.Root = filepath.Join(t.TempDir(), "nope")
	wantErr(t, s, "根目录")
	f := filepath.Join(t.TempDir(), "file")
	os.WriteFile(f, []byte("x"), 0o644)
	s.FTP.Root = f
	wantErr(t, s, "不是目录")
	s.FTP.Root = t.TempDir()
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	// 未启用时不检查根目录
	s.HTTPFiles.Enabled = false
	s.FTP.Root = filepath.Join(t.TempDir(), "nope")
	if err := s.Validate(); err != nil {
		t.Fatalf("未启用不检查根目录: %v", err)
	}
}

func TestFTPValidationChecksHTTPFilesPort(t *testing.T) {
	s := ftpOn()
	s.HTTPFiles = HTTPFilesSettings{Enabled: true, Port: 2121}
	s.FTP.Port = 2121
	wantErr(t, s, "HTTP 文件服务")

	s = ftpOn()
	s.FTP.PassivePorts = "50000-50100"
	s.HTTPFiles = HTTPFilesSettings{Enabled: true, Port: 50001}
	wantErr(t, s, "HTTP 文件服务")

	s = ftpOn()
	s.HTTPFiles = HTTPFilesSettings{Enabled: false, Port: 21}
	if err := s.Validate(); err != nil {
		t.Fatalf("HTTP 文件服务未启用不应冲突: %v", err)
	}
	s = ftpOn()
	s.FTP.Listen = []string{"0.0.0.0"}
	s.HTTPFiles = HTTPFilesSettings{Enabled: true, Port: 21}
	if err := s.Validate(); err != nil {
		t.Fatalf("监听不含 tunnel 时不检查: %v", err)
	}
}

func TestShellValidationRanges(t *testing.T) {
	type tc struct {
		name string
		mod  func(*ShellSettings)
		want string
	}
	for _, c := range []tc{
		{"port 0", func(s *ShellSettings) { s.Port = 0 }, "端口"},
		{"port high", func(s *ShellSettings) { s.Port = 70000 }, "端口"},
		{"program empty", func(s *ShellSettings) { s.Program = "" }, "程序"},
		{"program bash", func(s *ShellSettings) { s.Program = "bash" }, "程序"},
		{"program path", func(s *ShellSettings) { s.Program = `C:\Windows\System32\cmd.exe` }, "程序"},
		{"program case", func(s *ShellSettings) { s.Program = "PowerShell" }, "程序"},
		{"sessions 0", func(s *ShellSettings) { s.MaxSessions = 0 }, "最大会话数"},
		{"sessions 51", func(s *ShellSettings) { s.MaxSessions = 51 }, "最大会话数"},
		{"idle 0", func(s *ShellSettings) { s.IdleTimeoutMin = 0 }, "空闲超时"},
		{"idle 1441", func(s *ShellSettings) { s.IdleTimeoutMin = 1441 }, "空闲超时"},
	} {
		// 范围类字段不论是否启用都检查。
		for _, enabled := range []bool{false, true} {
			s := Defaults()
			s.Shell.Enabled = enabled
			c.mod(&s.Shell)
			t.Run(c.name, func(t *testing.T) { wantErr(t, s, c.want) })
		}
	}
	for _, ok := range []ShellSettings{
		{Enabled: true, Port: 1, Program: "cmd", MaxSessions: 1, IdleTimeoutMin: 1},
		{Enabled: true, Port: 65535, Program: "powershell", MaxSessions: 50, IdleTimeoutMin: 1440},
	} {
		s := Defaults()
		s.Shell = ok
		if ok.Port == 1 {
			s.RemoteAdminPort = 9090
		}
		if err := s.Validate(); err != nil {
			t.Errorf("%+v 应有效: %v", ok, err)
		}
	}
}

func TestShellPortConflicts(t *testing.T) {
	type tc struct {
		name string
		mod  func(*Settings)
		want string
	}
	for _, c := range []tc{
		{"socks", func(s *Settings) { s.Shell.Port = s.SocksPort }, "SOCKS5"},
		{"http proxy", func(s *Settings) { s.Shell.Port = s.HTTPPort }, "HTTP 代理"},
		{"remote admin", func(s *Settings) { s.Shell.Port = s.RemoteAdminPort }, "远程管理"},
		{"console", func(s *Settings) {
			s.Consoles = []ConsoleMapping{{Port: "COM3", TCPPort: 2001, Baud: 9600, DataBits: 8, Parity: "none", StopBits: "1"}}
			s.Shell.Port = 2001
		}, "Console"},
		{"ftp control", func(s *Settings) { s.FTP.Enabled = true; s.FTP.Port = 2121; s.Shell.Port = 2121 }, "FTP"},
		{"ftp passive range", func(s *Settings) {
			s.FTP.Enabled = true
			s.FTP.PassivePorts = "50000-50100"
			s.Shell.Port = 50100
		}, "被动端口"},
		{"http files", func(s *Settings) { s.HTTPFiles = HTTPFilesSettings{Enabled: true, Port: 8000}; s.Shell.Port = 8000 }, "HTTP 文件服务"},
	} {
		s := Defaults()
		s.Shell.Enabled = true
		c.mod(s)
		t.Run(c.name, func(t *testing.T) { wantErr(t, s, c.want) })
	}

	// 未启用不检查冲突；FTP/HTTP 文件服务未启用或不监听 tunnel 时不算占用。
	s := Defaults()
	s.Shell.Port = s.SocksPort
	if err := s.Validate(); err != nil {
		t.Fatalf("未启用不检查冲突: %v", err)
	}
	s = Defaults()
	s.Shell.Enabled = true
	s.FTP = FTPSettings{Enabled: true, Port: 2323, Listen: []string{"127.0.0.1"}}
	if err := s.Validate(); err != nil {
		t.Fatalf("FTP 不监听隧道时不冲突: %v", err)
	}
	s = Defaults()
	s.Shell.Enabled = true
	s.HTTPFiles = HTTPFilesSettings{Enabled: false, Port: 2323}
	if err := s.Validate(); err != nil {
		t.Fatalf("HTTP 文件服务未启用不冲突: %v", err)
	}
	s = Defaults()
	s.Shell.Enabled = true
	s.HTTPFiles = HTTPFilesSettings{Enabled: true, Port: 2323}
	s.FTP.Listen = []string{"0.0.0.0"}
	if err := s.Validate(); err != nil {
		t.Fatalf("HTTP 文件服务不监听隧道时不冲突: %v", err)
	}
	// 反方向：FTP 启用时也会发现与 Shell 端口冲突。
	s = ftpOn()
	s.FTP.Port = 2323
	s.Shell.Enabled = true
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "Shell") {
		t.Fatalf("FTP 与 Shell 端口冲突应报错: %v", err)
	}
}
