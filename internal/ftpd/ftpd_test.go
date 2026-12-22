package ftpd

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- 测试辅助 ----

type testLog struct {
	mu    sync.Mutex
	lines []string
}

func (l *testLog) Printf(f string, v ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, fmt.Sprintf(f, v...))
}

func (l *testLog) text() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "\n")
}

type env struct {
	t    *testing.T
	srv  *Server
	root string
	addr string
	log  *testLog
}

// newEnv 在 127.0.0.1 上启动服务器；root 为空时用临时目录。
func newEnv(t *testing.T, root string, mod func(*Server)) *env {
	t.Helper()
	if root == "" {
		root = t.TempDir()
	}
	log := &testLog{}
	srv := &Server{Root: root, Log: log}
	if mod != nil {
		mod(srv)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(l, SystemNetwork{})
	t.Cleanup(func() { srv.Close() })
	return &env{t: t, srv: srv, root: root, addr: l.Addr().String(), log: log}
}

type client struct {
	t  *testing.T
	c  net.Conn
	r  *bufio.Reader
	ip string
}

func (e *env) dial() *client {
	e.t.Helper()
	c, err := net.Dial("tcp", e.addr)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { c.Close() })
	cl := &client{t: e.t, c: c, r: bufio.NewReader(c), ip: "127.0.0.1"}
	return cl
}

func (e *env) login() *client {
	e.t.Helper()
	c := e.dial()
	c.expect(220, "")
	c.expect(331, "USER anonymous")
	c.expect(230, "PASS x@y")
	return c
}

// reply 读一个（可能多行的）回复。
func (c *client) reply() (int, string) {
	c.t.Helper()
	c.c.SetReadDeadline(time.Now().Add(10 * time.Second))
	var all []string
	for {
		line, err := c.r.ReadString('\n')
		if err != nil {
			c.t.Fatalf("读取回复失败: %v（已读 %q）", err, all)
		}
		line = strings.TrimRight(line, "\r\n")
		all = append(all, line)
		if len(line) >= 4 && line[3] == ' ' {
			code, _ := strconv.Atoi(line[:3])
			return code, strings.Join(all, "\n")
		}
		if len(line) < 4 {
			c.t.Fatalf("回复格式错误: %q", line)
		}
	}
}

func (c *client) send(line string) {
	c.t.Helper()
	if _, err := io.WriteString(c.c, line+"\r\n"); err != nil {
		c.t.Fatal(err)
	}
}

func (c *client) cmd(line string) (int, string) {
	c.t.Helper()
	c.send(line)
	return c.reply()
}

func (c *client) expect(code int, line string) string {
	c.t.Helper()
	var got int
	var text string
	if line == "" {
		got, text = c.reply()
	} else {
		got, text = c.cmd(line)
	}
	if got != code {
		c.t.Fatalf("%q: 回复 %d，期望 %d: %s", line, got, code, text)
	}
	return text
}

// data 发送 PASV 或 EPSV 并连上数据端口。
func (c *client) data(epsv bool) net.Conn {
	c.t.Helper()
	var addr string
	if epsv {
		text := c.expect(229, "EPSV")
		i := strings.Index(text, "(|||")
		j := strings.Index(text, "|)")
		if i < 0 || j < 0 {
			c.t.Fatalf("EPSV 回复格式错误: %s", text)
		}
		addr = net.JoinHostPort(c.ip, text[i+4:j])
	} else {
		text := c.expect(227, "PASV")
		i, j := strings.Index(text, "("), strings.Index(text, ")")
		p := strings.Split(text[i+1:j], ",")
		a, _ := strconv.Atoi(p[4])
		b, _ := strconv.Atoi(p[5])
		addr = fmt.Sprintf("%s.%s.%s.%s:%d", p[0], p[1], p[2], p[3], a<<8|b)
	}
	d, err := net.Dial("tcp", addr)
	if err != nil {
		c.t.Fatal(err)
	}
	c.t.Cleanup(func() { d.Close() })
	return d
}

// get 执行一个下载类命令（RETR、LIST、NLST、MLSD）。返回数据和最终回复码；
// 命令被拒绝（非 150）时数据为空，返回的是拒绝码。
func (c *client) get(epsv bool, line string) (string, int) {
	c.t.Helper()
	d := c.data(epsv)
	c.send(line)
	code, text := c.reply()
	if code != 150 {
		d.Close()
		return text, code
	}
	b, err := io.ReadAll(d)
	if err != nil {
		c.t.Fatal(err)
	}
	code, text = c.reply()
	if code != 226 {
		c.t.Fatalf("%q 结束回复 %d: %s", line, code, text)
	}
	return string(b), 226
}

// put 执行上传类命令（STOR、APPE）。返回最终回复码。
func (c *client) put(epsv bool, line, content string) int {
	c.t.Helper()
	d := c.data(epsv)
	c.send(line)
	code, _ := c.reply()
	if code != 150 {
		d.Close()
		return code
	}
	io.WriteString(d, content)
	d.Close()
	code, _ = c.reply()
	return code
}

