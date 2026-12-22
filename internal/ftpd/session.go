package ftpd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"wiregress/internal/proxy"
)

// session 是一个控制连接。除 kill 外，所有方法都只在会话自己的 goroutine 里调用。
type session struct {
	srv  *Server
	conn net.Conn
	nw   Network
	opt  options

	remote   netip.AddrPort
	local    netip.AddrPort
	remoteIP netip.Addr

	root     *os.Root
	hiddenFI os.FileInfo // HiddenDir 的 stat，nil 表示不隐藏

	userOK   bool // 已收到合法的 USER
	loggedIn bool
	cwd      string // FTP 绝对路径
	rest     int64
	rnfr     string // RNFR 的 FTP 路径，空表示没有
	utf8     bool

	// 数据通道：被动监听器，或 PORT/EPRT 指定的目标。
	pasv   net.Listener
	portTo netip.AddrPort

	cmds    chan string // 读 goroutine 送来的命令行
	pending []string    // 传输期间收到、待处理的命令
	quit    chan struct{}
	quitOne sync.Once
	dead    bool // 控制连接已断开

	trMu  sync.Mutex
	trDC  net.Conn
	trAbt bool
}

func newSession(srv *Server, c net.Conn, nw Network, opt options) *session {
	s := &session{srv: srv, conn: c, nw: nw, opt: opt, cwd: "/", quit: make(chan struct{})}
	s.remote = addrPortOf(c.RemoteAddr())
	s.local = addrPortOf(c.LocalAddr())
	s.remoteIP = s.remote.Addr().Unmap()
	return s
}

// kill 由 Server.Close 调用：断开控制连接并通知会话退出。
func (s *session) kill() {
	s.quitOne.Do(func() { close(s.quit) })
	_ = s.conn.Close()
}

func addrPortOf(a net.Addr) netip.AddrPort {
	if ta, ok := a.(*net.TCPAddr); ok {
		if ip, ok := netip.AddrFromSlice(ta.IP); ok {
			return netip.AddrPortFrom(ip.Unmap(), uint16(ta.Port))
		}
	}
	if a == nil {
		return netip.AddrPort{}
	}
	ap, _ := netip.ParseAddrPort(a.String())
	return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
}

func (s *session) logf(format string, args ...any) {
	proxy.Logf(s.srv.Log, "FTP %s "+format, append([]any{s.remote}, args...)...)
}

// ---- 回复 ----

func (s *session) write(text string) {
	_ = s.conn.SetWriteDeadline(time.Now().Add(30 * time.Second))
	if _, err := io.WriteString(s.conn, text); err != nil {
		s.dead = true
	}
}

func (s *session) reply(code int, msg string) {
	s.write(fmt.Sprintf("%d %s\r\n", code, msg))
}

// replyMulti 发送多行回复：首行 code-head，中间行缩进一格，末行 code tail。
func (s *session) replyMulti(code int, head string, lines []string, tail string) {
	var b strings.Builder
	fmt.Fprintf(&b, "%d-%s\r\n", code, head)
	for _, l := range lines {
		b.WriteString(" " + l + "\r\n")
	}
	fmt.Fprintf(&b, "%d %s\r\n", code, tail)
	s.write(b.String())
}

// ---- 主循环 ----

func (s *session) readLoop() {
	defer close(s.cmds)
	br := bufio.NewReaderSize(s.conn, 4096)
	for {
		line, err := br.ReadSlice('\n')
		if err != nil {
			return // 断开，或单行超过 4096 字节（直接断开）
		}
		str := stripTelnet(strings.TrimRight(string(line), "\r\n"))
		select {
		case s.cmds <- str:
		case <-s.quit:
			return
		}
	}
}

// stripTelnet 去掉行首的 Telnet IAC 序列（有些客户端把 ABOR 以 Telnet 格式发来）。
func stripTelnet(l string) string {
	for len(l) > 0 && l[0] == 0xff {
		switch {
		case len(l) >= 3 && l[1] >= 251 && l[1] <= 254:
			l = l[3:]
		case len(l) >= 2:
			l = l[2:]
		default:
			l = l[1:]
		}
	}
	return l
}

