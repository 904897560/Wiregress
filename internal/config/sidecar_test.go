package config

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// confWith 生成一份有效的 wg-quick 文本，seed 不同内容就不同。
func confWith(seed byte) string {
	k := func(b byte) string {
		x := make([]byte, 32)
		for i := range x {
			x[i] = b
		}
		return base64.StdEncoding.EncodeToString(x)
	}
	return "[Interface]\nPrivateKey = " + k(seed) + "\nAddress = 10.0.0.2/32\n[Peer]\nPublicKey = " + k(seed+1) + "\nEndpoint = 1.2.3.4:51820\nAllowedIPs = 10.0.0.0/24\n"
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func TestSidecarPrefersWiregressConf(t *testing.T) {
	for _, name := range []string{"wiregress.conf", "Wiregress.CONF", "WIREGRESS.conf"} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, "a.conf", confWith(10))
			want := confWith(20)
			writeFile(t, dir, name, want)
			s := Defaults()
			res, err := ImportSidecar(dir, s)
			if err != nil {
				t.Fatal(err)
			}
			if !res.Found || !res.Imported || filepath.Base(res.Path) != name {
				t.Fatalf("res=%+v", res)
			}
			if s.WGConfig != want || s.SidecarHash != sum(want) {
				t.Fatalf("settings not updated: hash=%s", s.SidecarHash)
			}
		})
	}
}

func TestSidecarFallsBackToFirstValidSorted(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "a-bad.conf", "this is not a wireguard config")
	writeFile(t, dir, "B-good.CONF", confWith(30))
	writeFile(t, dir, "c-good.conf", confWith(40))
	writeFile(t, dir, "notes.txt", "ignored")
	if err := os.Mkdir(filepath.Join(dir, "sub.conf"), 0o700); err != nil { // 目录不算
		t.Fatal(err)
	}
	s := Defaults()
	res, err := ImportSidecar(dir, s)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Found || filepath.Base(res.Path) != "B-good.CONF" {
		t.Fatalf("res=%+v", res)
	}
	if len(res.Skipped) != 1 || filepath.Base(res.Skipped[0].Path) != "a-bad.conf" || res.Skipped[0].Reason == "" {
		t.Fatalf("skipped=%+v", res.Skipped)
	}
	if s.WGConfig != confWith(30) {
		t.Fatal("wrong content imported")
	}
}

func TestSidecarNoConfDoesNothing(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "readme.txt", "x")
	s := Defaults()
	s.WGConfig, s.SidecarHash = "keep", "h"
	res, err := ImportSidecar(dir, s)
	if err != nil || res.Found || res.Imported || len(res.Skipped) != 0 {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if s.WGConfig != "keep" || s.SidecarHash != "h" {
		t.Fatal("settings changed")
	}
	if res, err := ImportSidecar(filepath.Join(dir, "missing"), s); err != nil || res.Found {
		t.Fatalf("missing dir: %+v %v", res, err)
	}
}

func TestSidecarSameHashKeepsLocalEdits(t *testing.T) {
	dir := t.TempDir()
	text := confWith(50)
	p := writeFile(t, dir, "wiregress.conf", text)
	s := Defaults()
	if res, err := ImportSidecar(dir, s); err != nil || !res.Imported {
		t.Fatalf("first import: %+v %v", res, err)
	}
	s.WGConfig = confWith(99) // 本机配置页改过
	res, err := ImportSidecar(dir, s)
	if err != nil || !res.Found || res.Imported {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if s.WGConfig != confWith(99) {
		t.Fatal("local edit was overwritten")
	}

	// 内容变化后重新导入
	changed := confWith(60)
	if err := os.WriteFile(p, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err = ImportSidecar(dir, s)
	if err != nil || !res.Imported {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if s.WGConfig != changed || s.SidecarHash != sum(changed) {
		t.Fatal("changed file not re-imported")
	}
}

func TestSidecarAllInvalid(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "a.conf", "garbage")
	writeFile(t, dir, "b.conf", "[Interface]\nPrivateKey = nope\n")
	s := Defaults()
	s.WGConfig, s.SidecarHash = "old", "oldhash"
	res, err := ImportSidecar(dir, s)
	if err == nil {
		t.Fatal("expected error")
	}
	if res.Found || res.Imported || len(res.Skipped) != 2 {
		t.Fatalf("res=%+v", res)
	}
	if s.WGConfig != "old" || s.SidecarHash != "oldhash" {
		t.Fatal("settings must stay unchanged")
	}
	if !strings.Contains(err.Error(), "a.conf") || !strings.Contains(err.Error(), "b.conf") {
		t.Fatalf("error should name the files: %v", err)
	}
}

func TestSidecarInvalidWiregressConfDoesNotFallBack(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "wiregress.conf", "garbage")
	writeFile(t, dir, "other.conf", confWith(70))
	s := Defaults()
	if _, err := ImportSidecar(dir, s); err == nil {
		t.Fatal("an invalid wiregress.conf must be an error, not fall back to other.conf")
	}
	if s.WGConfig != "" {
		t.Fatal("settings must stay unchanged")
	}
}

func TestSidecarBOMAndCRLF(t *testing.T) {
	dir := t.TempDir()
	text := strings.ReplaceAll(confWith(80), "\n", "\r\n")
	raw := "\xEF\xBB\xBF" + text
	writeFile(t, dir, "wiregress.conf", raw)
	s := Defaults()
	res, err := ImportSidecar(dir, s)
	if err != nil || !res.Imported {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if strings.HasPrefix(s.WGConfig, "\xEF\xBB\xBF") || s.WGConfig != text {
		t.Fatalf("BOM not stripped / CRLF changed: %q", s.WGConfig[:20])
	}
	if s.SidecarHash != sum(raw) {
		t.Fatal("hash must cover the raw file content")
	}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestSidecarDoesNotTouchFile(t *testing.T) {
	dir := t.TempDir()
	text := confWith(90)
	p := writeFile(t, dir, "wiregress.conf", text)
	before, _ := os.Stat(p)
	if _, err := ImportSidecar(dir, Defaults()); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(p)
	if err != nil || !after.ModTime().Equal(before.ModTime()) || after.Size() != before.Size() {
		t.Fatal("file was modified")
	}
	if b, _ := os.ReadFile(p); string(b) != text {
		t.Fatal("content changed")
	}
}

func TestSidecarHashPersists(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	s := Defaults()
	s.WGConfig, s.SidecarHash = confWith(5), "abc123"
	if err := s.Save(path); err != nil {
		t.Fatal(err)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got.SidecarHash != "abc123" || got.WGConfig != confWith(5) {
		t.Fatalf("%+v", got)
	}
}
