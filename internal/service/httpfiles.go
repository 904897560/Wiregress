package service

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"sync/atomic"

	"wiregress/internal/config"
	"wiregress/internal/httpfiles"
	"wiregress/internal/proxy"
)

// httpListener 是 HTTP 文件服务的一个监听器。key 在设置变化前后用来判断监听器能否保留。
type httpListener struct {
	key, desc string
	l         net.Listener
	closed    atomic.Bool
}

func (x *httpListener) close() {
	x.closed.Store(true)
	_ = x.l.Close()
}

// httpState 是运行中的 HTTP 文件服务：一个 Server、一个 http.Server 和若干监听器。
// 监听器变化时 Server 保持不变，保留下来的监听器和已建立的连接都不受影响。
type httpState struct {
	srv *httpfiles.Server
	hs  *http.Server
	lns []*httpListener
}

func (h *httpState) close() {
	for _, x := range h.lns {
		x.closed.Store(true)
	}
	_ = h.hs.Close()
	for _, x := range h.lns {
		_ = x.l.Close()
	}
}

func (h *httpState) listenDesc() []string {
	out := make([]string, 0, len(h.lns))
	for _, x := range h.lns {
		out = append(out, x.desc)
	}
	return out
}

type httpTarget struct {
	key, desc string
	open      func() (net.Listener, error)
}

// httpTargetsLocked 按 FTP 段的监听地址和 HTTP 文件服务端口计算应当存在的监听器。调用者需持有 s.mu。
func (s *Service) httpTargetsLocked(listen []string, port int) ([]httpTarget, error) {
	var out []httpTarget
	for _, item := range listen {
		n, err := config.NormalizeListen(item)
		if err != nil {
			return nil, err
		}
		if n == config.FTPListenTunnel {
			tnet := s.tnet
			for _, ip := range s.cfg.ListenAddrs() {
				ap := netip.AddrPortFrom(ip, uint16(port))
				out = append(out, httpTarget{
					key: "tunnel|" + ap.String(), desc: ap.String() + " (HTTP Files)",
					open: func() (net.Listener, error) {
						l, err := tnet.ListenTCP(&net.TCPAddr{IP: ap.Addr().AsSlice(), Port: int(ap.Port())})
						if err != nil {
							return nil, fmt.Errorf("在隧道地址 %s 监听 HTTP 文件服务失败: %w", ap, err)
						}
						return l, nil
					},
				})
			}
			continue
		}
		ap := netip.AddrPortFrom(netip.MustParseAddr(n), uint16(port))
		out = append(out, httpTarget{
			key: "sys|" + ap.String(), desc: ap.String() + " (HTTP Files)",
			open: func() (net.Listener, error) {
				l, err := net.Listen("tcp", ap.String())
				if err != nil {
					return nil, fmt.Errorf("在 %s 监听 HTTP 文件服务失败: %w", ap, err)
				}
				return l, nil
			},
		})
	}
	return out, nil
}

// httpRootLocked 返回实际使用的根目录（与 FTP 相同）并检查它是目录。
func (s *Service) httpRootLocked(f config.FTPSettings) (string, error) {
	root := f.EffectiveRoot(s.ExeDir)
	if root == "" {
		return "", errors.New("没有指定根目录，也无法确定 exe 所在目录")
	}
	fi, err := os.Stat(root)
	if err != nil {
		return "", fmt.Errorf("HTTP 文件服务根目录 %q 不可用: %w", root, err)
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("HTTP 文件服务根目录 %q 不是目录", root)
	}
	return root, nil
}

func (s *Service) setHTTPErr(err error) {
	if err == nil {
		s.httpErr.Store(nil)
		return
	}
	msg := err.Error()
	s.httpErr.Store(&msg)
}

func (s *Service) serveHTTP(st *httpState, x *httpListener) {
	go func() {
		if err := st.hs.Serve(x.l); err != nil && !x.closed.Load() && !errors.Is(err, http.ErrServerClosed) {
			s.setHTTPErr(err)
			proxy.Logf(s.log, "HTTP files service exited: %v", err)
		}
	}()
}

