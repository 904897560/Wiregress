package httpfiles

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// 测试里的网络只用 httptest.Server，它监听 127.0.0.1。

type logBuf struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuf) Printf(format string, v ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	fmt.Fprintf(&l.b, format+"\n", v...)
}

func (l *logBuf) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type env struct {
	t    *testing.T
	root string
	exe  string
	srv  *Server
	ts   *httptest.Server
	log  *logBuf
}

func newEnv(t *testing.T, readOnly bool) *env {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "root")
	exe := filepath.Join(base, "exe")
	for _, d := range []string{root, exe} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	lg := &logBuf{}
	s := &Server{Root: root, ReadOnly: readOnly, HiddenDir: exe, Log: lg}
	ts := httptest.NewServer(s)
	t.Cleanup(ts.Close)
	return &env{t: t, root: root, exe: exe, srv: s, ts: ts, log: lg}
}

func (e *env) write(rel, content string) {
	e.t.Helper()
	p := filepath.Join(e.root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) read(rel string) string {
	e.t.Helper()
	b, err := os.ReadFile(filepath.Join(e.root, filepath.FromSlash(rel)))
	if err != nil {
		e.t.Fatal(err)
	}
	return string(b)
}

func (e *env) noRedirect() *http.Client {
	return &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func (e *env) do(method, path string, body io.Reader, hdr map[string]string) (*http.Response, string) {
	e.t.Helper()
	req, err := http.NewRequest(method, e.ts.URL+path, body)
	if err != nil {
		e.t.Fatal(err)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := e.noRedirect().Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// raw 发送原样的请求行（不做任何路径规范化），返回状态码和响应体。
func (e *env) raw(requestLine string) (int, string) {
	e.t.Helper()
	c, err := net.Dial("tcp", e.ts.Listener.Addr().String())
	if err != nil {
		e.t.Fatal(err)
	}
	defer c.Close()
	fmt.Fprintf(c, "%s\r\nHost: x\r\nConnection: close\r\n\r\n", requestLine)
	resp, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		e.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func (e *env) waitLog(substr string) {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(e.log.String(), substr) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	e.t.Fatalf("日志里没有 %q:\n%s", substr, e.log.String())
}

func (e *env) names(dir string) []string {
	e.t.Helper()
	ents, err := os.ReadDir(filepath.Join(e.root, dir))
	if err != nil {
		e.t.Fatal(err)
	}
	var out []string
	for _, x := range ents {
		out = append(out, x.Name())
	}
	return out
}

func TestGetHeadRange(t *testing.T) {
	e := newEnv(t, false)
	e.write("fw/firmware.bin", "0123456789")
	resp, body := e.do("GET", "/fw/firmware.bin", nil, nil)
	if resp.StatusCode != 200 || body != "0123456789" {
		t.Fatalf("GET: %d %q", resp.StatusCode, body)
	}
	if resp.Header.Get("Accept-Ranges") != "bytes" || resp.Header.Get("Last-Modified") == "" {
		t.Fatalf("缺少 Accept-Ranges 或 Last-Modified: %v", resp.Header)
	}

	resp, body = e.do("HEAD", "/fw/firmware.bin", nil, nil)
	if resp.StatusCode != 200 || body != "" || resp.Header.Get("Content-Length") != "10" {
		t.Fatalf("HEAD: %d %q %v", resp.StatusCode, body, resp.Header)
	}

	resp, body = e.do("GET", "/fw/firmware.bin", nil, map[string]string{"Range": "bytes=2-4"})
	if resp.StatusCode != 206 || body != "234" || resp.Header.Get("Content-Range") != "bytes 2-4/10" {
		t.Fatalf("Range: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	resp, body = e.do("GET", "/fw/firmware.bin", nil, map[string]string{"Range": "bytes=7-"})
	if resp.StatusCode != 206 || body != "789" {
		t.Fatalf("Range 开放尾: %d %q", resp.StatusCode, body)
	}

	lm := resp.Header.Get("Last-Modified")
	resp, body = e.do("GET", "/fw/firmware.bin", nil, map[string]string{"If-Modified-Since": lm})
	if resp.StatusCode != 304 || body != "" {
		t.Fatalf("If-Modified-Since: %d %q", resp.StatusCode, body)
	}

	if resp, _ = e.do("GET", "/fw/nope.bin", nil, nil); resp.StatusCode != 404 {
		t.Fatalf("不存在的文件: %d", resp.StatusCode)
	}
	if resp, _ = e.do("GET", "/fw/firmware.bin/", nil, nil); resp.StatusCode != 404 {
		t.Fatalf("文件加斜杠: %d", resp.StatusCode)
	}
}

func TestDirectoryListing(t *testing.T) {
	e := newEnv(t, false)
	e.write("a.txt", "hello")
	e.write("sub/b.txt", "x")
	e.write("<b>&\"x\".txt", "1")
	e.write("中文 文件.txt", "你好")
	e.write(TempPrefix+"abcd", "partial")

	resp, body := e.do("GET", "/", nil, nil)
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("根目录: %d %v", resp.StatusCode, resp.Header)
	}
	for _, want := range []string{`href="./sub/"`, `href="./a.txt"`, ">5<", "&lt;b&gt;&amp;&#34;x&#34;.txt", `href="./%E4%B8%AD%E6%96%87%20%E6%96%87%E4%BB%B6.txt"`, "中文 文件.txt", `enctype="multipart/form-data"`} {
		if !strings.Contains(body, want) {
			t.Errorf("列表缺少 %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "<b>&\"x\"") {
		t.Errorf("文件名没有转义:\n%s", body)
	}
	if strings.Contains(body, TempPrefix) {
		t.Errorf("临时文件出现在列表里:\n%s", body)
	}
	if strings.Contains(body, "<script") {
		t.Errorf("列表不应含脚本")
	}

	// 子目录：带 ../ 链接；目录 URL 不以 / 结尾时 301。
	resp, _ = e.do("GET", "/sub", nil, nil)
	if resp.StatusCode != 301 || resp.Header.Get("Location") != "/sub/" {
		t.Fatalf("目录无斜杠: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp, body = e.do("GET", "/sub/", nil, nil)
	if resp.StatusCode != 200 || !strings.Contains(body, `href="../"`) || !strings.Contains(body, "b.txt") {
		t.Fatalf("子目录: %d\n%s", resp.StatusCode, body)
	}
	resp, body = e.do("GET", "/sub?x=1", nil, nil)
	if resp.StatusCode != 301 || resp.Header.Get("Location") != "/sub/?x=1" {
		t.Fatalf("301 应保留查询串: %q", resp.Header.Get("Location"))
	}

	resp, body = e.do("HEAD", "/", nil, nil)
	if resp.StatusCode != 200 || body != "" {
		t.Fatalf("HEAD 目录: %d %q", resp.StatusCode, body)
	}
}

func TestUnicodeFileName(t *testing.T) {
	e := newEnv(t, false)
	e.write("固件/版本 1.bin", "data")
	resp, body := e.do("GET", "/%E5%9B%BA%E4%BB%B6/%E7%89%88%E6%9C%AC%201.bin", nil, nil)
	if resp.StatusCode != 200 || body != "data" {
		t.Fatalf("中文路径下载: %d %q", resp.StatusCode, body)
	}
	resp, _ = e.do("PUT", "/%E5%9B%BA%E4%BB%B6/%E6%96%B0%E6%96%87%E4%BB%B6.txt", strings.NewReader("new"), nil)
	if resp.StatusCode != 201 || e.read("固件/新文件.txt") != "new" {
		t.Fatalf("中文路径上传: %d", resp.StatusCode)
	}
}

func TestPut(t *testing.T) {
	e := newEnv(t, false)
	resp, _ := e.do("PUT", "/new.bin", strings.NewReader("v1"), nil)
	if resp.StatusCode != 201 || e.read("new.bin") != "v1" {
		t.Fatalf("新建: %d", resp.StatusCode)
	}
	resp, _ = e.do("PUT", "/new.bin", strings.NewReader("version2"), nil)
	if resp.StatusCode != 204 || e.read("new.bin") != "version2" {
		t.Fatalf("覆盖: %d", resp.StatusCode)
	}
	if got := e.names("."); len(got) != 1 {
		t.Fatalf("目录里应只有 new.bin: %v", got)
	}

	// 空文件
	resp, _ = e.do("PUT", "/empty", strings.NewReader(""), nil)
	if resp.StatusCode != 201 || e.read("empty") != "" {
		t.Fatalf("空文件: %d", resp.StatusCode)
	}

	// 父目录不存在 -> 409，且不会自动创建
	resp, _ = e.do("PUT", "/nodir/x.bin", strings.NewReader("x"), nil)
	if resp.StatusCode != 409 {
		t.Fatalf("父目录不存在: %d", resp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(e.root, "nodir")); err == nil {
		t.Fatal("不应创建父目录")
	}
	// 父路径是文件 -> 409
	resp, _ = e.do("PUT", "/new.bin/x", strings.NewReader("x"), nil)
	if resp.StatusCode != 409 {
		t.Fatalf("父路径是文件: %d", resp.StatusCode)
	}
	// 目标是目录 -> 409
	e.write("d/x", "1")
	resp, _ = e.do("PUT", "/d", strings.NewReader("x"), nil)
	if resp.StatusCode != 409 {
		t.Fatalf("目标是目录: %d", resp.StatusCode)
	}
	// 以 / 结尾或根 -> 405
	resp, _ = e.do("PUT", "/d/", strings.NewReader("x"), nil)
	if resp.StatusCode != 405 {
		t.Fatalf("PUT 目录: %d", resp.StatusCode)
	}
	// 临时文件名前缀不能直接上传
	resp, _ = e.do("PUT", "/"+TempPrefix+"1", strings.NewReader("x"), nil)
	if resp.StatusCode != 400 {
		t.Fatalf("临时文件名: %d", resp.StatusCode)
	}
}

func TestPutInterruptedLeavesNothing(t *testing.T) {
	e := newEnv(t, false)
	e.write("keep.bin", "old")

	for _, target := range []string{"/keep.bin", "/fresh.bin"} {
		c, err := net.Dial("tcp", e.ts.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(c, "PUT %s HTTP/1.1\r\nHost: x\r\nContent-Length: 100000\r\n\r\npartial-data", target)
		time.Sleep(50 * time.Millisecond)
		c.Close()
		e.waitLog(fmt.Sprintf("PUT %q", target))
	}
	if got := e.names("."); len(got) != 1 || got[0] != "keep.bin" {
		t.Fatalf("中断后目录应只有 keep.bin: %v", got)
	}
	if e.read("keep.bin") != "old" {
		t.Fatal("中断的上传不应覆盖原文件")
	}
}

func multipartBody(t *testing.T, files [][2]string, extra map[string]string) (string, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range extra {
		mw.WriteField(k, v)
	}
	for _, f := range files {
		h := textproto.MIMEHeader{}
		h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename=%q`, f[0]))
		h.Set("Content-Type", "application/octet-stream")
		w, err := mw.CreatePart(h)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(w, f[1])
	}
	mw.Close()
	return mw.FormDataContentType(), &buf
}

func TestMultipartUpload(t *testing.T) {
	e := newEnv(t, false)
	e.write("up/old.txt", "o")
	ct, body := multipartBody(t, [][2]string{{"a.txt", "AAA"}, {"中文.txt", "你好"}, {"b.bin", "BBB"}}, map[string]string{"note": "ignored"})
	resp, _ := e.do("POST", "/up/", body, map[string]string{"Content-Type": ct})
	if resp.StatusCode != 303 || resp.Header.Get("Location") != "/up/" {
		t.Fatalf("POST: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	if e.read("up/a.txt") != "AAA" || e.read("up/中文.txt") != "你好" || e.read("up/b.bin") != "BBB" {
		t.Fatal("多文件内容不对")
	}
	if got := e.names("up"); len(got) != 4 {
		t.Fatalf("不应有多余文件: %v", got)
	}

	// 目录 URL 不带斜杠也接受；根目录跳回 /
	ct, body = multipartBody(t, [][2]string{{"r.txt", "R"}}, nil)
	resp, _ = e.do("POST", "/", body, map[string]string{"Content-Type": ct})
	if resp.StatusCode != 303 || resp.Header.Get("Location") != "/" || e.read("r.txt") != "R" {
		t.Fatalf("根目录 POST: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	ct, body = multipartBody(t, [][2]string{{"s.txt", "S"}}, nil)
	resp, _ = e.do("POST", "/up", body, map[string]string{"Content-Type": ct})
	if resp.StatusCode != 303 || e.read("up/s.txt") != "S" {
		t.Fatalf("无斜杠 POST: %d", resp.StatusCode)
	}

	// 覆盖已有文件
	ct, body = multipartBody(t, [][2]string{{"old.txt", "new"}}, nil)
	resp, _ = e.do("POST", "/up/", body, map[string]string{"Content-Type": ct})
	if resp.StatusCode != 303 || e.read("up/old.txt") != "new" {
		t.Fatalf("覆盖: %d", resp.StatusCode)
	}
}

func TestMultipartBadNames(t *testing.T) {
	e := newEnv(t, false)
	e.write("up/keep", "k")
	for _, name := range []string{"", ".", "..", "a\\b.txt", "..\\x", "dir/..", "/"} {
		ct, body := multipartBody(t, [][2]string{{name, "x"}}, nil)
		resp, _ := e.do("POST", "/up/", body, map[string]string{"Content-Type": ct})
		if resp.StatusCode != 400 {
			t.Errorf("文件名 %q: 状态 %d，期望 400", name, resp.StatusCode)
		}
	}
	if got := e.names("up"); len(got) != 1 {
		t.Fatalf("非法文件名不应写入任何文件: %v", got)
	}
	// 带目录的文件名只取 base，不会逃出目录。
	ct, body := multipartBody(t, [][2]string{{"../../escape.txt", "x"}, {"sub/dir/ok.txt", "y"}}, nil)
	resp, _ := e.do("POST", "/up/", body, map[string]string{"Content-Type": ct})
	if resp.StatusCode != 303 {
		t.Fatalf("带目录的文件名: %d", resp.StatusCode)
	}
	if e.read("up/escape.txt") != "x" || e.read("up/ok.txt") != "y" {
		t.Fatal("应只取 base 写到目标目录")
	}
	if _, err := os.Stat(filepath.Join(e.root, "escape.txt")); err == nil {
		t.Fatal("文件逃出了目标目录")
	}

	// 非 multipart、没有 file 字段、目标不是目录、目录不存在
	resp, _ = e.do("POST", "/up/", strings.NewReader("x"), map[string]string{"Content-Type": "text/plain"})
	if resp.StatusCode != 400 {
		t.Errorf("非 multipart: %d", resp.StatusCode)
	}
	ct, body = multipartBody(t, nil, map[string]string{"other": "v"})
	resp, _ = e.do("POST", "/up/", body, map[string]string{"Content-Type": ct})
	if resp.StatusCode != 400 {
		t.Errorf("没有 file 字段: %d", resp.StatusCode)
	}
	ct, body = multipartBody(t, [][2]string{{"x", "y"}}, nil)
	resp, _ = e.do("POST", "/up/keep", body, map[string]string{"Content-Type": ct})
	if resp.StatusCode != 409 {
		t.Errorf("目标是文件: %d", resp.StatusCode)
	}
	ct, body = multipartBody(t, [][2]string{{"x", "y"}}, nil)
	resp, _ = e.do("POST", "/nodir/", body, map[string]string{"Content-Type": ct})
	if resp.StatusCode != 404 {
		t.Errorf("目录不存在: %d", resp.StatusCode)
	}
}

func TestMultipartInterruptedLeavesNoTemp(t *testing.T) {
	e := newEnv(t, false)
	e.write("up/keep", "k")
	c, err := net.Dial("tcp", e.ts.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	// 声明很长的 multipart 体，只发一部分后断开。
	fmt.Fprintf(c, "POST /up/ HTTP/1.1\r\nHost: x\r\nContent-Type: multipart/form-data; boundary=XX\r\nContent-Length: 100000\r\n\r\n--XX\r\nContent-Disposition: form-data; name=\"file\"; filename=\"big.bin\"\r\n\r\nsome partial bytes")
	time.Sleep(50 * time.Millisecond)
	c.Close()
	e.waitLog(`POST "/up/"`)
	if got := e.names("up"); len(got) != 1 || got[0] != "keep" {
		t.Fatalf("中断后不应留下文件或临时文件: %v", got)
	}
}

func TestReadOnly(t *testing.T) {
	e := newEnv(t, true)
	e.write("a.txt", "A")
	resp, body := e.do("GET", "/a.txt", nil, nil)
	if resp.StatusCode != 200 || body != "A" {
		t.Fatalf("只读模式下载: %d", resp.StatusCode)
	}
	resp, _ = e.do("PUT", "/b.txt", strings.NewReader("x"), nil)
	if resp.StatusCode != 403 {
		t.Fatalf("PUT: %d", resp.StatusCode)
	}
	ct, mb := multipartBody(t, [][2]string{{"c.txt", "x"}}, nil)
	resp, _ = e.do("POST", "/", mb, map[string]string{"Content-Type": ct})
	if resp.StatusCode != 403 {
		t.Fatalf("POST: %d", resp.StatusCode)
	}
	if got := e.names("."); len(got) != 1 {
		t.Fatalf("只读模式不应写入: %v", got)
	}
	_, body = e.do("GET", "/", nil, nil)
	if strings.Contains(body, "<form") {
		t.Fatal("只读模式不应显示上传表单")
	}

	// 热更新为可写后立即生效
	e.srv.Update(e.root, false)
	resp, _ = e.do("PUT", "/b.txt", strings.NewReader("x"), nil)
	if resp.StatusCode != 201 {
		t.Fatalf("Update 后 PUT: %d", resp.StatusCode)
	}
}

func TestOtherMethods(t *testing.T) {
	e := newEnv(t, false)
	e.write("a.txt", "A")
	for _, m := range []string{"DELETE", "PATCH", "OPTIONS", "PROPFIND", "MKCOL", "TRACE"} {
		resp, _ := e.do(m, "/a.txt", nil, nil)
		if resp.StatusCode != 405 {
			t.Errorf("%s: %d，期望 405", m, resp.StatusCode)
		}
	}
	if e.read("a.txt") != "A" {
		t.Fatal("文件被改动")
	}
}

func TestPathEscapeAttempts(t *testing.T) {
	e := newEnv(t, false)
	// 根目录外的文件
	outside := filepath.Join(filepath.Dir(e.root), "secret.txt")
	os.WriteFile(outside, []byte("TOPSECRET"), 0o644)
	e.write("in.txt", "inside")

	for _, line := range []string{
		"GET /../secret.txt HTTP/1.1",
		"GET /%2e%2e/secret.txt HTTP/1.1",
		"GET /%2E%2E%2Fsecret.txt HTTP/1.1",
		"GET /a/../../secret.txt HTTP/1.1",
		"GET /./../secret.txt HTTP/1.1",
		"GET /..%2fsecret.txt HTTP/1.1",
		"GET /%2e%2e/%2e%2e/secret.txt HTTP/1.1",
		"PUT /../pwn.txt HTTP/1.1",
		"PUT /%2e%2e/pwn.txt HTTP/1.1",
	} {
		code, body := e.raw(line)
		if strings.Contains(body, "TOPSECRET") {
			t.Errorf("%s 泄露了根目录外的文件", line)
		}
		if code < 400 {
			t.Errorf("%s: 状态 %d，应被拒绝", line, code)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(e.root), "pwn.txt")); err == nil {
		t.Fatal("文件写到了根目录外")
	}

	// 绝对路径风格
	code, body := e.raw("GET //etc/passwd HTTP/1.1")
	if code == 200 && strings.Contains(body, "root:") {
		t.Fatal("读到了系统文件")
	}
}

func TestSymlinkEscape(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 上创建符号链接需要权限")
	}
	e := newEnv(t, false)
	outDir := filepath.Join(filepath.Dir(e.root), "outside")
	os.Mkdir(outDir, 0o755)
	os.WriteFile(filepath.Join(outDir, "secret.txt"), []byte("TOPSECRET"), 0o644)
	if err := os.Symlink(outDir, filepath.Join(e.root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outDir, "secret.txt"), filepath.Join(e.root, "flink")); err != nil {
		t.Fatal(err)
	}
	// 根内的符号链接仍然可用
	e.write("real.txt", "real")
	if err := os.Symlink("real.txt", filepath.Join(e.root, "inlink")); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{"/link/secret.txt", "/flink", "/link/"} {
		resp, body := e.do("GET", p, nil, nil)
		if resp.StatusCode == 200 || strings.Contains(body, "TOPSECRET") {
			t.Errorf("GET %s 越过了根目录: %d", p, resp.StatusCode)
		}
	}
	resp, _ := e.do("PUT", "/link/pwn.txt", strings.NewReader("x"), nil)
	if resp.StatusCode < 400 {
		t.Errorf("PUT 经符号链接越过根目录: %d", resp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(outDir, "pwn.txt")); err == nil {
		t.Fatal("文件写到了根目录外")
	}
	ct, mb := multipartBody(t, [][2]string{{"pwn2.txt", "x"}}, nil)
	resp, _ = e.do("POST", "/link/", mb, map[string]string{"Content-Type": ct})
	if resp.StatusCode < 400 {
		t.Errorf("POST 经符号链接越过根目录: %d", resp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(outDir, "pwn2.txt")); err == nil {
		t.Fatal("文件写到了根目录外")
	}
	// 覆盖一个指向根外文件的符号链接：替换的是链接本身，不能写穿
	resp, _ = e.do("PUT", "/flink", strings.NewReader("overwritten"), nil)
	if b, _ := os.ReadFile(filepath.Join(outDir, "secret.txt")); string(b) != "TOPSECRET" {
		t.Fatalf("经符号链接改写了根目录外的文件（PUT 状态 %d）: %q", resp.StatusCode, b)
	}

	// 列表不显示逃逸的链接，但显示根内的链接
	_, body := e.do("GET", "/", nil, nil)
	if strings.Contains(body, ">link/<") || strings.Contains(body, ">link<") {
		t.Errorf("列表不应出现指向根外目录的链接:\n%s", body)
	}
	if resp, b := e.do("GET", "/inlink", nil, nil); resp.StatusCode != 200 || b != "real" {
		t.Errorf("根内符号链接: %d %q", resp.StatusCode, b)
	}
}

func TestConfFilesHidden(t *testing.T) {
	e := newEnv(t, false)
	// exe 目录作为根目录（默认情况）
	e.srv.Update(e.exe, false)
	os.WriteFile(filepath.Join(e.exe, "wiregress.conf"), []byte("[Interface]\nPrivateKey = SECRET"), 0o644)
	os.WriteFile(filepath.Join(e.exe, "Other.CONF"), []byte("SECRET2"), 0o644)
	os.WriteFile(filepath.Join(e.exe, "notes.txt"), []byte("ok"), 0o644)
	os.WriteFile(filepath.Join(e.exe, "x.conf.bak"), []byte("ok2"), 0o644)

	_, body := e.do("GET", "/", nil, nil)
	if strings.Contains(body, "wiregress.conf") || strings.Contains(strings.ToLower(body), "other.conf") {
		t.Fatalf("列表里不应出现 .conf:\n%s", body)
	}
	if !strings.Contains(body, "notes.txt") || !strings.Contains(body, "x.conf.bak") {
		t.Fatalf("普通文件应该显示:\n%s", body)
	}
	for _, name := range []string{"wiregress.conf", "Other.CONF", "other.conf", "WIREGRESS.CONF"} {
		resp, b := e.do("GET", "/"+name, nil, nil)
		if resp.StatusCode != 404 || strings.Contains(b, "SECRET") {
			t.Errorf("GET %s: %d %q", name, resp.StatusCode, b)
		}
		resp, _ = e.do("HEAD", "/"+name, nil, nil)
		if resp.StatusCode != 404 {
			t.Errorf("HEAD %s: %d", name, resp.StatusCode)
		}
		resp, _ = e.do("GET", "/"+name, nil, map[string]string{"Range": "bytes=0-3"})
		if resp.StatusCode != 404 {
			t.Errorf("Range %s: %d", name, resp.StatusCode)
		}
		resp, _ = e.do("PUT", "/"+name, strings.NewReader("pwn"), nil)
		if resp.StatusCode != 403 {
			t.Errorf("PUT %s: %d，期望 403", name, resp.StatusCode)
		}
		ct, mb := multipartBody(t, [][2]string{{name, "pwn"}}, nil)
		resp, _ = e.do("POST", "/", mb, map[string]string{"Content-Type": ct})
		if resp.StatusCode != 403 {
			t.Errorf("POST %s: %d，期望 403", name, resp.StatusCode)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(e.exe, "wiregress.conf")); !strings.Contains(string(b), "SECRET") {
		t.Fatal("conf 文件被改写")
	}
	// 同时上传多个文件，其中一个是 conf：整体失败，conf 不被改写。
	ct, mb := multipartBody(t, [][2]string{{"fine.txt", "f"}, {"wiregress.conf", "pwn"}}, nil)
	resp, _ := e.do("POST", "/", mb, map[string]string{"Content-Type": ct})
	if resp.StatusCode != 403 {
		t.Errorf("混合上传: %d", resp.StatusCode)
	}
	if b, _ := os.ReadFile(filepath.Join(e.exe, "wiregress.conf")); !strings.Contains(string(b), "SECRET") {
		t.Fatal("conf 文件被改写")
	}
	// conf 文件的 URL 编码和大小写变体
	if resp, _ := e.do("GET", "/wiregress%2Econf", nil, nil); resp.StatusCode != 404 {
		t.Errorf("编码的 conf: %d", resp.StatusCode)
	}
	if resp, _ := e.do("GET", "/./wiregress.conf", nil, nil); resp.StatusCode != 404 {
		t.Errorf("./conf: %d", resp.StatusCode)
	}
}

func TestConfLinksHidden(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 上创建符号链接需要权限")
	}
	e := newEnv(t, false)
	e.srv.Update(e.exe, false)
	conf := filepath.Join(e.exe, "wiregress.conf")
	os.WriteFile(conf, []byte("SECRET"), 0o644)
	os.Symlink("wiregress.conf", filepath.Join(e.exe, "alias.txt"))
	if err := os.Link(conf, filepath.Join(e.exe, "hard.txt")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"alias.txt", "hard.txt"} {
		resp, b := e.do("GET", "/"+name, nil, nil)
		if resp.StatusCode != 404 || strings.Contains(b, "SECRET") {
			t.Errorf("指向 conf 的 %s: %d %q", name, resp.StatusCode, b)
		}
		resp, _ = e.do("PUT", "/"+name, strings.NewReader("pwn"), nil)
		if resp.StatusCode != 403 {
			t.Errorf("PUT 指向 conf 的 %s: %d", name, resp.StatusCode)
		}
	}
	_, body := e.do("GET", "/", nil, nil)
	if strings.Contains(body, "alias.txt") || strings.Contains(body, "hard.txt") {
		t.Errorf("指向 conf 的链接不应列出:\n%s", body)
	}
	if b, _ := os.ReadFile(conf); string(b) != "SECRET" {
		t.Fatal("conf 被改写")
	}
}

func TestConfOutsideExeDirNotHidden(t *testing.T) {
	e := newEnv(t, false)
	e.write("device.conf", "switch config")
	resp, body := e.do("GET", "/device.conf", nil, nil)
	if resp.StatusCode != 200 || body != "switch config" {
		t.Fatalf("非 exe 目录的 .conf 应可访问: %d", resp.StatusCode)
	}
	resp, _ = e.do("PUT", "/new.conf", strings.NewReader("x"), nil)
	if resp.StatusCode != 201 {
		t.Fatalf("非 exe 目录上传 .conf: %d", resp.StatusCode)
	}
	// exe 目录是根的子目录时，里面的 conf 同样隐藏
	e.srv.Update(filepath.Dir(e.exe), false)
	os.WriteFile(filepath.Join(e.exe, "wiregress.conf"), []byte("SECRET"), 0o644)
	if resp, _ := e.do("GET", "/exe/wiregress.conf", nil, nil); resp.StatusCode != 404 {
		t.Fatalf("子目录里的 exe conf: %d", resp.StatusCode)
	}
	if resp, _ := e.do("PUT", "/exe/wiregress.conf", strings.NewReader("x"), nil); resp.StatusCode != 403 {
		t.Fatalf("子目录里上传 exe conf: %d", resp.StatusCode)
	}
}

func TestTempFilesNotListedOrServedFromUpload(t *testing.T) {
	e := newEnv(t, false)
	e.write(TempPrefix+"x", "partial")
	_, body := e.do("GET", "/", nil, nil)
	if strings.Contains(body, TempPrefix) {
		t.Fatalf("列表不应显示临时文件:\n%s", body)
	}
}

func TestLogFormat(t *testing.T) {
	e := newEnv(t, false)
	e.write("a.txt", "12345")
	e.do("GET", "/a.txt", nil, nil)
	e.do("PUT", "/b.txt", strings.NewReader("abc"), nil)
	e.waitLog(`PUT "/b.txt" -> 201 (3 bytes uploaded)`)
	log := e.log.String()
	if !strings.Contains(log, `GET "/a.txt" -> 200 (5 bytes)`) || !strings.Contains(log, "127.0.0.1:") {
		t.Fatalf("日志不含远端地址、方法、路径、状态码和字节数:\n%s", log)
	}
}

func TestRootUnavailable(t *testing.T) {
	e := newEnv(t, false)
	e.srv.Update(filepath.Join(e.root, "gone"), false)
	resp, _ := e.do("GET", "/", nil, nil)
	if resp.StatusCode != 503 {
		t.Fatalf("根目录不存在: %d", resp.StatusCode)
	}
}

func TestConcurrentUploadsSameName(t *testing.T) {
	e := newEnv(t, false)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			e.do("PUT", "/same.bin", strings.NewReader(strings.Repeat(string(rune('a'+i)), 4096)), nil)
		}(i)
	}
	wg.Wait()
	got := e.read("same.bin")
	if len(got) != 4096 || strings.Count(got, got[:1]) != 4096 {
		t.Fatalf("并发上传后文件内容不完整或混杂")
	}
	if names := e.names("."); len(names) != 1 {
		t.Fatalf("不应留下临时文件: %v", names)
	}
}
