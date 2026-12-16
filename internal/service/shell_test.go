package service

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"wiregress/internal/auth"
	"wiregress/internal/config"
	"wiregress/internal/shell"
)

const shellTestPort = 2323

func tunnelShellAddr(port int) string { return fmt.Sprintf("%s:%d", proxyIP, port) }

// svcFakeShell 是假的 shell 启动器：进程把收到的内容原样回显，并记录启动参数。
type svcFakeShell struct {
	mu       sync.Mutex
	programs []string
	procs    []*svcFakeProc
}

type svcFakeProc struct {
	r        *io.PipeReader
	w        *io.PipeWriter
	killed   chan struct{}
	once     sync.Once
	exitOnce sync.Once
	exited   chan struct{}
}

func (p *svcFakeProc) Read(b []byte) (int, error)  { return p.r.Read(b) }
func (p *svcFakeProc) Write(b []byte) (int, error) { return p.w.Write(b) } // 回显
func (p *svcFakeProc) Close() error                { p.w.Close(); p.r.Close(); return nil }
func (p *svcFakeProc) Resize(cols, rows int) error { return nil }
func (p *svcFakeProc) Wait() error                 { <-p.exited; return nil }
func (p *svcFakeProc) Kill() error {
	p.once.Do(func() { close(p.killed) })
	p.exitOnce.Do(func() { close(p.exited); p.w.Close() })
	return nil
}

func (s *svcFakeShell) Spawn(program, dir string, cols, rows int) (shell.Process, error) {
	r, w := io.Pipe()
	p := &svcFakeProc{r: r, w: w, killed: make(chan struct{}), exited: make(chan struct{})}
	s.mu.Lock()
	s.programs = append(s.programs, program+"@"+dir)
	s.procs = append(s.procs, p)
	s.mu.Unlock()
	return p, nil
}

func (s *svcFakeShell) spawned() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.programs...)
}

func (s *svcFakeShell) proc(i int) *svcFakeProc {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i < len(s.procs) {
		return s.procs[i]
	}
	return nil
}

func shellEnv(t *testing.T, mod func(*config.Settings)) (*applyEnv, *svcFakeShell, string) {
	t.Helper()
	exe := t.TempDir()
	sp := &svcFakeShell{}
	e := newApplyEnvWith(t, func(set *config.Settings, svc *Service) {
		svc.ExeDir = exe
		svc.Spawner = sp
		svc.Limiter = auth.NewLimiter()
		set.Shell = config.ShellSettings{Enabled: true, Port: shellTestPort, Program: "powershell", MaxSessions: 5, IdleTimeoutMin: 30}
		if mod != nil {
			mod(set)
		}
	})
	return e, sp, exe
}

// shellLogin 经隧道连接 Shell 并用 psk 登录，返回已通过认证的连接。
func (e *applyEnv) shellLogin(port int, psk string) net.Conn {
	e.t.Helper()
	c, err := e.dial(tunnelShellAddr(port))
	if err != nil {
		e.t.Fatalf("连接 Shell: %v", err)
	}
	e.t.Cleanup(func() { c.Close() })
	readUntil(e.t, c, "PresharedKey: ")
	if _, err := io.WriteString(c, psk+"\r\n"); err != nil {
		e.t.Fatal(err)
	}
	return c
}

func TestShellOverTunnel(t *testing.T) {
	e, sp, exe := shellEnv(t, nil)
	c := e.shellLogin(shellTestPort, e.psk)
	if _, err := io.WriteString(c, "echo hi\r"); err != nil {
		t.Fatal(err)
	}
	readUntil(t, c, "echo hi\r")
	if got := sp.spawned(); len(got) != 1 || got[0] != "powershell@"+exe {
		t.Fatalf("Spawn 参数: %v", got)
	}
	st := e.svc.Status().Shell
	if len(st.Listen) != 1 || st.Listen[0] != tunnelShellAddr(shellTestPort)+" (Shell)" || st.Sessions != 1 || st.LastError != "" {
		t.Fatalf("Status.Shell = %+v", st)
	}
	// 错误的 PSK 被拒绝
	c2, err := e.dial(tunnelShellAddr(shellTestPort))
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	readUntil(t, c2, "PresharedKey: ")
	io.WriteString(c2, "AAAA\r\n")
	readUntil(t, c2, "不正确")
	// Shell 只监听隧道 IP：本机地址上没有
	mustRefuse(t, localDial, fmt.Sprintf("127.0.0.1:%d", shellTestPort))
}

