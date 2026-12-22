// Package service 把隧道、ACL、SOCKS5 和 HTTP 代理组合成一个可启停的服务。
package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.zx2c4.com/wireguard/tun/netstack"

	"wiregress/internal/acl"
	"wiregress/internal/auth"
	"wiregress/internal/config"
	"wiregress/internal/console"
	"wiregress/internal/proxy"
	"wiregress/internal/proxy/httpproxy"
	"wiregress/internal/proxy/socks5"
	"wiregress/internal/shell"
	"wiregress/internal/tunnel"
	"wiregress/internal/wgconf"
)

// consoleChangedMsg 在映射配置被修改而断开会话时发给客户端。
const consoleChangedMsg = "\r\nWiregress: 映射配置已修改，连接已断开\r\n"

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
	FTP           FTPStatus
	HTTPFiles     HTTPFilesStatus
	Shell         ShellStatus
}

// HTTPFilesStatus 是 HTTP 文件服务的运行状态。
type HTTPFilesStatus struct {
	Listen    []string // 如 "10.8.0.2:8000 (HTTP Files)"
	LastError string   // 最近一次监听或热更新失败的原因
}

// ShellStatus 是 Telnet Shell 的运行状态。
type ShellStatus struct {
	Listen    []string // 如 "10.8.0.2:2323 (Shell)"
	Sessions  int      // 当前连接数（含尚未登录的）
	LastError string
}

// FTPStatus 是 FTP 服务器的运行状态。
type FTPStatus struct {
	Listen    []string // 如 "10.8.0.2:21 (FTP)"
	Conns     int
	LastError string // 最近一次 FTP 监听或热更新失败的原因
}

// listener 是 Service 持有的一个监听器；关闭它不影响已经接受的连接。
type listener struct {
	l      net.Listener
	closed atomic.Bool // 主动关闭后，Serve 的退出不再当作错误记录
}

func (x *listener) close() {
	x.closed.Store(true)
	_ = x.l.Close()
}

func closeAll(ls []*listener) {
	for _, x := range ls {
		x.close()
	}
}

// consoleEntry 是一个启用的 Console 映射在运行时的状态。监听器归 Service 所有，
// 连接交给当前的 Hub；TCP 端口不变而其他字段变化时，只替换 Hub，监听器保持绑定。
type consoleEntry struct {
	m   config.ConsoleMapping
	hub atomic.Pointer[console.Hub]
	ls  []*listener
}

func (e *consoleEntry) close(msg string) {
	closeAll(e.ls)
	if h := e.hub.Load(); msg != "" {
		h.Shutdown(msg)
	} else {
		h.Close()
	}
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
	// ExeDir 是 exe 所在目录：FTP 根目录为空时使用它，其中的 *.conf 文件在 FTP 里隐藏。
	// 为空时 FTP 不隐藏任何文件，且必须显式设置根目录。
	ExeDir string
	// Limiter 是 Telnet Shell 登录失败限速器，应与远程管理共用同一个实例；nil 表示不限速。
	Limiter *auth.Limiter
	// Spawner 创建 shell 进程，nil 表示真实实现（Windows 上是 ConPTY，测试可替换）。
	Spawner shell.Spawner

	log   proxy.Logger
	conns proxy.Counter

	// mu 让 Start、Stop、Apply 互斥，也让 Status 看不到更新到一半的状态。
	mu       sync.Mutex
	tun      *tunnel.Tunnel
	tnet     *netstack.Net
	cfg      *wgconf.Config
	applied  *config.Settings // 最近一次成功应用的设置（副本）
	rules    *acl.ACL         // 当前生效的 ACL
	dialer   *acl.Dialer
	socks    *socks5.Server
	httpd    *httpproxy.Server
	admin    *http.Server
	socksLs  []*listener
	httpLs   []*listener
	adminLs  []*listener
	consoles []*consoleEntry
	ftp      *ftpState
	httpf    *httpState
	shell    *shellEntry

	ftpErr   atomic.Pointer[string] // 最近一次 FTP 失败的原因，nil 表示没有
	httpErr  atomic.Pointer[string] // HTTP 文件服务
	shellErr atomic.Pointer[string] // Telnet Shell
	// psks 是当前已应用配置的 PresharedKey 集合，Telnet Shell 每次认证时读取；不经过 mu。
	psks atomic.Pointer[[][]byte]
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

func cloneSettings(s *config.Settings) *config.Settings {
	c := *s
	c.ACLDeny = slices.Clone(s.ACLDeny)
	c.Consoles = slices.Clone(s.Consoles)
	c.FTP.Listen = slices.Clone(s.FTP.Listen)
	return &c
}

// normWG 去掉 BOM、统一换行并去掉首尾空白，用来判断 WireGuard 配置是否真的变了。
func normWG(s string) string {
	s = strings.TrimPrefix(s, "\ufeff")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.TrimSpace(s)
}

func newAdminServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
	}
}

