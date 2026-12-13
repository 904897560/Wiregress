// Package proxy 放 SOCKS5 与 HTTP 代理共用的小工具。
package proxy

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"errors"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"
)

// Dialer 是代理的出站拨号接口。
type Dialer interface {
	DialContext(ctx context.Context, network, address string) (net.Conn, error)
}

// Logger 是日志接口，*log.Logger 满足它。
type Logger interface {
	Printf(format string, v ...any)
}

// Logf 对 nil Logger 安全。
func Logf(l Logger, format string, v ...any) {
	if l != nil {
		l.Printf(format, v...)
	}
}

// CheckCredentials 用常量时间比较用户名和密码。
func CheckCredentials(wantUser, wantPass, gotUser, gotPass string) bool {
	u := sha256.Sum256([]byte(wantUser))
	gu := sha256.Sum256([]byte(gotUser))
	p := sha256.Sum256([]byte(wantPass))
	gp := sha256.Sum256([]byte(gotPass))
	ok1 := subtle.ConstantTimeCompare(u[:], gu[:])
	ok2 := subtle.ConstantTimeCompare(p[:], gp[:])
	return ok1&ok2 == 1
}

// Counter 统计当前活动连接数。
type Counter struct{ n atomic.Int64 }

// Active 返回当前连接数。
func (c *Counter) Active() int { return int(c.n.Load()) }

type countListener struct {
	net.Listener
	c *Counter
}

type countConn struct {
	net.Conn
	c    *Counter
	once sync.Once
}

func (cc *countConn) Close() error {
	cc.once.Do(func() { cc.c.n.Add(-1) })
	return cc.Conn.Close()
}

func (l *countListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.c.n.Add(1)
	return &countConn{Conn: conn, c: l.c}, nil
}

// CountListener 包装 Listener，使每个被接受的连接计入 c，直到被关闭。
func CountListener(l net.Listener, c *Counter) net.Listener {
	return &countListener{Listener: l, c: c}
}

type closeWriter interface{ CloseWrite() error }

// Relay 在两条连接之间双向转发，两个方向都结束后关闭两端。
// 一个方向正常 EOF 时只半关闭对端；出错时立即关闭两端。
func Relay(a, b net.Conn) {
	done := make(chan struct{}, 2)
	cp := func(dst, src net.Conn) {
		_, err := io.Copy(dst, src)
		if cw, ok := dst.(closeWriter); ok && err == nil {
			_ = cw.CloseWrite()
		} else {
			_ = dst.Close()
			_ = src.Close()
		}
		done <- struct{}{}
	}
	go cp(a, b)
	go cp(b, a)
	<-done
	<-done
	_ = a.Close()
	_ = b.Close()
}

// IsTimeout 判断错误是否为超时。
func IsTimeout(err error) bool {
	var ne net.Error
	return errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout())
}

// ErrText 返回小写的错误文本，用于跨平台粗略分类。
func ErrText(err error) string { return strings.ToLower(err.Error()) }
