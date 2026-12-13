package platform

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestMigrateConfigCopiesOldConfig(t *testing.T) {
	base := t.TempDir()
	oldDir, newDir := filepath.Join(base, "wgproxy"), filepath.Join(base, "Wiregress")
	write(t, filepath.Join(oldDir, "config.json"), `{"old":true}`)
	write(t, filepath.Join(oldDir, "wgproxy.log"), "log")

	res, err := migrateConfig(oldDir, newDir)
	if err != nil {
		t.Fatal(err)
	}
	if !res.ConfigCopied || res.From != filepath.Join(oldDir, "config.json") || res.To != filepath.Join(newDir, "config.json") {
		t.Fatalf("结果不对: %+v", res)
	}
	if got := read(t, filepath.Join(newDir, "config.json")); got != `{"old":true}` {
		t.Fatalf("内容不对: %q", got)
	}
	// 旧目录必须原样保留。
	if got := read(t, filepath.Join(oldDir, "config.json")); got != `{"old":true}` {
		t.Fatalf("旧配置被改动: %q", got)
	}
	if _, err := os.Stat(filepath.Join(oldDir, "wgproxy.log")); err != nil {
		t.Fatalf("旧目录内容被删除: %v", err)
	}
	// 不应遗留临时文件。
	entries, _ := os.ReadDir(newDir)
	if len(entries) != 1 {
		t.Fatalf("新目录应只有 config.json: %v", entries)
	}
}

func TestMigrateConfigDoesNotOverwrite(t *testing.T) {
	base := t.TempDir()
	oldDir, newDir := filepath.Join(base, "wgproxy"), filepath.Join(base, "Wiregress")
	write(t, filepath.Join(oldDir, "config.json"), "old")
	write(t, filepath.Join(newDir, "config.json"), "new")

	res, err := migrateConfig(oldDir, newDir)
	if err != nil {
		t.Fatal(err)
	}
	if res.ConfigCopied {
		t.Fatal("新配置已存在时不应迁移")
	}
	if got := read(t, filepath.Join(newDir, "config.json")); got != "new" {
		t.Fatalf("新配置被覆盖: %q", got)
	}
}

func TestMigrateConfigNoOldConfig(t *testing.T) {
	base := t.TempDir()
	oldDir, newDir := filepath.Join(base, "wgproxy"), filepath.Join(base, "Wiregress")
	res, err := migrateConfig(oldDir, newDir)
	if err != nil {
		t.Fatal(err)
	}
	if res.ConfigCopied {
		t.Fatal("没有旧配置时不应迁移")
	}
	if _, err := os.Stat(newDir); err == nil {
		t.Fatal("没有旧配置时不应创建新目录")
	}
}

func TestMigrateLegacyUsesSiblingDir(t *testing.T) {
	base := t.TempDir()
	write(t, filepath.Join(base, "wgproxy", "config.json"), "x")
	res, err := MigrateLegacy(filepath.Join(base, "Wiregress"))
	if err != nil || !res.ConfigCopied {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

type fakeRun struct {
	m       map[string]string
	failSet bool
}

func (f *fakeRun) Get(n string) (string, bool, error) { v, ok := f.m[n]; return v, ok, nil }
func (f *fakeRun) Set(n, v string) error {
	if f.failSet {
		return fmt.Errorf("denied")
	}
	f.m[n] = v
	return nil
}
func (f *fakeRun) Delete(n string) error { delete(f.m, n); return nil }

func TestMigrateRunValue(t *testing.T) {
	exe := `C:\tools\Wiregress.exe`
	s := &fakeRun{m: map[string]string{"wgproxy": `"C:\old\wgproxy.exe"`, "Other": "keep"}}
	changed, err := migrateRunValue(s, "Wiregress", exe)
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	if _, ok := s.m["wgproxy"]; ok {
		t.Fatal("旧值应被删除")
	}
	if s.m["Wiregress"] != `"`+exe+`"` {
		t.Fatalf("新值不对: %q", s.m["Wiregress"])
	}
	if s.m["Other"] != "keep" {
		t.Fatal("不应动其他值")
	}
}

func TestMigrateRunValueNoLegacy(t *testing.T) {
	s := &fakeRun{m: map[string]string{}}
	changed, err := migrateRunValue(s, "Wiregress", "x")
	if err != nil || changed || len(s.m) != 0 {
		t.Fatalf("没有旧值时不应写入: changed=%v err=%v m=%v", changed, err, s.m)
	}
}

func TestMigrateRunValueKeepsLegacyWhenSetFails(t *testing.T) {
	s := &fakeRun{m: map[string]string{"wgproxy": "v"}, failSet: true}
	if _, err := migrateRunValue(s, "Wiregress", "x"); err == nil {
		t.Fatal("应返回错误")
	}
	if _, ok := s.m["wgproxy"]; !ok {
		t.Fatal("写入新值失败时不应删除旧值")
	}
}