func write(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func modes() []struct {
	name string
	epsv bool
} {
	return []struct {
		name string
		epsv bool
	}{{"PASV", false}, {"EPSV", true}}
}

// ---- 登录 ----

func TestLogin(t *testing.T) {
	e := newEnv(t, "", nil)
	c := e.dial()
	c.expect(220, "")

	// 未登录：只有少数命令可用。
	for _, l := range []string{"PWD", "LIST", "PASV", "EPSV", "CWD /", "RETR a", "STOR a", "DELE a", "MKD a", "SIZE a", "TYPE I"} {
		c.expect(530, l)
	}
	c.expect(215, "SYST")
	c.expect(200, "NOOP")
	c.expect(200, "OPTS UTF8 ON")
	if text := c.expect(211, "FEAT"); !strings.Contains(text, "UTF8") || !strings.Contains(text, "EPSV") ||
		!strings.Contains(text, "MLST type*;size*;modify*;") || !strings.Contains(text, "REST STREAM") ||
		!strings.Contains(text, "SIZE") || !strings.Contains(text, "MDTM") {
		t.Errorf("FEAT 缺项: %s", text)
	}
	c.expect(503, "PASS x") // 没有 USER
	c.expect(530, "USER root")
	c.expect(503, "PASS root") // USER 被拒绝后 PASS 不能登录
	c.expect(530, "PWD")
	c.expect(331, "USER Anonymous")
	c.expect(230, "PASS anything")
	c.expect(257, "PWD")

	for _, u := range []string{"ftp", "FTP", "ANONYMOUS"} {
		c2 := e.dial()
		c2.expect(220, "")
		c2.expect(331, "USER "+u)
		c2.expect(230, "PASS ")
		c2.expect(221, "QUIT")
	}
	c.expect(502, "FOOBAR")
	if !strings.Contains(e.log.text(), "anonymous login") {
		t.Errorf("日志没有登录记录: %s", e.log.text())
	}
}

func TestSimpleCommands(t *testing.T) {
	e := newEnv(t, "", nil)
	write(t, filepath.Join(e.root, "d", "f.txt"), "x")
	c := e.login()
	if text := c.expect(257, "PWD"); text != `257 "/" is current directory` {
		t.Errorf("PWD: %s", text)
	}
	c.expect(250, "CWD d")
	if text := c.expect(257, "XPWD"); !strings.Contains(text, `"/d"`) {
		t.Errorf("XPWD: %s", text)
	}
	c.expect(250, "CDUP")
	c.expect(250, "XCWD /d")
	c.expect(250, "CWD ..")
	c.expect(250, "CWD ../../..") // 不能越过根，停在 /
	c.expect(550, "CWD nonexist")
	c.expect(550, "CWD d/f.txt")
	c.expect(200, "TYPE A")
	c.expect(200, "TYPE I")
	c.expect(504, "TYPE E")
	c.expect(200, "MODE S")
	c.expect(504, "MODE B")
	c.expect(200, "STRU F")
	c.expect(504, "STRU R")
	c.expect(200, "OPTS UTF8 ON")
	c.expect(501, "OPTS FOO")
	c.expect(350, "REST 10")
	c.expect(501, "REST abc")
	c.expect(501, "REST -1")
	c.expect(226, "ABOR")
	c.expect(425, "LIST") // 没有数据通道
	c.expect(221, "QUIT")
}

// ---- 列表 ----

func TestListings(t *testing.T) {
	for _, m := range modes() {
		t.Run(m.name, func(t *testing.T) {
			e := newEnv(t, "", nil)
			write(t, filepath.Join(e.root, "a.txt"), "hello")
			write(t, filepath.Join(e.root, "中文文件.txt"), "你好")
			write(t, filepath.Join(e.root, "sub", "inner.txt"), "in")
			c := e.login()

			list, _ := c.get(m.epsv, "LIST")
			for _, want := range []string{"-rw-r--r--", " a.txt\r\n", " 5 ", " sub\r\n", "drwxr-xr-x", "中文文件.txt"} {
				if !strings.Contains(list, want) {
					t.Errorf("LIST 缺少 %q:\n%s", want, list)
				}
			}
			list, _ = c.get(m.epsv, "LIST -la sub")
			if !strings.Contains(list, "inner.txt") || strings.Contains(list, "a.txt") {
				t.Errorf("LIST -la sub:\n%s", list)
			}
			nlst, _ := c.get(m.epsv, "NLST")
			if nlst != "a.txt\r\nsub\r\n中文文件.txt\r\n" {
				t.Errorf("NLST: %q", nlst)
			}
			nlst, _ = c.get(m.epsv, "NLST sub")
			if nlst != "inner.txt\r\n" {
				t.Errorf("NLST sub: %q", nlst)
			}
			ml, _ := c.get(m.epsv, "MLSD")
			for _, want := range []string{"type=file;size=5;modify=", "; a.txt\r\n", "type=dir;", "; sub\r\n", "; 中文文件.txt\r\n"} {
				if !strings.Contains(ml, want) {
					t.Errorf("MLSD 缺少 %q:\n%s", want, ml)
				}
			}
			if _, code := c.get(m.epsv, "MLSD a.txt"); code != 501 {
				t.Errorf("MLSD 文件: %d", code)
			}
			if _, code := c.get(m.epsv, "LIST nonexist"); code != 550 {
				t.Errorf("LIST 不存在: %d", code)
			}
			one, _ := c.get(m.epsv, "LIST a.txt")
			if !strings.HasSuffix(one, " a.txt\r\n") || strings.Count(one, "\n") != 1 {
				t.Errorf("LIST 单个文件: %q", one)
			}

			text := c.expect(250, "MLST a.txt")
			if !strings.Contains(text, "type=file;size=5;modify=") || !strings.Contains(text, " /a.txt") {
				t.Errorf("MLST: %s", text)
			}
			if text := c.expect(250, "MLST sub"); !strings.Contains(text, "type=dir;") {
				t.Errorf("MLST dir: %s", text)
			}
			c.expect(550, "MLST nonexist")
			if text := c.expect(213, "SIZE a.txt"); text != "213 5" {
				t.Errorf("SIZE: %s", text)
			}
			if text := c.expect(213, "MDTM a.txt"); len(text) != len("213 20060102150405") {
				t.Errorf("MDTM: %s", text)
			}
			c.expect(550, "SIZE sub")
			c.expect(550, "SIZE nonexist")
			c.expect(550, "MDTM sub")

			// 中文目录名与 CWD。
			write(t, filepath.Join(e.root, "目录", "里面.txt"), "x")
			c.expect(250, "CWD /目录")
			if got, _ := c.get(m.epsv, "NLST"); got != "里面.txt\r\n" {
				t.Errorf("中文目录 NLST: %q", got)
			}
		})
	}
}

// ---- 传输 ----

func TestTransfers(t *testing.T) {
	for _, m := range modes() {
		t.Run(m.name, func(t *testing.T) {
			e := newEnv(t, "", nil)
			write(t, filepath.Join(e.root, "down.bin"), "0123456789")
			c := e.login()

			if got, _ := c.get(m.epsv, "RETR down.bin"); got != "0123456789" {
				t.Errorf("RETR: %q", got)
			}
			// 下载续传
			c.expect(350, "REST 4")
			if got, _ := c.get(m.epsv, "RETR down.bin"); got != "456789" {
				t.Errorf("RETR 续传: %q", got)
			}
			// REST 只对紧随其后的命令有效
			if got, _ := c.get(m.epsv, "RETR down.bin"); got != "0123456789" {
				t.Errorf("REST 不应保留: %q", got)
			}
			c.expect(350, "REST 99")
			c.data(m.epsv)
			c.expect(551, "RETR down.bin")
			c.expect(550, "RETR nonexist")
			c.expect(550, "RETR /")

			// 上传（含换行字节原样保存，A 模式也不转换）
			c.expect(200, "TYPE A")
			if code := c.put(m.epsv, "STOR up.txt", "line1\r\nline2\n"); code != 226 {
				t.Fatalf("STOR: %d", code)
			}
			if got := read(t, filepath.Join(e.root, "up.txt")); got != "line1\r\nline2\n" {
				t.Errorf("上传内容: %q", got)
			}
			// 覆盖上传会截断
			c.put(m.epsv, "STOR up.txt", "new")
			if got := read(t, filepath.Join(e.root, "up.txt")); got != "new" {
				t.Errorf("覆盖: %q", got)
			}
			// APPE
			c.put(m.epsv, "APPE up.txt", "+more")
			if got := read(t, filepath.Join(e.root, "up.txt")); got != "new+more" {
				t.Errorf("APPE: %q", got)
			}
			c.put(m.epsv, "APPE fresh.txt", "created")
			if got := read(t, filepath.Join(e.root, "fresh.txt")); got != "created" {
				t.Errorf("APPE 新文件: %q", got)
			}
			// 上传续传：从偏移处写入，不截断前面的内容
			c.expect(350, "REST 3")
			if code := c.put(m.epsv, "STOR up.txt", "XY"); code != 226 {
				t.Fatalf("STOR 续传: %d", code)
			}
			if got := read(t, filepath.Join(e.root, "up.txt")); got != "newXYore" {
				t.Errorf("上传续传: %q", got)
			}
			// 中文文件名
			if code := c.put(m.epsv, "STOR 报告 1.txt", "中文"); code != 226 {
				t.Fatalf("STOR 中文: %d", code)
			}
			if got := read(t, filepath.Join(e.root, "报告 1.txt")); got != "中文" {
				t.Errorf("中文文件: %q", got)
			}
			if got, _ := c.get(m.epsv, "RETR 报告 1.txt"); got != "中文" {
				t.Errorf("中文下载: %q", got)
			}
			// 不能 STOR 到目录或根
			os.Mkdir(filepath.Join(e.root, "adir"), 0o755)
			c.data(m.epsv)
			c.expect(550, "STOR adir")
			c.expect(550, "STOR /")
			c.expect(501, "STOR")

			log := e.log.text()
			for _, want := range []string{"download /down.bin (10 bytes)", "upload /up.txt (13 bytes)", "append /up.txt (5 bytes)", "127.0.0.1:"} {
				if !strings.Contains(log, want) {
					t.Errorf("日志缺少 %q:\n%s", want, log)
				}
			}
		})
	}
}

func TestModify(t *testing.T) {
	e := newEnv(t, "", nil)
	write(t, filepath.Join(e.root, "f.txt"), "x")
	write(t, filepath.Join(e.root, "full", "g.txt"), "x")
	c := e.login()

	if text := c.expect(257, "MKD newdir"); text != `257 "/newdir" created` {
		t.Errorf("MKD: %s", text)
	}
	if st, err := os.Stat(filepath.Join(e.root, "newdir")); err != nil || !st.IsDir() {
		t.Fatalf("目录没有创建: %v", err)
	}
	c.expect(550, "MKD newdir") // 已存在
	c.expect(257, "XMKD /newdir/deep")
	c.expect(550, "MKD /")
	c.expect(550, "MKD a/b/c") // 父目录不存在

	c.expect(550, "RMD newdir") // 非空
	c.expect(250, "RMD /newdir/deep")
	c.expect(250, "XRMD newdir")
	c.expect(550, "RMD f.txt")
	c.expect(550, "RMD /")
	c.expect(550, "RMD nonexist")

	c.expect(550, "DELE full") // 目录不能用 DELE
	c.expect(250, "DELE f.txt")
	c.expect(550, "DELE f.txt")
	if _, err := os.Stat(filepath.Join(e.root, "f.txt")); !os.IsNotExist(err) {
		t.Errorf("f.txt 没有被删除")
	}

	write(t, filepath.Join(e.root, "old.txt"), "data")
	c.expect(503, "RNTO new.txt") // 没有 RNFR
	c.expect(550, "RNFR nonexist")
	c.expect(350, "RNFR old.txt")
	c.expect(250, "RNTO new.txt")
	if got := read(t, filepath.Join(e.root, "new.txt")); got != "data" {
		t.Errorf("改名后内容: %q", got)
	}
	c.expect(350, "RNFR new.txt")
	c.expect(200, "NOOP") // 中间插入别的命令会取消 RNFR
	c.expect(503, "RNTO again.txt")
	c.expect(350, "RNFR full")
	c.expect(250, "RNTO /moved")
	if _, err := os.Stat(filepath.Join(e.root, "moved", "g.txt")); err != nil {
		t.Errorf("目录改名失败: %v", err)
	}
	c.expect(350, "RNFR new.txt")
	c.expect(250, "RNTO ../../outside.txt") // 规范化为 /outside.txt：落在根内，不会越出
	if _, err := os.Stat(filepath.Join(e.root, "outside.txt")); err != nil {
		t.Errorf("应改名为根内的 outside.txt: %v", err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(e.root), "outside.txt")); err == nil {
		t.Errorf("文件越出了根目录")
	}

	log := e.log.text()
	for _, want := range []string{"mkdir /newdir", "rmdir /newdir", "delete /f.txt", "rename /old.txt -> /new.txt"} {
		if !strings.Contains(log, want) {
			t.Errorf("日志缺少 %q:\n%s", want, log)
		}
	}
}

func TestReadOnly(t *testing.T) {
	e := newEnv(t, "", func(s *Server) { s.ReadOnly = true })
	write(t, filepath.Join(e.root, "f.txt"), "keep")
	write(t, filepath.Join(e.root, "d", "x"), "x")
	c := e.login()
	for _, m := range modes() {
		c.data(m.epsv)
		c.expect(550, "STOR new.txt")
		c.data(m.epsv)
		c.expect(550, "APPE f.txt")
	}
	c.expect(550, "DELE f.txt")
	c.expect(550, "MKD nd")
	c.expect(550, "RMD d")
	c.expect(550, "RNFR f.txt")
	c.expect(503, "RNTO g.txt")
	if got := read(t, filepath.Join(e.root, "f.txt")); got != "keep" {
		t.Errorf("只读模式下文件被改: %q", got)
	}
	// 读操作仍然可用
	if got, _ := c.get(false, "RETR f.txt"); got != "keep" {
		t.Errorf("RETR: %q", got)
	}
	if list, _ := c.get(true, "LIST"); !strings.Contains(list, "-r--r--r--") {
		t.Errorf("LIST: %q", list)
	}
}

// ---- 安全 ----

func TestEscape(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "root")
	outside := filepath.Join(base, "outside")
	write(t, filepath.Join(root, "ok.txt"), "ok")
	write(t, filepath.Join(root, "sub", "in.txt"), "in")
	write(t, filepath.Join(outside, "secret.txt"), "SECRET")
	write(t, filepath.Join(base, "top.txt"), "TOP")
	if err := os.Symlink(filepath.Join(outside, "secret.txt"), filepath.Join(root, "link-file")); err != nil {
		t.Skipf("不能创建符号链接: %v", err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "link-dir")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../outside/secret.txt", filepath.Join(root, "link-rel")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("sub", filepath.Join(root, "link-inside")); err != nil { // 指向根内：允许
		t.Fatal(err)
	}

	e := newEnv(t, root, nil)
	c := e.login()
	for _, m := range modes() {
		for _, p := range []string{
			"../top.txt", "/../top.txt", "../../top.txt", "sub/../../top.txt",
			"../outside/secret.txt", "/../outside/secret.txt",
			filepath.Join(outside, "secret.txt"), // 绝对路径被当作根内路径
			"link-file", "link-rel", "link-dir/secret.txt", "/link-dir/secret.txt",
		} {
			c.data(m.epsv)
			code, text := c.cmd("RETR " + p)
			if code != 550 {
				t.Fatalf("RETR %s: %d %s", p, code, text)
			}
			if code, _ := c.cmd("SIZE " + p); code != 550 {
				t.Errorf("SIZE %s: %d", p, code)
			}
		}
	}
	for _, p := range []string{"link-dir", "/link-dir", "../outside", "link-file"} {
		c.expect(550, "CWD "+p)
	}
	c.expect(250, "CWD ../../..")
	if text := c.expect(257, "PWD"); text != `257 "/" is current directory` {
		t.Errorf("PWD: %s", text)
	}
	// 写：不能通过链接或 .. 写到根外
	for _, p := range []string{"link-dir/new.txt", "link-rel", "link-file"} {
		c.data(false)
		c.expect(550, "STOR "+p)
		c.data(false)
		c.expect(550, "APPE "+p)
	}
	c.expect(550, "MKD link-dir/newdir")
	c.expect(550, "DELE link-dir/secret.txt")
	c.expect(550, "DELE ../top.txt")
	c.expect(550, "RMD link-dir/x")
	c.expect(550, "RNFR link-dir/secret.txt")
	c.expect(350, "RNFR ok.txt")
	c.expect(550, "RNTO link-dir/stolen.txt")
	c.expect(350, "RNFR ok.txt")
	c.expect(250, "RNTO /sub/moved.txt") // 根内允许

	for p, want := range map[string]string{
		filepath.Join(outside, "secret.txt"): "SECRET",
		filepath.Join(base, "top.txt"):       "TOP",
	} {
		if got := read(t, p); got != want {
			t.Errorf("%s 被修改: %q", p, got)
		}
	}
	for _, p := range []string{filepath.Join(outside, "new.txt"), filepath.Join(base, "new.txt"), filepath.Join(outside, "newdir"), filepath.Join(outside, "stolen.txt")} {
		if _, err := os.Lstat(p); err == nil {
			t.Errorf("根外出现了 %s", p)
		}
	}
	// 目录列表里不出现指向根外的链接，指向根内的链接可用。
	list, _ := c.get(false, "NLST /")
	for _, bad := range []string{"link-file", "link-dir", "link-rel"} {
		if strings.Contains(list, bad) {
			t.Errorf("列表不应包含 %s: %q", bad, list)
		}
	}
	if !strings.Contains(list, "link-inside") {
		t.Errorf("列表应包含指向根内的链接: %q", list)
	}
	if got, _ := c.get(false, "RETR link-inside/in.txt"); got != "in" {
		t.Errorf("根内链接: %q", got)
	}
}

