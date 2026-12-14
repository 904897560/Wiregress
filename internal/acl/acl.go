// Package acl 实现出站访问控制：默认拒绝 loopback、本机地址、link-local 等，
// 并支持显式的允许/拒绝 CIDR 列表。域名解析后再逐个 IP 检查，防止绕过。
package acl

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// ErrDenied 表示目标被访问控制拒绝。
var ErrDenied = errors.New("目标地址被访问控制拒绝")

// ACL 的判定顺序：
//  1. 命中 Deny 列表 -> 拒绝
//  2. 命中 Allow 列表 -> 允许（可用来放行默认拒绝的地址段）
//  3. loopback / 未指定 / link-local / 组播 / 本机网卡地址 -> 拒绝
//  4. 其余 -> 允许
type ACL struct {
	allow []netip.Prefix
	deny  []netip.Prefix

	// LocalAddrs 返回本机网卡地址，测试中可替换。
	LocalAddrs func() []netip.Addr

	mu        sync.Mutex
	localTime time.Time
	local     map[netip.Addr]bool
}

// New 用已解析的前缀创建 ACL。
func New(allow, deny []netip.Prefix) *ACL {
	return &ACL{allow: allow, deny: deny, LocalAddrs: systemLocalAddrs}
}

// ParseList 解析 CIDR 或单个 IP 的文本列表；空行和 # 注释会被跳过。
func ParseList(lines []string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	for _, l := range lines {
		if i := strings.IndexByte(l, '#'); i >= 0 {
			l = l[:i]
		}
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		var p netip.Prefix
		var err error
		if strings.Contains(l, "/") {
			p, err = netip.ParsePrefix(l)
		} else {
			var a netip.Addr
			a, err = netip.ParseAddr(l)
			if err == nil {
				p = netip.PrefixFrom(a, a.BitLen())
			}
		}
		if err != nil {
			return nil, fmt.Errorf("无效的 CIDR/IP %q", l)
		}
		out = append(out, normalize(p))
	}
	return out, nil
}

// normalize 把 IPv4-mapped IPv6 前缀转成 IPv4 前缀，并清除主机位。
func normalize(p netip.Prefix) netip.Prefix {
	a := p.Addr()
	if a.Is4In6() && p.Bits() >= 96 {
		return netip.PrefixFrom(a.Unmap(), p.Bits()-96).Masked()
	}
	return p.Masked()
}

func systemLocalAddrs() []netip.Addr {
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil
	}
	var out []netip.Addr
	for _, a := range addrs {
		var ip net.IP
		switch v := a.(type) {
		case *net.IPNet:
			ip = v.IP
		case *net.IPAddr:
			ip = v.IP
		}
		if addr, ok := netip.AddrFromSlice(ip); ok {
			out = append(out, addr.Unmap())
		}
	}
	return out
}

func (a *ACL) isLocal(ip netip.Addr) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.local == nil || time.Since(a.localTime) > 5*time.Second {
		a.local = map[netip.Addr]bool{}
		f := a.LocalAddrs
		if f == nil {
			f = systemLocalAddrs
		}
		for _, l := range f() {
			a.local[l.Unmap().WithZone("")] = true
		}
		a.localTime = time.Now()
	}
	return a.local[ip]
}

func contains(list []netip.Prefix, ip netip.Addr) bool {
	for _, p := range list {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// Check 判断 ip 是否允许访问。
func (a *ACL) Check(ip netip.Addr) error {
	ip = ip.Unmap().WithZone("")
	if !ip.IsValid() {
		return fmt.Errorf("%w: 无效地址", ErrDenied)
	}
	if contains(a.deny, ip) {
		return fmt.Errorf("%w: %s 在拒绝列表中", ErrDenied, ip)
	}
	if contains(a.allow, ip) {
		return nil
	}
	switch {
	case ip.IsLoopback():
		return fmt.Errorf("%w: %s 是 loopback 地址", ErrDenied, ip)
	case ip.IsUnspecified():
		return fmt.Errorf("%w: %s 是未指定地址", ErrDenied, ip)
	case ip.IsLinkLocalUnicast(), ip.IsLinkLocalMulticast(), ip.IsInterfaceLocalMulticast():
		return fmt.Errorf("%w: %s 是 link-local 地址", ErrDenied, ip)
	case ip.IsMulticast():
		return fmt.Errorf("%w: %s 是组播地址", ErrDenied, ip)
	case a.isLocal(ip):
		return fmt.Errorf("%w: %s 是本机地址", ErrDenied, ip)
	}
	return nil
}

// Dialer 在拨号前做 ACL 检查。域名由本机解析，所有解析结果都要过 ACL，
// 然后只用通过检查的 IP 字面量拨号，避免二次解析（DNS rebinding）。
type Dialer struct {
	// ACL 是初始规则；调用过 SetACL 之后以 SetACL 设置的为准。
	ACL      *ACL
	Dialer   *net.Dialer
	Resolver *net.Resolver

	cur atomic.Pointer[ACL]
}

// SetACL 原地替换规则，只影响之后的拨号，可与 DialContext 并发调用。
func (d *Dialer) SetACL(a *ACL) { d.cur.Store(a) }

func (d *Dialer) acl() *ACL {
	if a := d.cur.Load(); a != nil {
		return a
	}
	return d.ACL
}

// DialContext 实现 proxy.Dialer。
func (d *Dialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	nd := d.Dialer
	if nd == nil {
		nd = &net.Dialer{Timeout: 15 * time.Second}
	}

	var candidates []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		candidates = []netip.Addr{ip}
	} else {
		r := d.Resolver
		if r == nil {
			r = net.DefaultResolver
		}
		ips, err := r.LookupNetIP(ctx, "ip", host)
		if err != nil {
			return nil, err
		}
		if len(ips) == 0 {
			return nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true}
		}
		candidates = ips
	}

	rules := d.acl() // 整个拨号过程使用同一份规则
	var allowed []netip.Addr
	var denyErr error
	for _, ip := range candidates {
		if err := rules.Check(ip); err != nil {
			if denyErr == nil {
				denyErr = err
			}
			continue
		}
		allowed = append(allowed, ip.Unmap())
	}
	if len(allowed) == 0 {
		return nil, denyErr
	}

	var lastErr error
	for _, ip := range allowed {
		conn, err := nd.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			break
		}
	}
	return nil, lastErr
}