// openListeners 在每个隧道地址的 port 上监听并启动 serve。任何一个失败时关闭本次已打开的并返回错误。
// 调用者需持有 s.mu。
func (s *Service) openListeners(port int, what string, count bool, serve func(net.Listener) error) ([]*listener, error) {
	var out []*listener
	for _, ip := range s.cfg.ListenAddrs() {
		gl, err := s.tnet.ListenTCP(&net.TCPAddr{IP: ip.AsSlice(), Port: port})
		if err != nil {
			closeAll(out)
			return nil, fmt.Errorf("在隧道地址 %s:%d 监听 %s 失败: %w", ip, port, what, err)
		}
		var l net.Listener = gl
		if count {
			l = proxy.CountListener(gl, &s.conns)
		}
		x := &listener{l: l}
		out = append(out, x)
		go func() {
			if err := serve(l); err != nil && !x.closed.Load() && !errors.Is(err, http.ErrServerClosed) {
				proxy.Logf(s.log, "%s service exited: %v", what, err)
			}
		}()
	}
	return out, nil
}

func (s *Service) openSocks(port int) ([]*listener, error) {
	return s.openListeners(port, "SOCKS5", true, s.socks.Serve)
}

func (s *Service) openHTTP(port int) ([]*listener, error) {
	return s.openListeners(port, "HTTP", true, s.httpd.Serve)
}

func (s *Service) openAdmin(srv *http.Server, port int) ([]*listener, error) {
	return s.openListeners(port, "remote admin", false, srv.Serve)
}

// newHub 按映射创建 Hub（串口在第一个连接到来时才打开）。
func (s *Service) newHub(m config.ConsoleMapping) *console.Hub {
	open := s.SerialOpener
	if open == nil {
		open = console.OpenSerial
	}
	hub := console.NewHub(m.Port, console.Params{Baud: m.Baud, DataBits: m.DataBits, Parity: m.Parity, StopBits: m.StopBits}, open, s.log)
	for _, ip := range s.cfg.ListenAddrs() {
		hub.Listen = append(hub.Listen, netip.AddrPortFrom(ip, uint16(m.TCPPort)).String())
	}
	return hub
}

// openConsole 为一个启用的映射创建 Hub 并在所有隧道地址上监听。
func (s *Service) openConsole(m config.ConsoleMapping) (*consoleEntry, error) {
	e := &consoleEntry{m: m}
	e.hub.Store(s.newHub(m))
	serve := func(l net.Listener) error {
		for {
			c, err := l.Accept()
			if err != nil {
				if errors.Is(err, net.ErrClosed) {
					return nil
				}
				return err
			}
			e.hub.Load().ServeConn(c)
		}
	}
	ls, err := s.openListeners(m.TCPPort, "Console "+m.Port, false, serve)
	if err != nil {
		e.hub.Load().Close()
		return nil, err
	}
	e.ls = ls
	return e, nil
}

// listenDescLocked 返回代理监听地址描述。
func (s *Service) listenDescLocked() []string {
	var out []string
	for _, ip := range s.cfg.ListenAddrs() {
		if len(s.socksLs) > 0 {
			out = append(out, fmt.Sprintf("%s (SOCKS5)", netip.AddrPortFrom(ip, uint16(s.applied.SocksPort))))
		}
		if len(s.httpLs) > 0 {
			out = append(out, fmt.Sprintf("%s (HTTP)", netip.AddrPortFrom(ip, uint16(s.applied.HTTPPort))))
		}
	}
	return out
}

func (s *Service) adminDescLocked() []string {
	if len(s.adminLs) == 0 {
		return nil
	}
	var out []string
	for _, ip := range s.cfg.ListenAddrs() {
		out = append(out, "http://"+netip.AddrPortFrom(ip, uint16(s.applied.RemoteAdminPort)).String()+"/")
	}
	return out
}

