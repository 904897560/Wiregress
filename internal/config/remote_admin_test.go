package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemoteAdminDefaults(t *testing.T) {
	s := Defaults()
	if !s.RemoteAdmin || s.RemoteAdminPort != 9090 {
		t.Fatalf("defaults: %+v", s)
	}
	path := filepath.Join(t.TempDir(), "config.json")
	first, err := Load(path) // 不存在时生成默认配置
	if err != nil {
		t.Fatal(err)
	}
	if !first.RemoteAdmin || first.RemoteAdminPort != 9090 {
		t.Fatalf("first run: %+v", first)
	}
	if err := first.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestRemoteAdminOldConfigCompat(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	raw := `{"version":1,"socks_port":1080,"http_port":8080,"username":"","password_enc":"","acl_allow":[],"acl_deny":[],"auto_connect":true,"consoles":[]}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if !s.RemoteAdmin || s.RemoteAdminPort != 9090 || s.SidecarHash != "" {
		t.Fatalf("old config must load as remote_admin=true, port 9090: %+v", s)
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestRemoteAdminRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	s := Defaults()
	s.RemoteAdmin, s.RemoteAdminPort = false, 9191
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), `"remote_admin": false`) {
		t.Fatalf("remote_admin=false must be written explicitly:\n%s", raw)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.RemoteAdmin || got.RemoteAdminPort != 9191 {
		t.Fatalf("round trip: %+v", got)
	}
}

func TestRemoteAdminPortValidation(t *testing.T) {
	cases := map[string]func(*Settings){
		"port 0":          func(s *Settings) { s.RemoteAdminPort = 0 },
		"port too big":    func(s *Settings) { s.RemoteAdminPort = 65536 },
		"same as socks":   func(s *Settings) { s.RemoteAdminPort = s.SocksPort },
		"same as http":    func(s *Settings) { s.RemoteAdminPort = s.HTTPPort },
		"same as console": func(s *Settings) { s.RemoteAdminPort = s.Consoles[0].TCPPort },
		// 未启用的 console 也要检查
		"same as disabled console": func(s *Settings) { s.RemoteAdminPort = s.Consoles[1].TCPPort },
		// 远程管理关闭时端口也要合法且不冲突
		"conflict while disabled": func(s *Settings) { s.RemoteAdmin = false; s.RemoteAdminPort = s.HTTPPort },
	}
	for name, mut := range cases {
		s := consoleBase()
		mut(s)
		if err := s.Validate(); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	// 反向：改 console 端口撞上远程管理端口
	s := consoleBase()
	s.Consoles[1].TCPPort = s.RemoteAdminPort
	if err := s.Validate(); err == nil || !strings.Contains(err.Error(), "#2") {
		t.Fatalf("console port clash should name the mapping: %v", err)
	}
	if err := consoleBase().Validate(); err != nil {
		t.Fatal(err)
	}
}