func TestShellApplyOnlyDoesNotReconnect(t *testing.T) {
	e, _, _ := shellEnv(t, nil)
	tun := e.svc.Tunnel()
	s := e.next()
	s.Shell.MaxSessions = 7
	re, err := e.apply(s)
	if err != nil || re {
		t.Fatalf("reconnected=%v err=%v", re, err)
	}
	if e.svc.Tunnel() != tun {
		t.Fatal("隧道被重建")
	}
}

func TestShellApplySamePortSwapsServer(t *testing.T) {
	e, sp, _ := shellEnv(t, nil)
	old := e.shellLogin(shellTestPort, e.psk)
	readUntil(t, old, "\r\n")
	waitUntil(t, "进程创建", func() bool { return len(sp.spawned()) == 1 })

	s := e.next()
	s.Shell.Program = "cmd"
	e.mustApply(s)

	rest := readUntil(t, old, "Shell 配置已修改，连接已断开")
	if !strings.Contains(rest, "Shell 配置已修改，连接已断开") {
		t.Fatalf("旧会话应收到提示: %q", rest)
	}
	old.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.Copy(io.Discard, old); err != nil {
		t.Fatalf("旧会话应被断开: %v", err)
	}
	select {
	case <-sp.proc(0).killed:
	case <-time.After(5 * time.Second):
		t.Fatal("旧会话的进程应被 Kill")
	}

	// 新连接使用新配置，同一个端口。
	c := e.shellLogin(shellTestPort, e.psk)
	io.WriteString(c, "x\r")
	readUntil(t, c, "x\r")
	if got := sp.spawned(); len(got) != 2 || !strings.HasPrefix(got[1], "cmd@") {
		t.Fatalf("新会话应使用 cmd: %v", got)
	}
	// 没有变化的 Apply 不会断开会话。
	e.mustApply(e.next())
	io.WriteString(c, "y\r")
	readUntil(t, c, "y\r")
}

func TestShellApplyPortChangeAndDisable(t *testing.T) {
	e, sp, _ := shellEnv(t, nil)
	old := e.shellLogin(shellTestPort, e.psk)
	waitUntil(t, "进程创建", func() bool { return len(sp.spawned()) == 1 })

	s := e.next()
	s.Shell.Port = shellTestPort + 1
	e.mustApply(s)
	readUntil(t, old, "Shell 配置已修改，连接已断开")
	mustRefuse(t, e.dial, tunnelShellAddr(shellTestPort))
	c := e.shellLogin(shellTestPort+1, e.psk)
	io.WriteString(c, "z\r")
	readUntil(t, c, "z\r")
	if st := e.svc.Status().Shell; len(st.Listen) != 1 || st.Listen[0] != tunnelShellAddr(shellTestPort+1)+" (Shell)" {
		t.Fatalf("Status.Shell = %+v", st)
	}

	// 关闭：会话收到提示，端口拒绝连接。
	s = e.next()
	s.Shell.Enabled = false
	e.mustApply(s)
	readUntil(t, c, "Shell 配置已修改，连接已断开")
	mustRefuse(t, e.dial, tunnelShellAddr(shellTestPort+1))
	if st := e.svc.Status().Shell; len(st.Listen) != 0 || st.Sessions != 0 {
		t.Fatalf("关闭后状态: %+v", st)
	}

	// 关闭状态下改配置不会启动。
	s = e.next()
	s.Shell.Port = shellTestPort + 5
	s.Shell.Program = "cmd"
	e.mustApply(s)
	mustRefuse(t, e.dial, tunnelShellAddr(shellTestPort+5))

	// 重新开启（换端口，避开 netstack 对刚关闭端口的限制）。
	s = e.next()
	s.Shell.Enabled = true
	s.Shell.Port = shellTestPort + 6
	e.mustApply(s)
	c = e.shellLogin(shellTestPort+6, e.psk)
	io.WriteString(c, "w\r")
	readUntil(t, c, "w\r")
}

