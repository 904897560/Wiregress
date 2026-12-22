package ui

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"wiregress/internal/auth"
	"wiregress/internal/proxy"
)

// 远程管理的认证参数。
const (
	sessionCookie = "wiregress_session"
	sessionIdle   = 12 * time.Hour // 空闲超过它会话失效，每次有效请求刷新
)

type session struct{ last time.Time }

// remoteAuth 保存远程模式的会话（只在内存里）。登录失败限速在 App.Limiter 里，与 Telnet Shell 共用。
type remoteAuth struct {
	mu       sync.Mutex
	sessions map[string]*session
	fp       string // sessions 对应的 PSK 集合指纹
	warned   bool   // 已经记过“没有 PSK”的日志
}

func newRemoteAuth() *remoteAuth {
	return &remoteAuth{sessions: map[string]*session{}}
}

// NewRemoteWeb 创建远程管理页面。它与本机配置页使用同一套路由，但不带 token，
// 通过 Handler 挂到 service.Service.AdminHandler 上，要求用 WireGuard 配置里的 PresharedKey 登录。
func NewRemoteWeb(app *App) *Web {
	return &Web{app: app, remote: true, auth: newRemoteAuth(), now: time.Now}
}

// Handler 返回可以挂到 http.Server 上的处理器。
func (w *Web) Handler() http.Handler { return http.HandlerFunc(w.route) }

