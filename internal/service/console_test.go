package service

import (
	"context"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"wiregress/internal/console"
)

// svcFakePort 是集成测试用的假串口：in 是“串口输出”，Written 是客户端写入串口的内容。
type svcFakePort struct {
	in     chan []byte
	closed chan struct{}
	once   sync.Once

	mu      sync.Mutex
	written []byte
}

func (p *svcFakePort) Read(b []byte) (int, error) {
	select {
	case d := <-p.in:
		return copy(b, d), nil
	case <-p.closed:
		return 0, io.EOF
	}
}

func (p *svcFakePort) Write(b []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.written = append(p.written, b...)
	return len(b), nil
}

func (p *svcFakePort) Break(time.Duration) error { return nil }
func (p *svcFakePort) Close() error              { p.once.Do(func() { close(p.closed) }); return nil }

func (p *svcFakePort) Written() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return string(p.written)
}

func (p *svcFakePort) isClosed() bool {
	select {
	case <-p.closed:
		return true
	default:
		return false
	}
}

type svcFakeSerial struct {
	mu     sync.Mutex
	ports  []*svcFakePort
	params []console.Params
}

func (s *svcFakeSerial) Open(name string, p console.Params) (console.Port, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fp := &svcFakePort{in: make(chan []byte, 64), closed: make(chan struct{})}
	s.ports = append(s.ports, fp)
	s.params = append(s.params, p)
	return fp, nil
}

// Last 返回最近打开的串口、累计打开次数和它的参数。
func (s *svcFakeSerial) Last() (*svcFakePort, int, console.Params) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.ports) == 0 {
		return nil, 0, console.Params{}
	}
	return s.ports[len(s.ports)-1], len(s.ports), s.params[len(s.params)-1]
}

// readUntil 从 c 读取直到累计内容包含 sub。
func readUntil(t *testing.T, c net.Conn, sub string) string {
	t.Helper()
	var got []byte
	buf := make([]byte, 4096)
	deadline := time.Now().Add(10 * time.Second)
	for !strings.Contains(string(got), sub) {
		_ = c.SetReadDeadline(deadline)
		n, err := c.Read(buf)
		got = append(got, buf[:n]...)
		if err != nil {
			t.Fatalf("读取 %q 失败: %v（已收到 %q）", sub, err, got)
		}
	}
	return string(got)
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("等待超时: %s", what)
}

// consoleSubtests 是 TestEndToEnd 的 console 部分：从 relay 的 netstack 经隧道连接 Service 上的 console 端口
// （底层是假串口）。它最后会 Stop 服务，所以必须放在会重新 Start 之前。
func consoleSubtests(t *testing.T, svc *Service, rnet tunnelNet, fs *svcFakeSerial) {
	dial := func(t *testing.T, port string) (net.Conn, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return rnet.DialContext(ctx, "tcp", proxyIP+":"+port)
	}
	var a, b net.Conn
	var port *svcFakePort

	t.Run("console disabled mapping does not listen", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if c, err := rnet.DialContext(ctx, "tcp", proxyIP+":2009"); err == nil {
			c.Close()
			t.Fatal("未启用的映射不应监听")
		}
	})
	t.Run("console negotiation and prompt", func(t *testing.T) {
		var err error
		if a, err = dial(t, "2001"); err != nil {
			t.Fatal(err)
		}
		got := readUntil(t, a, "当前 1 人在线\r\n")
		if !strings.HasPrefix(got, "\xff\xfb\x01\xff\xfb\x03\xff\xfd\x03\xff\xfb\x00\xff\xfd\x00") {
			t.Fatalf("协商字节: %q", got)
		}
		if !strings.Contains(got, "Wiregress: COM3 115200 7E2，当前 1 人在线") {
			t.Fatalf("提示行: %q", got)
		}
		var opens int
		var params console.Params
		port, opens, params = fs.Last()
		if opens != 1 || params != (console.Params{Baud: 115200, DataBits: 7, Parity: "even", StopBits: "2"}) {
			t.Fatalf("opens=%d params=%+v", opens, params)
		}
	})
	t.Run("console bidirectional data", func(t *testing.T) {
		port.in <- []byte("Switch>\xff")
		readUntil(t, a, "Switch>\xff\xff")
		if _, err := a.Write([]byte("show ver\r\x00")); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, "串口收到输入", func() bool { return port.Written() == "show ver\r" })
	})
	t.Run("console two clients share the session", func(t *testing.T) {
		var err error
		if b, err = dial(t, "2001"); err != nil {
			t.Fatal(err)
		}
		got := readUntil(t, b, "当前 2 人在线\r\n")
		if !strings.Contains(got, "Switch>\xff\xff") {
			t.Fatalf("新连接应收到回放: %q", got)
		}
		if _, n, _ := fs.Last(); n != 1 {
			t.Fatalf("共享会话不应再次打开串口: %d", n)
		}
		port.in <- []byte("hello")
		readUntil(t, a, "hello")
		readUntil(t, b, "hello")
		if _, err := b.Write([]byte("from-b")); err != nil {
			t.Fatal(err)
		}
		waitUntil(t, "b 的输入写入串口", func() bool { return strings.HasSuffix(port.Written(), "from-b") })
	})
	t.Run("console status", func(t *testing.T) {
		st := svc.Status()
		if len(st.Consoles) != 1 {
			t.Fatalf("status consoles: %+v", st.Consoles)
		}
		cs := st.Consoles[0]
		if cs.Port != "COM3" || !cs.Open || cs.Clients != 2 || cs.RxBytes == 0 || cs.TxBytes == 0 ||
			len(cs.Listen) != 1 || cs.Listen[0] != proxyIP+":2001" {
			t.Fatalf("console status: %+v", cs)
		}
		if len(st.Listen) != 2 {
			t.Fatalf("代理监听不应包含 console: %v", st.Listen)
		}
	})
	t.Run("console closed on stop", func(t *testing.T) {
		svc.Stop()
		// 隧道随 Stop 一起关闭，客户端侧不一定能收到 FIN，所以这里只检查服务端状态；
		// 连接被 Hub.Close 断开的行为由 internal/console 的测试覆盖。
		a.Close()
		b.Close()
		if !port.isClosed() {
			t.Fatal("Stop 应关闭串口")
		}
		if got := svc.Status(); len(got.Consoles) != 0 {
			t.Fatalf("停止后不应有 console 状态: %+v", got.Consoles)
		}
	})
}

// tunnelNet 是 relay netstack 里用到的那部分接口。
type tunnelNet interface {
	DialContext(ctx context.Context, network, address string) (net.Conn, error)
}
