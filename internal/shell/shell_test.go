package shell

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"wiregress/internal/auth"
)

// 测试里的网络只监听 127.0.0.1；shell 进程用管道模拟（echo）。

var (
	testPSK  = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	otherPSK = base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))
)

func pskSet() [][]byte { return [][]byte{bytes.Repeat([]byte{7}, 32)} }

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

// ---- 假进程 ----

type fakeProc struct {
	mu      sync.Mutex
	in      bytes.Buffer // 写进“终端”的内容
	resizes [][2]int
	echo    bool

	outR *io.PipeReader
	outW *io.PipeWriter

	killed    chan struct{}
	killOnce  sync.Once
	exited    chan struct{}
	exitOnce  sync.Once
	closeOnce sync.Once
}

func newFakeProc(echo bool) *fakeProc {
	r, w := io.Pipe()
	return &fakeProc{echo: echo, outR: r, outW: w, killed: make(chan struct{}), exited: make(chan struct{})}
}

func (p *fakeProc) Read(b []byte) (int, error) { return p.outR.Read(b) }

func (p *fakeProc) Write(b []byte) (int, error) {
	p.mu.Lock()
	p.in.Write(b)
	p.mu.Unlock()
	if p.echo {
		return p.outW.Write(b)
	}
	return len(b), nil
}

func (p *fakeProc) Close() error {
	p.closeOnce.Do(func() { p.outW.Close(); p.outR.Close() })
	return nil
}

func (p *fakeProc) Resize(cols, rows int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.resizes = append(p.resizes, [2]int{cols, rows})
	return nil
}

func (p *fakeProc) Wait() error { <-p.exited; return nil }

func (p *fakeProc) Kill() error {
	p.killOnce.Do(func() { close(p.killed) })
	p.exit()
	return nil
}

// exit 模拟进程自己退出：输出结束，Wait 返回。
func (p *fakeProc) exit() {
	p.exitOnce.Do(func() { close(p.exited); p.outW.Close() })
}

func (p *fakeProc) emit(b []byte) { p.outW.Write(b) }

func (p *fakeProc) input() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.in.String()
}

func (p *fakeProc) sizes() [][2]int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([][2]int(nil), p.resizes...)
}

func (p *fakeProc) waitInput(t *testing.T, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if p.input() == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("shell 收到的输入 %q，期望 %q", p.input(), want)
}

func (p *fakeProc) waitKilled(t *testing.T) {
	t.Helper()
	select {
	case <-p.killed:
	case <-time.After(5 * time.Second):
		t.Fatal("进程没有被 Kill")
	}
}

type spawnCall struct {
	program, dir string
	cols, rows   int
}

type fakeSpawner struct {
	mu    sync.Mutex
	calls []spawnCall
	procs []*fakeProc
	err   error
	echo  bool
}

func (s *fakeSpawner) Spawn(program, dir string, cols, rows int) (Process, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	p := newFakeProc(s.echo)
	s.calls = append(s.calls, spawnCall{program, dir, cols, rows})
	s.procs = append(s.procs, p)
	return p, nil
}

func (s *fakeSpawner) proc(t *testing.T, i int) *fakeProc {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		if len(s.procs) > i {
			p := s.procs[i]
			s.mu.Unlock()
			return p
		}
		s.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("第 %d 个进程没有被创建", i)
	return nil
}

func (s *fakeSpawner) spawnCalls() []spawnCall {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]spawnCall(nil), s.calls...)
}

// ---- 环境 ----

