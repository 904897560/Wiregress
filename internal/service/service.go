// Package service 把隧道、ACL、SOCKS5 和 HTTP 代理组合成一个可启停的服务。
package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"wiregress/internal/acl"
	"wiregress/internal/config"
	"wiregress/internal/console"
	"wiregress/internal/proxy"
	"wiregress/internal/proxy/httpproxy"
	"wiregress/internal/proxy/socks5"
	"wiregress/internal/tunnel"
	"wiregress/internal/wgconf"
)

// Status 是对外展示的运行状态。
type Status struct {
	Running       bool
	LastHandshake time.Time
	RxBytes       uint64
	TxBytes       uint64
	Conns         int
	Listen        []string // 如 "10.8.0.2:1080 (SOCKS5)"
	Consoles      []console.Status
	AdminListen   []string // 远程管理页面地址，如 "http://10.8.0.4:9090/"
}

// Service 管理一次连接的完整生命周期。
type Service struct {
	// Resolver 用于解析 Endpoint 域名，nil 表示系统解析器（测试可替换）。
	Resolver wgconf.Resolver
	// SerialOpener 打开串口，nil 表示真实实现（测试可替换）。
	SerialOpener console.Opener
	// SerialLister 列出系统串口，nil 表示真实实现（测试可替换）。
	SerialLister console.Lister
	// AdminHandler 是远程管理页面的处理器。remote_admin 开启且它非 nil 时，
	// Start 会在隧道 IP 的 remote_admin_port 上提供它。
	AdminHandler http.Handler

	log   proxy.Logger
	conns proxy.Counter

	mu          sync.Mutex
	tun         *tunnel.Tunnel
	socks       *socks5.Server
	httpd       *httpproxy.Server
	admin       *http.Server
	hubs        []*console.Hub
	listen      []string
	adminListen []string
	ls          []net.Listener
}

// ListSerialPorts 列出系统串口，使用注入的 SerialLister（没有则用真实实现）。
func (s *Service) ListSerialPorts() ([]console.PortInfo, error) {
	if s.SerialLister != nil {
		return s.SerialLister()
	}
	return console.ListPorts()
}

// New 创建 Service。log 可为 nil。
func New(log proxy.Logger) *Service { return &Service{log: log} }

// Start 按设置启动隧道和两个代理。已在运行时返回错误。
func (s *Service) Start(ctx context.Context, set *config.Settings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tun != nil {
		return errors.New("已经在运行")
	}
	if err := set.Validate(); err != nil {
		return err
	}
	if set.WGConfig == "" {
		return errors.New("尚未导入 WireGuard 配置")
	}
	cfg, err := wgconf.Parse(set.WGConfig)
	if err != nil {
		return err
	}
	a, err := set.ACL()
	if err != nil {
		return err
	}
	for _, w := range cfg.Warnings {
		proxy.Logf(s.log, "配置提示: %s", w)
	}

	tun := tunnel.New(s.log)
	if err := tun.Start(ctx, cfg, s.Resolver); err != nil {
		return err
	}
	tnet := tun.Net()

	dialer := &acl.Dialer{ACL: a, Dialer: &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}}
	socks := &socks5.Server{Dialer: dialer, Username: set.Username, Password: set.Password, Log: s.log}
	httpd := &httpproxy.Server{Dialer: dialer, Username: set.Username, Password: set.Password, Log: s.log}

	var ls []net.Listener
	var desc []string
	var hubs []*console.Hub
	var admin *http.Server
	fail := func(err error) error {
		if admin != nil {
			admin.Close()
		}
		for _, l := range ls {
			l.Close()
		}
		for _, h := range hubs {
			h.Close()
		}
		socks.Close()
		httpd.Close()
		tun.Stop()
		return err
	}
	for _, ip := range cfg.ListenAddrs() {
		for _, p := range []struct {
			port int
			name string
			srv  interface{ Serve(net.Listener) error }
		}{
			{set.SocksPort, "SOCKS5", socks},
			{set.HTTPPort, "HTTP", httpd},
		} {
			gl, err := tnet.ListenTCP(&net.TCPAddr{IP: ip.AsSlice(), Port: p.port})
			if err != nil {
				return fail(fmt.Errorf("在隧道地址 %s:%d 监听 %s 失败: %w", ip, p.port, p.name, err))
			}
			l := proxy.CountListener(gl, &s.conns)
			ls = append(ls, l)
			addr := netip.AddrPortFrom(ip, uint16(p.port)).String()
			desc = append(desc, fmt.Sprintf("%s (%s)", addr, p.name))
			srv, name := p.srv, p.name
			go func() {
				if err := srv.Serve(l); err != nil {
					proxy.Logf(s.log, "%s 服务退出: %v", name, err)
				}
			}()
		}
	}

	// Console 映射：只监听隧道 IP，不受出站 ACL 约束，不做认证。
	open := s.SerialOpener
	if open == nil {
		open = console.OpenSerial
	}
	var consoleDesc []string
	for _, m := range set.Consoles {
		if !m.Enabled {
			continue
		}
		hub := console.NewHub(m.Port, console.Params{Baud: m.Baud, DataBits: m.DataBits, Parity: m.Parity, StopBits: m.StopBits}, open, s.log)
		hubs = append(hubs, hub)
		for _, ip := range cfg.ListenAddrs() {
			gl, err := tnet.ListenTCP(&net.TCPAddr{IP: ip.AsSlice(), Port: m.TCPPort})
			if err != nil {
				return fail(fmt.Errorf("在隧道地址 %s:%d 监听 Console %s 失败: %w", ip, m.TCPPort, m.Port, err))
			}
			ls = append(ls, gl)
			addr := netip.AddrPortFrom(ip, uint16(m.TCPPort)).String()
			hub.Listen = append(hub.Listen, addr)
			consoleDesc = append(consoleDesc, fmt.Sprintf("%s (Console %s)", addr, m.Port))
			name := m.Port
			go func() {
				if err := hub.Serve(gl); err != nil {
					proxy.Logf(s.log, "Console %s 服务退出: %v", name, err)
				}
			}()
		}
	}

	// 远程管理：只监听隧道 IP，不受出站 ACL 约束；认证由 AdminHandler 负责。
	var adminDesc []string
	if set.RemoteAdmin && s.AdminHandler != nil {
		admin = &http.Server{
			Handler:           s.AdminHandler,
			ReadHeaderTimeout: 10 * time.Second,
			ReadTimeout:       30 * time.Second,
			WriteTimeout:      60 * time.Second,
			IdleTimeout:       2 * time.Minute,
			MaxHeaderBytes:    64 << 10,
		}
		for _, ip := range cfg.ListenAddrs() {
			gl, err := tnet.ListenTCP(&net.TCPAddr{IP: ip.AsSlice(), Port: set.RemoteAdminPort})
			if err != nil {
				return fail(fmt.Errorf("在隧道地址 %s:%d 监听远程管理失败: %w", ip, set.RemoteAdminPort, err))
			}
			ls = append(ls, gl)
			adminDesc = append(adminDesc, "http://"+netip.AddrPortFrom(ip, uint16(set.RemoteAdminPort)).String()+"/")
			go func() {
				if err := admin.Serve(gl); err != nil && !errors.Is(err, http.ErrServerClosed) {
					proxy.Logf(s.log, "远程管理服务退出: %v", err)
				}
			}()
		}
	}

	s.tun, s.socks, s.httpd, s.admin, s.hubs, s.ls, s.listen, s.adminListen = tun, socks, httpd, admin, hubs, ls, desc, adminDesc
	proxy.Logf(s.log, "已连接，代理监听: %v", desc)
	if len(consoleDesc) > 0 {
		proxy.Logf(s.log, "Console 监听: %v", consoleDesc)
	}
	if len(adminDesc) > 0 {
		proxy.Logf(s.log, "远程管理监听: %v", adminDesc)
	}
	return nil
}

