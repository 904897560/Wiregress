// Package shell 在隧道内提供带 PresharedKey 认证的 Telnet Shell：
// 客户端用 PSK 登录后，得到一个运行在 ConPTY 里的 PowerShell 或 cmd（以当前 Windows 用户身份）。
// 进程的创建由 Spawner 抽象，Windows 上用 ConPTY，其他系统返回“仅支持 Windows”，测试用假实现。
package shell

import (
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"wiregress/internal/auth"
	"wiregress/internal/console"
	"wiregress/internal/proxy"
)

// Process 是一个正在运行的 shell 进程（通过伪终端读写）。
type Process interface {
	io.ReadWriteCloser
	// Resize 修改终端大小。
	Resize(cols, rows int) error
	// Wait 等待进程退出。
	Wait() error
	// Kill 终止进程。
	Kill() error
}

// Spawner 创建 shell 进程。program 是 "powershell" 或 "cmd"，dir 是工作目录。
type Spawner interface {
	Spawn(program string, dir string, cols, rows int) (Process, error)
}

// 默认值。
const (
	DefaultCols        = 120
	DefaultRows        = 30
	DefaultAuthTimeout = 60 * time.Second
	DefaultIdleTimeout = 30 * time.Minute
	DefaultMaxSessions = 5
	maxAuthAttempts    = 3
	maxLineLen         = 256
	writeTimeout       = 30 * time.Second
	maxTermSize        = 500 // NAWS 报告的宽高上限，防止荒谬的值
)

// Telnet 命令和选项（RFC 854/857/858/856/1073）。
const (
	iac  = 255
	do   = 253
	will = 251

	optBinary = 0
	optEcho   = 1
	optSGA    = 3
	optNAWS   = 31
)

// negotiation 是连接建立后服务端发送的协商字节。
var negotiation = []byte{
	iac, will, optEcho,
	iac, will, optSGA,
	iac, do, optSGA,
	iac, will, optBinary,
	iac, do, optBinary,
	iac, do, optNAWS,
}

// Status 是 Server 的运行状态。
type Status struct {
	Sessions int // 当前连接数（含尚未登录的）
}

// Server 是 Telnet Shell 服务。导出字段在开始服务前设置。
type Server struct {
	Spawner     Spawner
	Program     string        // powershell 或 cmd
	Dir         string        // shell 的工作目录
	MaxSessions int           // 默认 5
	IdleTimeout time.Duration // 客户端无输入多久后断开，默认 30 分钟（shell 输出不重置）
	AuthTimeout time.Duration // 登录超时，默认 60 秒
	// PSKs 返回当前可用的 PSK 集合，每次认证时调用。
	PSKs func() [][]byte
	// Limiter 是登录失败限速器，与远程管理共用；nil 时不限速。
	Limiter *auth.Limiter
	// Now 是 Limiter 使用的时间来源，nil 表示 time.Now。
	Now func() time.Time
	Log proxy.Logger

	mu       sync.Mutex
	sessions map[*sess]struct{}
	closed   bool
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Server) maxSessions() int {
	if s.MaxSessions > 0 {
		return s.MaxSessions
	}
	return DefaultMaxSessions
}

func (s *Server) idleTimeout() time.Duration {
	if s.IdleTimeout > 0 {
		return s.IdleTimeout
	}
	return DefaultIdleTimeout
}

func (s *Server) authTimeout() time.Duration {
	if s.AuthTimeout > 0 {
		return s.AuthTimeout
	}
	return DefaultAuthTimeout
}

// Status 返回当前状态。
func (s *Server) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Status{Sessions: len(s.sessions)}
}

// Serve 在 l 上接受连接，直到 l 被关闭（返回 nil）或出现不可恢复的错误。
func (s *Server) Serve(l net.Listener) error {
	for {
		c, err := l.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			return err
		}
		s.ServeConn(c)
	}
}

// ServeConn 在新的 goroutine 里处理一个已接受的连接，供自己管理监听器的调用者使用。
func (s *Server) ServeConn(c net.Conn) { go s.handle(c) }

// Close 给所有连接发 msg（可为空）并断开，之后新来的连接直接关闭。可重复调用。
func (s *Server) Close(msg string) {
	s.mu.Lock()
	s.closed = true
	list := make([]*sess, 0, len(s.sessions))
	for x := range s.sessions {
		list = append(list, x)
	}
	s.mu.Unlock()
	for _, x := range list {
		x.terminate(msg)
	}
}

// sess 是一个连接。
type sess struct {
	srv    *Server
	conn   net.Conn
	remote string
	ip     string

	wmu sync.Mutex // 串行化对 conn 的写

	mu         sync.Mutex
	cols, rows int
	proc       Process
	lastInput  time.Time
	ended      bool
	endMsg     string

	closeOnce sync.Once
	done      chan struct{} // 会话结束时关闭，唤醒各个 goroutine
}