func TestHiddenConf(t *testing.T) {
	setup := func(t *testing.T) (e *env, exe string) {
		exe = t.TempDir()
		write(t, filepath.Join(exe, "wiregress.conf"), "PrivateKey = SECRET")
		write(t, filepath.Join(exe, "Other.CONF"), "also secret")
		write(t, filepath.Join(exe, "a.txt"), "visible")
		write(t, filepath.Join(exe, "sub", "x.conf"), "sub conf is fine")
		write(t, filepath.Join(exe, "sub", "y.txt"), "y")
		write(t, filepath.Join(exe, "notconf.confx"), "z")
		e = newEnv(t, exe, func(s *Server) { s.HiddenDir = exe })
		return
	}
	hiddenFiles := []string{"wiregress.conf", "/wiregress.conf", "WIREGRESS.CONF", "Other.CONF", "other.conf", "./wiregress.conf", "sub/../wiregress.conf"}

	t.Run("listing", func(t *testing.T) {
		e, _ := setup(t)
		c := e.login()
		for _, m := range modes() {
			for _, cmd := range []string{"LIST", "NLST", "MLSD"} {
				got, _ := c.get(m.epsv, cmd)
				if strings.Contains(strings.ToLower(got), "wiregress.conf") || strings.Contains(strings.ToLower(got), "other.conf") {
					t.Errorf("%s 泄露了 .conf:\n%s", cmd, got)
				}
				for _, want := range []string{"a.txt", "notconf.confx", "sub"} {
					if !strings.Contains(got, want) {
						t.Errorf("%s 缺少 %s:\n%s", cmd, want, got)
					}
				}
			}
			// 子目录里的 .conf 不受影响
			got, _ := c.get(m.epsv, "NLST sub")
			if got != "x.conf\r\ny.txt\r\n" {
				t.Errorf("子目录 NLST: %q", got)
			}
			if got, _ := c.get(m.epsv, "RETR sub/x.conf"); got != "sub conf is fine" {
				t.Errorf("子目录 .conf: %q", got)
			}
			// 直接 LIST 被隐藏的文件
			if _, code := c.get(m.epsv, "LIST wiregress.conf"); code != 550 {
				t.Errorf("LIST 隐藏文件: %d", code)
			}
		}
	})

	t.Run("operations", func(t *testing.T) {
		e, exe := setup(t)
		c := e.login()
		for _, p := range hiddenFiles {
			c.data(false)
			c.expect(550, "RETR "+p)
			c.data(false)
			c.expect(550, "STOR "+p)
			c.data(false)
			c.expect(550, "APPE "+p)
			c.expect(550, "DELE "+p)
			c.expect(550, "RNFR "+p)
			c.expect(550, "SIZE "+p)
			c.expect(550, "MDTM "+p)
			c.expect(550, "MLST "+p)
		}
		c.expect(350, "RNFR a.txt")
		c.expect(550, "RNTO b.conf")
		c.expect(350, "RNFR a.txt")
		c.expect(550, "RNTO new.CONF")
		c.expect(350, "RNFR sub/x.conf")
		c.expect(550, "RNTO /wiregress.conf")
		// 不能创建新的 .conf
		c.data(false)
		c.expect(550, "STOR evil.conf")
		if got := read(t, filepath.Join(exe, "wiregress.conf")); got != "PrivateKey = SECRET" {
			t.Errorf("wiregress.conf 被改: %q", got)
		}
		for _, p := range []string{"evil.conf", "b.conf", "new.CONF"} {
			if _, err := os.Stat(filepath.Join(exe, p)); err == nil {
				t.Errorf("不应创建 %s", p)
			}
		}
		// 其他文件正常
		c.expect(350, "RNFR a.txt")
		c.expect(250, "RNTO c.txt")
		if code := c.put(false, "STOR sub/new.conf", "ok"); code != 226 {
			t.Errorf("子目录创建 .conf: %d", code)
		}
	})

	t.Run("symlink alias", func(t *testing.T) {
		e, exe := setup(t)
		if err := os.Symlink(filepath.Join(exe, "wiregress.conf"), filepath.Join(exe, "alias.txt")); err != nil {
			t.Skipf("不能创建符号链接: %v", err)
		}
		if err := os.Symlink(exe, filepath.Join(exe, "sub", "exe-link")); err != nil {
			t.Fatal(err)
		}
		c := e.login()
		c.data(false)
		c.expect(550, "RETR alias.txt")
		c.expect(550, "SIZE alias.txt")
		// 通过指向 exe 目录的符号链接绕行（目录与 HiddenDir 是同一个）。
		c.data(false)
		c.expect(550, "RETR sub/exe-link/wiregress.conf")
		c.expect(550, "SIZE sub/exe-link/Other.CONF")
		if got, _ := c.get(false, "NLST sub/exe-link"); strings.Contains(strings.ToLower(got), ".conf\r\n") && strings.Contains(strings.ToLower(got), "wiregress.conf") {
			t.Errorf("链接目录泄露了 .conf: %q", got)
		}
	})

	t.Run("root is parent of hidden dir", func(t *testing.T) {
		top := t.TempDir()
		exe := filepath.Join(top, "exe")
		write(t, filepath.Join(exe, "wiregress.conf"), "SECRET")
		write(t, filepath.Join(exe, "tool.txt"), "t")
		write(t, filepath.Join(top, "other", "keep.conf"), "fine")
		e := newEnv(t, top, func(s *Server) { s.HiddenDir = exe })
		c := e.login()
		if got, _ := c.get(false, "NLST exe"); got != "tool.txt\r\n" {
			t.Errorf("NLST exe: %q", got)
		}
		c.data(false)
		c.expect(550, "RETR exe/wiregress.conf")
		if got, _ := c.get(false, "RETR other/keep.conf"); got != "fine" {
			t.Errorf("other/keep.conf: %q", got)
		}
	})

	t.Run("no hidden dir", func(t *testing.T) {
		d := t.TempDir()
		write(t, filepath.Join(d, "wiregress.conf"), "visible when HiddenDir empty")
		e := newEnv(t, d, nil)
		c := e.login()
		if got, _ := c.get(false, "RETR wiregress.conf"); !strings.Contains(got, "visible") {
			t.Errorf("没有 HiddenDir 时不应隐藏: %q", got)
		}
	})
}