func (s *session) run(serverDone <-chan struct{}) {
	defer func() {
		s.kill()
		s.closeData()
		if s.root != nil {
			_ = s.root.Close()
		}
	}()
	root, err := os.OpenRoot(s.opt.root)
	if err != nil {
		s.reply(421, "Service not available")
		s.logf("failed to open root directory %q: %v", s.opt.root, err)
		return
	}
	s.root = root
	if s.opt.hiddenDir != "" {
		if fi, err := os.Stat(s.opt.hiddenDir); err == nil {
			s.hiddenFI = fi
		}
	}
	s.cmds = make(chan string, 16)
	go s.readLoop()

	s.reply(220, "Wiregress FTP ready")
	idle := time.NewTimer(s.opt.idle)
	defer idle.Stop()
	for !s.dead {
		var line string
		if len(s.pending) > 0 {
			line, s.pending = s.pending[0], s.pending[1:]
		} else {
			select {
			case l, ok := <-s.cmds:
				if !ok {
					return
				}
				line = l
			case <-idle.C:
				s.reply(421, "Idle timeout, closing connection")
				return
			case <-serverDone:
				s.reply(421, "Server shutting down")
				return
			}
		}
		if !s.dispatch(line) {
			return
		}
		if !idle.Stop() {
			select {
			case <-idle.C:
			default:
			}
		}
		idle.Reset(s.opt.idle)
	}
}

// ---- 路径 ----

// vpath 把客户端给的路径解析成 FTP 绝对路径（已规范化，不会越过根）。
func (s *session) vpath(arg string) (string, bool) {
	if strings.ContainsAny(arg, "\x00\r\n") {
		return "", false
	}
	if runtime.GOOS == "windows" && strings.ContainsAny(arg, `\:`) {
		return "", false
	}
	if arg == "" {
		return s.cwd, true
	}
	if !strings.HasPrefix(arg, "/") {
		arg = path.Join(s.cwd, arg)
	}
	return path.Clean("/" + arg), true
}

// rel 把 FTP 绝对路径转成 os.Root 使用的相对路径。
func rel(vp string) string {
	if vp == "/" {
		return "."
	}
	return vp[1:]
}

func isConfName(name string) bool {
	if runtime.GOOS == "windows" {
		name = strings.TrimRight(name, " .") // Windows 会忽略文件名末尾的点和空格
	}
	return strings.HasSuffix(strings.ToLower(name), ".conf")
}

// inHiddenDir 报告 FTP 路径 vdir（目录）实际上是不是 HiddenDir。
func (s *session) inHiddenDir(vdir string) bool {
	if s.hiddenFI == nil {
		return false
	}
	fi, err := s.root.Stat(rel(vdir))
	return err == nil && os.SameFile(fi, s.hiddenFI)
}

// hidden 报告 vp 是否是被隐藏的文件：位于 HiddenDir 且以 .conf 结尾，
// 或者（已存在时）与 HiddenDir 里某个 .conf 文件是同一个文件（符号链接、硬链接）。
func (s *session) hidden(vp string) bool {
	if s.hiddenFI == nil || vp == "/" {
		return false
	}
	if isConfName(path.Base(vp)) && s.inHiddenDir(path.Dir(vp)) {
		return true
	}
	fi, err := s.root.Stat(rel(vp))
	if err != nil || fi.IsDir() {
		return false
	}
	ents, err := os.ReadDir(s.opt.hiddenDir)
	if err != nil {
		return false
	}
	for _, e := range ents {
		if !isConfName(e.Name()) {
			continue
		}
		if cfi, err := os.Stat(filepath.Join(s.opt.hiddenDir, e.Name())); err == nil && os.SameFile(fi, cfi) {
			return true
		}
	}
	return false
}

// ftpQuote 按 RFC 959 给路径加引号（路径里的双引号写成两个）。
func ftpQuote(p string) string { return `"` + strings.ReplaceAll(p, `"`, `""`) + `"` }

func fsMsg(err error) string {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "No such file or directory"
	case errors.Is(err, fs.ErrPermission):
		return "Permission denied"
	case errors.Is(err, fs.ErrExist):
		return "File exists"
	}
	return "Requested action not taken"
}

