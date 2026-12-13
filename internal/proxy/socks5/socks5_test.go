package socks5

import (
	"context"
	"io"
	"net"
	"strconv"
	"testing"
	"time"

	"wiregress/internal/acl"
)

type plainDialer struct{}

func (plainDialer) DialContext(ctx context.Context, n, a string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, n, a)
}

type denyDialer struct{}

func (denyDialer) DialContext(ctx context.Context, n, a string) (net.Conn, error) {
	return nil, acl.ErrDenied
}

func start(t *testing.T, d interface {
	DialContext(context.Context, string, string) (net.Conn, error)
}) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Dialer: d, Username: "u", Password: "p"}
	go s.Serve(l)
	t.Cleanup(func() { s.Close() })
	return l.Addr().String()
}

func echoServer(t *testing.T) (string, int) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { io.Copy(c, c); c.Close() }()
		}
	}()
	a := l.Addr().(*net.TCPAddr)
	return a.IP.String(), a.Port
}

func auth(t *testing.T, c net.Conn, user, pass string) bool {
	t.Helper()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	c.Write([]byte{5, 2, 0, 2})
	var m [2]byte
	if _, err := io.ReadFull(c, m[:]); err != nil || m[1] != 2 {
		t.Fatalf("method reply %v err=%v", m, err)
	}
	req := append([]byte{1, byte(len(user))}, user...)
	req = append(req, byte(len(pass)))
	req = append(req, pass...)
	c.Write(req)
	var r [2]byte
	if _, err := io.ReadFull(c, r[:]); err != nil {
		t.Fatal(err)
	}
	return r[1] == 0
}

func connectReq(atyp byte, addr []byte, port int) []byte {
	b := []byte{5, 1, 0, atyp}
	b = append(b, addr...)
	return append(b, byte(port>>8), byte(port))
}

func readReply(t *testing.T, c net.Conn) byte {
	t.Helper()
	var h [4]byte
	if _, err := io.ReadFull(c, h[:]); err != nil {
		t.Fatal(err)
	}
	var n int
	switch h[3] {
	case 1:
		n = 4
	case 4:
		n = 16
	}
	io.ReadFull(c, make([]byte, n+2))
	return h[1]
}

func TestConnectAllAddrTypes(t *testing.T) {
	addr := start(t, plainDialer{})
	ip, port := echoServer(t)

	cases := map[string][]byte{
		"ipv4":   connectReq(1, net.ParseIP(ip).To4(), port),
		"domain": connectReq(3, append([]byte{9}, "localhost"...), port),
	}
	for name, req := range cases {
		t.Run(name, func(t *testing.T) {
			c, err := net.Dial("tcp", addr)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if !auth(t, c, "u", "p") {
				t.Fatal("auth failed")
			}
			c.Write(req)
			if rep := readReply(t, c); rep != 0 {
				t.Fatalf("reply=%d", rep)
			}
			c.Write([]byte("hello"))
			buf := make([]byte, 5)
			if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "hello" {
				t.Fatalf("echo %q %v", buf, err)
			}
		})
	}
}

func TestIPv6(t *testing.T) {
	l, err := net.Listen("tcp", "[::1]:0")
	if err != nil {
		t.Skip("no ipv6 loopback")
	}
	defer l.Close()
	go func() {
		c, err := l.Accept()
		if err == nil {
			io.Copy(c, c)
		}
	}()
	addr := start(t, plainDialer{})
	c, _ := net.Dial("tcp", addr)
	defer c.Close()
	auth(t, c, "u", "p")
	c.Write(connectReq(4, net.ParseIP("::1").To16(), l.Addr().(*net.TCPAddr).Port))
	if rep := readReply(t, c); rep != 0 {
		t.Fatalf("reply=%d", rep)
	}
}

