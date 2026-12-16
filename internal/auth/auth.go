// Package auth 放远程管理和 Telnet Shell 共用的 PresharedKey 认证：
// 从 WireGuard 配置取 PSK 集合、常数时间校验，以及按 IP 的登录失败限速。
package auth

import (
	"crypto/subtle"
	"encoding/base64"
	"strings"
	"sync"
	"time"

	"wiregress/internal/wgconf"
)

// 限速参数：同一 IP 在 FailWindow 内失败 MaxFails 次后锁定 Lockout。
const (
	FailWindow = time.Minute
	MaxFails   = 5
	Lockout    = 5 * time.Minute
)

// PSKSet 返回 WireGuard 配置里所有 [Peer] 的 PresharedKey（解码后的 32 字节）。
// 配置无法解析或没有 PSK 时返回 nil。
func PSKSet(wgconfig string) [][]byte {
	cfg, err := wgconf.Parse(wgconfig)
	if err != nil {
		return nil
	}
	var out [][]byte
	for _, p := range cfg.Peers {
		if p.PresharedKey == "" {
			continue
		}
		b, err := base64.StdEncoding.DecodeString(p.PresharedKey)
		if err == nil && len(b) == 32 {
			out = append(out, b)
		}
	}
	return out
}

// VerifyPSK 把输入去空白后按 base64 解码为 32 字节，与每个 PSK 做常数时间比较，不提前退出。
func VerifyPSK(input string, psks [][]byte) bool {
	in, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(input), ""))
	valid := err == nil && len(in) == 32
	if !valid {
		in = make([]byte, 32)
	}
	match := 0
	for _, p := range psks {
		match |= subtle.ConstantTimeCompare(in, p)
	}
	return valid && match == 1
}

type ipState struct {
	fails       []time.Time
	lockedUntil time.Time
}

// Limiter 按 IP 限制登录失败次数。时间由调用者传入，便于测试。零值不可用，用 NewLimiter 创建。
// 远程管理和 Telnet Shell 共用同一个实例，所以任一入口被锁定后另一个入口也会拒绝该 IP。
type Limiter struct {
	mu  sync.Mutex
	ips map[string]*ipState
}

// NewLimiter 创建 Limiter。
func NewLimiter() *Limiter { return &Limiter{ips: map[string]*ipState{}} }

func recent(fails []time.Time, now time.Time) bool {
	for _, t := range fails {
		if now.Sub(t) < FailWindow {
			return true
		}
	}
	return false
}

// prune 清理已无意义的记录。调用者需持有 l.mu。
func (l *Limiter) prune(now time.Time) {
	for k, st := range l.ips {
		if !now.Before(st.lockedUntil) && !recent(st.fails, now) {
			delete(l.ips, k)
		}
	}
}

// Locked 报告 ip 在 now 时是否处于锁定期。
func (l *Limiter) Locked(ip string, now time.Time) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune(now)
	st := l.ips[ip]
	return st != nil && now.Before(st.lockedUntil)
}

// Fail 记录一次失败。本次失败使 ip 进入锁定时返回 true。
func (l *Limiter) Fail(ip string, now time.Time) (lockedNow bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune(now)
	st := l.ips[ip]
	if st == nil {
		st = &ipState{}
		l.ips[ip] = st
	}
	kept := st.fails[:0]
	for _, t := range st.fails {
		if now.Sub(t) < FailWindow {
			kept = append(kept, t)
		}
	}
	st.fails = append(kept, now)
	if len(st.fails) >= MaxFails {
		st.lockedUntil = now.Add(Lockout)
		st.fails = nil
		return true
	}
	return false
}

// Success 清除 ip 的失败记录和锁定。
func (l *Limiter) Success(ip string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.ips, ip)
}