// ---- 命令分发 ----

func (s *session) dispatch(line string) bool {
	if strings.TrimSpace(line) == "" {
		s.reply(500, "Empty command")
		return true
	}
	cmd, arg, _ := strings.Cut(line, " ")
	cmd = strings.ToUpper(cmd)
	rest := s.rest
	switch cmd {
	case "REST", "PASV", "EPSV", "PORT", "EPRT", "TYPE", "SIZE", "MDTM", "NOOP", "RETR", "STOR", "APPE":
		// REST 与这些命令的先后顺序因客户端而异（如 PASV、REST、RETR 或 REST、PASV、RETR），保留偏移。
		if cmd == "RETR" || cmd == "STOR" || cmd == "APPE" {
			s.rest = 0 // 传输命令消费偏移
		}
	default:
		s.rest = 0
	}
	rnfr := s.rnfr
	if cmd != "RNFR" && cmd != "RNTO" {
		s.rnfr = ""
	}

	// 未登录时只允许这几个命令。
	switch cmd {
	case "USER", "PASS", "QUIT", "FEAT", "SYST", "OPTS", "NOOP":
	default:
		if !s.loggedIn {
			s.reply(530, "Please login with USER and PASS")
			return true
		}
	}

	switch cmd {
	case "USER":
		s.loggedIn = false
		if strings.EqualFold(arg, "anonymous") || strings.EqualFold(arg, "ftp") {
			s.userOK = true
			s.reply(331, "Anonymous login ok, send any password")
		} else {
			s.userOK = false
			s.reply(530, "Only anonymous login is allowed")
		}
	case "PASS":
		switch {
		case s.loggedIn:
			s.reply(230, "Already logged in")
		case !s.userOK:
			s.reply(503, "Login with USER first")
		default:
			s.loggedIn = true
			s.logf("anonymous login")
			s.reply(230, "Anonymous login ok")
		}
	case "QUIT":
		s.reply(221, "Goodbye")
		return false
	case "NOOP":
		s.reply(200, "OK")
	case "SYST":
		s.reply(215, "UNIX Type: L8")
	case "FEAT":
		s.replyMulti(211, "Features:", []string{"UTF8", "EPSV", "MLST type*;size*;modify*;", "REST STREAM", "SIZE", "MDTM"}, "End")
	case "OPTS":
		s.cmdOpts(arg)
	case "PWD", "XPWD":
		s.reply(257, ftpQuote(s.cwd)+" is current directory")
	case "CWD", "XCWD":
		s.cmdCwd(arg)
	case "CDUP", "XCUP":
		s.cmdCwd("..")
	case "TYPE":
		switch strings.ToUpper(strings.Fields(arg + " x")[0]) {
		case "A", "I", "L":
			s.reply(200, "Type set")
		default:
			s.reply(504, "Unsupported type")
		}
	case "MODE":
		if strings.EqualFold(strings.TrimSpace(arg), "S") {
			s.reply(200, "Mode set to Stream")
		} else {
			s.reply(504, "Only Stream mode is supported")
		}
	case "STRU":
		if strings.EqualFold(strings.TrimSpace(arg), "F") {
			s.reply(200, "Structure set to File")
		} else {
			s.reply(504, "Only File structure is supported")
		}
	case "PASV":
		s.cmdPasv(false, arg)
	case "EPSV":
		s.cmdPasv(true, arg)
	case "PORT":
		s.cmdPort(arg)
	case "EPRT":
		s.cmdEprt(arg)
	case "LIST", "NLST", "MLSD":
		s.cmdList(cmd, arg)
	case "MLST":
		s.cmdMlst(arg)
	case "RETR":
		s.cmdRetr(arg, rest)
	case "STOR", "APPE":
		s.cmdStor(cmd, arg, rest)
	case "REST":
		n, err := strconv.ParseInt(strings.TrimSpace(arg), 10, 64)
		if err != nil || n < 0 {
			s.reply(501, "Invalid REST offset")
			break
		}
		s.rest = n
		s.reply(350, fmt.Sprintf("Restarting at %d", n))
	case "SIZE":
		s.cmdSizeMdtm(true, arg)
	case "MDTM":
		s.cmdSizeMdtm(false, arg)
	case "DELE":
		s.cmdDele(arg)
	case "MKD", "XMKD":
		s.cmdMkd(arg)
	case "RMD", "XRMD":
		s.cmdRmd(arg)
	case "RNFR":
		s.cmdRnfr(arg)
	case "RNTO":
		s.rnfr = ""
		s.cmdRnto(arg, rnfr)
	case "ABOR":
		s.reply(226, "No transfer to abort")
	default:
		s.reply(502, "Command not implemented")
	}
	return !s.dead
}