func TestAuthFailures(t *testing.T) {
	addr := start(t, plainDialer{})

	c, _ := net.Dial("tcp", addr)
	if auth(t, c, "u", "wrong") {
		t.Fatal("wrong password accepted")
	}
	c.Close()

	c, _ = net.Dial("tcp", addr)
	if auth(t, c, "x", "p") {
		t.Fatal("wrong user accepted")
	}
	c.Close()

	// 只提供"无认证"方法必须被拒绝
	c, _ = net.Dial("tcp", addr)
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	c.Write([]byte{5, 1, 0})
	var m [2]byte
	io.ReadFull(c, m[:])
	if m[1] != 0xFF {
		t.Fatalf("expected no acceptable method, got %v", m)
	}
}

func TestRepliesAndUnsupported(t *testing.T) {
	addr := start(t, denyDialer{})
	c, _ := net.Dial("tcp", addr)
	auth(t, c, "u", "p")
	c.Write(connectReq(1, []byte{1, 2, 3, 4}, 80))
	if rep := readReply(t, c); rep != repNotAllowed {
		t.Fatalf("acl deny should be 0x02, got %d", rep)
	}
	c.Close()

	// BIND 不支持
	addr = start(t, plainDialer{})
	c, _ = net.Dial("tcp", addr)
	auth(t, c, "u", "p")
	c.Write([]byte{5, 2, 0, 1, 1, 2, 3, 4, 0, 80})
	if rep := readReply(t, c); rep != repCmdNotSupported {
		t.Fatalf("bind should be 0x07, got %d", rep)
	}
	c.Close()

	// UDP ASSOCIATE 不支持
	c, _ = net.Dial("tcp", addr)
	auth(t, c, "u", "p")
	c.Write([]byte{5, 3, 0, 1, 0, 0, 0, 0, 0, 0})
	if rep := readReply(t, c); rep != repCmdNotSupported {
		t.Fatalf("udp should be 0x07, got %d", rep)
	}
	c.Close()

	// 连接被拒绝 -> 0x05
	l, _ := net.Listen("tcp", "127.0.0.1:0")
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	c, _ = net.Dial("tcp", addr)
	auth(t, c, "u", "p")
	c.Write(connectReq(1, []byte{127, 0, 0, 1}, port))
	if rep := readReply(t, c); rep != repConnRefused {
		t.Fatalf("refused should be 0x05, got %d (port %s)", rep, strconv.Itoa(port))
	}
	c.Close()
}

func startNoAuth(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Dialer: plainDialer{}}
	go s.Serve(l)
	t.Cleanup(func() { s.Close() })
	return l.Addr().String()
}

func TestNoAuthMode(t *testing.T) {
	addr := startNoAuth(t)
	ip, port := echoServer(t)

	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	c.Write([]byte{5, 1, 0})
	var m [2]byte
	if _, err := io.ReadFull(c, m[:]); err != nil || m != [2]byte{5, 0} {
		t.Fatalf("method reply %v err=%v", m, err)
	}
	c.Write(connectReq(1, net.ParseIP(ip).To4(), port))
	if rep := readReply(t, c); rep != 0 {
		t.Fatalf("reply=%d", rep)
	}
	c.Write([]byte("hello"))
	buf := make([]byte, 5)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "hello" {
		t.Fatalf("echo %q %v", buf, err)
	}

	// 只提供用户名密码方法时，不认证模式没有可接受的方法
	c2, _ := net.Dial("tcp", addr)
	defer c2.Close()
	c2.SetDeadline(time.Now().Add(5 * time.Second))
	c2.Write([]byte{5, 1, 2})
	io.ReadFull(c2, m[:])
	if m[1] != 0xFF {
		t.Fatalf("expected no acceptable method, got %v", m)
	}
}

func TestAuthModeRejectsNoAuthMethod(t *testing.T) {
	addr := start(t, plainDialer{})
	c, _ := net.Dial("tcp", addr)
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	c.Write([]byte{5, 2, 0, 1}) // NO AUTH + GSSAPI，没有 0x02
	var m [2]byte
	io.ReadFull(c, m[:])
	if m[1] != 0xFF {
		t.Fatalf("auth mode must not accept NO AUTH, got %v", m)
	}
}
