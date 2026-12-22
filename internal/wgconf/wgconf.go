// Package wgconf 解析标准 wg-quick 配置，并生成 wireguard-go 的 IpcSet(UAPI) 文本。
package wgconf

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"time"
)

// DefaultMTU 是未指定 MTU 时使用的值。
const DefaultMTU = 1420

// Config 是解析后的 wg-quick 配置。
type Config struct {
	PrivateKey string // base64
	Addresses  []netip.Prefix
	DNS        []netip.Addr
	MTU        int // 0 表示使用默认值
	ListenPort int
	Peers      []Peer
	// Warnings 记录被忽略的字段（如 PostUp、Table）。
	Warnings []string
}

// Peer 对应 [Peer] 段。
type Peer struct {
	PublicKey           string // base64
	PresharedKey        string // base64，可为空
	Endpoint            string // host:port，可为空
	AllowedIPs          []netip.Prefix
	PersistentKeepalive int
}

// EffectiveMTU 返回实际使用的 MTU。
func (c *Config) EffectiveMTU() int {
	if c.MTU <= 0 {
		return DefaultMTU
	}
	return c.MTU
}

// ignoredKeys 是 wg-quick 特有、对用户态实现无意义的 Interface 键。
var ignoredKeys = map[string]bool{
	"table": true, "preup": true, "postup": true, "predown": true,
	"postdown": true, "saveconfig": true, "fwmark": true,
}

// Parse 解析 wg-quick 文本。
func Parse(text string) (*Config, error) {
	cfg := &Config{}
	const (
		secNone = iota
		secInterface
		secPeer
	)
	section := secNone
	var cur *Peer
	seenInterface := false
	warned := map[string]bool{}

	flushPeer := func() error {
		if cur == nil {
			return nil
		}
		if cur.PublicKey == "" {
			return errors.New("[Peer] 缺少 PublicKey")
		}
		cfg.Peers = append(cfg.Peers, *cur)
		cur = nil
		return nil
	}

	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i, raw := range lines {
		lineNo := i + 1
		line := raw
		if idx := strings.IndexByte(line, '#'); idx >= 0 {
			line = line[:idx]
		}
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") {
			if !strings.HasSuffix(line, "]") {
				return nil, fmt.Errorf("第 %d 行: 段名格式错误", lineNo)
			}
			name := strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
			switch name {
			case "interface":
				if seenInterface {
					return nil, fmt.Errorf("第 %d 行: 只允许一个 [Interface]", lineNo)
				}
				seenInterface = true
				if err := flushPeer(); err != nil {
					return nil, err
				}
				section = secInterface
			case "peer":
				if err := flushPeer(); err != nil {
					return nil, err
				}
				section = secPeer
				cur = &Peer{}
			default:
				return nil, fmt.Errorf("第 %d 行: 未知段 %q", lineNo, name)
			}
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq < 0 {
			return nil, fmt.Errorf("第 %d 行: 缺少 '='", lineNo)
		}
		key := strings.ToLower(strings.TrimSpace(line[:eq]))
		val := strings.TrimSpace(line[eq+1:])
		switch section {
		case secNone:
			return nil, fmt.Errorf("第 %d 行: 键值出现在任何段之前", lineNo)
		case secInterface:
			if err := parseInterfaceKey(cfg, key, val, warned); err != nil {
				return nil, fmt.Errorf("第 %d 行: %w", lineNo, err)
			}
		case secPeer:
			if err := parsePeerKey(cur, key, val, warned, cfg); err != nil {
				return nil, fmt.Errorf("第 %d 行: %w", lineNo, err)
			}
		}
	}
	if err := flushPeer(); err != nil {
		return nil, err
	}
	if !seenInterface {
		return nil, errors.New("缺少 [Interface]")
	}
	if cfg.PrivateKey == "" {
		return nil, errors.New("[Interface] 缺少 PrivateKey")
	}
	if len(cfg.Addresses) == 0 {
		return nil, errors.New("[Interface] 缺少 Address")
	}
	if len(cfg.Peers) == 0 {
		return nil, errors.New("缺少 [Peer]")
	}
	return cfg, nil
}

func parseInterfaceKey(cfg *Config, key, val string, warned map[string]bool) error {
	switch key {
	case "privatekey":
		if err := checkKey(val); err != nil {
			return fmt.Errorf("PrivateKey 无效: %w", err)
		}
		cfg.PrivateKey = val
	case "address":
		for _, s := range splitList(val) {
			p, err := parsePrefixOrAddr(s)
			if err != nil {
				return fmt.Errorf("Address %q 无效: %w", s, err)
			}
			cfg.Addresses = append(cfg.Addresses, p)
		}
	case "dns":
		for _, s := range splitList(val) {
			// DNS 行里可能混有搜索域，忽略非 IP 项。
			if a, err := netip.ParseAddr(s); err == nil {
				cfg.DNS = append(cfg.DNS, a.Unmap())
			}
		}
	case "mtu":
		n, err := strconv.Atoi(val)
		if err != nil || n < 576 || n > 65535 {
			return fmt.Errorf("MTU %q 无效（范围 576-65535）", val)
		}
		cfg.MTU = n
	case "listenport":
		n, err := strconv.Atoi(val)
		if err != nil || n < 0 || n > 65535 {
			return fmt.Errorf("ListenPort %q 无效", val)
		}
		cfg.ListenPort = n
	default:
		warn(cfg, warned, key, ignoredKeys[key])
	}
	return nil
}

