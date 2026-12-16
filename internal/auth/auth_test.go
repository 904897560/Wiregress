package auth

import (
	"bytes"
	"encoding/base64"
	"strings"
	"testing"
	"time"
)

func key(b byte) string { return base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{b}, 32)) }

func wg(psks ...byte) string {
	s := "[Interface]\nPrivateKey = " + key(1) + "\nAddress = 10.0.0.2/32\n"
	for i, p := range psks {
		s += "[Peer]\nPublicKey = " + key(byte(100+i)) + "\n"
		if p != 0 {
			s += "PresharedKey = " + key(p) + "\n"
		}
		s += "Endpoint = 1.2.3." + string(rune('1'+i)) + ":51820\nAllowedIPs = 10.0.0." + string(rune('0'+i)) + "/32\n"
	}
	return s
}

func TestPSKSet(t *testing.T) {
	if got := PSKSet(wg(5, 0, 6)); len(got) != 2 || !bytes.Equal(got[0], bytes.Repeat([]byte{5}, 32)) || !bytes.Equal(got[1], bytes.Repeat([]byte{6}, 32)) {
		t.Fatalf("PSKSet = %x", got)
	}
	if got := PSKSet(wg(0)); len(got) != 0 {
		t.Fatalf("没有 PSK 时应为空: %x", got)
	}
	if got := PSKSet("not a config"); got != nil {
		t.Fatalf("无法解析时应为 nil: %x", got)
	}
	if got := PSKSet(""); got != nil {
		t.Fatalf("空配置应为 nil: %x", got)
	}
}

func TestVerifyPSK(t *testing.T) {
	psks := PSKSet(wg(5, 6))
	for _, tt := range []struct {
		name, in string
		want     bool
	}{
		{"first", key(5), true},
		{"second", key(6), true},
		{"wrong", key(7), false},
		{"empty", "", false},
		{"surrounding space", "  " + key(5) + "\r\n", true},
		{"embedded whitespace", key(5)[:20] + " \t" + key(5)[20:], true},
		{"not base64", "%%%%", false},
		{"short key", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{5}, 16)), false},
		{"long key", base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{5}, 33)), false},
		{"prefix only", key(5)[:10], false},
		{"lowercase variant", strings.ToLower(key(5)), false},
	} {
		if got := VerifyPSK(tt.in, psks); got != tt.want {
			t.Errorf("%s: VerifyPSK = %v，期望 %v", tt.name, got, tt.want)
		}
	}
	if VerifyPSK(key(5), nil) {
		t.Error("没有 PSK 时不能通过")
	}
	// 全零的输入不能匹配（无效输入用全零占位比较）。
	if VerifyPSK("not base64", [][]byte{make([]byte, 32)}) {
		t.Error("无效输入不能匹配全零 PSK")
	}
}

func TestLimiterLockAndRecover(t *testing.T) {
	l := NewLimiter()
	now := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	ip := "10.8.0.9"
	for i := 0; i < MaxFails-1; i++ {
		if l.Fail(ip, now) {
			t.Fatalf("第 %d 次失败不应锁定", i+1)
		}
		now = now.Add(time.Second)
		if l.Locked(ip, now) {
			t.Fatal("未达上限不应锁定")
		}
	}
	if !l.Fail(ip, now) {
		t.Fatal("第 5 次失败应进入锁定")
	}
	if !l.Locked(ip, now) {
		t.Fatal("应处于锁定")
	}
	if l.Locked("10.8.0.10", now) {
		t.Fatal("其他 IP 不受影响")
	}
	if !l.Locked(ip, now.Add(Lockout-time.Second)) {
		t.Fatal("锁定期内应保持")
	}
	if l.Locked(ip, now.Add(Lockout)) {
		t.Fatal("锁定期满应恢复")
	}
	// 恢复后重新计数
	later := now.Add(Lockout + time.Second)
	for i := 0; i < MaxFails-1; i++ {
		if l.Fail(ip, later) {
			t.Fatal("恢复后应重新计数")
		}
	}
}

func TestLimiterWindow(t *testing.T) {
	l := NewLimiter()
	now := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	ip := "1.2.3.4"
	for i := 0; i < MaxFails-1; i++ {
		l.Fail(ip, now)
	}
	// 窗口过后，之前的失败不再计数。
	now = now.Add(FailWindow + time.Second)
	if l.Fail(ip, now) {
		t.Fatal("窗口外的失败不应累计")
	}
	if l.Locked(ip, now) {
		t.Fatal("不应锁定")
	}
}

func TestLimiterSuccessClears(t *testing.T) {
	l := NewLimiter()
	now := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	ip := "1.2.3.4"
	for i := 0; i < MaxFails-1; i++ {
		l.Fail(ip, now)
	}
	l.Success(ip)
	for i := 0; i < MaxFails-1; i++ {
		if l.Fail(ip, now) {
			t.Fatal("Success 之后应重新计数")
		}
	}
	// 锁定后 Success 也会解除（登录成功只可能发生在未锁定时，这里只验证状态被清除）
	l.Fail(ip, now)
	if !l.Locked(ip, now) {
		t.Fatal("应锁定")
	}
	l.Success(ip)
	if l.Locked(ip, now) {
		t.Fatal("Success 应清除锁定")
	}
}

func TestLimiterPrunesStale(t *testing.T) {
	l := NewLimiter()
	now := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	for i := 0; i < 50; i++ {
		l.Fail(string(rune('a'+i%26))+string(rune('a'+i/26)), now)
	}
	l.Locked("x", now.Add(time.Hour))
	l.mu.Lock()
	n := len(l.ips)
	l.mu.Unlock()
	if n != 0 {
		t.Fatalf("过期记录应被清理: %d", n)
	}
}

func TestLimiterConcurrent(t *testing.T) {
	l := NewLimiter()
	now := time.Now()
	done := make(chan struct{})
	for i := 0; i < 8; i++ {
		go func() {
			for j := 0; j < 200; j++ {
				l.Fail("ip", now)
				l.Locked("ip", now)
				if j%50 == 0 {
					l.Success("ip")
				}
			}
			done <- struct{}{}
		}()
	}
	for i := 0; i < 8; i++ {
		<-done
	}
}