func (s *session) cmdOpts(arg string) {
	f := strings.Fields(arg)
	switch {
	case len(f) >= 1 && strings.EqualFold(f[0], "UTF8"):
		s.utf8 = len(f) < 2 || !strings.EqualFold(f[1], "OFF")
		s.reply(200, "UTF8 set to on")
	case len(f) >= 1 && strings.EqualFold(f[0], "MLST"):
		s.reply(200, "MLST OPTS type;size;modify;")
	default:
		s.reply(501, "Option not understood")
	}
}

func (s *session) cmdCwd(arg string) {
	vp, ok := s.vpath(arg)
	if !ok {
		s.reply(501, "Invalid path")
		return
	}
	fi, err := s.root.Stat(rel(vp))
	if err != nil {
		s.reply(550, fsMsg(err))
		return
	}
	if !fi.IsDir() {
		s.reply(550, "Not a directory")
		return
	}
	s.cwd = vp
	s.reply(250, "Directory changed")
}

// ---- 数据通道 ----

func (s *session) closeData() {
	if s.pasv != nil {
		_ = s.pasv.Close()
		s.pasv = nil
	}
	s.portTo = netip.AddrPort{}
}

func portOf(a net.Addr) int { return int(addrPortOf(a).Port()) }

// listenPassive 在控制连接的本地 IP 上，于被动范围内随机挑一个可用端口监听。
func (s *session) listenPassive(ip netip.Addr) (net.Listener, error) {
	lo, hi := s.opt.passiveMin, s.opt.passiveMax
	if lo == 0 {
		if l, err := s.nw.Listen(ip, 0); err == nil && portOf(l.Addr()) != 0 {
			return l, nil
		} else if err == nil {
			_ = l.Close()
		}
		lo, hi = 49152, 65535
		for i := 0; i < 50; i++ {
			l, err := s.nw.Listen(ip, lo+rand.IntN(hi-lo+1))
			if err == nil {
				return l, nil
			}
		}
		return nil, errors.New("no available passive port")
	}
	n := hi - lo + 1
	start := rand.IntN(n)
	var last error
	for i := 0; i < n; i++ {
		l, err := s.nw.Listen(ip, lo+(start+i)%n)
		if err == nil {
			return l, nil
		}
		last = err
	}
	return nil, fmt.Errorf("no available port in passive range: %w", last)
}

func (s *session) cmdPasv(ext bool, arg string) {
	ip := s.local.Addr()
	if ext {
		a := strings.TrimSpace(arg)
		switch {
		case strings.EqualFold(a, "ALL"):
			s.reply(200, "EPSV ALL ok")
			return
		case a == "1" && !ip.Is4(), a == "2" && !ip.Is6(), a != "" && a != "1" && a != "2":
			s.reply(522, "Network protocol not supported, use (1,2)")
			return
		}
	} else if !ip.Is4() {
		s.reply(425, "Can't open passive connection on IPv6, use EPSV")
		return
	}
	s.closeData()
	l, err := s.listenPassive(ip)
	if err != nil {
		s.logf("passive listen failed: %v", err)
		s.reply(425, "Can't open passive connection")
		return
	}
	s.pasv = l
	port := portOf(l.Addr())
	if ext {
		s.reply(229, fmt.Sprintf("Entering Extended Passive Mode (|||%d|)", port))
		return
	}
	b := ip.As4()
	s.reply(227, fmt.Sprintf("Entering Passive Mode (%d,%d,%d,%d,%d,%d)", b[0], b[1], b[2], b[3], port>>8, port&0xff))
}

