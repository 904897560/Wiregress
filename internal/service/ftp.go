package service

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"slices"
	"sync/atomic"

	"golang.zx2c4.com/wireguard/tun/netstack"

	"wiregress/internal/config"
	"wiregress/internal/ftpd"
	"wiregress/internal/proxy"
)

// ftpTunnelNet 让 FTP 的被动监听和主动数据连接都走隧道。
type ftpTunnelNet struct{ n *netstack.Net }

func (t ftpTunnelNet) Listen(ip netip.Addr, port int) (net.Listener, error) {
	return t.n.ListenTCP(&net.TCPAddr{IP: ip.AsSlice(), Port: port})
}

func (t ftpTunnelNet) Dial(ctx context.Context, raddr netip.AddrPort) (net.Conn, error) {
	return t.n.DialContext(ctx, "tcp", raddr.String())
}

// ftpListener 是 FTP 的一个控制端口监听器。key 在 FTP 设置变化前后用来判断监听器能否保留。
type ftpListener struct {
	key    string
	desc   string
	l      net.Listener
	closed atomic.Bool
}

func (x *ftpListener) close() {
	x.closed.Store(true)
	_ = x.l.Close()
}

// ftpState 是运行中的 FTP：一个 Server 加若干监听器。监听器变化时 Server 保持不变，
// 这样保留下来的监听器和已建立的会话都不受影响。
type ftpState struct {
	srv *ftpd.Server
	set config.FTPSettings
	lns []*ftpListener
}

func (f *ftpState) close() {
	for _, x := range f.lns {
		x.closed.Store(true)
	}
	_ = f.srv.Close()
	for _, x := range f.lns {
		_ = x.l.Close()
	}
}

// ftpTarget 描述一个应当存在的监听器。
type ftpTarget struct {
	key, desc string
	open      func() (net.Listener, ftpd.Network, error)
}

// ftpTargetsLocked 按 FTP 设置计算应当存在的监听器。调用者需持有 s.mu。
func (s *Service) ftpTargetsLocked(f config.FTPSettings) ([]ftpTarget, error) {
	var out []ftpTarget
	for _, item := range f.Listen {
		n, err := config.NormalizeListen(item)
		if err != nil {
			return nil, err
		}
		if n == config.FTPListenTunnel {
			tnet := s.tnet
			for _, ip := range s.cfg.ListenAddrs() {
				ap := netip.AddrPortFrom(ip, uint16(f.Port))
				out = append(out, ftpTarget{
					key: "tunnel|" + ap.String(), desc: ap.String() + " (FTP)",
					open: func() (net.Listener, ftpd.Network, error) {
						nw := ftpTunnelNet{tnet}
						l, err := nw.Listen(ap.Addr(), int(ap.Port()))
						if err != nil {
							return nil, nil, fmt.Errorf("在隧道地址 %s 监听 FTP 失败: %w", ap, err)
						}
						return l, nw, nil
					},
				})
			}
			continue
		}
		ap := netip.AddrPortFrom(netip.MustParseAddr(n), uint16(f.Port))
		out = append(out, ftpTarget{
			key: "sys|" + ap.String(), desc: ap.String() + " (FTP)",
			open: func() (net.Listener, ftpd.Network, error) {
				nw := ftpd.SystemNetwork{}
				l, err := nw.Listen(ap.Addr(), int(ap.Port()))
				if err != nil {
					return nil, nil, fmt.Errorf("在 %s 监听 FTP 失败: %w", ap, err)
				}
				return l, nw, nil
			},
		})
	}
	return out, nil
}

// ftpRootLocked 返回实际使用的根目录并检查它是目录。
func (s *Service) ftpRootLocked(f config.FTPSettings) (string, error) {
	root := f.EffectiveRoot(s.ExeDir)
	if root == "" {
		return "", errors.New("没有指定 FTP 根目录，也无法确定 exe 所在目录")
	}
	fi, err := os.Stat(root)
	if err != nil {
		return "", fmt.Errorf("FTP 根目录 %q 不可用: %w", root, err)
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("FTP 根目录 %q 不是目录", root)
	}
	return root, nil
}

func (s *Service) newFTPServerLocked(f config.FTPSettings, root string) *ftpd.Server {
	lo, hi, _ := config.ParsePassivePorts(f.PassivePorts)
	return &ftpd.Server{
		Root: root, ReadOnly: f.ReadOnly, HiddenDir: s.ExeDir,
		PassiveMin: lo, PassiveMax: hi, Log: s.log,
	}
}

func (s *Service) setFTPErr(err error) {
	if err == nil {
		s.ftpErr.Store(nil)
		return
	}
	msg := err.Error()
	s.ftpErr.Store(&msg)
}