func parsePeerKey(p *Peer, key, val string, warned map[string]bool, cfg *Config) error {
	switch key {
	case "publickey":
		if err := checkKey(val); err != nil {
			return fmt.Errorf("PublicKey 无效: %w", err)
		}
		p.PublicKey = val
	case "presharedkey":
		if err := checkKey(val); err != nil {
			return fmt.Errorf("PresharedKey 无效: %w", err)
		}
		p.PresharedKey = val
	case "endpoint":
		if _, _, err := SplitEndpoint(val); err != nil {
			return err
		}
		p.Endpoint = val
	case "allowedips":
		for _, s := range splitList(val) {
			pf, err := parsePrefixOrAddr(s)
			if err != nil {
				return fmt.Errorf("AllowedIPs %q 无效: %w", s, err)
			}
			p.AllowedIPs = append(p.AllowedIPs, pf.Masked())
		}
	case "persistentkeepalive":
		if strings.EqualFold(val, "off") {
			p.PersistentKeepalive = 0
			return nil
		}
		n, err := strconv.Atoi(val)
		if err != nil || n < 0 || n > 65535 {
			return fmt.Errorf("PersistentKeepalive %q 无效", val)
		}
		p.PersistentKeepalive = n
	default:
		warn(cfg, warned, key, false)
	}
	return nil
}

func warn(cfg *Config, warned map[string]bool, key string, known bool) {
	if warned[key] {
		return
	}
	warned[key] = true
	if known {
		cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("ignored %s (not needed in user-space mode)", key))
	} else {
		cfg.Warnings = append(cfg.Warnings, fmt.Sprintf("ignored unknown field %s", key))
	}
}

func splitList(s string) []string {
	var out []string
	for _, f := range strings.Split(s, ",") {
		f = strings.TrimSpace(f)
		if f != "" {
			out = append(out, f)
		}
	}
	return out
}

func parsePrefixOrAddr(s string) (netip.Prefix, error) {
	if strings.Contains(s, "/") {
		return netip.ParsePrefix(s)
	}
	a, err := netip.ParseAddr(s)
	if err != nil {
		return netip.Prefix{}, err
	}
	return netip.PrefixFrom(a, a.BitLen()), nil
}

func checkKey(s string) error {
	b, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return errors.New("不是合法的 base64")
	}
	if len(b) != 32 {
		return fmt.Errorf("长度应为 32 字节，实际 %d", len(b))
	}
	return nil
}

// KeyToHex 把 base64 密钥转成 IpcSet 使用的 hex。
func KeyToHex(b64 string) (string, error) {
	b, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		return "", err
	}
	if len(b) != 32 {
		return "", fmt.Errorf("密钥长度应为 32 字节，实际 %d", len(b))
	}
	return hex.EncodeToString(b), nil
}

// SplitEndpoint 拆分 host:port（支持 [v6]:port）。
func SplitEndpoint(s string) (host string, port int, err error) {
	h, p, err := net.SplitHostPort(s)
	if err != nil {
		return "", 0, fmt.Errorf("Endpoint %q 格式应为 host:port", s)
	}
	n, err := strconv.Atoi(p)
	if err != nil || n < 1 || n > 65535 {
		return "", 0, fmt.Errorf("Endpoint %q 端口无效", s)
	}
	if h == "" {
		return "", 0, fmt.Errorf("Endpoint %q 主机为空", s)
	}
	return h, n, nil
}

// Resolver 把域名解析成单个 IP。
type Resolver func(ctx context.Context, host string) (netip.Addr, error)

// SystemResolver 使用系统解析器，优先返回 IPv4。
func SystemResolver(ctx context.Context, host string) (netip.Addr, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return netip.Addr{}, err
	}
	if len(addrs) == 0 {
		return netip.Addr{}, fmt.Errorf("域名 %s 没有解析结果", host)
	}
	sort.SliceStable(addrs, func(i, j int) bool { return addrs[i].Unmap().Is4() && !addrs[j].Unmap().Is4() })
	return addrs[0].Unmap(), nil
}