// setActive 检查并记录 PORT/EPRT 的目标。
func (s *session) setActive(ap netip.AddrPort) {
	if ap.Addr().Unmap() != s.remoteIP {
		s.reply(500, "Illegal PORT command: address must match the control connection")
		return
	}
	if ap.Port() < 1024 {
		s.reply(500, "Illegal PORT command: port below 1024")
		return
	}
	s.closeData()
	s.portTo = netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
	s.reply(200, "PORT command successful")
}

func (s *session) cmdPort(arg string) {
	p := strings.Split(strings.TrimSpace(arg), ",")
	if len(p) != 6 {
		s.reply(501, "Invalid PORT arguments")
		return
	}
	var v [6]int
	for i, x := range p {
		n, err := strconv.Atoi(strings.TrimSpace(x))
		if err != nil || n < 0 || n > 255 {
			s.reply(501, "Invalid PORT arguments")
			return
		}
		v[i] = n
	}
	ip := netip.AddrFrom4([4]byte{byte(v[0]), byte(v[1]), byte(v[2]), byte(v[3])})
	s.setActive(netip.AddrPortFrom(ip, uint16(v[4]<<8|v[5])))
}

func (s *session) cmdEprt(arg string) {
	arg = strings.TrimSpace(arg)
	if len(arg) < 2 {
		s.reply(501, "Invalid EPRT arguments")
		return
	}
	f := strings.Split(arg, arg[:1])
	// 形如 |1|1.2.3.4|5000| 切分后是 ["", "1", "1.2.3.4", "5000", ""]
	if len(f) != 5 {
		s.reply(501, "Invalid EPRT arguments")
		return
	}
	ip, err := netip.ParseAddr(f[2])
	port, err2 := strconv.Atoi(f[3])
	if err != nil || err2 != nil || port < 1 || port > 65535 || (f[1] != "1" && f[1] != "2") ||
		(f[1] == "1") != ip.Unmap().Is4() {
		s.reply(501, "Invalid EPRT arguments")
		return
	}
	s.setActive(netip.AddrPortFrom(ip, uint16(port)))
}

// timeoutConn 给每次读写设置超时，防止数据连接卡死。
type timeoutConn struct {
	net.Conn
	d time.Duration
}

func (c timeoutConn) Read(p []byte) (int, error) {
	_ = c.Conn.SetReadDeadline(time.Now().Add(c.d))
	return c.Conn.Read(p)
}

func (c timeoutConn) Write(p []byte) (int, error) {
	_ = c.Conn.SetWriteDeadline(time.Now().Add(c.d))
	return c.Conn.Write(p)
}

var errNoData = errors.New("no data connection")

// openData 建立数据连接（接受被动连接或拨 PORT 目标），用完后清除数据通道设置。
func (s *session) openData(ctx context.Context) (net.Conn, error) {
	l, to := s.pasv, s.portTo
	s.pasv, s.portTo = nil, netip.AddrPort{}
	switch {
	case l != nil:
		defer l.Close()
		stop := make(chan struct{})
		defer close(stop)
		timer := time.AfterFunc(s.opt.dataWait, func() { _ = l.Close() })
		defer timer.Stop()
		go func() {
			select {
			case <-ctx.Done():
				_ = l.Close()
			case <-stop:
			}
		}()
		for {
			c, err := l.Accept()
			if err != nil {
				return nil, err
			}
			if addrPortOf(c.RemoteAddr()).Addr().Unmap() != s.remoteIP {
				s.logf("rejected data connection from %s (address differs from control connection)", c.RemoteAddr())
				_ = c.Close()
				continue
			}
			return c, nil
		}
	case to.IsValid():
		dctx, cancel := context.WithTimeout(ctx, s.opt.dataWait)
		defer cancel()
		return s.nw.Dial(dctx, to)
	}
	return nil, errNoData
}

func (s *session) abortTransfer() {
	s.trMu.Lock()
	s.trAbt = true
	if s.trDC != nil {
		_ = s.trDC.Close()
	}
	s.trMu.Unlock()
}

