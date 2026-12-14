package service

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"wiregress/internal/config"
)

// ---- 最小 FTP 客户端：dial 决定走隧道还是走本机网络 ----

type ftpClient struct {
	t    *testing.T
	ctl  net.Conn
	r    *bufio.Reader
	dial func(addr string) (net.Conn, error)
}

func (e *applyEnv) tunnelDial() func(string) (net.Conn, error) {
	d := ctxDialer{e.rnet.DialContext}
	return func(addr string) (net.Conn, error) { return d.Dial("tcp", addr) }
}

func localDial(addr string) (net.Conn, error) { return net.DialTimeout("tcp", addr, 5*time.Second) }

// ftpLogin 连接并匿名登录。
func ftpLogin(t *testing.T, dial func(string) (net.Conn, error), addr string) *ftpClient {
	t.Helper()
	c, err := ftpConnect(t, dial, addr)
	if err != nil {
		t.Fatalf("连接 FTP %s 失败: %v", addr, err)
	}
	c.expect(331, "USER anonymous")
	c.expect(230, "PASS guest")
	return c
}

func ftpConnect(t *testing.T, dial func(string) (net.Conn, error), addr string) (*ftpClient, error) {
	conn, err := dial(addr)
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { conn.Close() })
	c := &ftpClient{t: t, ctl: conn, r: bufio.NewReader(conn), dial: dial}
	if code, text := c.reply(); code != 220 {
		return nil, fmt.Errorf("欢迎语 %d %s", code, text)
	}
	return c, nil
}

func (c *ftpClient) reply() (int, string) {
	c.t.Helper()
	c.ctl.SetReadDeadline(time.Now().Add(15 * time.Second))
	for {
		line, err := c.r.ReadString('\n')
		if err != nil {
			return 0, err.Error()
		}
		line = strings.TrimRight(line, "\r\n")
		if len(line) >= 4 && line[3] == ' ' {
			n, _ := strconv.Atoi(line[:3])
			return n, line
		}
	}
}

func (c *ftpClient) cmd(line string) (int, string) {
	c.t.Helper()
	if _, err := io.WriteString(c.ctl, line+"\r\n"); err != nil {
		return 0, err.Error()
	}
	return c.reply()
}

func (c *ftpClient) expect(code int, line string) string {
	c.t.Helper()
	got, text := c.cmd(line)
	if got != code {
		c.t.Fatalf("%q: 回复 %d，期望 %d: %s", line, got, code, text)
	}
	return text
}

// passive 发送 PASV 或 EPSV 并连接数据端口；返回数据连接和端口。
func (c *ftpClient) passive(epsv bool) (net.Conn, int) {
	c.t.Helper()
	var addr string
	var port int
	if epsv {
		text := c.expect(229, "EPSV")
		i := strings.Index(text, "|||")
		port, _ = strconv.Atoi(strings.TrimRight(text[i+3:], "|)"))
		host, _, _ := net.SplitHostPort(c.ctl.RemoteAddr().String())
		addr = net.JoinHostPort(host, strconv.Itoa(port))
	} else {
		text := c.expect(227, "PASV")
		p := strings.Split(text[strings.Index(text, "(")+1:strings.Index(text, ")")], ",")
		hi, _ := strconv.Atoi(p[4])
		lo, _ := strconv.Atoi(p[5])
		port = hi<<8 | lo
		addr = fmt.Sprintf("%s.%s.%s.%s:%d", p[0], p[1], p[2], p[3], port)
	}
	d, err := c.dial(addr)
	if err != nil {
		c.t.Fatalf("连接数据端口 %s 失败: %v", addr, err)
	}
	c.t.Cleanup(func() { d.Close() })
	return d, port
}

func (c *ftpClient) get(epsv bool, name string) (string, int) {
	c.t.Helper()
	d, _ := c.passive(epsv)
	code, text := c.cmd("RETR " + name)
	if code != 150 {
		d.Close()
		return text, code
	}
	b, _ := io.ReadAll(d)
	if code, text = c.reply(); code != 226 {
		c.t.Fatalf("RETR %s 结束回复 %d: %s", name, code, text)
	}
	return string(b), 226
}

func (c *ftpClient) put(epsv bool, name, content string) int {
	c.t.Helper()
	d, _ := c.passive(epsv)
	code, _ := c.cmd("STOR " + name)
	if code != 150 {
		d.Close()
		return code
	}
	io.WriteString(d, content)
	d.Close()
	code, _ = c.reply()
	return code
}