// pskFingerprint 返回 PSK 集合的指纹，与顺序和重复无关。
func pskFingerprint(psks [][]byte) string {
	keys := make([]string, 0, len(psks))
	for _, p := range psks {
		keys = append(keys, string(p))
	}
	sort.Strings(keys)
	h := sha256.New()
	prev := ""
	for i, k := range keys {
		if i > 0 && k == prev {
			continue
		}
		prev = k
		h.Write([]byte(k))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func (w *Web) logf(format string, args ...any) { proxy.Logf(w.app.Logger, format, args...) }

func remoteIP(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return h
}

// currentPSKs 返回当前配置的 PSK 集合；没有时按需记一条日志（只记一次，直到又有 PSK）。
func (w *Web) currentPSKs() [][]byte {
	psks := auth.PSKSet(w.app.Settings().WGConfig)
	a := w.auth
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(psks) == 0 {
		if !a.warned {
			a.warned = true
			w.logf("remote admin: no PresharedKey configured, remote login disabled")
		}
	} else {
		a.warned = false
	}
	return psks
}

// syncFingerprint 在 PSK 集合变化时清空所有会话。调用方需持有 a.mu。
func (a *remoteAuth) syncFingerprint(fp string) {
	if fp != a.fp {
		a.sessions = map[string]*session{}
		a.fp = fp
	}
}

// loggedIn 判断请求是否带有有效会话，并刷新它的空闲时间。
func (w *Web) loggedIn(r *http.Request) bool {
	c, err := r.Cookie(sessionCookie)
	if err != nil || c.Value == "" {
		return false
	}
	fp := pskFingerprint(auth.PSKSet(w.app.Settings().WGConfig))
	now := w.now()
	a := w.auth
	a.mu.Lock()
	defer a.mu.Unlock()
	a.syncFingerprint(fp)
	s, ok := a.sessions[c.Value]
	if !ok {
		return false
	}
	if now.Sub(s.last) > sessionIdle {
		delete(a.sessions, c.Value)
		return false
	}
	s.last = now
	return true
}

func (w *Web) handleAuth(rw http.ResponseWriter, r *http.Request) {
	writeJSON(rw, 200, map[string]any{
		"logged_in":     w.loggedIn(r),
		"psk_available": len(w.currentPSKs()) > 0,
	})
}

func (w *Web) handleLogin(rw http.ResponseWriter, r *http.Request) {
	ip := remoteIP(r)
	now := w.now()
	a := w.auth
	limiter := w.app.Limiter

	if limiter.Locked(ip, now) {
		w.logf("remote admin: %s login rejected (locked out)", ip)
		writeJSON(rw, http.StatusTooManyRequests, map[string]any{"ok": false, "error": "失败次数过多，已锁定，请稍后再试"})
		return
	}

	psks := w.currentPSKs()
	if len(psks) == 0 {
		w.logf("remote admin: %s login rejected (no PresharedKey configured)", ip)
		writeJSON(rw, http.StatusForbidden, map[string]any{"ok": false, "error": "当前 WireGuard 配置没有 PresharedKey，无法远程登录"})
		return
	}
	var d struct {
		PSK string `json:"psk"`
	}
	if err := json.NewDecoder(r.Body).Decode(&d); err != nil {
		writeJSON(rw, 400, map[string]any{"ok": false, "error": "请求格式错误"})
		return
	}
	if !auth.VerifyPSK(d.PSK, psks) {
		lockedNow := limiter.Fail(ip, now)
		w.logf("remote admin: %s login failed", ip)
		if lockedNow {
			w.logf("remote admin: %s too many failed logins, locked for %v", ip, auth.Lockout)
		}
		writeJSON(rw, http.StatusUnauthorized, map[string]any{"ok": false, "error": "PresharedKey 不正确"})
		return
	}

	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		writeJSON(rw, 500, map[string]any{"ok": false, "error": "生成会话失败"})
		return
	}
	token := hex.EncodeToString(buf)
	fp := pskFingerprint(psks)
	limiter.Success(ip)
	a.mu.Lock()
	a.syncFingerprint(fp)
	for k, s := range a.sessions { // 顺便清理过期会话
		if now.Sub(s.last) > sessionIdle {
			delete(a.sessions, k)
		}
	}
	a.sessions[token] = &session{last: now}
	a.mu.Unlock()
	http.SetCookie(rw, &http.Cookie{
		Name: sessionCookie, Value: token, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
	w.logf("remote admin: %s login succeeded", ip)
	writeJSON(rw, 200, map[string]any{"ok": true})
}

func (w *Web) handleLogout(rw http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(sessionCookie); err == nil {
		w.auth.mu.Lock()
		delete(w.auth.sessions, c.Value)
		w.auth.mu.Unlock()
	}
	http.SetCookie(rw, &http.Cookie{
		Name: sessionCookie, Value: "", Path: "/", MaxAge: -1,
		HttpOnly: true, SameSite: http.SameSiteStrictMode,
	})
	w.logf("remote admin: %s logged out", remoteIP(r))
	writeJSON(rw, 200, map[string]any{"ok": true})
}

// routeRemote 处理远程模式的请求：Host 必须是请求实际到达的本地地址，
// POST 要求 JSON 和同源 Origin，未登录时只开放登录相关的几个入口。
func (w *Web) routeRemote(rw http.ResponseWriter, r *http.Request) {
	la, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if la == nil || r.Host != la.String() {
		http.Error(rw, "forbidden", http.StatusForbidden)
		return
	}
	sub := strings.TrimPrefix(r.URL.Path, "/")
	if r.Method == http.MethodPost {
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			http.Error(rw, "content-type must be application/json", http.StatusUnsupportedMediaType)
			return
		}
		o := r.Header.Get("Origin")
		if u, err := url.Parse(o); o == "" || err != nil || u.Host != r.Host {
			http.Error(rw, "bad origin", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(rw, r.Body, 1<<20)
	}

	switch {
	case r.Method == http.MethodGet && (sub == "" || sub == "favicon.png"):
		w.dispatch(rw, r, sub)
		return
	case r.Method == http.MethodGet && sub == "api/auth":
		w.handleAuth(rw, r)
		return
	case r.Method == http.MethodPost && sub == "api/login":
		w.handleLogin(rw, r)
		return
	}
	if !w.loggedIn(r) {
		writeJSON(rw, http.StatusUnauthorized, map[string]any{"ok": false, "error": "未登录"})
		return
	}
	if r.Method == http.MethodPost {
		if sub == "api/logout" {
			w.handleLogout(rw, r)
			return
		}
		w.logf("remote admin: %s requested %s", remoteIP(r), sub)
	}
	w.dispatch(rw, r, sub)
}