// openHTTPFilesLocked 为 Start 创建 HTTP 文件服务：按设置打开所有监听器，失败时全部关闭。
func (s *Service) openHTTPFilesLocked(set *config.Settings) (*httpState, error) {
	root, err := s.httpRootLocked(set.FTP)
	if err != nil {
		return nil, err
	}
	targets, err := s.httpTargetsLocked(set.FTP.Listen, set.HTTPFiles.Port)
	if err != nil {
		return nil, err
	}
	srv := &httpfiles.Server{Root: root, ReadOnly: set.FTP.ReadOnly, HiddenDir: s.ExeDir, Log: s.log}
	st := &httpState{srv: srv, hs: srv.NewHTTPServer()}
	for _, t := range targets {
		l, err := t.open()
		if err != nil {
			st.close()
			return nil, err
		}
		x := &httpListener{key: t.key, desc: t.desc, l: l}
		st.lns = append(st.lns, x)
		s.serveHTTP(st, x)
	}
	return st, nil
}

// httpFilesMove 为 Apply 生成 HTTP 文件服务的变更。没有变化时 ok 为 false。
// 监听器按 key 比较：保留不变的，只打开新增的，提交后才关闭多余的；只有根目录或只读变化时就地更新。
func (s *Service) httpFilesMove(old, set *config.Settings) (m move, change string, ok bool) {
	same := old.HTTPFiles == set.HTTPFiles && old.FTP.Root == set.FTP.Root &&
		old.FTP.ReadOnly == set.FTP.ReadOnly && slices.Equal(old.FTP.Listen, set.FTP.Listen)
	if same || (!old.HTTPFiles.Enabled && !set.HTTPFiles.Enabled) {
		return move{}, "", false
	}
	tunnelPort := func(c *config.Settings) int {
		if c.HTTPFiles.Enabled && c.FTP.HasTunnel() {
			return c.HTTPFiles.Port
		}
		return 0
	}
	m.oldPort, m.newPort = tunnelPort(old), tunnelPort(set)

	if !set.HTTPFiles.Enabled { // 关闭
		m.commit = func() {
			if s.httpf != nil {
				s.httpf.close()
				s.httpf = nil
			}
			s.setHTTPErr(nil)
		}
		return m, "HTTP files (disabled)", true
	}

	prev := s.httpf
	if !old.HTTPFiles.Enabled || prev == nil { // 开启：全新的 Server 和监听器
		var st *httpState
		m.open = func() error {
			var err error
			st, err = s.openHTTPFilesLocked(set)
			if err != nil {
				s.setHTTPErr(err)
			}
			return err
		}
		m.undo = func() {
			if st != nil {
				st.close()
			}
		}
		m.commit = func() { s.httpf = st; s.setHTTPErr(nil) }
		return m, fmt.Sprintf("HTTP files (enabled, port %d)", set.HTTPFiles.Port), true
	}

	// 已开启，设置变化。
	root, rootErr := s.httpRootLocked(set.FTP)
	targets, tErr := s.httpTargetsLocked(set.FTP.Listen, set.HTTPFiles.Port)
	var added []*httpListener
	m.open = func() error {
		if rootErr != nil {
			s.setHTTPErr(rootErr)
			return rootErr
		}
		if tErr != nil {
			s.setHTTPErr(tErr)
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
			l, err := t.open()
			if err != nil {
				for _, a := range added {
					a.close()
				}
				added = nil
				s.setHTTPErr(err)
				return err
			}
			added = append(added, &httpListener{key: t.key, desc: t.desc, l: l})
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
		var keep, drop []*httpListener
		for _, x := range prev.lns {
			if want[x.key] {
				keep = append(keep, x)
			} else {
				drop = append(drop, x)
			}
		}
		prev.srv.Update(root, set.FTP.ReadOnly)
		for _, a := range added {
			s.serveHTTP(prev, a)
			keep = append(keep, a)
		}
		for _, x := range drop {
			x.close()
		}
		prev.lns = keep
		s.setHTTPErr(nil)
	}
	return m, "HTTP files settings", true
}