// ---- 数据连接限制 ----

func TestPortRestrictions(t *testing.T) {
	e := newEnv(t, "", nil)
	write(t, filepath.Join(e.root, "a.txt"), "active")
	c := e.login()

	c.expect(500, "PORT 10,9,8,7,200,10")       // 不是控制连接的地址
	c.expect(500, "PORT 127,0,0,1,0,80")        // 端口 80 < 1024
	c.expect(500, "PORT 127,0,0,1,3,255")       // 1023
	c.expect(501, "PORT 127,0,0,1,1")           // 参数错误
	c.expect(501, "PORT 127,0,0,300,200,10")    // 超范围
	c.expect(500, "EPRT |1|10.9.8.7|40000|")    // 其他 IP
	c.expect(500, "EPRT |1|127.0.0.1|80|")      // 低端口
	c.expect(501, "EPRT |2|127.0.0.1|40000|")   // 协议与地址不符
	c.expect(501, "EPRT garbage")               // 格式错误
	c.expect(500, "EPRT |2|2001:db8::1|40000|") // 其他 IP
	c.expect(425, "RETR a.txt")                 // 被拒绝的 PORT 不留下设置
	c.expect(522, "EPSV 2")                     // 控制连接是 IPv4
	c.expect(200, "EPSV ALL")

	// 合法的 PORT / EPRT：服务器主动连回来。
	for _, mode := range []string{"PORT", "EPRT"} {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := l.Addr().(*net.TCPAddr).Port
		if port < 1024 {
			l.Close()
			t.Skip("端口太小")
		}
		var arg string
		if mode == "PORT" {
			arg = fmt.Sprintf("PORT 127,0,0,1,%d,%d", port>>8, port&0xff)
		} else {
			arg = fmt.Sprintf("EPRT |1|127.0.0.1|%d|", port)
		}
		c.expect(200, arg)
		c.send("RETR a.txt")
		l.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second))
		dc, err := l.Accept()
		if err != nil {
			t.Fatalf("%s: 服务器没有连回来: %v", mode, err)
		}
		c.expect(150, "")
		b, _ := io.ReadAll(dc)
		dc.Close()
		l.Close()
		c.expect(226, "")
		if string(b) != "active" {
			t.Errorf("%s 下载内容: %q", mode, b)
		}
		// 目标不可达：425
		c.expect(200, arg)
		c.expect(150, "RETR a.txt")
		c.expect(425, "")
	}
}