// transfer 发送 150，建立数据连接并运行 fn，然后发送最终回复（226、426 或 425）。
// 传输期间继续读取控制连接：ABOR 中止传输，其他命令排队，之后处理。返回传输的字节数和是否成功。
func (s *session) transfer(openMsg string, fn func(dc net.Conn) (int64, error)) (int64, bool) {
	if s.pasv == nil && !s.portTo.IsValid() {
		s.reply(425, "Use PORT, EPRT, PASV or EPSV first")
		return 0, false
	}
	s.reply(150, openMsg)
	s.trMu.Lock()
	s.trDC, s.trAbt = nil, false
	s.trMu.Unlock()

	type result struct {
		n       int64
		err     error
		dataErr bool
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan result, 1)
	go func() {
		dc, err := s.openData(ctx)
		if err != nil {
			done <- result{err: err, dataErr: true}
			return
		}
		s.trMu.Lock()
		if s.trAbt {
			s.trMu.Unlock()
			_ = dc.Close()
			done <- result{err: errors.New("aborted")}
			return
		}
		s.trDC = dc
		s.trMu.Unlock()
		n, err := fn(timeoutConn{Conn: dc, d: dataStallTimeout})
		_ = dc.Close()
		done <- result{n: n, err: err}
	}()

	aborted := false
	var res result
wait:
	for {
		select {
		case res = <-done:
			break wait
		case line, ok := <-s.cmds:
			if !ok {
				s.dead = true
				aborted = true
				s.abortTransfer()
				cancel()
				res = <-done
				break wait
			}
			if strings.EqualFold(strings.TrimSpace(line), "ABOR") {
				aborted = true
				s.abortTransfer()
				cancel()
				res = <-done
				break wait
			}
			s.pending = append(s.pending, line)
		case <-s.quit:
			s.dead = true
			s.abortTransfer()
			cancel()
			res = <-done
			break wait
		}
	}
	switch {
	case aborted:
		if !s.dead {
			s.reply(426, "Transfer aborted")
			s.reply(226, "ABOR command successful")
		}
		return res.n, false
	case res.dataErr:
		s.reply(425, "Can't open data connection")
		return 0, false
	case res.err != nil:
		s.reply(426, "Connection closed; transfer aborted")
		return res.n, false
	}
	s.reply(226, "Transfer complete")
	return res.n, true
}

// ---- 列表 ----

type dirEntry struct {
	name string
	fi   fs.FileInfo
}

