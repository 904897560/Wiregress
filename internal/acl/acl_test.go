package acl

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"testing"
)

func mk(t *testing.T, allow, deny []string) *ACL {
	t.Helper()
	al, err := ParseList(allow)
	if err != nil {
		t.Fatal(err)
	}
	dl, err := ParseList(deny)
	if err != nil {
		t.Fatal(err)
	}
	a := New(al, dl)
	a.LocalAddrs = func() []netip.Addr { return []netip.Addr{netip.MustParseAddr("192.168.1.10")} }
	return a
}

func TestDefaults(t *testing.T) {
	a := mk(t, nil, nil)
	denied := []string{
		"127.0.0.1", "127.8.9.10", "::1", "0.0.0.0", "::",
		"169.254.1.1", "fe80::1", "224.0.0.1", "ff02::1",
		"192.168.1.10",     // 本机网卡地址
		"::ffff:127.0.0.1", // IPv4-mapped 绕过
		"::ffff:192.168.1.10",
	}
	for _, s := range denied {
		err := a.Check(netip.MustParseAddr(s))
		if !errors.Is(err, ErrDenied) {
			t.Errorf("%s should be denied, err=%v", s, err)
		}
	}
	for _, s := range []string{"8.8.8.8", "10.1.2.3", "192.168.1.11", "2001:db8::1"} {
		if err := a.Check(netip.MustParseAddr(s)); err != nil {
			t.Errorf("%s should be allowed: %v", s, err)
		}
	}
}

func TestAllowAndDeny(t *testing.T) {
	a := mk(t, []string{"127.0.0.1", "# note", ""}, []string{"10.0.0.0/8", "127.0.0.1/32"})
	// Deny 优先于 Allow
	if err := a.Check(netip.MustParseAddr("127.0.0.1")); !errors.Is(err, ErrDenied) {
		t.Fatalf("deny must win: %v", err)
	}
	if err := a.Check(netip.MustParseAddr("10.2.3.4")); !errors.Is(err, ErrDenied) {
		t.Fatalf("10/8 should be denied: %v", err)
	}

	b := mk(t, []string{"127.0.0.0/8", "192.168.1.10"}, nil)
	for _, s := range []string{"127.0.0.1", "::ffff:127.0.0.1", "192.168.1.10"} {
		if err := b.Check(netip.MustParseAddr(s)); err != nil {
			t.Errorf("%s should be explicitly allowed: %v", s, err)
		}
	}
	// 放行 127/8 不影响 ::1
	if err := b.Check(netip.MustParseAddr("::1")); err == nil {
		t.Error("::1 should still be denied")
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

	// 默认拒绝：IP 字面量
	d := &Dialer{ACL: mk(t, nil, nil)}
	if _, err := d.DialContext(context.Background(), "tcp", "127.0.0.1:"+port); !errors.Is(err, ErrDenied) {
		t.Fatalf("literal loopback: %v", err)
	}
	// 默认拒绝：域名解析后检查（localhost -> 127.0.0.1 / ::1）
	if _, err := d.DialContext(context.Background(), "tcp", "localhost:"+port); !errors.Is(err, ErrDenied) {
		t.Fatalf("localhost must be denied after resolve: %v", err)
	}
	// 显式放行
	d = &Dialer{ACL: mk(t, []string{"127.0.0.0/8"}, nil)}
	c, err := d.DialContext(context.Background(), "tcp", "127.0.0.1:"+port)
	if err != nil {
		t.Fatalf("allowed dial: %v", err)
	}
	c.Close()
	c, err = d.DialContext(context.Background(), "tcp", "localhost:"+port)
	if err != nil {
		t.Fatalf("allowed localhost dial: %v", err)
	}
	c.Close()
	// 地址格式错误
	if _, err := d.DialContext(context.Background(), "tcp", "noport"); err == nil {
		t.Fatal("expected error")
	}
}