// Start 按设置启动隧道和两个代理。已在运行时返回错误。
func (s *Service) Start(ctx context.Context, set *config.Settings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.startLocked(ctx, set)
}

func (s *Service) startLocked(ctx context.Context, set *config.Settings) error {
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
		proxy.Logf(s.log, "config warning: %s", w)
	}

	s.setFTPErr(nil)
	s.setHTTPErr(nil)
	s.setShellErr(nil)
	tun := tunnel.New(s.log)
	if err := tun.Start(ctx, cfg, s.Resolver); err != nil {
		return err
	}
	s.tun, s.tnet, s.cfg = tun, tun.Net(), cfg
	s.applied = cloneSettings(set)
	psks := auth.PSKSet(set.WGConfig)
	s.psks.Store(&psks)
	s.rules = a
	s.dialer = &acl.Dialer{ACL: a, Dialer: &net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}}
	s.socks = &socks5.Server{Dialer: s.dialer, Username: set.Username, Password: set.Password, Log: s.log}
	s.httpd = &httpproxy.Server{Dialer: s.dialer, Username: set.Username, Password: set.Password, Log: s.log}
	fail := func(err error) error {
		s.teardownLocked()
		return err
	}

	if s.socksLs, err = s.openSocks(set.SocksPort); err != nil {
		return fail(err)
	}
	if s.httpLs, err = s.openHTTP(set.HTTPPort); err != nil {
		return fail(err)
	}

	// Console 映射：只监听隧道 IP，不受出站 ACL 约束，不做认证。
	var consoleDesc []string
	for _, m := range set.Consoles {
		if !m.Enabled {
			continue
		}
		e, err := s.openConsole(m)
		if err != nil {
			return fail(err)
		}
		s.consoles = append(s.consoles, e)
		for _, addr := range e.hub.Load().Listen {
			consoleDesc = append(consoleDesc, fmt.Sprintf("%s (Console %s)", addr, m.Port))
		}
	}

	// 远程管理：只监听隧道 IP，不受出站 ACL 约束；认证由 AdminHandler 负责。
	if set.RemoteAdmin && s.AdminHandler != nil {
		s.admin = newAdminServer(s.AdminHandler)
		if s.adminLs, err = s.openAdmin(s.admin, set.RemoteAdminPort); err != nil {
			return fail(err)
		}
	}

	// FTP：匿名，不受出站 ACL 约束，不认证。
	if set.FTP.Enabled {
		st, err := s.openFTPLocked(set.FTP)
		if err != nil {
			s.setFTPErr(err)
			return fail(err)
		}
		s.ftp = st
		proxy.Logf(s.log, "FTP listening: %v", st.listenDesc())
	}

	// HTTP 文件服务：与 FTP 共用根目录、监听地址和只读；匿名，不受出站 ACL 约束。
	if set.HTTPFiles.Enabled {
		st, err := s.openHTTPFilesLocked(set)
		if err != nil {
			s.setHTTPErr(err)
			return fail(err)
		}
		s.httpf = st
		proxy.Logf(s.log, "HTTP files listening: %v", st.listenDesc())
	}

	// Telnet Shell：只监听隧道 IP，不受出站 ACL 约束；认证用 PresharedKey。
	if set.Shell.Enabled {
		e, err := s.openShellLocked(set.Shell)
		if err != nil {
			s.setShellErr(err)
			return fail(err)
		}
		s.shell = e
		proxy.Logf(s.log, "Telnet Shell listening: %v", s.shellDescLocked())
	}

	proxy.Logf(s.log, "connected, proxy listening: %v", s.listenDescLocked())
	if len(consoleDesc) > 0 {
		proxy.Logf(s.log, "Console listening: %v", consoleDesc)
	}
	if desc := s.adminDescLocked(); len(desc) > 0 {
		proxy.Logf(s.log, "remote admin listening: %v", desc)
	}
	return nil
}

// Stop 停止代理和隧道，可重复调用。
func (s *Service) Stop() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopLocked()
}

func (s *Service) stopLocked() {
	if s.tun == nil {
		return
	}
	s.teardownLocked()
	proxy.Logf(s.log, "disconnected")
}

