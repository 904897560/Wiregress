// Package httpproxy 实现支持 CONNECT 和普通 http:// 转发的 HTTP 代理，使用 Basic 认证。
package httpproxy

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"wiregress/internal/acl"
	"wiregress/internal/proxy"
)

// Server 是 HTTP 代理。Username 和 Password 都为空时不认证，否则要求 Basic 代理认证。
type Server struct {
	Dialer   proxy.Dialer
	Username string
	Password string
	Log      proxy.Logger

	once sync.Once
	srv  *http.Server
	tr   *http.Transport

	cmu sync.RWMutex // 保护 Username/Password 的运行时替换
}

// SetCredentials 原地替换用户名和密码，只影响之后的请求。
func (s *Server) SetCredentials(user, pass string) {
	s.cmu.Lock()
	s.Username, s.Password = user, pass
	s.cmu.Unlock()
}

func (s *Server) credentials() (user, pass string) {
	s.cmu.RLock()
	defer s.cmu.RUnlock()
	return s.Username, s.Password
}

// Serve 在 l 上提供服务，直到 Close。
func (s *Server) Serve(l net.Listener) error {
	if s.Dialer == nil {
		return errors.New("httpproxy: missing Dialer")
	}
	s.setup()
	err := s.srv.Serve(l)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// setup 懒初始化。同一个 Server 可以在多个监听器（如 IPv4 与 IPv6 隧道地址）上 Serve。
func (s *Server) setup() {
	s.once.Do(func() {
		s.tr = &http.Transport{
			Proxy: nil, // 不再套代理，直接走 Windows 本机网络
			DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
				return s.Dialer.DialContext(ctx, network, addr)
			},
			DisableCompression:    true,
			MaxIdleConns:          64,
			IdleConnTimeout:       30 * time.Second,
			ResponseHeaderTimeout: 60 * time.Second,
		}
		s.srv = &http.Server{
			Handler:           http.HandlerFunc(s.serveHTTP),
			ReadHeaderTimeout: 15 * time.Second,
			IdleTimeout:       60 * time.Second,
		}
	})
}

// Close 关闭监听器和空闲连接；已被 CONNECT 劫持的隧道不受影响，直到其结束。
func (s *Server) Close() error {
	s.setup()
	s.tr.CloseIdleConnections()
	return s.srv.Close()
}

func (s *Server) authorized(r *http.Request) bool {
	wantUser, wantPass := s.credentials()
	if wantUser == "" && wantPass == "" {
		return true // 未启用认证
	}
	h := r.Header.Get("Proxy-Authorization")
	const prefix = "basic "
	if len(h) < len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return false
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(h[len(prefix):]))
	if err != nil {
		return false
	}
	user, pass, ok := strings.Cut(string(raw), ":")
	if !ok {
		return false
	}
	return proxy.CheckCredentials(wantUser, wantPass, user, pass)
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		proxy.Logf(s.Log, "http %s: authentication failed", r.RemoteAddr)
		w.Header().Set("Proxy-Authenticate", `Basic realm="Wiregress"`)
		w.Header().Set("Connection", "close")
		http.Error(w, "需要代理认证", http.StatusProxyAuthRequired)
		return
	}
	if r.Method == http.MethodConnect {
		s.handleConnect(w, r)
		return
	}
	s.handlePlain(w, r)
}

func dialStatus(err error) int {
	switch {
	case errors.Is(err, acl.ErrDenied):
		return http.StatusForbidden
	case proxy.IsTimeout(err):
		return http.StatusGatewayTimeout
	}
	return http.StatusBadGateway
}

func (s *Server) handleConnect(w http.ResponseWriter, r *http.Request) {
	target := r.Host
	if target == "" {
		target = r.URL.Host
	}
	if _, _, err := net.SplitHostPort(target); err != nil {
		target = net.JoinHostPort(strings.Trim(target, "[]"), "443")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	out, err := s.Dialer.DialContext(ctx, "tcp", target)
	cancel()
	if err != nil {
		proxy.Logf(s.Log, "http %s CONNECT %s: dial failed: %v", r.RemoteAddr, target, err)
		http.Error(w, "无法连接目标: "+shortErr(err), dialStatus(err))
		return
	}
	hj, ok := w.(http.Hijacker)
	if !ok {
		out.Close()
		http.Error(w, "不支持连接劫持", http.StatusInternalServerError)
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		out.Close()
		return
	}
	_ = conn.SetDeadline(time.Time{})
	if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
		conn.Close()
		out.Close()
		return
	}
	// 客户端可能在收到 200 前就发出了数据，已被 bufio 读走，需要先转交。
	if n := rw.Reader.Buffered(); n > 0 {
		buf, _ := rw.Reader.Peek(n)
		if _, err := out.Write(buf); err != nil {
			conn.Close()
			out.Close()
			return
		}
	}
	proxy.Logf(s.Log, "http %s CONNECT %s", r.RemoteAddr, target)
	proxy.Relay(conn, out)
}

var hopHeaders = []string{
	"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate",
	"Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade",
}

func removeHopHeaders(h http.Header) {
	for _, v := range h["Connection"] {
		for _, f := range strings.Split(v, ",") {
			if f = strings.TrimSpace(f); f != "" {
				h.Del(f)
			}
		}
	}
	for _, k := range hopHeaders {
		h.Del(k)
	}
}

func (s *Server) handlePlain(w http.ResponseWriter, r *http.Request) {
	if !r.URL.IsAbs() || r.URL.Host == "" {
		http.Error(w, "这是代理端口，请求必须使用绝对 URI", http.StatusBadRequest)
		return
	}
	if r.URL.Scheme != "http" {
		http.Error(w, "普通转发只支持 http://，https 请使用 CONNECT", http.StatusBadRequest)
		return
	}
	out := r.Clone(r.Context())
	out.RequestURI = ""
	out.Close = false
	removeHopHeaders(out.Header)
	if _, ok := out.Header["User-Agent"]; !ok {
		out.Header["User-Agent"] = []string{""} // 阻止 Go 自动加默认 UA
	}

	resp, err := s.tr.RoundTrip(out)
	if err != nil {
		proxy.Logf(s.Log, "http %s %s %s: forward failed: %v", r.RemoteAddr, r.Method, r.URL.Host, err)
		http.Error(w, "转发失败: "+shortErr(err), dialStatus(err))
		return
	}
	defer resp.Body.Close()
	removeHopHeaders(resp.Header)
	for k, vs := range resp.Header {
		for _, v := range vs {
			w.Header().Add(k, v)
		}
	}
	w.WriteHeader(resp.StatusCode)
	fl, _ := w.(http.Flusher)
	buf := make([]byte, 32*1024)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			if fl != nil {
				fl.Flush()
			}
		}
		if rerr != nil {
			return
		}
	}
}

func shortErr(err error) string {
	if errors.Is(err, acl.ErrDenied) {
		return err.Error()
	}
	return "目标不可达"
}