func TestShellApplyFailureRollsBack(t *testing.T) {
	e, _, _ := shellEnv(t, nil)
	e.occupy(shellTestPort + 2)
	c := e.shellLogin(shellTestPort, e.psk)
	io.WriteString(c, "a\r")
	readUntil(t, c, "a\r")

	s := e.next()
	s.Shell.Port = shellTestPort + 2 // 已被占用
	s.SocksPort = 1099
	if _, err := e.svc.Apply(context.Background(), s); err == nil {
		t.Fatal("端口被占用，Apply 应失败")
	}
	if st := e.svc.Status().Shell; st.LastError == "" {
		t.Fatal("LastError 应记录失败原因")
	}
	// 旧会话和旧监听器都还在。
	io.WriteString(c, "b\r")
	readUntil(t, c, "b\r")
	c2 := e.shellLogin(shellTestPort, e.psk)
	io.WriteString(c2, "c\r")
	readUntil(t, c2, "c\r")
	if _, err := e.dial(e.socksAddr(1099)); err == nil {
		t.Error("SOCKS 新端口应已关闭")
	}
	s = e.next()
	s.Shell.MaxSessions = 9
	e.mustApply(s)
	if st := e.svc.Status().Shell; st.LastError != "" {
		t.Fatalf("成功后 LastError 应清空: %q", st.LastError)
	}
}

func TestShellEnableFailureKeepsDisabled(t *testing.T) {
	e, _, _ := shellEnv(t, func(set *config.Settings) { set.Shell.Enabled = false })
	e.occupy(shellTestPort + 3)
	s := e.next()
	s.Shell = config.ShellSettings{Enabled: true, Port: shellTestPort + 3, Program: "cmd", MaxSessions: 5, IdleTimeoutMin: 30}
	if _, err := e.svc.Apply(context.Background(), s); err == nil {
		t.Fatal("开启应因端口占用失败")
	}
	if st := e.svc.Status().Shell; len(st.Listen) != 0 || st.LastError == "" {
		t.Fatalf("状态: %+v", st)
	}
}

func TestShellStopClosesSessions(t *testing.T) {
	e, sp, _ := shellEnv(t, nil)
	c := e.shellLogin(shellTestPort, e.psk)
	io.WriteString(c, "q\r")
	readUntil(t, c, "q\r")
	e.svc.Stop()
	// 隧道随 Stop 一起关闭，FIN 到不了对端，所以不检查客户端是否收到 EOF，只检查服务端清理了进程。
	select {
	case <-sp.proc(0).killed:
	case <-time.After(5 * time.Second):
		t.Fatal("Stop 后进程应被 Kill")
	}
}

func TestShellSharesLimiterWithRemoteAdmin(t *testing.T) {
	e, _, _ := shellEnv(t, nil)
	lim := e.svc.Limiter
	// 远程管理那一侧对同一个 IP 累计失败。Shell 看到的对端 IP 是隧道里的 relayIP。
	for i := 0; i < auth.MaxFails; i++ {
		lim.Fail(relayIP, time.Now())
	}
	c, err := e.dial(tunnelShellAddr(shellTestPort))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	got := readUntil(t, c, "已锁定")
	if strings.Contains(got, "PresharedKey: ") {
		t.Fatalf("锁定后不应提示登录: %q", got)
	}
	// 反向：Shell 上累计失败使限速器锁定。
	lim.Success(relayIP)
	// 第一个连接失败 3 次（之后被断开），第二个连接再失败 2 次，共 5 次，第 5 次触发锁定。
	for _, tries := range []int{3, 2} {
		c, err := e.dial(tunnelShellAddr(shellTestPort))
		if err != nil {
			t.Fatal(err)
		}
		readUntil(t, c, "PresharedKey: ")
		for j := 0; j < tries; j++ {
			io.WriteString(c, "bad\r\n")
			if j < tries-1 {
				readUntil(t, c, "PresharedKey: ")
			}
		}
		if tries == 2 {
			readUntil(t, c, "已锁定")
		}
		c.Close()
	}
	if !lim.Locked(relayIP, time.Now()) {
		t.Fatal("Shell 上累计失败后，共享的限速器应处于锁定状态（远程管理登录也会被拒绝）")
	}
}

func TestShellPSKFollowsAppliedConfig(t *testing.T) {
	e, _, _ := shellEnv(t, nil)
	// 配置里的 PresharedKey 是 e.psk；其他字符串不能登录。
	other := strings.Repeat("A", 43) + "="
	if bytes.Contains([]byte(e.psk), []byte(other)) {
		t.Skip("随机 PSK 与测试用的假 PSK 碰撞")
	}
	c, err := e.dial(tunnelShellAddr(shellTestPort))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	readUntil(t, c, "PresharedKey: ")
	io.WriteString(c, other+"\r\n")
	readUntil(t, c, "不正确")
}