// teardownLocked 关闭所有监听器、Hub、代理和隧道并清空状态。
func (s *Service) teardownLocked() {
	if s.ftp != nil {
		s.ftp.close()
		s.ftp = nil
	}
	if s.httpf != nil {
		s.httpf.close()
		s.httpf = nil
	}
	if s.shell != nil {
		s.shell.close("")
		s.shell = nil
	}
	if s.admin != nil {
		s.admin.Close()
	}
	closeAll(s.adminLs)
	closeAll(s.socksLs)
	closeAll(s.httpLs)
	for _, e := range s.consoles {
		e.close("") // 断开所有 console 连接并关闭串口
	}
	if s.socks != nil {
		s.socks.Close()
	}
	if s.httpd != nil {
		s.httpd.Close()
	}
	if s.tun != nil {
		s.tun.Stop() // 关闭 netstack 会使其中所有连接失效
	}
	s.tun, s.tnet, s.cfg, s.applied, s.rules, s.dialer = nil, nil, nil, nil, nil, nil
	s.socks, s.httpd, s.admin = nil, nil, nil
	s.socksLs, s.httpLs, s.adminLs, s.consoles = nil, nil, nil, nil
}

// move 描述一个监听端口的变化：旧端口（0 表示原来没有）换成新端口（0 表示不再监听）。
// 原地替换（oldPort == newPort，只换 Hub）没有 open 和 undo。
type move struct {
	oldPort, newPort int
	open             func() error // 打开新监听器
	undo             func()       // 关闭 open 打开的监听器
	commit           func()       // 全部成功后：关闭旧监听器，切换到新状态
}