type env struct {
	t       *testing.T
	srv     *Server
	sp      *fakeSpawner
	addr    string
	log     *logBuf
	limiter *auth.Limiter
	clock   *clock
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newEnv(t *testing.T, mod func(*Server)) *env {
	t.Helper()
	lg := &logBuf{}
	sp := &fakeSpawner{echo: true}
	clk := &clock{t: time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)}
	lim := auth.NewLimiter()
	srv := &Server{
		Spawner: sp, Program: "powershell", Dir: "/exe", MaxSessions: 5,
		PSKs: pskSet, Limiter: lim, Now: clk.Now, Log: lg,
	}
	if mod != nil {
		mod(srv)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go srv.Serve(l)
	t.Cleanup(func() { l.Close(); srv.Close("") })
	return &env{t: t, srv: srv, sp: sp, addr: l.Addr().String(), log: lg, limiter: lim, clock: clk}
}

type client struct {
	t   *testing.T
	c   net.Conn
	buf []byte
	pos int
}

func (e *env) dial() *client {
	e.t.Helper()
	c, err := net.DialTimeout("tcp", e.addr, 5*time.Second)
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { c.Close() })
	return &client{t: e.t, c: c}
}

func (c *client) send(s string) {
	c.t.Helper()
	if _, err := io.WriteString(c.c, s); err != nil {
		c.t.Fatalf("发送失败: %v", err)
	}
}

func (c *client) sendBytes(b ...byte) {
	c.t.Helper()
	if _, err := c.c.Write(b); err != nil {
		c.t.Fatalf("发送失败: %v", err)
	}
}

// readUntil 读到出现 sub（从上次读取的位置之后找）为止，返回之前新读到的所有内容。
func (c *client) readUntil(sub string) string {
	c.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	tmp := make([]byte, 4096)
	for {
		if i := bytes.Index(c.buf[c.pos:], []byte(sub)); i >= 0 {
			out := string(c.buf[c.pos : c.pos+i+len(sub)])
			c.pos += i + len(sub)
			return out
		}
		c.c.SetReadDeadline(deadline)
		n, err := c.c.Read(tmp)
		c.buf = append(c.buf, tmp[:n]...)
		if err != nil {
			if bytes.Contains(c.buf[c.pos:], []byte(sub)) {
				continue
			}
			c.t.Fatalf("等待 %q 失败: %v，已读到 %q", sub, err, c.buf[c.pos:])
		}
	}
}

// readAll 读到连接关闭，返回之后所有内容；超时则失败。
func (c *client) readAll() string {
	c.t.Helper()
	c.c.SetReadDeadline(time.Now().Add(5 * time.Second))
	b, err := io.ReadAll(c.c)
	if err != nil {
		c.t.Fatalf("等待连接关闭失败: %v，已读到 %q", err, b)
	}
	c.buf = append(c.buf, b...)
	out := string(c.buf[c.pos:])
	c.pos = len(c.buf)
	return out
}

func (c *client) expectClosed() { c.t.Helper(); c.readAll() }

// login 完成登录：等提示，发送 PSK。返回后 shell 进程已创建。
func (c *client) login(psk string) {
	c.t.Helper()
	c.readUntil("PresharedKey: ")
	c.send(psk + "\r\n")
}

// ---- 测试 ----

func TestNegotiationBytes(t *testing.T) {
	e := newEnv(t, nil)
	c := e.dial()
	c.readUntil("PresharedKey: ")
	want := []byte{
		255, 251, 1, // WILL ECHO
		255, 251, 3, // WILL SGA
		255, 253, 3, // DO SGA
		255, 251, 0, // WILL BINARY
		255, 253, 0, // DO BINARY
		255, 253, 31, // DO NAWS
	}
	if !bytes.HasPrefix(c.buf, want) {
		t.Fatalf("协商字节 % x，期望以 % x 开头", c.buf, want)
	}
}

func TestLoginSuccessAndEcho(t *testing.T) {
	e := newEnv(t, nil)
	c := e.dial()
	c.login(testPSK)
	p := e.sp.proc(t, 0)

	calls := e.sp.spawnCalls()
	if len(calls) != 1 || calls[0].program != "powershell" || calls[0].dir != "/exe" || calls[0].cols != 120 || calls[0].rows != 30 {
		t.Fatalf("Spawn 参数: %+v", calls)
	}
	c.send("dir\r\n")
	c.readUntil("dir\r")
	p.waitInput(t, "dir\r") // CR LF -> CR
	c.send("ls\r\x00")      // CR NUL -> CR
	c.readUntil("ls\r")
	p.waitInput(t, "dir\rls\r")

	if !strings.Contains(e.log.String(), "login succeeded") {
		t.Fatalf("日志里没有登录成功:\n%s", e.log.String())
	}
}