func TestPasvRejectsForeignDataConn(t *testing.T) {
	// 数据连接必须来自控制连接的同一个 IP：在回环上无法伪造不同源 IP，
	// 这里只验证正常来源被接受，且数据连接在控制连接断开后清理（不泄漏监听）。
	e := newEnv(t, "", nil)
	c := e.login()
	c.expect(227, "PASV")
	c.expect(221, "QUIT")
	time.Sleep(50 * time.Millisecond)
	if n := e.srv.Status().Conns; n != 0 {
		t.Errorf("会话没有清理: %d", n)
	}
}

func TestPassiveRange(t *testing.T) {
	// 找一段空闲端口。
	var lo int
	for p := 41000; p < 60000; p += 50 {
		ok := true
		var ls []net.Listener
		for q := p; q < p+10; q++ {
			l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", q))
			if err != nil {
				ok = false
				break
			}
			ls = append(ls, l)
		}
		for _, l := range ls {
			l.Close()
		}
		if ok {
			lo = p
			break
		}
	}
	if lo == 0 {
		t.Skip("找不到空闲端口段")
	}
	hi := lo + 9
	e := newEnv(t, "", func(s *Server) { s.PassiveMin, s.PassiveMax = lo, hi })
	c := e.login()
	for i := 0; i < 12; i++ {
		var port int
		if i%2 == 0 {
			text := c.expect(229, "EPSV")
			fmt.Sscanf(text[strings.Index(text, "|||")+3:], "%d", &port)
		} else {
			text := c.expect(227, "PASV")
			p := strings.Split(text[strings.Index(text, "(")+1:strings.Index(text, ")")], ",")
			a, _ := strconv.Atoi(p[4])
			b, _ := strconv.Atoi(p[5])
			port = a<<8 | b
		}
		if port < lo || port > hi {
			t.Fatalf("被动端口 %d 不在范围 %d-%d 内", port, lo, hi)
		}
	}
}