// Apply 把新设置应用到正在运行的服务。
//
// 未运行时什么也不做。WGConfig 变化时整体重连（reconnected=true）。否则只更新受影响的部分：
// ACL 和代理认证原地替换，代理端口、Console 映射、远程管理只重建对应的监听器。
// 已建立的连接不受影响，只有被修改的 Console 映射会断开其会话。
//
// 顺序：先打开所有新监听器，全部成功后才关闭旧监听器并切换。这样任何一个新监听器打开失败时，
// 旧监听器根本没有被动过，只需关闭本次新开的并恢复 ACL 与认证。
// 不这样做不行：netstack 不允许在仍有已建立连接的端口上重新监听，关闭后再恢复可能失败。
// 同样的原因，新端口不能是本次修改中正被释放的旧端口（例如对调端口），这种修改会被拒绝。
// 失败时“已应用设置”不变。
func (s *Service) Apply(ctx context.Context, set *config.Settings) (reconnected bool, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tun == nil {
		return false, nil
	}
	if err := set.Validate(); err != nil {
		return false, err
	}
	old := s.applied

	if normWG(set.WGConfig) != normWG(old.WGConfig) {
		s.stopLocked()
		return true, s.startLocked(ctx, set)
	}

	newRules, err := set.ACL()
	if err != nil {
		return false, err
	}

	var changes []string
	var moves []move

	slotMove := func(slot *[]*listener, oldPort, newPort int, open func(int) ([]*listener, error)) move {
		var nl []*listener
		return move{
			oldPort: oldPort, newPort: newPort,
			open:   func() (err error) { nl, err = open(newPort); return },
			undo:   func() { closeAll(nl) },
			commit: func() { closeAll(*slot); *slot = nl },
		}
	}
	if old.SocksPort != set.SocksPort {
		moves = append(moves, slotMove(&s.socksLs, old.SocksPort, set.SocksPort, s.openSocks))
		changes = append(changes, fmt.Sprintf("SOCKS port %d->%d", old.SocksPort, set.SocksPort))
	}
	if old.HTTPPort != set.HTTPPort {
		moves = append(moves, slotMove(&s.httpLs, old.HTTPPort, set.HTTPPort, s.openHTTP))
		changes = append(changes, fmt.Sprintf("HTTP port %d->%d", old.HTTPPort, set.HTTPPort))
	}

	// 远程管理：换端口或开关时使用新的 http.Server，旧的在提交后 Shutdown，
	// 以便断开旧端口上残留的空闲连接（正在处理的请求，包括这次保存，会先完成）。
	oldAdminOn := s.admin != nil
	newAdminOn := set.RemoteAdmin && s.AdminHandler != nil
	if oldAdminOn != newAdminOn || (newAdminOn && old.RemoteAdminPort != set.RemoteAdminPort) {
		oldAdmin := s.admin
		var newAdmin *http.Server
		var nl []*listener
		m := move{
			undo: func() {
				closeAll(nl)
				if newAdmin != nil {
					newAdmin.Close()
				}
			},
			commit: func() {
				closeAll(s.adminLs)
				s.adminLs, s.admin = nl, newAdmin
				if oldAdmin != nil {
					go func() {
						ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
						defer cancel()
						if err := oldAdmin.Shutdown(ctx); err != nil {
							_ = oldAdmin.Close()
						}
					}()
				}
			},
		}
		if oldAdminOn {
			m.oldPort = old.RemoteAdminPort
		}
		if newAdminOn {
			m.newPort = set.RemoteAdminPort
			m.open = func() error {
				newAdmin = newAdminServer(s.AdminHandler)
				var err error
				if nl, err = s.openAdmin(newAdmin, set.RemoteAdminPort); err != nil {
					newAdmin.Close()
					newAdmin = nil
					return err
				}
				return nil
			}
		}
		moves = append(moves, m)
		switch {
		case !newAdminOn:
			changes = append(changes, "remote admin (disabled)")
		case !oldAdminOn:
			changes = append(changes, fmt.Sprintf("remote admin (enabled, port %d)", set.RemoteAdminPort))
		default:
			changes = append(changes, fmt.Sprintf("remote admin port %d->%d", old.RemoteAdminPort, set.RemoteAdminPort))
		}
	}

	// FTP：监听集合不变时就地更新 Server；否则只打开新增的监听器，提交后才关闭多余的。
	if m, change, ok := s.ftpMove(old.FTP, set.FTP); ok {
		moves = append(moves, m)
		changes = append(changes, change)
	}

	// HTTP 文件服务和 Telnet Shell。
	if m, change, ok := s.httpFilesMove(old, set); ok {
		moves = append(moves, m)
		changes = append(changes, change)
	}
	if m, change, ok := s.shellMove(old.Shell, set.Shell); ok {
		moves = append(moves, m)
		changes = append(changes, change)
	}

	// Console：完全相同的映射保留 Hub 和会话。TCP 端口相同而其他字段变化的，保留监听器、
	// 换新 Hub 并断开旧会话。其余的新建或关闭。
	var newEnabled []config.ConsoleMapping
	for _, m := range set.Consoles {
		if m.Enabled {
			newEnabled = append(newEnabled, m)
		}
	}
	kept := map[config.ConsoleMapping]*consoleEntry{}
	unmatched := slices.Clone(s.consoles)
	for _, m := range newEnabled {
		if i := slices.IndexFunc(unmatched, func(e *consoleEntry) bool { return e.m == m }); i >= 0 {
			kept[m] = unmatched[i]
			unmatched = slices.Delete(unmatched, i, i+1)
		}
	}
	finalEntry := map[config.ConsoleMapping]*consoleEntry{} // 提交后每个映射对应的条目
	for m, e := range kept {
		finalEntry[m] = e
	}
	nameIn := func(name string) (config.ConsoleMapping, bool) {
		for _, m := range set.Consoles {
			if m.Port == name {
				return m, true
			}
		}
		return config.ConsoleMapping{}, false
	}
	for _, m := range newEnabled {
		if kept[m] != nil {
			continue
		}
		m := m
		if i := slices.IndexFunc(unmatched, func(e *consoleEntry) bool { return e.m.TCPPort == m.TCPPort }); i >= 0 {
			e := unmatched[i]
			unmatched = slices.Delete(unmatched, i, i+1)
			finalEntry[m] = e
			moves = append(moves, move{oldPort: m.TCPPort, newPort: m.TCPPort, commit: func() {
				prev := e.hub.Swap(s.newHub(m))
				prev.Shutdown(consoleChangedMsg)
				e.m = m
			}})
			changes = append(changes, "Console "+m.Port+" (recreated)")
			continue
		}
		var ne *consoleEntry
		moves = append(moves, move{
			newPort: m.TCPPort,
			open:    func() (err error) { ne, err = s.openConsole(m); return },
			undo:    func() { ne.close("") },
			commit:  func() { finalEntry[m] = ne },
		})
		changes = append(changes, "Console "+m.Port+" (added)")
	}
	for _, e := range unmatched {
		e := e
		moves = append(moves, move{oldPort: e.m.TCPPort, commit: func() { e.close(consoleChangedMsg) }})
		if m, ok := nameIn(e.m.Port); !ok {
			changes = append(changes, "Console "+e.m.Port+" (removed)")
		} else if !m.Enabled {
			changes = append(changes, "Console "+e.m.Port+" (disabled)")
		} else {
			changes = append(changes, "Console "+e.m.Port+" (recreated)")
		}
	}

	// 拒绝使用本次正在释放的旧端口。
	freed := map[int]bool{}
	for _, m := range moves {
		if m.oldPort != 0 && m.oldPort != m.newPort {
			freed[m.oldPort] = true
		}
	}
	for _, m := range moves {
		if m.open != nil && freed[m.newPort] {
			return false, fmt.Errorf("端口 %d 在本次修改前正被另一个监听器使用，不能在同一次保存里直接复用或对调，请分两次保存（先释放，再使用）", m.newPort)
		}
	}

	// 1. 原地替换：认证、ACL（不会失败）。
	var undo []func()
	if old.Username != set.Username || old.Password != set.Password {
		oldUser, oldPass := old.Username, old.Password
		s.socks.SetCredentials(set.Username, set.Password)
		s.httpd.SetCredentials(set.Username, set.Password)
		undo = append(undo, func() {
			s.socks.SetCredentials(oldUser, oldPass)
			s.httpd.SetCredentials(oldUser, oldPass)
		})
		changes = append(changes, "proxy auth")
	}
	oldRules := s.rules
	aclChanged := !slices.Equal(old.ACLDeny, set.ACLDeny)
	if aclChanged {
		s.dialer.SetACL(newRules)
		s.rules = newRules
		undo = append(undo, func() {
			s.dialer.SetACL(oldRules)
			s.rules = oldRules
		})
		changes = append(changes, "ACL")
	}

	// 2. 打开所有新监听器；任何一个失败就关闭已开的新监听器并恢复认证和 ACL。
	var opened []move
	for _, m := range moves {
		if m.open == nil {
			continue
		}
		if err := m.open(); err != nil {
			for _, o := range opened {
				o.undo()
			}
			for i := len(undo) - 1; i >= 0; i-- {
				undo[i]()
			}
			proxy.Logf(s.log, "hot reload failed, restored previous settings: %v", err)
			return false, err
		}
		opened = append(opened, m)
	}

	// 3. 提交：关闭旧监听器、切换状态。
	for _, m := range moves {
		if m.commit != nil {
			m.commit()
		}
	}
	list := make([]*consoleEntry, 0, len(newEnabled))
	for _, m := range newEnabled {
		list = append(list, finalEntry[m])
	}
	s.consoles = list
	s.applied = cloneSettings(set)
	if len(changes) > 0 {
		proxy.Logf(s.log, "hot-reloaded: %s", strings.Join(changes, ", "))
	}
	return false, nil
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
	var listen, adminListen []string
	var hubs []*console.Hub
	ftp := FTPStatus{Listen: []string{}}
	if e := s.ftpErr.Load(); e != nil {
		ftp.LastError = *e
	}
	hf := HTTPFilesStatus{Listen: []string{}}
	if e := s.httpErr.Load(); e != nil {
		hf.LastError = *e
	}
	sh := ShellStatus{Listen: []string{}}
	if e := s.shellErr.Load(); e != nil {
		sh.LastError = *e
	}
	var shellSrv *shell.Server
	if tun != nil {
		listen = s.listenDescLocked()
		adminListen = s.adminDescLocked()
		for _, e := range s.consoles {
			hubs = append(hubs, e.hub.Load())
		}
		if s.ftp != nil {
			ftp.Listen = s.ftp.listenDesc()
			ftp.Conns = s.ftp.srv.Status().Conns
		}
		if s.httpf != nil {
			hf.Listen = s.httpf.listenDesc()
		}
		if s.shell != nil {
			sh.Listen = s.shellDescLocked()
			shellSrv = s.shell.srv.Load()
		}
	}
	s.mu.Unlock()
	if shellSrv != nil {
		sh.Sessions = shellSrv.Status().Sessions
	}
	if tun == nil {
		return Status{FTP: ftp, HTTPFiles: hf, Shell: sh} // 没有运行时仍带上最近的错误（例如启动因这些服务失败）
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
		FTP:           ftp,
		HTTPFiles:     hf,
		Shell:         sh,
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