func (x *sess) write(p []byte) error {
	x.wmu.Lock()
	defer x.wmu.Unlock()
	_ = x.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	_, err := x.conn.Write(p)
	return err
}

// terminate 结束会话：尽力发送 msg，然后关闭连接并终止进程。
func (x *sess) terminate(msg string) {
	x.closeOnce.Do(func() {
		if msg != "" && x.wmu.TryLock() {
			_ = x.conn.SetWriteDeadline(time.Now().Add(2 * time.Second))
			_, _ = x.conn.Write([]byte(msg))
			x.wmu.Unlock()
		}
		close(x.done)
		_ = x.conn.Close()
		x.mu.Lock()
		p := x.proc
		x.mu.Unlock()
		if p != nil {
			_ = p.Kill()
		}
	})
}

func (x *sess) setSize(cols, rows int) {
	if cols < 1 || rows < 1 {
		return
	}
	cols, rows = min(cols, maxTermSize), min(rows, maxTermSize)
	x.mu.Lock()
	x.cols, x.rows = cols, rows
	p := x.proc
	x.mu.Unlock()
	if p != nil {
		_ = p.Resize(cols, rows)
	}
}

func (x *sess) size() (int, int) {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.cols, x.rows
}

func remoteIP(c net.Conn) string {
	h, _, err := net.SplitHostPort(c.RemoteAddr().String())
	if err != nil {
		return c.RemoteAddr().String()
	}
	return h
}

func (s *Server) logf(format string, args ...any) {
	proxy.Logf(s.Log, "Telnet Shell: "+format, args...)
}

func (s *Server) handle(c net.Conn) {
	x := &sess{
		srv: s, conn: c, remote: c.RemoteAddr().String(), ip: remoteIP(c),
		cols: DefaultCols, rows: DefaultRows, done: make(chan struct{}),
	}
	defer x.terminate("")

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if len(s.sessions) >= s.maxSessions() {
		s.mu.Unlock()
		_ = x.write([]byte("\r\nWiregress: 会话数已达上限\r\n"))
		s.logf("%s connection rejected: max sessions %d reached", x.remote, s.maxSessions())
		return
	}
	if s.sessions == nil {
		s.sessions = map[*sess]struct{}{}
	}
	s.sessions[x] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.sessions, x)
		s.mu.Unlock()
	}()

	if err := x.write(negotiation); err != nil {
		return
	}

	// 一个过滤器贯穿登录和会话，登录前收到的 NAWS 也会被记下来。
	f := &console.InputFilter{CRLFToCR: true, OnNAWS: x.setSize}
	buf := make([]byte, 4096)

	left, ok := x.login(f, buf)
	if !ok {
		return
	}
	start := time.Now()
	s.logf("%s login succeeded", x.remote)
	x.run(f, buf, left)
	s.logf("%s session ended, duration %s", x.remote, time.Since(start).Round(time.Second))
}

// login 完成 PSK 认证。成功时返回登录行之后已经收到的输入（要转交给 shell）。
func (x *sess) login(f *console.InputFilter, buf []byte) (leftover []byte, ok bool) {
	s := x.srv
	bye := func(msg string) { _ = x.write([]byte(msg)) }

	if s.Limiter != nil && s.Limiter.Locked(x.ip, s.now()) {
		s.logf("%s login rejected (locked out)", x.remote)
		bye("\r\nWiregress: 失败次数过多，已锁定，请稍后再试\r\n")
		return nil, false
	}
	var psks [][]byte
	if s.PSKs != nil {
		psks = s.PSKs()
	}
	if len(psks) == 0 {
		s.logf("%s login rejected (no PresharedKey configured)", x.remote)
		bye("\r\nWiregress: 当前配置没有 PresharedKey，无法登录\r\n")
		return nil, false
	}

	deadline := time.Now().Add(s.authTimeout())
	_ = x.conn.SetReadDeadline(deadline)
	defer x.conn.SetReadDeadline(time.Time{})

	for attempt := 1; attempt <= maxAuthAttempts; attempt++ {
		if err := x.write([]byte("\r\nPresharedKey: ")); err != nil {
			return nil, false
		}
		line, rest, err := x.readLine(f, buf)
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				s.logf("%s login timed out", x.remote)
				bye("\r\nWiregress: 登录超时\r\n")
			}
			return nil, false
		}
		good := auth.VerifyPSK(line, psks)
		if good {
			if s.Limiter != nil {
				s.Limiter.Success(x.ip)
			}
			bye("\r\n")
			return rest, true
		}
		s.logf("%s login failed", x.remote)
		if s.Limiter != nil && s.Limiter.Fail(x.ip, s.now()) {
			s.logf("%s too many failed logins, locked for %v", x.remote, auth.Lockout)
			bye("\r\nWiregress: 失败次数过多，已锁定，请稍后再试\r\n")
			return nil, false
		}
		if attempt == maxAuthAttempts {
			bye("\r\nWiregress: PresharedKey 不正确，已达最大重试次数\r\n")
			return nil, false
		}
		bye("\r\nWiregress: PresharedKey 不正确\r\n")
	}
	return nil, false
}