// serveFTP 启动一个监听器的接受循环。
func (s *Service) serveFTP(srv *ftpd.Server, x *ftpListener, nw ftpd.Network) {
	go func() {
		if err := srv.Serve(x.l, nw); err != nil && !x.closed.Load() && !errors.Is(err, ftpd.ErrServerClosed) {
			s.setFTPErr(err)
			proxy.Logf(s.log, "FTP service exited: %v", err)
		}
	}()
}

// openFTPLocked 为 Start 创建 FTP：启用时按设置打开所有监听器，失败时全部关闭。
func (s *Service) openFTPLocked(f config.FTPSettings) (*ftpState, error) {
	root, err := s.ftpRootLocked(f)
	if err != nil {
		return nil, err
	}
	targets, err := s.ftpTargetsLocked(f)
	if err != nil {
		return nil, err
	}
	st := &ftpState{srv: s.newFTPServerLocked(f, root), set: f}
	for _, t := range targets {
		l, nw, err := t.open()
		if err != nil {
			st.close()
			return nil, err
		}
		x := &ftpListener{key: t.key, desc: t.desc, l: l}
		st.lns = append(st.lns, x)
		s.serveFTP(st.srv, x, nw)
	}
	return st, nil
}

func (f *ftpState) listenDesc() []string {
	out := make([]string, 0, len(f.lns))
	for _, x := range f.lns {
		out = append(out, x.desc)
	}
	return out
}

// ftpMove 为 Apply 生成 FTP 的变更。没有变化时 ok 为 false。
// 监听器按 key 比较：保留不变的，只打开新增的，提交后才关闭多余的；同端口同地址不会重新监听。
// 只有根目录、只读或被动端口变化时，就地更新 Server，新会话生效。
func (s *Service) ftpMove(old, set config.FTPSettings) (m move, change string, ok bool) {
	same := old.Enabled == set.Enabled && old.Port == set.Port && old.Root == set.Root &&
		old.ReadOnly == set.ReadOnly && old.PassivePorts == set.PassivePorts && slices.Equal(old.Listen, set.Listen)
	if same || (!old.Enabled && !set.Enabled) {
		return move{}, "", false
	}
	tunnelPort := func(f config.FTPSettings) int {
		if f.Enabled && f.HasTunnel() {
			return f.Port
		}
		return 0
	}
	m.oldPort, m.newPort = tunnelPort(old), tunnelPort(set)

	if !set.Enabled { // 关闭
		m.commit = func() {
			if s.ftp != nil {
				s.ftp.close()
				s.ftp = nil
			}
			s.setFTPErr(nil)
		}
		return m, "FTP (disabled)", true
	}

	prev := s.ftp
	if !old.Enabled || prev == nil { // 开启：全新的 Server 和监听器
		var st *ftpState
		m.newPort = tunnelPort(set)
		m.open = func() error {
			var err error
			st, err = s.openFTPLocked(set)
			if err != nil {
				s.setFTPErr(err)
			}
			return err
		}
		m.undo = func() {
			if st != nil {
				st.close()
			}
		}
		m.commit = func() { s.ftp = st; s.setFTPErr(nil) }
		return m, fmt.Sprintf("FTP (enabled, port %d)", set.Port), true
	}

	// 已开启，设置变化。
	root, rootErr := s.ftpRootLocked(set)
	targets, tErr := s.ftpTargetsLocked(set)
	var added []*ftpListener
	var removed []*ftpListener
	var nets = map[*ftpListener]ftpd.Network{}
	m.open = func() error {
		if rootErr != nil {
			s.setFTPErr(rootErr)
			return rootErr
		}
		if tErr != nil {
			s.setFTPErr(tErr)
			return tErr
		}
		have := map[string]bool{}
		for _, x := range prev.lns {
			have[x.key] = true
		}
		for _, t := range targets {
			if have[t.key] {
				continue
			}
			l, nw, err := t.open()
			if err != nil {
				for _, a := range added {
					a.close()
				}
				added = nil
				s.setFTPErr(err)
				return err
			}
			x := &ftpListener{key: t.key, desc: t.desc, l: l}
			added = append(added, x)
			nets[x] = nw
		}
		return nil
	}
	m.undo = func() {
		for _, a := range added {
			a.close()
		}
	}
	m.commit = func() {
		want := map[string]bool{}
		for _, t := range targets {
			want[t.key] = true
		}
		var lns []*ftpListener
		for _, x := range prev.lns {
			if want[x.key] {
				lns = append(lns, x)
			} else {
				removed = append(removed, x)
			}
		}
		lo, hi, _ := config.ParsePassivePorts(set.PassivePorts)
		prev.srv.Update(root, set.ReadOnly, lo, hi)
		for _, a := range added {
			s.serveFTP(prev.srv, a, nets[a])
			lns = append(lns, a)
		}
		for _, x := range removed {
			x.close()
		}
		prev.lns, prev.set = lns, set
		s.setFTPErr(nil)
	}
	return m, "FTP settings", true
}