func TestPasswordNotEchoed(t *testing.T) {
	e := newEnv(t, nil)
	c := e.dial()
	c.login(testPSK)
	e.sp.proc(t, 0)
	c.send("x\r")
	c.readUntil("x\r")
	if bytes.Contains(c.buf, []byte(testPSK)) || bytes.Contains(c.buf, []byte(testPSK[:10])) {
		t.Fatalf("PSK 被回显: %q", c.buf)
	}
}

func TestLeftoverAfterLoginGoesToShell(t *testing.T) {
	e := newEnv(t, nil)
	c := e.dial()
	c.readUntil("PresharedKey: ")
	c.send(testPSK + "\r\nwhoami\r")
	p := e.sp.proc(t, 0)
	p.waitInput(t, "whoami\r")
}

func TestBackspaceInPassword(t *testing.T) {
	e := newEnv(t, nil)
	c := e.dial()
	c.readUntil("PresharedKey: ")
	c.send("garbage" + strings.Repeat("\x08", 7) + testPSK + "Z\x7f\r\n")
	e.sp.proc(t, 0)
}

func TestWrongPSKRetriesThenDisconnect(t *testing.T) {
	e := newEnv(t, nil)
	c := e.dial()
	for i := 0; i < 2; i++ {
		c.login(otherPSK)
		c.readUntil("PresharedKey 不正确")
	}
	// 第三次错误后断开
	c.login("not even base64")
	rest := c.readAll()
	if !strings.Contains(rest, "最大重试次数") {
		t.Fatalf("第三次失败后的提示: %q", rest)
	}
	if n := len(e.sp.spawnCalls()); n != 0 {
		t.Fatalf("认证失败不应创建进程: %d", n)
	}
	log := e.log.String()
	if strings.Count(log, "login failed") != 3 {
		t.Fatalf("应记 3 次登录失败:\n%s", log)
	}
	if strings.Contains(log, otherPSK) || strings.Contains(log, "not even base64") {
		t.Fatalf("日志里不应有输入内容:\n%s", log)
	}

	// 第二次连接：第 2 次尝试成功（失败后仍可重试）
	c2 := e.dial()
	c2.login(otherPSK)
	c2.readUntil("PresharedKey 不正确")
	c2.login(testPSK)
	e.sp.proc(t, 0)
}

func TestSharedLimiterLocksShell(t *testing.T) {
	e := newEnv(t, nil)
	// 远程管理那一侧累计失败 5 次（同一个 IP）。
	for i := 0; i < auth.MaxFails; i++ {
		e.limiter.Fail("127.0.0.1", e.clock.Now())
	}
	c := e.dial()
	got := c.readAll()
	if !strings.Contains(got, "已锁定") || strings.Contains(got, "PresharedKey: ") {
		t.Fatalf("锁定后应直接提示并断开: %q", got)
	}
	if !strings.Contains(e.log.String(), "locked out") {
		t.Fatalf("日志应记录锁定:\n%s", e.log.String())
	}
	// 锁定期过后恢复
	e.clock.Advance(auth.Lockout + time.Second)
	c = e.dial()
	c.login(testPSK)
	e.sp.proc(t, 0)
}

