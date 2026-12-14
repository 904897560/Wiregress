package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func consoleBase() *Settings {
	s := Defaults()
	s.Consoles = []ConsoleMapping{
		{Enabled: true, Port: "COM3", TCPPort: 2001, Baud: 9600, DataBits: 8, Parity: "none", StopBits: "1"},
		{Enabled: false, Port: "COM4", TCPPort: 2002, Baud: 115200, DataBits: 8, Parity: "even", StopBits: "2"},
	}
	return s
}

func TestConsoleDefaultsOnLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	raw := `{"version":1,"socks_port":1080,"http_port":8080,"consoles":[{"enabled":true,"port":"COM3","tcp_port":2001}]}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	want := ConsoleMapping{Enabled: true, Port: "COM3", TCPPort: 2001, Baud: 9600, DataBits: 8, Parity: "none", StopBits: "1"}
	if len(s.Consoles) != 1 || s.Consoles[0] != want {
		t.Fatalf("defaults: %+v", s.Consoles)
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestConsoleOldConfigWithoutField(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	raw := `{"version":1,"socks_port":1080,"http_port":8080,"username":"","password_enc":"","acl_allow":[],"acl_deny":[],"auto_connect":true}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Consoles) != 0 {
		t.Fatalf("旧配置应得到空列表: %+v", s.Consoles)
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestConsoleRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	s := consoleBase()
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), `"consoles"`) || !strings.Contains(string(raw), `"tcp_port": 2001`) {
		t.Fatalf("落盘字段: %s", raw)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Consoles) != 2 || got.Consoles[0] != s.Consoles[0] || got.Consoles[1] != s.Consoles[1] {
		t.Fatalf("round trip: %+v", got.Consoles)
	}
}

func TestConsoleValidate(t *testing.T) {
	if err := consoleBase().Validate(); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		mut  func(*Settings)
		want string // 错误里必须出现的片段
	}{
		{"empty port", func(s *Settings) { s.Consoles[1].Port = " " }, "#2"},
		{"tcp port 0", func(s *Settings) { s.Consoles[0].TCPPort = 0 }, "#1"},
		{"tcp port too big", func(s *Settings) { s.Consoles[1].TCPPort = 65536 }, "#2"},
		{"conflict socks (enabled)", func(s *Settings) { s.Consoles[0].TCPPort = s.SocksPort }, "SOCKS5"},
		{"conflict http (disabled)", func(s *Settings) { s.Consoles[1].TCPPort = s.HTTPPort }, "HTTP"},
		{"duplicate tcp port", func(s *Settings) { s.Consoles[1].TCPPort = 2001 }, "与映射 #1 重复"},
		{"duplicate com", func(s *Settings) { s.Consoles[1].Port = "COM3" }, "COM3"},
		{"duplicate com case-insensitive", func(s *Settings) { s.Consoles[1].Port = "com3" }, "#2"},
		{"baud 0", func(s *Settings) { s.Consoles[0].Baud = 0 }, "波特率"},
		{"baud negative", func(s *Settings) { s.Consoles[0].Baud = -1 }, "波特率"},
		{"baud too big", func(s *Settings) { s.Consoles[1].Baud = 4000001 }, "#2"},
		{"data bits 4", func(s *Settings) { s.Consoles[0].DataBits = 4 }, "数据位"},
		{"data bits 9", func(s *Settings) { s.Consoles[1].DataBits = 9 }, "数据位"},
		{"bad parity", func(s *Settings) { s.Consoles[0].Parity = "weird" }, "校验"},
		{"bad stop bits", func(s *Settings) { s.Consoles[1].StopBits = "3" }, "停止位"},
	}
	for _, tc := range cases {
		s := consoleBase()
		tc.mut(s)
		err := s.Validate()
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), "Console 映射 #") {
			t.Errorf("%s: err=%v, want substring %q", tc.name, err, tc.want)
		}
	}

	// 边界值合法
	s := consoleBase()
	s.Consoles[0].Baud = 1
	s.Consoles[1].Baud = 4000000
	s.Consoles[0].DataBits = 5
	s.Consoles[0].StopBits = "1.5"
	s.Consoles[0].Parity = "space"
	s.Consoles[1].Parity = "mark"
	s.Consoles[1].TCPPort = 65535
	if err := s.Validate(); err != nil {
		t.Fatalf("边界值应合法: %v", err)
	}
}
