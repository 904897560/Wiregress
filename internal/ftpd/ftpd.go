// Package ftpd 是一个自包含的匿名 FTP 服务器（不依赖第三方库）。
//
// 所有文件操作都通过 *os.Root，路径先做 FTP 规范化（以 / 为根），因此 ../、绝对路径和符号链接都不能逃出根目录。
// 监听器和数据连接都通过 Network 打开：隧道内用 netstack，本机地址用系统网络。
package ftpd

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"time"

	"wiregress/internal/proxy"
)

// 默认值。
const (
	DefaultMaxConns    = 20
	DefaultIdleTimeout = 5 * time.Minute
	defaultDataTimeout = 30 * time.Second
	// dataStallTimeout 是数据连接上单次读写的最长等待，超过就判定传输卡死。
	dataStallTimeout = 5 * time.Minute
)

// Network 是 FTP 服务器打开监听和拨号的方式。每个监听器带自己的 Network。
type Network interface {
	Listen(ip netip.Addr, port int) (net.Listener, error)
	Dial(ctx context.Context, raddr netip.AddrPort) (net.Conn, error)
}

// SystemNetwork 使用操作系统的网络栈。
type SystemNetwork struct{}

// Listen 在 ip:port 上监听 TCP。
func (SystemNetwork) Listen(ip netip.Addr, port int) (net.Listener, error) {
	return net.Listen("tcp", netip.AddrPortFrom(ip, uint16(port)).String())
}

// Dial 连接 raddr。
func (SystemNetwork) Dial(ctx context.Context, raddr netip.AddrPort) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, "tcp", raddr.String())
}

// Status 是服务器的运行状态。
type Status struct {
	Conns int // 当前控制连接数
}

// Server 是匿名 FTP 服务器。导出字段在 Serve 之前设置；运行中用 Update 修改的字段只对新会话生效。
type Server struct {
	Root       string
	ReadOnly   bool
	HiddenDir  string // exe 目录：其中以 .conf 结尾的文件被隐藏；空表示不隐藏
	PassiveMin int    // 被动端口范围；0 表示由系统挑选
	PassiveMax int

	MaxConns    int           // 默认 20
	IdleTimeout time.Duration // 控制连接空闲超时，默认 5 分钟（传输中不算空闲）
	Log         proxy.Logger

	mu        sync.Mutex
	listeners map[net.Listener]struct{}
	sessions  map[*session]struct{}
	closed    bool
	done      chan struct{}

	dataTimeout time.Duration // 等待数据连接的时间，0 表示 30 秒（测试可改）
}

// options 是会话开始时取的一份设置快照。
type options struct {
	root       string
	readOnly   bool
	hiddenDir  string
	passiveMin int
	passiveMax int
	maxConns   int
	idle       time.Duration
	dataWait   time.Duration
}

func (s *Server) snapshot() options {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := options{
		root: s.Root, readOnly: s.ReadOnly, hiddenDir: s.HiddenDir,
		passiveMin: s.PassiveMin, passiveMax: s.PassiveMax,
		maxConns: s.MaxConns, idle: s.IdleTimeout, dataWait: s.dataTimeout,
	}
	if o.maxConns <= 0 {
		o.maxConns = DefaultMaxConns
	}
	if o.idle <= 0 {
		o.idle = DefaultIdleTimeout
	}
	if o.dataWait <= 0 {
		o.dataWait = defaultDataTimeout
	}
	return o
}

// Update 原地修改根目录、只读和被动端口范围，只对之后新建的会话生效。
func (s *Server) Update(root string, readOnly bool, passiveMin, passiveMax int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Root, s.ReadOnly, s.PassiveMin, s.PassiveMax = root, readOnly, passiveMin, passiveMax
}

// Status 返回当前状态。
func (s *Server) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return Status{Conns: len(s.sessions)}
}

func (s *Server) doneChan() chan struct{} {
	if s.done == nil {
		s.done = make(chan struct{})
	}
	return s.done
}

// ErrServerClosed 在 Close 之后调用 Serve 时返回。
var ErrServerClosed = errors.New("ftpd: server closed")

// Serve 在 l 上接受控制连接，直到 l 被关闭或 Server 被 Close（此时返回 nil）。
// nw 用来为这个监听器上的会话打开被动数据监听和主动数据连接。
func (s *Server) Serve(l net.Listener, nw Network) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		_ = l.Close()
		return ErrServerClosed
	}
	if s.listeners == nil {
		s.listeners = map[net.Listener]struct{}{}
	}
	s.listeners[l] = struct{}{}
	s.mu.Unlock()

	for {
		c, err := l.Accept()
		if err != nil {
			s.mu.Lock()
			closed := s.closed
			delete(s.listeners, l)
			s.mu.Unlock()
			if closed || errors.Is(err, net.ErrClosed) {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			return err
		}
		go s.serveConn(c, nw)
	}
}

// ServeConn 处理一个已经接受的控制连接（在新的 goroutine 里），供自己管理监听器的调用者使用。
// Server 已关闭时直接关闭这个连接。
func (s *Server) ServeConn(c net.Conn, nw Network) { go s.serveConn(c, nw) }

func (s *Server) serveConn(c net.Conn, nw Network) {
	defer c.Close()
	opt := s.snapshot()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	if len(s.sessions) >= opt.maxConns {
		s.mu.Unlock()
		_ = c.SetWriteDeadline(time.Now().Add(5 * time.Second))
		_, _ = c.Write([]byte("421 Too many connections, try again later\r\n"))
		proxy.Logf(s.Log, "FTP %s connection rejected: max connections %d reached", c.RemoteAddr(), opt.maxConns)
		return
	}
	sess := newSession(s, c, nw, opt)
	if s.sessions == nil {
		s.sessions = map[*session]struct{}{}
	}
	s.sessions[sess] = struct{}{}
	done := s.doneChan()
	s.mu.Unlock()

	sess.run(done)

	s.mu.Lock()
	delete(s.sessions, sess)
	s.mu.Unlock()
}

// Close 关闭所有监听和连接，可重复调用。
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	close(s.doneChan())
	ls := make([]net.Listener, 0, len(s.listeners))
	for l := range s.listeners {
		ls = append(ls, l)
	}
	ss := make([]*session, 0, len(s.sessions))
	for x := range s.sessions {
		ss = append(ss, x)
	}
	s.mu.Unlock()
	for _, l := range ls {
		_ = l.Close()
	}
	for _, x := range ss {
		x.kill()
	}
	return nil
}
