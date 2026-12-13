package logx

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRedaction(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "wiregress.log")
	w, err := New(Options{Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	w.SetSecrets("s3cretPassw0rd", "ab") // 过短的被忽略

	key := base64.StdEncoding.EncodeToString(make([]byte, 32))
	hexKey := strings.Repeat("ab", 32)
	l := w.Logger()
	l.Printf("password=s3cretPassw0rd key=%s hex=%s ab", key, hexKey)

	data, _ := os.ReadFile(path)
	text := string(data)
	for _, bad := range []string{"s3cretPassw0rd", key, hexKey} {
		if strings.Contains(text, bad) {
			t.Fatalf("log leaks %q: %s", bad, text)
		}
	}
	if !strings.HasSuffix(strings.TrimSpace(text), " ab") {
		t.Fatalf("short secret should not be redacted: %s", text)
	}
	if lines := w.Lines(10); len(lines) != 1 || strings.Contains(lines[0], "s3cretPassw0rd") {
		t.Fatalf("ring buffer: %v", lines)
	}
}

func TestRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "wiregress.log")
	w, err := New(Options{Path: path, MaxSize: 200, MaxFiles: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	line := strings.Repeat("x", 49) + "\n"
	for i := 0; i < 40; i++ {
		w.Write([]byte(line))
	}
	for _, p := range []string{path, path + ".1", path + ".2"} {
		st, err := os.Stat(p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if st.Size() > 200 {
			t.Fatalf("%s too big: %d", p, st.Size())
		}
	}
	if _, err := os.Stat(path + ".3"); err == nil {
		t.Fatal("should keep only 2 old files")
	}
}

func TestRingLimit(t *testing.T) {
	w, _ := New(Options{RingSize: 3})
	for _, s := range []string{"1\n", "2\n", "3\n", "4\n", "5\n"} {
		w.Write([]byte(s))
	}
	got := strings.Join(w.Lines(0), ",")
	if got != "3,4,5" {
		t.Fatalf("got %s", got)
	}
}