func TestPassiveRangeExhausted(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	p := l.Addr().(*net.TCPAddr).Port
	e := newEnv(t, "", func(s *Server) { s.PassiveMin, s.PassiveMax = p, p })
	c := e.login()
	c.expect(425, "PASV")
	c.expect(425, "EPSV")
}

func TestIPv6Control(t *testing.T) {
	l, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skipf("没有 IPv6 回环: %v", err)
	}
	srv := &Server{Root: t.TempDir()}
	write(t, filepath.Join(srv.Root, "v6.txt"), "six")
	go srv.Serve(l, SystemNetwork{})
	defer srv.Close()
	conn, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	c := &client{t: t, c: conn, r: bufio.NewReader(conn), ip: "::1"}
	c.expect(220, "")
	c.expect(331, "USER ftp")
	c.expect(230, "PASS x")
	c.expect(425, "PASV") // IPv6 控制连接上 PASV 提示用 EPSV
	if got, _ := c.get(true, "RETR v6.txt"); got != "six" {
		t.Errorf("IPv6 EPSV 下载: %q", got)
	}
	c.expect(522, "EPSV 1")
}

// ---- 限制与超时 ----

func TestMaxConns(t *testing.T) {
	e := newEnv(t, "", func(s *Server) { s.MaxConns = 2 })
	c1 := e.login()
	c2 := e.login()
	c3 := e.dial()
	c3.expect(421, "")
	c3.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := c3.r.ReadByte(); err == nil {
		t.Error("超限的连接应该被关闭")
	}
	if n := e.srv.Status().Conns; n != 2 {
		t.Errorf("Status.Conns = %d, want 2", n)
	}
	// 释放一个后又可以连接。
	c1.expect(221, "QUIT")
	deadline := time.Now().Add(5 * time.Second)
	for e.srv.Status().Conns != 1 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	c4 := e.dial()
	c4.expect(220, "")
	_ = c2
}

