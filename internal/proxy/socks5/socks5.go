// Package socks5 实现 RFC1928 的 CONNECT（支持域名/IPv4/IPv6）与 RFC1929 用户名密码认证。
package socks5

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"wiregress/internal/acl"
	"wiregress/internal/proxy"
)

const (
	ver5 = 0x05

	methodNoAuth   = 0x00
	methodUserPass = 0x02
	methodNoAccept = 0xFF

	cmdConnect = 0x01

	atypIPv4   = 0x01
	atypDomain = 0x03
	atypIPv6   = 0x04

	repSucceeded          = 0x00
	repGeneralFailure     = 0x01
	repNotAllowed         = 0x02
	repNetUnreachable     = 0x03
	repHostUnreachable    = 0x04
	repConnRefused        = 0x05
	repTTLExpired         = 0x06
	repCmdNotSupported    = 0x07
	repAddrTypeNotSupport = 0x08
)

// Server 是 SOCKS5 服务。Username 和 Password 都为空时不认证（只接受 NO AUTH），
// 否则要求用户名密码认证（只接受 0x02）。
type Server struct {
	Dialer   proxy.Dialer
	Username string
	Password string
	Log      proxy.Logger

	// HandshakeTimeout 限制握手与请求阶段的时间，默认 15 秒。
	HandshakeTimeout time.Duration

	mu     sync.Mutex
	closed bool
	ls     []net.Listener

	cmu sync.RWMutex // 保护 Username/Password 的运行时替换
}

// SetCredentials 原地替换用户名和密码，只影响之后的握手。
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

// Serve 在 l 上接受连接，直到 l 被关闭。
func (s *Server) Serve(l net.Listener) error {
	if s.Dialer == nil {
		return errors.New("socks5: missing Dialer")
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return net.ErrClosed
	}
	s.ls = append(s.ls, l)
	s.mu.Unlock()
	for {
		c, err := l.Accept()
		if err != nil {
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed || errors.Is(err, net.ErrClosed) {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				time.Sleep(50 * time.Millisecond)
				continue
			}
			return err
		}
		go s.handle(c)
	}
}

// Close 关闭所有监听器（已建立的连接继续直到结束）。
func (s *Server) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for _, l := range s.ls {
		_ = l.Close()
	}
	return nil
}

func (s *Server) handle(c net.Conn) {
	defer c.Close()
	to := s.HandshakeTimeout
	if to == 0 {
		to = 15 * time.Second
	}
	_ = c.SetDeadline(time.Now().Add(to))

	remote := c.RemoteAddr().String()
	if err := s.negotiate(c); err != nil {
		proxy.Logf(s.Log, "socks5 %s: handshake failed: %v", remote, err)
		return
	}
	host, port, err := readRequest(c)
	if err != nil {
		var re *replyError
		if errors.As(err, &re) {
			_ = writeReply(c, re.code)
		}
		proxy.Logf(s.Log, "socks5 %s: invalid request: %v", remote, err)
		return
	}
	target := net.JoinHostPort(host, strconv.Itoa(port))

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	out, err := s.Dialer.DialContext(ctx, "tcp", target)
	cancel()
	if err != nil {
		code := replyCode(err)
		_ = writeReply(c, code)
		proxy.Logf(s.Log, "socks5 %s -> %s: dial failed: %v", remote, target, err)
		return
	}
	defer out.Close()
	if err := writeReplyAddr(c, out.LocalAddr()); err != nil {
		return
	}
	_ = c.SetDeadline(time.Time{})
	proxy.Logf(s.Log, "socks5 %s -> %s", remote, target)
	proxy.Relay(c, out)
}