func TestShellFailuresLockRemoteAdmin(t *testing.T) {
	e := newEnv(t, nil)
	if e.limiter.Locked("127.0.0.1", e.clock.Now()) {
		t.Fatal("初始不应锁定")
	}
	// 两个连接，共 5 次错误：第 5 次触发锁定并断开。
	c := e.dial()
	for i := 0; i < 3; i++ {
		c.login(otherPSK)
		if i < 2 {
			c.readUntil("不正确")
		}
	}
	c.readAll()
	c = e.dial()
	c.login(otherPSK)
	c.readUntil("不正确")
	c.login(otherPSK)
	rest := c.readAll()
	if !strings.Contains(rest, "已锁定") {
		t.Fatalf("第 5 次失败应提示锁定: %q", rest)
	}
	if !e.limiter.Locked("127.0.0.1", e.clock.Now()) {
		t.Fatal("共享的 Limiter 应处于锁定状态（远程管理登录也会被拒绝）")
	}
	// 登录成功会清除失败记录
	e.clock.Advance(auth.Lockout + time.Second)
	e.limiter.Fail("127.0.0.1", e.clock.Now())
	c = e.dial()
	c.login(testPSK)
	e.sp.proc(t, 0)
	for i := 0; i < auth.MaxFails-1; i++ {
		if e.limiter.Fail("127.0.0.1", e.clock.Now()) {
			t.Fatal("登录成功后失败计数应清零")
		}
	}
}

func TestNoPSKConfigured(t *testing.T) {
	e := newEnv(t, func(s *Server) { s.PSKs = func() [][]byte { return nil } })
	c := e.dial()
	got := c.readAll()
	if !strings.Contains(got, "当前配置没有 PresharedKey，无法登录") || strings.Contains(got, "PresharedKey: ") {
		t.Fatalf("没有 PSK 时的提示: %q", got)
	}
}

func TestPSKSourceIsReadPerAttempt(t *testing.T) {
	var mu sync.Mutex
	psks := [][]byte{bytes.Repeat([]byte{9}, 32)}
	e := newEnv(t, func(s *Server) {
		s.PSKs = func() [][]byte { mu.Lock(); defer mu.Unlock(); return psks }
	})
	c := e.dial()
	c.readUntil("PresharedKey: ")
	mu.Lock()
	psks = pskSet() // 配置里的 PSK 在提示之后换了
	mu.Unlock()
	c.send(testPSK + "\r\n")
	c.readUntil("不正确") // 本次连接开始时取到的是旧集合
	_ = c
	c2 := e.dial()
	c2.login(testPSK)
	e.sp.proc(t, 0)
}

func TestAuthTimeout(t *testing.T) {
	e := newEnv(t, func(s *Server) { s.AuthTimeout = 150 * time.Millisecond })
	c := e.dial()
	c.readUntil("PresharedKey: ")
	rest := c.readAll()
	if !strings.Contains(rest, "登录超时") {
		t.Fatalf("超时提示: %q", rest)
	}
	if n := len(e.sp.spawnCalls()); n != 0 {
		t.Fatal("超时不应创建进程")
	}
}

func TestNAWS(t *testing.T) {
	e := newEnv(t, nil)
	c := e.dial()
	c.readUntil("PresharedKey: ")
	// 认证前收到的 NAWS（100x40）用于 Spawn 的尺寸。
	c.sendBytes(255, 250, 31, 0, 100, 0, 40, 255, 240)
	c.send(testPSK + "\r\n")
	p := e.sp.proc(t, 0)
	if calls := e.sp.spawnCalls(); calls[0].cols != 100 || calls[0].rows != 40 {
		t.Fatalf("Spawn 应使用认证前的 NAWS: %+v", calls[0])
	}
	if len(p.sizes()) != 0 {
		t.Fatalf("不应有多余的 Resize: %v", p.sizes())
	}

	// 登录后的 NAWS 触发 Resize；宽度里的 0xFF 以 IAC IAC 转义；被读取边界切开也能处理。
	c.sendBytes(255, 250, 31, 0, 255, 255)
	time.Sleep(20 * time.Millisecond)
	c.sendBytes(0, 24, 255, 240)
	deadline := time.Now().Add(5 * time.Second)
	for len(p.sizes()) < 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if s := p.sizes(); len(s) != 1 || s[0] != [2]int{255, 24} {
		t.Fatalf("Resize 记录: %v", s)
	}
	c.sendBytes(255, 250, 31, 0, 80, 0, 25, 255, 240)
	for len(p.sizes()) < 2 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if s := p.sizes(); len(s) != 2 || s[1] != [2]int{80, 25} {
		t.Fatalf("Resize 记录: %v", s)
	}
	// NAWS 不会进入 shell 的输入
	if got := p.input(); got != "" {
		t.Fatalf("NAWS 泄漏到 shell: %q", got)
	}
	// 0x0 的窗口被忽略
	c.sendBytes(255, 250, 31, 0, 0, 0, 0, 255, 240)
	c.send("z\r")
	p.waitInput(t, "z\r")
	if len(p.sizes()) != 2 {
		t.Fatalf("0x0 不应触发 Resize: %v", p.sizes())
	}
}

