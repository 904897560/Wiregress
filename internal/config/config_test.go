package config

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func wgText() string {
	k := func(b byte) string {
		x := make([]byte, 32)
		for i := range x {
			x[i] = b
		}
		return base64.StdEncoding.EncodeToString(x)
	}
	return "[Interface]\nPrivateKey = " + k(1) + "\nAddress = 10.0.0.2/32\n[Peer]\nPublicKey = " + k(2) + "\nEndpoint = 1.2.3.4:51820\nAllowedIPs = 10.0.0.0/24\n"
}

func TestFirstRunHasNoAuth(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sub", "config.json")
	s, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if s.Password != "" || s.Username != "" || s.AuthEnabled() || s.SocksPort != 1080 || s.HTTPPort != 8080 {
		t.Fatalf("defaults: %+v", s)
	}
	if err := s.Validate(); err != nil {
		t.Fatalf("default config must validate: %v", err)
	}
	// 再次加载也不能自动生成密码或回填用户名。
	s2, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if s2.Password != "" || s2.Username != "" {
		t.Fatalf("reload must stay empty: %+v", s2)
	}
	if got := Defaults(); got.Password != "" || got.Username != "" {
		t.Fatalf("Defaults: %+v", got)
	}
}

func TestExistingCredentialsKept(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	s := Defaults()
	s.Username, s.Password = "alice", "secret-pw"
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.Username != "alice" || got.Password != "secret-pw" || !got.AuthEnabled() {
		t.Fatalf("credentials lost: %+v", got)
	}
}

func TestRoundTripAndNoPlaintextOnDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	s := Defaults()
	s.Username, s.Password = "alice", "secret-pw"
	s.WGConfig = wgText()
	s.ACLDeny = []string{"10.0.0.0/8"}
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	text := string(raw)
	if strings.Contains(text, "PrivateKey") || strings.Contains(text, s.Password) {
		t.Fatalf("config.json contains plaintext secrets:\n%s", text)
	}
	if strings.Contains(text, `"acl_allow"`) {
		t.Fatalf("config.json should not write acl_allow:\n%s", text)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("perm=%v", st.Mode().Perm())
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.WGConfig != s.WGConfig || got.Password != s.Password || len(got.ACLDeny) != 1 || got.ACLDeny[0] != "10.0.0.0/8" {
		t.Fatalf("round trip mismatch: %+v", got)
	}
	if err := got.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(got.Secrets()) != 2 { // 密码 + 私钥（样例没有 PresharedKey）
		t.Fatalf("secrets: %v", got.Secrets())
	}
}

func TestLegacyACLAllowIgnoredOnLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	raw := `{"version":1,"socks_port":1080,"http_port":8080,"username":"","password_enc":"","acl_allow":["127.0.0.1"],"acl_deny":["10.0.0.0/8"],"auto_connect":true}`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatalf("load legacy config: %v", err)
	}
	if len(got.ACLDeny) != 1 || got.ACLDeny[0] != "10.0.0.0/8" {
		t.Fatalf("acl_deny = %v", got.ACLDeny)
	}
	if err := got.Save(path); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(path)
	if strings.Contains(string(after), `"acl_allow"`) {
		t.Fatalf("acl_allow should not be persisted after resave:\n%s", after)
	}
}

func TestValidate(t *testing.T) {
	base := func() *Settings {
		s := Defaults()
		s.Username, s.Password = "alice", "secret-pw"
		s.WGConfig = wgText()
		return s
	}
	cases := map[string]func(*Settings){
		"port 0":       func(s *Settings) { s.SocksPort = 0 },
		"port too big": func(s *Settings) { s.HTTPPort = 70000 },
		"same port":    func(s *Settings) { s.HTTPPort = s.SocksPort },
		"blank user":   func(s *Settings) { s.Username = " " },
		"user only":    func(s *Settings) { s.Password = "" },
		"pass only":    func(s *Settings) { s.Username = "" },
		"colon user":   func(s *Settings) { s.Username = "a:b" },
		"long user":    func(s *Settings) { s.Username = strings.Repeat("a", 256) },
		"long pass":    func(s *Settings) { s.Password = strings.Repeat("a", 256) },
		"bad acl deny": func(s *Settings) { s.ACLDeny = []string{"1.2.3.4/99"} },
		"bad wg":       func(s *Settings) { s.WGConfig = "[Interface]\n" },
	}
	for name, mut := range cases {
		s := base()
		mut(s)
		if err := s.Validate(); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
	if err := base().Validate(); err != nil {
		t.Fatal(err)
	}
	empty := Defaults()
	if err := empty.Validate(); err != nil {
		t.Fatalf("empty wg config is allowed before import: %v", err)
	}
	noAuth := base()
	noAuth.Username, noAuth.Password = "", ""
	if err := noAuth.Validate(); err != nil {
		t.Fatalf("both empty must validate: %v", err)
	}
	half := base()
	half.Password = ""
	if err := half.Validate(); err == nil || !strings.Contains(err.Error(), "用户名和密码需同时填写或同时留空") {
		t.Fatalf("half-filled error: %v", err)
	}
}
