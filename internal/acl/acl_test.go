package acl

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
)

func mk(t *testing.T, deny []string) *ACL {
	t.Helper()
	dl, err := ParseList(deny)
	if err != nil {
		t.Fatal(err)
	}
	return New(dl)
}

func TestDefaults(t *testing.T) {
	a := mk(t, nil)
	allowed := []string{
		"127.0.0.1", "127.8.9.10", "::1", "0.0.0.0", "::",
		"169.254.1.1", "fe80::1", "224.0.0.1", "ff02::1",
		"192.168.1.10",
		"::ffff:127.0.0.1",
		"::ffff:192.168.1.10",
		"8.8.8.8", "10.1.2.3", "192.168.1.11", "2001:db8::1",
	}
	for _, s := range allowed {
		if err := a.Check(netip.MustParseAddr(s)); err != nil {
			t.Errorf("%s should be allowed by default: %v", s, err)
		}
	}
	if err := a.Check(netip.Addr{}); !errors.Is(err, ErrDenied) {
		t.Errorf("invalid addr should be denied, err=%v", err)
	}
}

func TestDenyList(t *testing.T) {
	a := mk(t, []string{"10.0.0.0/8", "127.0.0.1/32", "# note", ""})
	for _, s := range []string{"127.0.0.1", "::ffff:127.0.0.1", "10.2.3.4", "::ffff:10.2.3.4"} {
		if err := a.Check(netip.MustParseAddr(s)); !errors.Is(err, ErrDenied) {
			t.Errorf("%s should be denied, err=%v", s, err)
		}
	}
	for _, s := range []string{"127.0.0.2", "::1", "192.168.1.10", "8.8.8.8"} {
		if err := a.Check(netip.MustParseAddr(s)); err != nil {
			t.Errorf("%s should be allowed: %v", s, err)
		}
	}
}

func TestParseListErrors(t *testing.T) {
	for _, s := range []string{"foo", "1.2.3.4/33", "300.0.0.1"} {
		if _, err := ParseList([]string{s}); err == nil {
			t.Errorf("%q should fail", s)
		}
	}
	p, err := ParseList([]string{"10.1.2.3/8"})
	if err != nil || p[0].String() != "10.0.0.0/8" {
		t.Fatalf("host bits should be masked: %v %v", p, err)
	}
}

func listener(t *testing.T) (net.Listener, string) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	t.Cleanup(func() { l.Close() })
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return l, port
}

func TestDialer(t *testing.T) {
	_, port := listener(t)

	// 默认放行：IP 字面量与域名
	d := &Dialer{ACL: mk(t, nil)}
	c, err := d.DialContext(context.Background(), "tcp", "127.0.0.1:"+port)
	if err != nil {
		t.Fatalf("default loopback dial: %v", err)
	}
	c.Close()
	c, err = d.DialContext(context.Background(), "tcp", "localhost:"+port)
	if err != nil {
		t.Fatalf("default localhost dial: %v", err)
	}
	c.Close()
	// 拒绝列表拦截 IP 字面量与域名解析结果
	d = &Dialer{ACL: mk(t, []string{"127.0.0.0/8", "::1"})}
	if _, err := d.DialContext(context.Background(), "tcp", "127.0.0.1:"+port); !errors.Is(err, ErrDenied) {
		t.Fatalf("literal loopback: %v", err)
	}
	if _, err := d.DialContext(context.Background(), "tcp", "localhost:"+port); !errors.Is(err, ErrDenied) {
		t.Fatalf("localhost must be denied after resolve: %v", err)
	}
	// 地址格式错误
	if _, err := d.DialContext(context.Background(), "tcp", "noport"); err == nil {
		t.Fatal("expected error")
	}
}