func (s *session) readDir(vdir string) ([]dirEntry, error) {
	d, err := s.root.Open(rel(vdir))
	if err != nil {
		return nil, err
	}
	defer d.Close()
	des, err := d.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	hideConf := s.inHiddenDir(vdir)
	var out []dirEntry
	for _, de := range des {
		name := de.Name()
		if strings.ContainsAny(name, "\r\n") || (hideConf && isConfName(name)) {
			continue
		}
		fi, err := s.root.Stat(path.Join(rel(vdir), name))
		if err != nil {
			if de.Type()&fs.ModeSymlink != 0 {
				continue // 指向根外或已失效的符号链接
			}
			if fi, err = de.Info(); err != nil {
				continue
			}
		}
		out = append(out, dirEntry{name, fi})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, nil
}

func (s *session) lsLine(name string, fi fs.FileInfo) string {
	perm, size := "-rw-r--r--", fi.Size()
	if s.opt.readOnly {
		perm = "-r--r--r--"
	}
	if fi.IsDir() {
		perm, size = "drwxr-xr-x", 4096
		if s.opt.readOnly {
			perm = "dr-xr-xr-x"
		}
	}
	t := fi.ModTime().UTC()
	now := time.Now().UTC()
	ts := t.Format("Jan _2  2006")
	if t.After(now.AddDate(0, -6, 0)) && t.Before(now.Add(time.Hour)) {
		ts = t.Format("Jan _2 15:04")
	}
	return fmt.Sprintf("%s   1 ftp      ftp      %12d %s %s\r\n", perm, size, ts, name)
}

func mlFacts(fi fs.FileInfo) string {
	typ := "file"
	if fi.IsDir() {
		typ = "dir"
	}
	f := "type=" + typ + ";"
	if !fi.IsDir() {
		f += fmt.Sprintf("size=%d;", fi.Size())
	}
	return f + "modify=" + fi.ModTime().UTC().Format("20060102150405") + ";"
}

// stripListOpts 去掉 LIST -la 之类的选项参数。
func stripListOpts(arg string) string {
	for strings.HasPrefix(arg, "-") {
		_, r, _ := strings.Cut(arg, " ")
		arg = strings.TrimLeft(r, " ")
	}
	return arg
}

func (s *session) cmdList(cmd, arg string) {
	if cmd != "MLSD" {
		arg = stripListOpts(arg)
	}
	vp, ok := s.vpath(arg)
	if !ok {
		s.reply(501, "Invalid path")
		return
	}
	if s.hidden(vp) {
		s.reply(550, "No such file or directory")
		return
	}
	fi, err := s.root.Stat(rel(vp))
	if err != nil {
		s.reply(550, fsMsg(err))
		return
	}
	var ents []dirEntry
	if fi.IsDir() {
		if ents, err = s.readDir(vp); err != nil {
			s.reply(550, fsMsg(err))
			return
		}
	} else {
		if cmd == "MLSD" {
			s.reply(501, "Not a directory")
			return
		}
		name := path.Base(vp)
		if cmd == "NLST" {
			name = strings.TrimPrefix(arg, "./")
			if name == "" {
				name = path.Base(vp)
			}
		}
		ents = []dirEntry{{name, fi}}
	}
	var b strings.Builder
	for _, e := range ents {
		switch cmd {
		case "LIST":
			b.WriteString(s.lsLine(e.name, e.fi))
		case "NLST":
			b.WriteString(e.name + "\r\n")
		case "MLSD":
			b.WriteString(mlFacts(e.fi) + " " + e.name + "\r\n")
		}
	}
	s.transfer("Here comes the directory listing", func(dc net.Conn) (int64, error) {
		n, err := io.WriteString(dc, b.String())
		return int64(n), err
	})
}

func (s *session) cmdMlst(arg string) {
	vp, ok := s.vpath(arg)
	if !ok {
		s.reply(501, "Invalid path")
		return
	}
	if s.hidden(vp) {
		s.reply(550, "No such file or directory")
		return
	}
	fi, err := s.root.Stat(rel(vp))
	if err != nil {
		s.reply(550, fsMsg(err))
		return
	}
	s.replyMulti(250, "Listing "+vp, []string{mlFacts(fi) + " " + vp}, "End")
}

// ---- 文件传输 ----

func (s *session) cmdRetr(arg string, rest int64) {
	if arg == "" {
		s.reply(501, "Missing file name")
		return
	}
	vp, ok := s.vpath(arg)
	if !ok {
		s.reply(501, "Invalid path")
		return
	}
	if s.hidden(vp) {
		s.reply(550, "No such file or directory")
		return
	}
	f, err := s.root.Open(rel(vp))
	if err != nil {
		s.reply(550, fsMsg(err))
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.IsDir() {
		s.reply(550, "Not a regular file")
		return
	}
	if rest > 0 {
		if rest > fi.Size() {
			s.reply(551, "Restart offset beyond end of file")
			return
		}
		if _, err := f.Seek(rest, io.SeekStart); err != nil {
			s.reply(550, "Cannot seek")
			return
		}
	}
	n, ok := s.transfer("Opening data connection for "+path.Base(vp), func(dc net.Conn) (int64, error) {
		return io.Copy(dc, f)
	})
	if ok {
		s.logf("download %s (%d bytes)", vp, n)
	} else {
		s.logf("download %s incomplete (%d bytes sent)", vp, n)
	}
}

func (s *session) cmdStor(cmd, arg string, rest int64) {
	if arg == "" {
		s.reply(501, "Missing file name")
		return
	}
	vp, ok := s.vpath(arg)
	if !ok {
		s.reply(501, "Invalid path")
		return
	}
	if s.opt.readOnly || vp == "/" || s.hidden(vp) {
		s.reply(550, "Permission denied")
		return
	}
	flags := os.O_WRONLY | os.O_CREATE
	switch {
	case cmd == "APPE":
		flags |= os.O_APPEND
	case rest == 0:
		flags |= os.O_TRUNC
	}
	f, err := s.root.OpenFile(rel(vp), flags, 0o644)
	if err != nil {
		s.reply(550, fsMsg(err))
		return
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || fi.IsDir() {
		s.reply(550, "Not a regular file")
		return
	}
	if cmd == "STOR" && rest > 0 {
		if _, err := f.Seek(rest, io.SeekStart); err != nil {
			s.reply(550, "Cannot seek")
			return
		}
	}
	n, ok := s.transfer("Ok to send data", func(dc net.Conn) (int64, error) {
		return io.Copy(f, dc)
	})
	verb := "upload"
	if cmd == "APPE" {
		verb = "append"
	}
	if ok {
		s.logf("%s %s (%d bytes)", verb, vp, n)
	} else {
		s.logf("%s %s incomplete (%d bytes received)", verb, vp, n)
	}
}

func (s *session) cmdSizeMdtm(size bool, arg string) {
	vp, ok := s.vpath(arg)
	if !ok || arg == "" {
		s.reply(501, "Invalid path")
		return
	}
	if s.hidden(vp) {
		s.reply(550, "No such file or directory")
		return
	}
	fi, err := s.root.Stat(rel(vp))
	if err != nil {
		s.reply(550, fsMsg(err))
		return
	}
	if fi.IsDir() {
		s.reply(550, "Not a regular file")
		return
	}
	if size {
		s.reply(213, strconv.FormatInt(fi.Size(), 10))
	} else {
		s.reply(213, fi.ModTime().UTC().Format("20060102150405"))
	}
}

// ---- 修改类命令 ----

// writable 解析路径并检查只读、根目录和隐藏规则；不通过时已经回复。
func (s *session) writable(arg string) (string, bool) {
	vp, ok := s.vpath(arg)
	if !ok || arg == "" {
		s.reply(501, "Invalid path")
		return "", false
	}
	if s.opt.readOnly || vp == "/" || s.hidden(vp) {
		s.reply(550, "Permission denied")
		return "", false
	}
	return vp, true
}

func (s *session) cmdDele(arg string) {
	vp, ok := s.writable(arg)
	if !ok {
		return
	}
	fi, err := s.root.Lstat(rel(vp))
	if err != nil {
		s.reply(550, fsMsg(err))
		return
	}
	if fi.IsDir() {
		s.reply(550, "Is a directory")
		return
	}
	if err := s.root.Remove(rel(vp)); err != nil {
		s.reply(550, fsMsg(err))
		return
	}
	s.logf("delete %s", vp)
	s.reply(250, "File deleted")
}

func (s *session) cmdMkd(arg string) {
	vp, ok := s.writable(arg)
	if !ok {
		return
	}
	if err := s.root.Mkdir(rel(vp), 0o755); err != nil {
		s.reply(550, fsMsg(err))
		return
	}
	s.logf("mkdir %s", vp)
	s.reply(257, ftpQuote(vp)+" created")
}

func (s *session) cmdRmd(arg string) {
	vp, ok := s.writable(arg)
	if !ok {
		return
	}
	fi, err := s.root.Lstat(rel(vp))
	if err != nil {
		s.reply(550, fsMsg(err))
		return
	}
	if !fi.IsDir() {
		s.reply(550, "Not a directory")
		return
	}
	if err := s.root.Remove(rel(vp)); err != nil {
		s.reply(550, "Cannot remove directory (not empty?)")
		return
	}
	s.logf("rmdir %s", vp)
	s.reply(250, "Directory removed")
}

func (s *session) cmdRnfr(arg string) {
	vp, ok := s.writable(arg)
	if !ok {
		return
	}
	if _, err := s.root.Lstat(rel(vp)); err != nil {
		s.reply(550, fsMsg(err))
		return
	}
	s.rnfr = vp
	s.reply(350, "Ready for RNTO")
}

func (s *session) cmdRnto(arg, from string) {
	if from == "" {
		s.reply(503, "Use RNFR first")
		return
	}
	to, ok := s.writable(arg)
	if !ok {
		return
	}
	if err := s.root.Rename(rel(from), rel(to)); err != nil {
		s.reply(550, fsMsg(err))
		return
	}
	s.logf("rename %s -> %s", from, to)
	s.reply(250, "Rename successful")
}
