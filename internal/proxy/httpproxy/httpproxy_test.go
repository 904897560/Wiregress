package httpproxy

import (
	"bufio"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"wiregress/internal/acl"
	"wiregress/internal/proxy"
)

type plainDialer struct{}

func (plainDialer) DialContext(ctx context.Context, n, a string) (net.Conn, error) {
	var d net.Dialer
	return d.DialContext(ctx, n, a)
}

type denyDialer struct{}

func (denyDialer) DialContext(ctx context.Context, n, a string) (net.Conn, error) {
	return nil, acl.ErrDenied
}

func start(t *testing.T, d proxy.Dialer) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Dialer: d, Username: "u", Password: "p"}
	go s.Serve(l)
	t.Cleanup(func() { s.Close() })
	return l.Addr().String()
}

func client(proxyAddr, user, pass string, tlsCfg *tls.Config) *http.Client {
	u := &url.URL{Scheme: "http", Host: proxyAddr}
	if user != "" {
		u.User = url.UserPassword(user, pass)
	}
	return &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(u), TLSClientConfig: tlsCfg}}
}

func TestPlainForward(t *testing.T) {
	var gotUA, gotAuth string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		gotAuth = r.Header.Get("Proxy-Authorization")
		w.Header().Set("X-Test", "1")
		io.WriteString(w, "hello "+r.URL.Path)
	}))
	defer ts.Close()
	addr := start(t, plainDialer{})

	resp, err := client(addr, "u", "p", nil).Get(ts.URL + "/abc")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != "hello /abc" || resp.Header.Get("X-Test") != "1" {
		t.Fatalf("resp %d %q", resp.StatusCode, b)
	}
	if gotAuth != "" {
		t.Fatal("Proxy-Authorization must not be forwarded")
	}
	_ = gotUA
}

func TestAuthRequired(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer ts.Close()
	addr := start(t, plainDialer{})

	for _, c := range []*http.Client{
		client(addr, "", "", nil),
		client(addr, "u", "bad", nil),
		client(addr, "bad", "p", nil),
	} {
		resp, err := c.Get(ts.URL)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusProxyAuthRequired {
			t.Fatalf("status=%d, want 407", resp.StatusCode)
		}
	}
}

func TestConnectTLS(t *testing.T) {
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "secure")
	}))
	defer ts.Close()
	addr := start(t, plainDialer{})

	c := client(addr, "u", "p", ts.Client().Transport.(*http.Transport).TLSClientConfig)
	resp, err := c.Get(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "secure" {
		t.Fatalf("body %q", b)
	}

	// 认证失败：CONNECT 返回 407，客户端报错
	if _, err := client(addr, "u", "nope", ts.Client().Transport.(*http.Transport).TLSClientConfig).Get(ts.URL); err == nil {
		t.Fatal("expected error with bad credentials")
	}
}

func rawConnect(t *testing.T, addr, target, authHdr string) (*http.Response, net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	req := "CONNECT " + target + " HTTP/1.1\r\nHost: " + target + "\r\n"
	if authHdr != "" {
		req += "Proxy-Authorization: " + authHdr + "\r\n"
	}
	io := c
	io.Write([]byte(req + "\r\n"))
	br := bufio.NewReader(c)
	resp, err := http.ReadResponse(br, &http.Request{Method: "CONNECT"})
	if err != nil {
		t.Fatal(err)
	}
	return resp, c, br
}

func TestConnectRaw(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "raw") }))
	defer ts.Close()
	addr := start(t, plainDialer{})
	host := strings.TrimPrefix(ts.URL, "http://")

	resp, _, _ := rawConnect(t, addr, host, "")
	if resp.StatusCode != 407 {
		t.Fatalf("no auth: %d", resp.StatusCode)
	}

	resp, c, br := rawConnect(t, addr, host, "Basic dTpw") // u:p
	defer c.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("status %d", resp.StatusCode)
	}
	c.Write([]byte("GET / HTTP/1.1\r\nHost: x\r\nConnection: close\r\n\r\n"))
	r2, err := http.ReadResponse(br, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r2.Body)
	if string(b) != "raw" {
		t.Fatalf("body %q", b)
	}
}

func TestACLDenied(t *testing.T) {
	addr := start(t, denyDialer{})
	resp, c, _ := rawConnect(t, addr, "127.0.0.1:80", "Basic dTpw")
	c.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("CONNECT status=%d, want 403", resp.StatusCode)
	}
	r, err := client(addr, "u", "p", nil).Get("http://127.0.0.1:1/")
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if r.StatusCode != http.StatusForbidden {
		t.Fatalf("plain status=%d, want 403", r.StatusCode)
	}
}

func TestRelativeRequestRejected(t *testing.T) {
	addr := start(t, plainDialer{})
	req, _ := http.NewRequest("GET", "http://"+addr+"/x", nil)
	req.SetBasicAuth("u", "p")
	req.Header.Set("Proxy-Authorization", "Basic dTpw")
	resp, err := http.DefaultTransport.(*http.Transport).Clone().RoundTrip(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("status=%d", resp.StatusCode)
	}
}

func TestNoAuthMode(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Dialer: plainDialer{}}
	go s.Serve(l)
	t.Cleanup(func() { s.Close() })
	addr := l.Addr().String()

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "open") }))
	defer ts.Close()
	resp, err := client(addr, "", "", nil).Get(ts.URL)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != "open" {
		t.Fatalf("plain: %d %q", resp.StatusCode, b)
	}

	tls := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "secure") }))
	defer tls.Close()
	resp, err = client(addr, "", "", tls.Client().Transport.(*http.Transport).TLSClientConfig).Get(tls.URL)
	if err != nil {
		t.Fatal(err)
	}
	b, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "secure" {
		t.Fatalf("connect: %q", b)
	}
}
