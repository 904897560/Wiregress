package wgconf

import (
	"context"
	"encoding/base64"
	"errors"
	"net/netip"
	"strings"
	"testing"
)

func key(b byte) string {
	k := make([]byte, 32)
	for i := range k {
		k[i] = b
	}
	return base64.StdEncoding.EncodeToString(k)
}

func sample() string {
	return `
# comment
[Interface]
PrivateKey = ` + key(1) + `
Address = 10.8.0.2/24, fd00::2/64
DNS = 1.1.1.1, 8.8.8.8, example.lan
MTU = 1380
PostUp = iptables -A FORWARD -i %i -j ACCEPT
Table = off

[Peer]
PublicKey = ` + key(2) + `
PresharedKey = ` + key(3) + `
Endpoint = vpn.example.com:51820
AllowedIPs = 10.8.0.0/24, 192.168.1.5
PersistentKeepalive = 25

[Peer]
PublicKey = ` + key(4) + `
Endpoint = [2001:db8::1]:51821
AllowedIPs = 10.9.0.1/16
`
}

func TestParse(t *testing.T) {
	c, err := Parse(sample())
	if err != nil {
		t.Fatal(err)
	}
	if c.PrivateKey != key(1) || c.MTU != 1380 || c.EffectiveMTU() != 1380 {
		t.Fatalf("interface wrong: %+v", c)
	}
	if len(c.Addresses) != 2 || c.Addresses[0] != netip.MustParsePrefix("10.8.0.2/24") {
		t.Fatalf("addresses: %v", c.Addresses)
	}
	if len(c.DNS) != 2 {
		t.Fatalf("dns should skip search domain: %v", c.DNS)
	}
	if len(c.Peers) != 2 {
		t.Fatalf("peers: %d", len(c.Peers))
	}
	p := c.Peers[0]
	if p.PresharedKey != key(3) || p.Endpoint != "vpn.example.com:51820" || p.PersistentKeepalive != 25 {
		t.Fatalf("peer0: %+v", p)
	}
	if p.AllowedIPs[1] != netip.MustParsePrefix("192.168.1.5/32") {
		t.Fatalf("bare ip should be /32: %v", p.AllowedIPs)
	}
	if c.Peers[1].AllowedIPs[0] != netip.MustParsePrefix("10.9.0.0/16") {
		t.Fatalf("allowed ips should be masked: %v", c.Peers[1].AllowedIPs)
	}
	if len(c.Warnings) != 2 {
		t.Fatalf("warnings: %v", c.Warnings)
	}
}

func TestDefaultMTU(t *testing.T) {
	c, err := Parse("[Interface]\nPrivateKey=" + key(1) + "\nAddress=10.0.0.2/32\n[Peer]\nPublicKey=" + key(2) + "\n")
	if err != nil {
		t.Fatal(err)
	}
	if c.EffectiveMTU() != 1420 {
		t.Fatalf("mtu=%d", c.EffectiveMTU())
	}
}

func TestParseErrors(t *testing.T) {
	good := sample()
	cases := map[string]string{
		"no interface":   "[Peer]\nPublicKey=" + key(2),
		"no peer":        "[Interface]\nPrivateKey=" + key(1) + "\nAddress=10.0.0.2/32",
		"no address":     "[Interface]\nPrivateKey=" + key(1) + "\n[Peer]\nPublicKey=" + key(2),
		"no privatekey":  "[Interface]\nAddress=10.0.0.2/32\n[Peer]\nPublicKey=" + key(2),
		"bad key":        strings.Replace(good, key(1), "abc", 1),
		"short key":      strings.Replace(good, key(1), base64.StdEncoding.EncodeToString([]byte("short")), 1),
		"bad endpoint":   strings.Replace(good, "vpn.example.com:51820", "vpn.example.com", 1),
		"bad port":       strings.Replace(good, "vpn.example.com:51820", "vpn.example.com:99999", 1),
		"bad mtu":        strings.Replace(good, "1380", "10", 1),
		"bad address":    strings.Replace(good, "10.8.0.2/24", "nonsense", 1),
		"bad allowed":    strings.Replace(good, "192.168.1.5", "300.1.1.1", 1),
		"two interface":  good + "\n[Interface]\n",
		"unknown sect":   "[Foo]\n",
		"no equals":      "[Interface]\nfoo\n",
		"before section": "PrivateKey=" + key(1) + "\n",
		"peer no pub":    "[Interface]\nPrivateKey=" + key(1) + "\nAddress=10.0.0.2/32\n[Peer]\nEndpoint=1.2.3.4:5\n",
	}
	for name, text := range cases {
		if _, err := Parse(text); err == nil {
			t.Errorf("%s: expected error", name)
		}
	}
}

func TestUAPI(t *testing.T) {
	c, err := Parse(sample())
	if err != nil {
		t.Fatal(err)
	}
	var asked []string
	res := func(_ context.Context, host string) (netip.Addr, error) {
		asked = append(asked, host)
		return netip.MustParseAddr("203.0.113.9"), nil
	}
	out, err := c.UAPI(context.Background(), res)
	if err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0] != "vpn.example.com" {
		t.Fatalf("resolver calls: %v", asked)
	}
	hex1 := strings.Repeat("01", 32)
	for _, want := range []string{
		"private_key=" + hex1 + "\n",
		"replace_peers=true\n",
		"public_key=" + strings.Repeat("02", 32) + "\n",
		"preshared_key=" + strings.Repeat("03", 32) + "\n",
		"endpoint=203.0.113.9:51820\n",
		"persistent_keepalive_interval=25\n",
		"allowed_ip=10.8.0.0/24\n",
		"allowed_ip=192.168.1.5/32\n",
		"endpoint=[2001:db8::1]:51821\n",
		"allowed_ip=10.9.0.0/16\n",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, c.PrivateKey) {
		t.Error("base64 key must not appear")
	}
}

func TestUAPIResolveFail(t *testing.T) {
	c, _ := Parse(sample())
	_, err := c.UAPI(context.Background(), func(context.Context, string) (netip.Addr, error) {
		return netip.Addr{}, errors.New("nxdomain")
	})
	if err == nil || !strings.Contains(err.Error(), "nxdomain") {
		t.Fatalf("err=%v", err)
	}
}

func TestMaskRestore(t *testing.T) {
	orig := sample()
	masked := MaskSecrets(orig)
	if strings.Contains(masked, key(1)) || strings.Contains(masked, key(3)) {
		t.Fatalf("secrets leaked:\n%s", masked)
	}
	if !strings.Contains(masked, key(2)) {
		t.Fatal("public key must stay")
	}
	restored, err := RestoreSecrets(masked, orig)
	if err != nil {
		t.Fatal(err)
	}
	c, err := Parse(restored)
	if err != nil {
		t.Fatal(err)
	}
	if c.PrivateKey != key(1) || c.Peers[0].PresharedKey != key(3) || c.Peers[1].PresharedKey != "" {
		t.Fatalf("restore wrong: %+v", c)
	}
	// 没有旧值时必须报错，而不是写入占位符。
	if _, err := RestoreSecrets(masked, ""); err == nil {
		t.Fatal("expected error without old secrets")
	}
	// 新输入的真实密钥保持不变。
	fresh := strings.Replace(masked, "PrivateKey = "+Unchanged, "PrivateKey = "+key(9), 1)
	r2, err := RestoreSecrets(fresh, orig)
	if err != nil || !strings.Contains(r2, key(9)) {
		t.Fatalf("fresh key lost: %v", err)
	}
}