// Stop 停止代理和隧道，可重复调用。
func (s *Service) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tun == nil {
		return
	}
	if s.admin != nil {
		s.admin.Close()
	}
	for _, l := range s.ls {
		l.Close()
	}
	for _, h := range s.hubs {
		h.Close() // 断开所有 console 连接并关闭串口
	}
	s.socks.Close()
	s.httpd.Close()
	s.tun.Stop() // 关闭 netstack 会使其中所有连接失效
	s.tun, s.socks, s.httpd, s.admin, s.hubs, s.ls, s.listen, s.adminListen = nil, nil, nil, nil, nil, nil, nil, nil
	proxy.Logf(s.log, "已断开")
}

// Running 返回是否在运行。
func (s *Service) Running() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tun != nil
}

// Tunnel 返回当前隧道（未运行为 nil），主要供测试使用。
func (s *Service) Tunnel() *tunnel.Tunnel {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tun
}

// Status 返回状态快照。
func (s *Service) Status() Status {
	s.mu.Lock()
	tun := s.tun
	listen := append([]string(nil), s.listen...)
	hubs := append([]*console.Hub(nil), s.hubs...)
	adminListen := append([]string(nil), s.adminListen...)
	s.mu.Unlock()
	if tun == nil {
		return Status{}
	}
	consoles := make([]console.Status, 0, len(hubs))
	for _, h := range hubs {
		consoles = append(consoles, h.Status())
	}
	ts := tun.Status()
	return Status{
		Running:       true,
		LastHandshake: ts.LastHandshake,
		RxBytes:       ts.RxBytes,
		TxBytes:       ts.TxBytes,
		Conns:         s.conns.Active(),
		Listen:        listen,
		Consoles:      consoles,
		AdminListen:   adminListen,
	}
}

// ProxyURLs 返回给用户参考的代理地址，不含密码。
func ProxyURLs(set *config.Settings, ip netip.Addr) (socks, http string) {
	h := ip.String()
	if ip.Is6() {
		h = "[" + h + "]"
	}
	userinfo := ""
	if set.Username != "" {
		userinfo = set.Username + "@"
	}
	return "socks5h://" + userinfo + h + ":" + strconv.Itoa(set.SocksPort),
		"http://" + userinfo + h + ":" + strconv.Itoa(set.HTTPPort)
}