func TestIACFilteredFromInput(t *testing.T) {
	e := newEnv(t, nil)
	c := e.dial()
	c.login(testPSK)
	p := e.sp.proc(t, 0)
	c.sendBytes('a', 255, 251, 1, 'b', 255, 253, 3, 'c', 255, 255, 'd', 255, 250, 24, 0, 'x', 't', 255, 240, 'e')
	p.waitInput(t, "abc\xffde")
}

func TestOutputIACEscaped(t *testing.T) {
	e := newEnv(t, func(s *Server) {})
	e.sp.echo = false
	c := e.dial()
	c.login(testPSK)
	p := e.sp.proc(t, 0)
	p.emit([]byte{'x', 0xFF, 'y'})
	c.readUntil("x\xff\xffy")
	p.emit([]byte{0xFF, 0xFF})
	c.readUntil("\xff\xff\xff\xff")
}

func TestMaxSessions(t *testing.T) {
	e := newEnv(t, func(s *Server) { s.MaxSessions = 2 })
	c1 := e.dial()
	c1.login(testPSK)
	e.sp.proc(t, 0)
	c2 := e.dial()
	c2.readUntil("PresharedKey: ") // 还没登录也占一个名额
	c3 := e.dial()
	got := c3.readAll()
	if !strings.Contains(got, "会话数已达上限") {
		t.Fatalf("超限提示: %q", got)
	}
	if e.srv.Status().Sessions != 2 {
		t.Fatalf("Status.Sessions=%d", e.srv.Status().Sessions)
	}
	// 释放一个名额后可以再连
	c2.c.Close()
	deadline := time.Now().Add(5 * time.Second)
	for e.srv.Status().Sessions != 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	c4 := e.dial()
	c4.login(testPSK)
	e.sp.proc(t, 1)
}

func TestIdleTimeoutIgnoresShellOutput(t *testing.T) {
	e := newEnv(t, func(s *Server) { s.IdleTimeout = 300 * time.Millisecond })
	e.sp.echo = false
	c := e.dial()
	c.login(testPSK)
	p := e.sp.proc(t, 0)
	stop := make(chan struct{})
	defer close(stop)
	go func() { // shell 持续输出不应重置空闲计时
		for {
			select {
			case <-stop:
				return
			case <-time.After(30 * time.Millisecond):
				p.emit([]byte("."))
			}
		}
	}()
	start := time.Now()
	rest := c.readAll()
	if !strings.Contains(rest, "空闲") {
		t.Fatalf("空闲提示: %q", rest)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("空闲断开太慢: %v", d)
	}
	p.waitKilled(t)
}

func TestIdleTimeoutResetByInput(t *testing.T) {
	e := newEnv(t, func(s *Server) { s.IdleTimeout = 400 * time.Millisecond })
	c := e.dial()
	c.login(testPSK)
	p := e.sp.proc(t, 0)
	for i := 0; i < 5; i++ { // 总时长超过 IdleTimeout，但一直有输入
		time.Sleep(150 * time.Millisecond)
		c.send("k")
		c.readUntil("k")
	}
	select {
	case <-p.killed:
		t.Fatal("有输入时不应空闲断开")
	default:
	}
}