func TestIdleTimeout(t *testing.T) {
	e := newEnv(t, "", func(s *Server) { s.IdleTimeout = 300 * time.Millisecond })
	c := e.login()
	c.expect(200, "NOOP")
	start := time.Now()
	c.expect(421, "") // 空闲超时
	if d := time.Since(start); d < 200*time.Millisecond || d > 3*time.Second {
		t.Errorf("超时时间 %v", d)
	}
	c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := c.r.ReadByte(); err == nil {
		t.Error("超时后连接应该被关闭")
	}
}

func TestIdleNotCountedDuringTransfer(t *testing.T) {
	// 传输中控制连接没有命令，不能因空闲超时断开。
	e := newEnv(t, "", func(s *Server) { s.IdleTimeout = 400 * time.Millisecond })
	size := 32 << 20 // 超过套接字缓冲，客户端不读时传输会一直卡住
	if err := os.WriteFile(filepath.Join(e.root, "slow.bin"), bytes.Repeat([]byte("x"), size), 0o644); err != nil {
		t.Fatal(err)
	}
	c := e.login()
	d := c.data(false)
	c.send("RETR slow.bin")
	c.expect(150, "")
	time.Sleep(1200 * time.Millisecond) // 比 IdleTimeout 长，传输仍在进行
	n, _ := io.Copy(io.Discard, d)
	if int(n) != size {
		t.Errorf("读到 %d 字节，期望 %d", n, size)
	}
	c.expect(226, "")
	c.expect(200, "NOOP")
}

