package service

import (
	"errors"
	"fmt"
	"net"
	"net/netip"
	"sync/atomic"
	"time"

	"wiregress/internal/config"
	"wiregress/internal/shell"
)

// shellChangedMsg 在 Shell 配置被修改而断开会话时发给客户端。
const shellChangedMsg = "\r\nWiregress: Shell 配置已修改，连接已断开\r\n"

// shellEntry 是运行中的 Telnet Shell。监听器归 Service 所有，连接交给当前的 Server；
// 端口不变而其他字段变化时，只替换 Server，监听器保持绑定。
type shellEntry struct {
	set config.ShellSettings
	srv atomic.Pointer[shell.Server]
	ls  []*listener
}

func (e *shellEntry) close(msg string) {
	closeAll(e.ls)
	e.srv.Load().Close(msg)
}

func (s *Service) setShellErr(err error) {
	if err == nil {
		s.shellErr.Store(nil)
		return
	}
	msg := err.Error()
	s.shellErr.Store(&msg)
}

// currentPSKs 返回当前已应用配置的 PresharedKey 集合，每次认证时调用。
func (s *Service) currentPSKs() [][]byte {
	if p := s.psks.Load(); p != nil {
		return *p
	}
	return nil
}

func (s *Service) newShellServer(set config.ShellSettings) *shell.Server {
	sp := s.Spawner
	if sp == nil {
		sp = shell.NewSpawner()
	}
	return &shell.Server{
		Spawner:     sp,
		Program:     set.Program,
		Dir:         s.ExeDir,
		MaxSessions: set.MaxSessions,
		IdleTimeout: time.Duration(set.IdleTimeoutMin) * time.Minute,
		PSKs:        s.currentPSKs,
		Limiter:     s.Limiter,
		Log:         s.log,
	}
}

// openShellLocked 创建 Server 并在所有隧道地址上监听。调用者需持有 s.mu。
func (s *Service) openShellLocked(set config.ShellSettings) (*shellEntry, error) {
	e := &shellEntry{set: set}
	e.srv.Store(s.newShellServer(set))
	serve := func(l net.Listener) error {
		for {
			c, err := l.Accept()
			if err != nil {
				if errors.Is(err, net.ErrClosed) {
					return nil
				}
				return err
			}
			e.srv.Load().ServeConn(c)
		}
	}
	ls, err := s.openListeners(set.Port, "Telnet Shell", false, serve)
	if err != nil {
		e.srv.Load().Close("")
		return nil, err
	}
	e.ls = ls
	return e, nil
}

func (s *Service) shellDescLocked() []string {
	if s.shell == nil {
		return nil
	}
	var out []string
	for _, ip := range s.cfg.ListenAddrs() {
		out = append(out, netip.AddrPortFrom(ip, uint16(s.shell.set.Port)).String()+" (Shell)")
	}
	return out
}

// shellMove 为 Apply 生成 Telnet Shell 的变更。没有变化时 ok 为 false。
// 任何配置变化都会断开旧会话并提示；端口相同时复用监听器。
func (s *Service) shellMove(old, set config.ShellSettings) (m move, change string, ok bool) {
	if old == set || (!old.Enabled && !set.Enabled) {
		return move{}, "", false
	}
	if old.Enabled {
		m.oldPort = old.Port
	}
	if set.Enabled {
		m.newPort = set.Port
	}
	prev := s.shell

	switch {
	case !set.Enabled: // 关闭
		m.commit = func() {
			if prev != nil {
				prev.close(shellChangedMsg)
			}
			s.shell = nil
			s.setShellErr(nil)
		}
		return m, "Telnet Shell (disabled)", true

	case !old.Enabled || prev == nil: // 开启
		var ne *shellEntry
		m.open = func() (err error) {
			if ne, err = s.openShellLocked(set); err != nil {
				s.setShellErr(err)
			}
			return
		}
		m.undo = func() {
			if ne != nil {
				ne.close("")
			}
		}
		m.commit = func() { s.shell = ne; s.setShellErr(nil) }
		return m, fmt.Sprintf("Telnet Shell (enabled, port %d)", set.Port), true

	case old.Port == set.Port: // 端口不变：保留监听器，换新 Server
		m.commit = func() {
			old := prev.srv.Swap(s.newShellServer(set))
			old.Close(shellChangedMsg)
			prev.set = set
			s.setShellErr(nil)
		}
		return m, "Telnet Shell settings", true
	}

	// 端口变化：新监听器打开成功后才关闭旧的。
	var ne *shellEntry
	m.open = func() (err error) {
		if ne, err = s.openShellLocked(set); err != nil {
			s.setShellErr(err)
		}
		return
	}
	m.undo = func() {
		if ne != nil {
			ne.close("")
		}
	}
	m.commit = func() {
		prev.close(shellChangedMsg)
		s.shell = ne
		s.setShellErr(nil)
	}
	return m, fmt.Sprintf("Telnet Shell port %d->%d", old.Port, set.Port), true
}