func TestProcessExitDisconnects(t *testing.T) {
	e := newEnv(t, nil)
	e.sp.echo = false
	c := e.dial()
	c.login(testPSK)
	p := e.sp.proc(t, 0)
	p.emit([]byte("bye\r\n"))
	p.exit()
	rest := c.readAll()
	if !strings.Contains(rest, "bye") {
		t.Fatalf("进程退出前的输出应送达: %q", rest)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(e.log.String(), "session ended") && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !strings.Contains(e.log.String(), "session ended") {
		t.Fatalf("日志应记录会话结束:\n%s", e.log.String())
	}
}

func TestClientDisconnectKillsProcess(t *testing.T) {
	e := newEnv(t, nil)
	c := e.dial()
	c.login(testPSK)
	p := e.sp.proc(t, 0)
	c.c.Close()
	p.waitKilled(t)
	deadline := time.Now().Add(5 * time.Second)
	for e.srv.Status().Sessions != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if e.srv.Status().Sessions != 0 {
		t.Fatal("会话没有清理")
	}
}

func TestServerCloseNotifiesSessions(t *testing.T) {
	e := newEnv(t, nil)
	c := e.dial()
	c.login(testPSK)
	p := e.sp.proc(t, 0)
	pending := e.dial() // 还没登录的连接也会被断开
	pending.readUntil("PresharedKey: ")

	e.srv.Close("\r\nWiregress: Shell 配置已修改，连接已断开\r\n")
	if rest := c.readAll(); !strings.Contains(rest, "Shell 配置已修改，连接已断开") {
		t.Fatalf("会话应收到提示: %q", rest)
	}
	if rest := pending.readAll(); !strings.Contains(rest, "Shell 配置已修改，连接已断开") {
		t.Fatalf("未登录的连接应收到提示: %q", rest)
	}
	p.waitKilled(t)

	// Close 之后新连接直接被关闭
	c2 := e.dial()
	if got := c2.readAll(); strings.Contains(got, "PresharedKey: ") {
		t.Fatalf("Close 之后不应再提示登录: %q", got)
	}
}

func TestSpawnFailure(t *testing.T) {
	e := newEnv(t, nil)
	e.sp.err = errors.New("仅支持 Windows")
	c := e.dial()
	c.login(testPSK)
	rest := c.readAll()
	if !strings.Contains(rest, "启动 shell 失败") || !strings.Contains(rest, "仅支持 Windows") {
		t.Fatalf("启动失败的提示: %q", rest)
	}
	if !strings.Contains(e.log.String(), "failed to start powershell") {
		t.Fatalf("日志:\n%s", e.log.String())
	}
}

func TestRealSpawnerNonWindows(t *testing.T) {
	_, err := NewSpawner().Spawn("cmd", "", 80, 24)
	if err == nil {
		t.Skip("当前系统支持 ConPTY")
	}
	if !strings.Contains(err.Error(), "仅支持 Windows") {
		t.Fatalf("错误信息: %v", err)
	}
}

func TestLogsDoNotContainInputOrOutput(t *testing.T) {
	e := newEnv(t, nil)
	c := e.dial()
	c.login(testPSK)
	p := e.sp.proc(t, 0)
	c.send("net user SECRETCOMMAND\r")
	c.readUntil("SECRETCOMMAND\r")
	p.emit([]byte("SECRETOUTPUT"))
	c.readUntil("SECRETOUTPUT")
	c.c.Close()
	p.waitKilled(t)
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(e.log.String(), "session ended") && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	log := e.log.String()
	for _, bad := range []string{"SECRETCOMMAND", "SECRETOUTPUT", testPSK} {
		if strings.Contains(log, bad) {
			t.Fatalf("日志不应包含 %q:\n%s", bad, log)
		}
	}
	if !strings.Contains(log, "127.0.0.1") {
		t.Fatalf("日志应有远端地址:\n%s", log)
	}
}

func TestConcurrentSessionsIndependent(t *testing.T) {
	e := newEnv(t, func(s *Server) { s.MaxSessions = 10 })
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c := e.dial()
			c.login(testPSK)
			msg := fmt.Sprintf("hello-%d\r", i)
			c.send(msg)
			c.readUntil(msg)
		}(i)
	}
	wg.Wait()
	if len(e.sp.spawnCalls()) != 5 {
		t.Fatalf("应创建 5 个进程: %d", len(e.sp.spawnCalls()))
	}
}