// readLine 读取一行输入（不回显，支持退格），直到 CR 或 LF。返回行内容和同一批输入里行结束符之后的字节。
func (x *sess) readLine(f *console.InputFilter, buf []byte) (line string, rest []byte, err error) {
	var cur []byte
	done := false
	for !done {
		n, rerr := x.conn.Read(buf)
		if n > 0 {
			f.Feed(buf[:n], func(b []byte) {
				for _, c := range b {
					if done {
						rest = append(rest, c)
						continue
					}
					switch c {
					case '\r', '\n':
						done = true
					case 0x08, 0x7f:
						if len(cur) > 0 {
							cur = cur[:len(cur)-1]
						}
					default:
						if len(cur) < maxLineLen {
							cur = append(cur, c)
						}
					}
				}
			}, func() {})
		}
		if done {
			return string(cur), rest, nil
		}
		if rerr != nil {
			return "", nil, rerr
		}
	}
	return string(cur), rest, nil
}

// run 启动 shell 并在连接和进程之间转发数据，直到任意一方结束。
func (x *sess) run(f *console.InputFilter, buf []byte, leftover []byte) {
	s := x.srv
	if s.Spawner == nil {
		_ = x.write([]byte("\r\nWiregress: 没有可用的 shell 启动器\r\n"))
		return
	}
	cols, rows := x.size()
	proc, err := s.Spawner.Spawn(s.Program, s.Dir, cols, rows)
	if err != nil {
		s.logf("%s failed to start %s: %v", x.remote, s.Program, err)
		_ = x.write([]byte("\r\nWiregress: 启动 shell 失败: " + err.Error() + "\r\n"))
		return
	}
	x.mu.Lock()
	x.proc = proc
	x.lastInput = time.Now()
	ended := false
	select {
	case <-x.done:
		ended = true
	default:
	}
	c2, r2 := x.cols, x.rows
	x.mu.Unlock()
	defer proc.Close()
	defer func() { _ = proc.Kill() }()
	if ended {
		return
	}
	if c2 != cols || r2 != rows { // Spawn 期间收到了新的 NAWS
		_ = proc.Resize(c2, r2)
	}

	touch := func() {
		x.mu.Lock()
		x.lastInput = time.Now()
		x.mu.Unlock()
	}
	var werr error
	toProc := func(b []byte) {
		touch()
		if werr == nil {
			_, werr = proc.Write(b)
		}
	}
	outDone := make(chan struct{})
	waitDone := make(chan struct{})
	reason := make(chan string, 4) // 四个 goroutine 各最多发一次，不会阻塞

	// shell 输出 -> 客户端（0xFF 转义）。
	go func() {
		defer close(outDone)
		b := make([]byte, 4096)
		for {
			n, err := proc.Read(b)
			if n > 0 {
				if x.write(console.EscapeOutput(b[:n])) != nil {
					reason <- "client"
					return
				}
			}
			if err != nil {
				return
			}
		}
	}()
	// 进程退出。
	go func() {
		defer close(waitDone)
		_ = proc.Wait()
		reason <- "exit"
	}()
	// 客户端输入 -> shell。
	go func() {
		if len(leftover) > 0 { // 登录行之后同一批收到的输入
			toProc(leftover)
			if werr != nil {
				reason <- "proc"
				return
			}
		}
		for {
			n, err := x.conn.Read(buf)
			if n > 0 {
				f.Feed(buf[:n], toProc, func() {})
				if werr != nil {
					reason <- "proc"
					return
				}
			}
			if err != nil {
				reason <- "client"
				return
			}
		}
	}()
	// 空闲超时：只看客户端输入。
	go func() {
		idle := s.idleTimeout()
		for {
			x.mu.Lock()
			wait := idle - time.Since(x.lastInput)
			x.mu.Unlock()
			if wait <= 0 {
				reason <- "idle"
				return
			}
			t := time.NewTimer(wait)
			select {
			case <-t.C:
			case <-x.done:
				t.Stop()
				return
			}
		}
	}()

	switch <-reason {
	case "idle":
		s.logf("%s idle timeout, disconnecting", x.remote)
		x.terminate(fmt.Sprintf("\r\nWiregress: 空闲 %s 无输入，连接已断开\r\n", durText(s.idleTimeout())))
	case "exit":
		// 进程退出：让最后的输出有机会发完。
		select {
		case <-outDone:
		case <-time.After(500 * time.Millisecond):
		}
		x.terminate("")
	default:
		x.terminate("")
	}
	_ = proc.Kill()
	// 等 Wait 返回；proc.Close（defer）会让输出 goroutine 结束。
	select {
	case <-waitDone:
	case <-time.After(3 * time.Second):
	}
}

func durText(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		return strconv.Itoa(int(d/time.Minute)) + " 分钟"
	}
	return strings.TrimSpace(d.String())
}