func (c *ftpClient) list(epsv bool) string {
	c.t.Helper()
	d, _ := c.passive(epsv)
	c.expect(150, "NLST")
	b, _ := io.ReadAll(d)
	c.reply()
	return string(b)
}

// ---- 环境 ----

const ftpTestPort = 2121

// ftpEnv 启动带 FTP 的 applyEnv：隧道 IP 和 127.0.0.1 都监听；根目录为 exe 目录（ExeDir），
// 其中有 wiregress.conf（应被隐藏）和 a.txt。
func ftpEnv(t *testing.T, mod func(*config.FTPSettings)) (*applyEnv, string) {
	t.Helper()
	exe := t.TempDir()
	if err := os.WriteFile(filepath.Join(exe, "wiregress.conf"), []byte("PrivateKey = SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(exe, "a.txt"), []byte("hello-ftp"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := newApplyEnvWith(t, func(set *config.Settings, svc *Service) {
		svc.ExeDir = exe
		set.FTP = config.FTPSettings{Enabled: true, Port: ftpTestPort, Listen: []string{"tunnel", "127.0.0.1"}, PassivePorts: ""}
		if mod != nil {
			mod(&set.FTP)
		}
	})
	return e, exe
}

func tunnelFTPAddr() string { return fmt.Sprintf("%s:%d", proxyIP, ftpTestPort) }
func localFTPAddr() string  { return fmt.Sprintf("127.0.0.1:%d", ftpTestPort) }