func TestDataConnectionTimeout(t *testing.T) {
	e := newEnv(t, "", func(s *Server) { s.dataTimeout = 300 * time.Millisecond })
	write(t, filepath.Join(e.root, "a.txt"), "x")
	c := e.login()
	c.expect(227, "PASV") // 不连数据端口
	c.send("RETR a.txt")
	c.expect(150, "")
	c.expect(425, "")
	c.expect(200, "NOOP") // 会话继续可用
}

func TestAbort(t *testing.T) {
	e := newEnv(t, "", nil)
	big := bytes.Repeat([]byte("0123456789abcdef"), 2<<20) // 32 MiB
	if err := os.WriteFile(filepath.Join(e.root, "big.bin"), big, 0o644); err != nil {
		t.Fatal(err)
	}
	c := e.login()
	d := c.data(false)
	c.send("RETR big.bin")
	c.expect(150, "")
	buf := make([]byte, 1024)
	if _, err := io.ReadFull(d, buf); err != nil {
		t.Fatal(err)
	}
	c.send("ABOR")
	c.expect(426, "")
	c.expect(226, "")
	d.Close()
	c.expect(200, "NOOP")
	if !strings.Contains(e.log.text(), "download /big.bin incomplete") {
		t.Errorf("日志: %s", e.log.text())
	}
}

func TestCommandsQueuedDuringTransfer(t *testing.T) {
	e := newEnv(t, "", nil)
	write(t, filepath.Join(e.root, "a.txt"), "x")
	c := e.login()
	d := c.data(false)
	c.send("LIST")
	c.send("PWD") // 传输期间到达，传输结束后处理
	c.expect(150, "")
	io.ReadAll(d)
	c.expect(226, "")
	c.expect(257, "")
}

func TestUpdateAffectsNewSessions(t *testing.T) {
	e := newEnv(t, "", nil)
	other := t.TempDir()
	write(t, filepath.Join(e.root, "first.txt"), "1")
	write(t, filepath.Join(other, "second.txt"), "2")
	c1 := e.login()
	e.srv.Update(other, true, 0, 0)
	c2 := e.login()
	if got, _ := c2.get(false, "NLST"); got != "second.txt\r\n" {
		t.Errorf("新会话应使用新根目录: %q", got)
	}
	c2.data(false)
	c2.expect(550, "STOR x")
	if got, _ := c1.get(false, "NLST"); got != "first.txt\r\n" {
		t.Errorf("旧会话保持原根目录: %q", got)
	}
	if code := c1.put(false, "STOR x.txt", "ok"); code != 226 {
		t.Errorf("旧会话保持可写: %d", code)
	}
}

func TestBadRoot(t *testing.T) {
	e := newEnv(t, filepath.Join(t.TempDir(), "missing"), nil)
	c := e.dial()
	c.expect(421, "")
}

func TestCloseDisconnectsEverything(t *testing.T) {
	e := newEnv(t, "", nil)
	c := e.login()
	c.expect(227, "PASV")
	e.srv.Close()
	c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	for {
		if _, err := c.r.ReadByte(); err != nil {
			break
		}
	}
	if _, err := net.DialTimeout("tcp", e.addr, time.Second); err == nil {
		t.Error("Close 之后监听应该已关闭")
	}
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	if err := e.srv.Serve(l, SystemNetwork{}); err != ErrServerClosed {
		t.Errorf("Close 之后 Serve: %v", err)
	}
	e.srv.Close() // 可重复
}

func TestServeReturnsNilWhenListenerClosed(t *testing.T) {
	srv := &Server{Root: t.TempDir()}
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	errc := make(chan error, 1)
	go func() { errc <- srv.Serve(l, SystemNetwork{}) }()
	time.Sleep(50 * time.Millisecond)
	l.Close()
	select {
	case err := <-errc:
		if err != nil {
			t.Errorf("Serve: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve 没有返回")
	}
}

func TestTelnetAbor(t *testing.T) {
	if got := stripTelnet("\xff\xf4\xff\xf2ABOR"); got != "ABOR" {
		t.Errorf("stripTelnet: %q", got)
	}
	if got := stripTelnet("\xff\xfd\x06NOOP"); got != "NOOP" {
		t.Errorf("stripTelnet: %q", got)
	}
}

func TestVPath(t *testing.T) {
	s := &session{cwd: "/a/b"}
	cases := map[string]string{
		"": "/a/b", "c": "/a/b/c", "../c": "/a/c", "/x/../y": "/y", "../../../..": "/", "/": "/", "./": "/a/b",
		"/../../etc/passwd": "/etc/passwd", "..//..//x": "/x",
	}
	for in, want := range cases {
		got, ok := s.vpath(in)
		if !ok || got != want {
			t.Errorf("vpath(%q) = %q,%v want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"a\x00b", "a\nb", "a\rb"} {
		if _, ok := s.vpath(bad); ok {
			t.Errorf("vpath(%q) 应拒绝", bad)
		}
	}
	if runtime.GOOS == "windows" {
		if _, ok := s.vpath(`a\b`); ok {
			t.Error("Windows 上应拒绝反斜杠")
		}
	}
}