func (s *Server) negotiate(c net.Conn) error {
	var hdr [2]byte
	if _, err := io.ReadFull(c, hdr[:]); err != nil {
		return err
	}
	if hdr[0] != ver5 {
		return fmt.Errorf("unsupported version %d", hdr[0])
	}
	methods := make([]byte, hdr[1])
	if _, err := io.ReadFull(c, methods); err != nil {
		return err
	}
	// 只要配置了用户名或密码任一项就要求认证（偏向安全；Validate 已保证两者同时填写或同时留空）。
	wantUser, wantPass := s.credentials()
	want := byte(methodNoAuth)
	if wantUser != "" || wantPass != "" {
		want = methodUserPass
	}
	ok := false
	for _, m := range methods {
		if m == want {
			ok = true
		}
	}
	if !ok {
		_, _ = c.Write([]byte{ver5, methodNoAccept})
		if want == methodUserPass {
			return errors.New("client did not offer username/password auth")
		}
		return errors.New("client did not offer no-auth method")
	}
	if _, err := c.Write([]byte{ver5, want}); err != nil {
		return err
	}
	if want == methodNoAuth {
		return nil
	}

	// RFC1929
	var v [2]byte
	if _, err := io.ReadFull(c, v[:1]); err != nil {
		return err
	}
	if v[0] != 0x01 {
		return errors.New("invalid auth subnegotiation version")
	}
	user, err := readLV(c)
	if err != nil {
		return err
	}
	pass, err := readLV(c)
	if err != nil {
		return err
	}
	if !proxy.CheckCredentials(wantUser, wantPass, string(user), string(pass)) {
		_, _ = c.Write([]byte{0x01, 0x01})
		return errors.New("invalid username or password")
	}
	_, err = c.Write([]byte{0x01, 0x00})
	return err
}

func readLV(r io.Reader) ([]byte, error) {
	var l [1]byte
	if _, err := io.ReadFull(r, l[:]); err != nil {
		return nil, err
	}
	b := make([]byte, l[0])
	if _, err := io.ReadFull(r, b); err != nil {
		return nil, err
	}
	return b, nil
}

type replyError struct {
	code byte
	msg  string
}

func (e *replyError) Error() string { return e.msg }

func readRequest(r io.Reader) (host string, port int, err error) {
	var h [4]byte
	if _, err = io.ReadFull(r, h[:]); err != nil {
		return
	}
	if h[0] != ver5 {
		return "", 0, &replyError{repGeneralFailure, "invalid request version"}
	}
	if h[1] != cmdConnect {
		return "", 0, &replyError{repCmdNotSupported, fmt.Sprintf("unsupported command %d", h[1])}
	}
	switch h[3] {
	case atypIPv4:
		var b [4]byte
		if _, err = io.ReadFull(r, b[:]); err != nil {
			return
		}
		host = net.IP(b[:]).String()
	case atypIPv6:
		var b [16]byte
		if _, err = io.ReadFull(r, b[:]); err != nil {
			return
		}
		host = net.IP(b[:]).String()
	case atypDomain:
		var b []byte
		if b, err = readLV(r); err != nil {
			return
		}
		if len(b) == 0 {
			return "", 0, &replyError{repGeneralFailure, "empty domain name"}
		}
		host = string(b)
	default:
		return "", 0, &replyError{repAddrTypeNotSupport, fmt.Sprintf("unsupported address type %d", h[3])}
	}
	var p [2]byte
	if _, err = io.ReadFull(r, p[:]); err != nil {
		return
	}
	port = int(p[0])<<8 | int(p[1])
	if port == 0 {
		return "", 0, &replyError{repGeneralFailure, "port is 0"}
	}
	return host, port, nil
}

func writeReply(w io.Writer, code byte) error {
	_, err := w.Write([]byte{ver5, code, 0, atypIPv4, 0, 0, 0, 0, 0, 0})
	return err
}

func writeReplyAddr(w io.Writer, a net.Addr) error {
	ta, ok := a.(*net.TCPAddr)
	if !ok {
		return writeReply(w, repSucceeded)
	}
	buf := []byte{ver5, repSucceeded, 0}
	if ip4 := ta.IP.To4(); ip4 != nil {
		buf = append(buf, atypIPv4)
		buf = append(buf, ip4...)
	} else {
		buf = append(buf, atypIPv6)
		buf = append(buf, ta.IP.To16()...)
	}
	buf = append(buf, byte(ta.Port>>8), byte(ta.Port))
	_, err := w.Write(buf)
	return err
}

// replyCode 把拨号错误映射成 SOCKS5 回复码。
// Windows 与类 Unix 的 errno 不同，所以同时看错误文本。
func replyCode(err error) byte {
	if errors.Is(err, acl.ErrDenied) {
		return repNotAllowed
	}
	if proxy.IsTimeout(err) {
		return repTTLExpired
	}
	var dns *net.DNSError
	if errors.As(err, &dns) {
		return repHostUnreachable
	}
	t := proxy.ErrText(err)
	switch {
	case strings.Contains(t, "refused"), strings.Contains(t, "actively refused"):
		return repConnRefused
	case strings.Contains(t, "network is unreachable"):
		return repNetUnreachable
	case strings.Contains(t, "no route to host"), strings.Contains(t, "host is unreachable"), strings.Contains(t, "no such host"):
		return repHostUnreachable
	}
	return repGeneralFailure
}