// UAPI 生成 IpcSet 文本。Endpoint 为域名时通过 resolve 先解析；resolve 为 nil 时使用系统解析器。
func (c *Config) UAPI(ctx context.Context, resolve Resolver) (string, error) {
	if resolve == nil {
		resolve = SystemResolver
	}
	var b strings.Builder
	priv, err := KeyToHex(c.PrivateKey)
	if err != nil {
		return "", fmt.Errorf("PrivateKey: %w", err)
	}
	fmt.Fprintf(&b, "private_key=%s\n", priv)
	if c.ListenPort > 0 {
		fmt.Fprintf(&b, "listen_port=%d\n", c.ListenPort)
	}
	b.WriteString("replace_peers=true\n")
	for i, p := range c.Peers {
		pub, err := KeyToHex(p.PublicKey)
		if err != nil {
			return "", fmt.Errorf("peer %d PublicKey: %w", i+1, err)
		}
		fmt.Fprintf(&b, "public_key=%s\n", pub)
		if p.PresharedKey != "" {
			psk, err := KeyToHex(p.PresharedKey)
			if err != nil {
				return "", fmt.Errorf("peer %d PresharedKey: %w", i+1, err)
			}
			fmt.Fprintf(&b, "preshared_key=%s\n", psk)
		}
		if p.Endpoint != "" {
			host, port, err := SplitEndpoint(p.Endpoint)
			if err != nil {
				return "", err
			}
			var ap netip.AddrPort
			if ip, perr := netip.ParseAddr(host); perr == nil {
				ap = netip.AddrPortFrom(ip.Unmap(), uint16(port))
			} else {
				ip, rerr := resolve(ctx, host)
				if rerr != nil {
					return "", fmt.Errorf("解析 Endpoint 域名 %s 失败: %w", host, rerr)
				}
				ap = netip.AddrPortFrom(ip, uint16(port))
			}
			fmt.Fprintf(&b, "endpoint=%s\n", ap)
		}
		if p.PersistentKeepalive > 0 {
			fmt.Fprintf(&b, "persistent_keepalive_interval=%d\n", p.PersistentKeepalive)
		}
		b.WriteString("replace_allowed_ips=true\n")
		for _, ip := range p.AllowedIPs {
			fmt.Fprintf(&b, "allowed_ip=%s\n", ip)
		}
	}
	return b.String(), nil
}

// ListenAddrs 返回 Interface Address 中的 IP（不含掩码）。
func (c *Config) ListenAddrs() []netip.Addr {
	out := make([]netip.Addr, 0, len(c.Addresses))
	for _, p := range c.Addresses {
		out = append(out, p.Addr().Unmap())
	}
	return out
}

// 用于配置页回显的占位符：保存时若仍为该值，则沿用已保存的密钥。
const Unchanged = "<unchanged>"

// MaskSecrets 把文本中的 PrivateKey / PresharedKey 值替换为占位符。
func MaskSecrets(text string) string {
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for i, l := range lines {
		if k, _, ok := keyOfLine(l); ok && (k == "privatekey" || k == "presharedkey") {
			lines[i] = l[:strings.IndexByte(l, '=')+1] + " " + Unchanged
		}
	}
	return strings.Join(lines, "\n")
}

// RestoreSecrets 把 newText 中的占位符还原为 oldText 里的真实值。
// PresharedKey 按 [Peer] 的出现顺序对应。
func RestoreSecrets(newText, oldText string) (string, error) {
	old, err := secretsOf(oldText)
	if err != nil {
		old = secrets{}
	}
	lines := strings.Split(strings.ReplaceAll(newText, "\r\n", "\n"), "\n")
	peer := -1
	for i, l := range lines {
		clean := strings.TrimSpace(stripComment(l))
		if strings.HasPrefix(clean, "[") {
			if strings.EqualFold(clean, "[peer]") {
				peer++
			}
			continue
		}
		k, v, ok := keyOfLine(l)
		if !ok || v != Unchanged {
			continue
		}
		prefix := l[:strings.IndexByte(l, '=')+1] + " "
		switch k {
		case "privatekey":
			if old.private == "" {
				return "", errors.New("PrivateKey 没有已保存的值，请重新填写")
			}
			lines[i] = prefix + old.private
		case "presharedkey":
			if peer < 0 || peer >= len(old.psk) || old.psk[peer] == "" {
				return "", errors.New("PresharedKey 没有已保存的值，请重新填写")
			}
			lines[i] = prefix + old.psk[peer]
		}
	}
	return strings.Join(lines, "\n"), nil
}

type secrets struct {
	private string
	psk     []string // 按 peer 顺序，没有则为空串
}

func secretsOf(text string) (secrets, error) {
	var s secrets
	peer := -1
	for _, l := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		clean := strings.TrimSpace(stripComment(l))
		if strings.HasPrefix(clean, "[") {
			if strings.EqualFold(clean, "[peer]") {
				peer++
				s.psk = append(s.psk, "")
			}
			continue
		}
		k, v, ok := keyOfLine(l)
		if !ok {
			continue
		}
		switch k {
		case "privatekey":
			s.private = v
		case "presharedkey":
			if peer >= 0 {
				s.psk[peer] = v
			}
		}
	}
	return s, nil
}

func stripComment(l string) string {
	if i := strings.IndexByte(l, '#'); i >= 0 {
		return l[:i]
	}
	return l
}

func keyOfLine(l string) (key, val string, ok bool) {
	l = stripComment(l)
	eq := strings.IndexByte(l, '=')
	if eq < 0 {
		return "", "", false
	}
	return strings.ToLower(strings.TrimSpace(l[:eq])), strings.TrimSpace(l[eq+1:]), true
}