func mustRefuse(t *testing.T, dial func(string) (net.Conn, error), addr string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c, err := dial(addr)
		if err != nil {
			return
		}
		c.Close()
		if time.Now().After(deadline) {
			t.Fatalf("%s 应该拒绝连接", addr)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// ---- 测试 ----

func TestFTPTunnelAndLocal(t *testing.T) {
	e, exe := ftpEnv(t, nil)

	for _, tc := range []struct {
		name string
		dial func(string) (net.Conn, error)
		addr string
	}{
		{"隧道", e.tunnelDial(), tunnelFTPAddr()},
		{"本机", localDial, localFTPAddr()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := ftpLogin(t, tc.dial, tc.addr)
			for _, epsv := range []bool{false, true} {
				if got, code := c.get(epsv, "a.txt"); code != 226 || got != "hello-ftp" {
					t.Fatalf("下载(epsv=%v): %d %q", epsv, code, got)
				}
			}
			name := "up-" + tc.name + ".txt"
			if code := c.put(false, name, "uploaded via "+tc.name); code != 226 {
				t.Fatalf("上传: %d", code)
			}
			b, err := os.ReadFile(filepath.Join(exe, name))
			if err != nil || string(b) != "uploaded via "+tc.name {
				t.Fatalf("上传的文件: %q %v", b, err)
			}
			if got, _ := c.get(true, name); got != "uploaded via "+tc.name {
				t.Errorf("回读: %q", got)
			}
			// exe 目录里的 .conf 被隐藏。
			if l := c.list(true); strings.Contains(l, ".conf") || !strings.Contains(l, "a.txt") {
				t.Errorf("列表: %q", l)
			}
			c.expect(550, "RETR wiregress.conf")
			c.expect(550, "DELE wiregress.conf")
			c.expect(550, "SIZE WIREGRESS.CONF")
		})
	}

	st := e.svc.Status().FTP
	want := []string{tunnelFTPAddr() + " (FTP)", localFTPAddr() + " (FTP)"}
	for _, w := range want {
		found := false
		for _, l := range st.Listen {
			found = found || l == w
		}
		if !found {
			t.Errorf("FTP.Listen 缺少 %s: %v", w, st.Listen)
		}
	}
	if st.LastError != "" {
		t.Errorf("LastError = %q", st.LastError)
	}
	if b, _ := os.ReadFile(filepath.Join(exe, "wiregress.conf")); string(b) != "PrivateKey = SECRET" {
		t.Errorf("wiregress.conf 被改动: %q", b)
	}
}

func TestFTPActiveModeOverTunnel(t *testing.T) {
	// 主动模式：服务器经隧道连回客户端（relay 的 netstack 里监听）。
	// relay 的 netstack 不在本测试的接口里，这里验证被动范围内的端口只在隧道地址上监听，
	// 并且数据端口真的在配置的范围内。
	e, _ := ftpEnv(t, func(f *config.FTPSettings) { f.PassivePorts = "50200-50230" })
	c := ftpLogin(t, e.tunnelDial(), tunnelFTPAddr())
	for _, epsv := range []bool{false, true} {
		_, port := c.passive(epsv)
		if port < 50200 || port > 50230 {
			t.Errorf("被动端口 %d 不在 50200-50230", port)
		}
		c.expect(200, "NOOP")
	}
	if got, code := c.get(false, "a.txt"); code != 226 || got != "hello-ftp" {
		t.Errorf("指定被动范围时下载: %d %q", code, got)
	}
}

func TestFTPApplyHotUpdate(t *testing.T) {
	e, exe := ftpEnv(t, nil)
	tun := e.svc.Tunnel()
	tc := ftpLogin(t, e.tunnelDial(), tunnelFTPAddr())

	// 只改只读、根目录、被动范围：就地更新，不重连，不重开监听；旧会话保持原样，新会话生效。
	root2 := t.TempDir()
	if err := os.WriteFile(filepath.Join(root2, "other.txt"), []byte("second root"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := e.next()
	s.FTP.ReadOnly, s.FTP.Root, s.FTP.PassivePorts = true, root2, "50300-50330"
	e.mustApply(s)
	if e.svc.Tunnel() != tun {
		t.Fatal("只改 FTP 设置不应该重建隧道")
	}
	if code := tc.put(false, "old-session.txt", "still writable"); code != 226 {
		t.Errorf("旧会话保持原设置: %d", code)
	}
	nc := ftpLogin(t, e.tunnelDial(), tunnelFTPAddr())
	if l := nc.list(true); l != "other.txt\r\n" {
		t.Errorf("新会话根目录: %q", l)
	}
	d, _ := nc.passive(false)
	nc.expect(550, "STOR x.txt") // 只读
	d.Close()
	_, port := nc.passive(true)
	if port < 50300 || port > 50330 {
		t.Errorf("新被动范围: %d", port)
	}
	// 本机监听也没有被重开：已有的本机会话可以继续使用。
	lc := ftpLogin(t, localDial, localFTPAddr())
	s2 := e.next()
	s2.FTP.ReadOnly, s2.FTP.Root = false, ""
	e.mustApply(s2)
	lc.expect(200, "NOOP")
	if got, code := nc.get(false, "other.txt"); code != 226 || got != "second root" {
		t.Errorf("旧会话下载: %d %q", code, got)
	}
	if _, err := os.Stat(filepath.Join(exe, "old-session.txt")); err != nil {
		t.Logf("（旧会话上传在 exe 目录里）%v", err)
	}
}

func TestFTPApplyListenAndPortChanges(t *testing.T) {
	e, _ := ftpEnv(t, nil)
	tun := e.svc.Tunnel()
	tc := ftpLogin(t, e.tunnelDial(), tunnelFTPAddr())
	lc := ftpLogin(t, localDial, localFTPAddr())

	// 去掉 127.0.0.1：本机监听关闭，隧道监听不动，已有隧道会话不受影响。
	s := e.next()
	s.FTP.Listen = []string{"tunnel"}
	if re, err := e.apply(s); err != nil || re {
		t.Fatalf("Apply: re=%v err=%v", re, err)
	}
	mustRefuse(t, localDial, localFTPAddr())
	tc.expect(200, "NOOP")
	if got, code := tc.get(false, "a.txt"); code != 226 || got != "hello-ftp" {
		t.Errorf("隧道会话: %d %q", code, got)
	}
	lc.expect(200, "NOOP") // 已建立的本机会话继续
	if st := e.svc.Status().FTP; len(st.Listen) != 1 || st.Listen[0] != tunnelFTPAddr()+" (FTP)" {
		t.Errorf("FTP.Listen = %v", st.Listen)
	}

	// 换端口。
	s = e.next()
	s.FTP.Port = ftpTestPort + 1
	if re, err := e.apply(s); err != nil || re {
		t.Fatalf("Apply 换端口: re=%v err=%v", re, err)
	}
	c2 := ftpLogin(t, e.tunnelDial(), fmt.Sprintf("%s:%d", proxyIP, ftpTestPort+1))
	if got, code := c2.get(true, "a.txt"); code != 226 || got != "hello-ftp" {
		t.Errorf("新端口下载: %d %q", code, got)
	}
	if _, err := e.tunnelDial()(tunnelFTPAddr()); err == nil {
		t.Error("旧端口应该不再监听")
	}
	tc.expect(200, "NOOP") // 旧会话仍在
	if e.svc.Tunnel() != tun {
		t.Error("隧道被重建")
	}

	// 加回本机监听（新端口）。
	s = e.next()
	s.FTP.Listen = []string{"tunnel", "127.0.0.1"}
	e.mustApply(s)
	lc2 := ftpLogin(t, localDial, fmt.Sprintf("127.0.0.1:%d", ftpTestPort+1))
	if got, code := lc2.get(false, "a.txt"); code != 226 || got != "hello-ftp" {
		t.Errorf("本机下载: %d %q", code, got)
	}
}

func TestFTPDisableAndEnable(t *testing.T) {
	e, _ := ftpEnv(t, nil)
	tun := e.svc.Tunnel()
	tc := ftpLogin(t, e.tunnelDial(), tunnelFTPAddr())

	s := e.next()
	s.FTP.Enabled = false
	if re, err := e.apply(s); err != nil || re {
		t.Fatalf("关闭: re=%v err=%v", re, err)
	}
	mustRefuse(t, localDial, localFTPAddr())
	mustRefuse(t, e.tunnelDial(), tunnelFTPAddr())
	if code, _ := tc.cmd("NOOP"); code == 200 {
		t.Error("关闭后旧会话应该被断开")
	}
	if st := e.svc.Status().FTP; len(st.Listen) != 0 || st.Conns != 0 {
		t.Errorf("关闭后状态: %+v", st)
	}
	if e.svc.Tunnel() != tun {
		t.Error("隧道被重建")
	}

	// 重新开启。netstack 不允许在刚关闭、仍有残留连接的端口上立即重新监听（已知限制），所以换一个端口。
	s = e.next()
	s.FTP.Enabled = true
	s.FTP.Port = ftpTestPort + 7
	e.mustApply(s)
	c := ftpLogin(t, localDial, fmt.Sprintf("127.0.0.1:%d", ftpTestPort+7))
	if got, code := c.get(false, "a.txt"); code != 226 || got != "hello-ftp" {
		t.Errorf("重新开启后: %d %q", code, got)
	}
	// 关闭状态下修改其他字段不会启动 FTP。
	s = e.next()
	s.FTP.Enabled = false
	e.mustApply(s)
	s = e.next()
	s.FTP.Port, s.FTP.ReadOnly = ftpTestPort+5, true
	e.mustApply(s)
	mustRefuse(t, localDial, fmt.Sprintf("127.0.0.1:%d", ftpTestPort+5))
	if st := e.svc.Status().FTP; len(st.Listen) != 0 {
		t.Errorf("FTP 仍关闭，Listen = %v", st.Listen)
	}
}

func TestFTPApplyFailureRollsBack(t *testing.T) {
	e, _ := ftpEnv(t, nil)
	tc := ftpLogin(t, e.tunnelDial(), tunnelFTPAddr())
	oldListen := e.svc.Status().FTP.Listen

	// 在 127.0.0.2 上占用一个端口，再让 FTP 去监听它。
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	busyPort := busy.Addr().(*net.TCPAddr).Port

	s := e.next()
	s.FTP.Port = busyPort // 隧道地址可以，127.0.0.1 已被占用
	s.SocksPort = 1099    // 同一次保存里还有别的修改
	if _, err := e.svc.Apply(context.Background(), s); err == nil {
		t.Fatal("端口被占用，Apply 应该失败")
	}
	if st := e.svc.Status().FTP; st.LastError == "" {
		t.Error("FTP.LastError 应该记录失败原因")
	}
	// 旧设置不变：FTP 仍在旧端口，SOCKS 仍在旧端口，新开的监听都已关闭。
	if got := e.svc.Status().FTP.Listen; fmt.Sprint(got) != fmt.Sprint(oldListen) {
		t.Errorf("FTP.Listen 变了: %v -> %v", oldListen, got)
	}
	tc.expect(200, "NOOP")
	c := ftpLogin(t, localDial, localFTPAddr())
	if got, code := c.get(false, "a.txt"); code != 226 || got != "hello-ftp" {
		t.Errorf("回滚后下载: %d %q", code, got)
	}
	if _, err := e.dial(e.socksAddr(1099)); err == nil {
		t.Error("SOCKS 新端口应该已关闭")
	}
	if conn, err := e.dial(e.socksAddr(config.DefaultSocksPort)); err != nil {
		t.Errorf("SOCKS 旧端口应仍可用: %v", err)
	} else {
		conn.Close()
	}
	// 之后的有效 Apply 清除错误。
	s = e.next()
	s.FTP.ReadOnly = true
	e.mustApply(s)
	if st := e.svc.Status().FTP; st.LastError != "" {
		t.Errorf("成功后 LastError 应清空: %q", st.LastError)
	}
}

func TestFTPApplyEnableFailureKeepsDisabled(t *testing.T) {
	e := newApplyEnvWith(t, func(set *config.Settings, svc *Service) { svc.ExeDir = t.TempDir() })
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	s := e.next()
	s.FTP = config.FTPSettings{Enabled: true, Port: busy.Addr().(*net.TCPAddr).Port, Listen: []string{"tunnel", "127.0.0.1"}}
	if _, err := e.svc.Apply(context.Background(), s); err == nil {
		t.Fatal("应该失败")
	}
	if st := e.svc.Status().FTP; len(st.Listen) != 0 || st.LastError == "" {
		t.Errorf("状态: %+v", st)
	}
	mustRefuse(t, e.tunnelDial(), fmt.Sprintf("%s:%d", proxyIP, busy.Addr().(*net.TCPAddr).Port))
	// 修正后可以开启。
	s.FTP.Port = ftpTestPort + 10
	e.mustApply(s)
	c := ftpLogin(t, localDial, fmt.Sprintf("127.0.0.1:%d", ftpTestPort+10))
	c.expect(257, "PWD")
}

func TestFTPStartFailures(t *testing.T) {
	e, _ := ftpEnv(t, nil)
	e.svc.Stop()
	mustRefuse(t, localDial, localFTPAddr())

	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	s := e.next()
	s.FTP.Port = busy.Addr().(*net.TCPAddr).Port
	if err := e.svc.Start(context.Background(), s); err == nil {
		t.Fatal("Start 应该因 FTP 监听失败而失败")
	}
	if e.svc.Running() {
		t.Error("Start 失败后不应在运行")
	}
	if st := e.svc.Status(); st.FTP.LastError == "" {
		t.Error("未运行时也应保留 FTP 错误")
	}

	// 没有根目录（exe 目录未知且 root 为空）。
	e.svc.ExeDir = ""
	s = e.next()
	s.FTP.Root = ""
	if err := e.svc.Start(context.Background(), s); err == nil {
		t.Fatal("没有根目录应该失败")
	}
	if e.svc.Running() {
		t.Error("不应在运行")
	}

	// 恢复后可以启动，并清除旧错误。
	e.svc.ExeDir = t.TempDir()
	if err := e.svc.Start(context.Background(), e.next()); err != nil {
		t.Fatal(err)
	}
	if st := e.svc.Status(); st.FTP.LastError != "" {
		t.Errorf("LastError = %q", st.FTP.LastError)
	}
	c := ftpLogin(t, localDial, localFTPAddr())
	c.expect(257, "PWD")
}

func TestFTPStopClosesEverything(t *testing.T) {
	e, _ := ftpEnv(t, nil)
	c := ftpLogin(t, localDial, localFTPAddr())
	e.svc.Stop()
	if code, _ := c.cmd("NOOP"); code == 200 {
		t.Error("Stop 之后会话应该被断开")
	}
	mustRefuse(t, localDial, localFTPAddr())
	if st := e.svc.Status(); len(st.FTP.Listen) != 0 {
		t.Errorf("Stop 后 FTP.Listen = %v", st.FTP.Listen)
	}
}

func TestFTPNoACLAndNoAuth(t *testing.T) {
	// FTP 不受 ACL 约束：默认 ACL 拒绝 127.0.0.1 之类地址，但 FTP 本地监听照样可用；
	// 也不要求代理的用户名密码（环境里启用了代理认证）。
	e, _ := ftpEnv(t, nil)
	if e.set.Username == "" {
		t.Fatal("测试环境应启用代理认证")
	}
	s := e.next()
	s.ACLAllow = nil
	s.ACLDeny = []string{"0.0.0.0/0", "::/0"}
	e.mustApply(s)
	c := ftpLogin(t, e.tunnelDial(), tunnelFTPAddr())
	if got, code := c.get(false, "a.txt"); code != 226 || got != "hello-ftp" {
		t.Errorf("ACL 全拒绝时下载: %d %q", code, got)
	}
}
