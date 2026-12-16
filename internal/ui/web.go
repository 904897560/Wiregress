package ui

import (
	"crypto/rand"
	"crypto/subtle"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"wiregress/assets/icon"
	"wiregress/internal/auth"
	"wiregress/internal/config"
	"wiregress/internal/console"
	"wiregress/internal/netinfo"
	"wiregress/internal/service"
	"wiregress/internal/version"
	"wiregress/internal/wgconf"
)

//go:embed index.html
var indexHTML []byte

// Web 是本地配置页：只监听 127.0.0.1 的随机端口，URL 路径里带随机 token。
type Web struct {
	app   *App
	token string
	ln    net.Listener
	srv   *http.Server
	host  string // 127.0.0.1:port

	// 远程模式（见 NewRemoteWeb）：不带 token，要求登录；now 是可注入的时间来源。
	remote bool
	auth   *remoteAuth
	now    func() time.Time
}

// NewWeb 创建配置页服务（尚未监听）。
func NewWeb(app *App) (*Web, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	return &Web{app: app, token: hex.EncodeToString(b), now: time.Now}, nil
}

// Start 开始监听。
func (w *Web) Start() error {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	w.ln = ln
	w.host = ln.Addr().String()
	w.srv = &http.Server{
		Handler:           http.HandlerFunc(w.route),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
	}
	go w.srv.Serve(ln)
	return nil
}

// URL 返回带 token 的访问地址。
func (w *Web) URL() string { return "http://" + w.host + "/" + w.token + "/" }

// Close 关闭服务。
func (w *Web) Close() {
	if w.srv != nil {
		w.srv.Close()
	}
}

func (w *Web) route(rw http.ResponseWriter, r *http.Request) {
	h := rw.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy", "default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'none'")

	if w.remote {
		w.routeRemote(rw, r)
		return
	}
	// 防 DNS rebinding：Host 必须就是我们监听的地址。
	if r.Host != w.host {
		http.Error(rw, "forbidden", http.StatusForbidden)
		return
	}
	// 路径形如 /<token>/...
	rest, ok := strings.CutPrefix(r.URL.Path, "/")
	tok, sub, _ := strings.Cut(rest, "/")
	if !ok || subtle.ConstantTimeCompare([]byte(tok), []byte(w.token)) != 1 {
		http.NotFound(rw, r)
		return
	}
	if r.Method == http.MethodPost {
		// 防 CSRF：只接受 JSON，且 Origin（若有）必须是本页。
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			http.Error(rw, "content-type must be application/json", http.StatusUnsupportedMediaType)
			return
		}
		if o := r.Header.Get("Origin"); o != "" {
			if u, err := url.Parse(o); err != nil || u.Host != w.host {
				http.Error(rw, "bad origin", http.StatusForbidden)
				return
			}
		}
		r.Body = http.MaxBytesReader(rw, r.Body, 1<<20)
	}
	w.dispatch(rw, r, sub)
}

// dispatch 处理已通过访问检查的请求，本机模式和远程模式共用。
func (w *Web) dispatch(rw http.ResponseWriter, r *http.Request, sub string) {
	switch {
	case sub == "" && r.Method == http.MethodGet:
		rw.Header().Set("Content-Type", "text/html; charset=utf-8")
		rw.Write(indexHTML)
	case sub == "favicon.png" && r.Method == http.MethodGet:
		rw.Header().Set("Content-Type", "image/png")
		rw.Write(icon.Favicon)
	case sub == "api/state" && r.Method == http.MethodGet:
		writeJSON(rw, 200, w.state(true))
	case sub == "api/status" && r.Method == http.MethodGet:
		writeJSON(rw, 200, w.state(false))
	case sub == "api/serial-ports" && r.Method == http.MethodGet:
		w.handleSerialPorts(rw)
	case sub == "api/interfaces" && r.Method == http.MethodGet:
		w.handleInterfaces(rw)
	case sub == "api/save" && r.Method == http.MethodPost:
		w.handleSave(rw, r)
	case sub == "api/connect" && r.Method == http.MethodPost:
		w.result(rw, w.app.Connect())
	case sub == "api/disconnect" && r.Method == http.MethodPost:
		w.app.Disconnect()
		w.result(rw, nil)
	default:
		http.NotFound(rw, r)
	}
}

type settingsDTO struct {
	WGConfig    string `json:"wg_config"`
	SocksPort   int    `json:"socks_port"`
	HTTPPort    int    `json:"http_port"`
	Username    string `json:"username"`
	Password    string `json:"password"`
	ACLAllow    string `json:"acl_allow"`
	ACLDeny     string `json:"acl_deny"`
	AutoConnect bool   `json:"auto_connect"`

	Consoles []config.ConsoleMapping `json:"consoles"`

	RemoteAdmin     bool `json:"remote_admin"`
	RemoteAdminPort int  `json:"remote_admin_port"`
	HasPSK          bool `json:"has_psk"` // 只读：WireGuard 配置里是否有 PresharedKey

	// FTP 为 nil（旧页面不带该字段）时保存沿用原设置。
	FTP *config.FTPSettings `json:"ftp,omitempty"`
	// HTTPFiles 和 Shell 同样，为 nil 时沿用原设置。
	HTTPFiles *config.HTTPFilesSettings `json:"http_files,omitempty"`
	Shell     *config.ShellSettings     `json:"shell,omitempty"`
}

type httpFilesStatusDTO struct {
	Listen    []string `json:"listen"`
	LastError string   `json:"last_error"`
}

type shellStatusDTO struct {
	Listen    []string `json:"listen"`
	Sessions  int      `json:"sessions"`
	LastError string   `json:"last_error"`
}

type consoleStatusDTO struct {
	Listen    []string `json:"listen"`
	Port      string   `json:"port"`
	Open      bool     `json:"open"`
	Clients   int      `json:"clients"`
	RxBytes   uint64   `json:"rx_bytes"` // 串口 -> 网络
	TxBytes   uint64   `json:"tx_bytes"` // 网络 -> 串口
	LastError string   `json:"last_error"`
}

type statusDTO struct {
	Running   bool               `json:"running"`
	Text      string             `json:"text"`
	Handshake string             `json:"last_handshake"`
	RxBytes   uint64             `json:"rx_bytes"`
	TxBytes   uint64             `json:"tx_bytes"`
	Conns     int                `json:"conns"`
	Listen    []string           `json:"listen"`
	Consoles  []consoleStatusDTO `json:"consoles"`

	AdminListen  []string `json:"admin_listen"`  // 远程管理地址，如 http://10.8.0.4:9090/
	SidecarFile  string   `json:"sidecar_file"`  // 使用的同目录配置文件名（不含目录）
	SidecarError string   `json:"sidecar_error"` // 同目录配置文件全部无效时的错误

	FTPListen []string `json:"ftp_listen"` // FTP 监听地址，如 10.8.0.4:21 (FTP)
	FTPConns  int      `json:"ftp_conns"`
	FTPError  string   `json:"ftp_error"` // 最近一次 FTP 监听失败的原因

	HTTPFiles httpFilesStatusDTO `json:"http_files"`
	Shell     shellStatusDTO     `json:"shell"`
}

func consoleStatuses(st service.Status) []consoleStatusDTO {
	out := make([]consoleStatusDTO, 0, len(st.Consoles))
	for _, c := range st.Consoles {
		out = append(out, consoleStatusDTO{
			Listen: append([]string{}, c.Listen...), Port: c.Port, Open: c.Open, Clients: c.Clients,
			RxBytes: c.RxBytes, TxBytes: c.TxBytes, LastError: c.LastError,
		})
	}
	return out
}

func (w *Web) state(withSettings bool) map[string]any {
	st := w.app.Svc.Status()
	cs := Describe(st, time.Now())
	sidecarFile, sidecarErr := w.app.Sidecar()
	adminListen := st.AdminListen
	if adminListen == nil {
		adminListen = []string{}
	}
	ftpListen := st.FTP.Listen
	if ftpListen == nil {
		ftpListen = []string{}
	}
	hfListen := st.HTTPFiles.Listen
	if hfListen == nil {
		hfListen = []string{}
	}
	shellListen := st.Shell.Listen
	if shellListen == nil {
		shellListen = []string{}
	}
	out := map[string]any{
		"status": statusDTO{
			Running: cs.Running, Text: cs.Text, Handshake: cs.Last,
			RxBytes: st.RxBytes, TxBytes: st.TxBytes, Conns: st.Conns, Listen: st.Listen,
			Consoles:    consoleStatuses(st),
			AdminListen: adminListen, SidecarFile: sidecarFile, SidecarError: sidecarErr,
			FTPListen: ftpListen, FTPConns: st.FTP.Conns, FTPError: st.FTP.LastError,
			HTTPFiles: httpFilesStatusDTO{Listen: hfListen, LastError: st.HTTPFiles.LastError},
			Shell:     shellStatusDTO{Listen: shellListen, Sessions: st.Shell.Sessions, LastError: st.Shell.LastError},
		},
		"logs":    w.app.Log.Lines(200),
		"version": version.String(),
		"remote":  w.remote,
	}
	if withSettings {
		out["exe_dir"] = w.app.ExeDir
		s := w.app.Settings()
		consoles := s.Consoles
		if consoles == nil {
			consoles = []config.ConsoleMapping{}
		}
		ftp := s.FTP
		if ftp.Listen == nil {
			ftp.Listen = []string{}
		}
		hf, sh := s.HTTPFiles, s.Shell
		password := s.Password
		if w.remote && password != "" {
			password = wgconf.Unchanged // 远程页面不回显代理密码
		}
		out["settings"] = settingsDTO{
			WGConfig:    wgconf.MaskSecrets(s.WGConfig),
			SocksPort:   s.SocksPort,
			HTTPPort:    s.HTTPPort,
			Username:    s.Username,
			Password:    password,
			ACLAllow:    strings.Join(s.ACLAllow, "\n"),
			ACLDeny:     strings.Join(s.ACLDeny, "\n"),
			AutoConnect: s.AutoConnect,
			Consoles:    consoles,

			RemoteAdmin:     s.RemoteAdmin,
			RemoteAdminPort: s.RemoteAdminPort,
			HasPSK:          len(auth.PSKSet(s.WGConfig)) > 0,
			FTP:             &ftp,
			HTTPFiles:       &hf,
			Shell:           &sh,
		}
	}
	return out
}

func (w *Web) handleSave(rw http.ResponseWriter, r *http.Request) {
	var d settingsDTO
	if err := json.NewDecoder(r.Body).Decode(&d); err != nil {
		w.result(rw, fmt.Errorf("请求格式错误: %w", err))
		return
	}
	old := w.app.Settings()
	s := old
	text := strings.TrimSpace(d.WGConfig)
	if text == "" {
		s.WGConfig = ""
	} else {
		restored, err := wgconf.RestoreSecrets(d.WGConfig, old.WGConfig)
		if err != nil {
			w.result(rw, err)
			return
		}
		s.WGConfig = restored
	}
	s.SocksPort, s.HTTPPort = d.SocksPort, d.HTTPPort
	s.Username, s.Password = strings.TrimSpace(d.Username), d.Password
	if w.remote && d.Password == wgconf.Unchanged {
		s.Password = old.Password // 远程页面回显的是占位符，原样提交表示沿用
	}
	s.RemoteAdmin = d.RemoteAdmin
	if d.RemoteAdminPort != 0 { // 缺省（0）沿用原端口
		s.RemoteAdminPort = d.RemoteAdminPort
	}
	s.ACLAllow, s.ACLDeny = splitLines(d.ACLAllow), splitLines(d.ACLDeny)
	s.AutoConnect = d.AutoConnect
	if d.FTP != nil { // 缺省沿用原设置
		f := *d.FTP
		f.Root = strings.TrimSpace(f.Root)
		f.PassivePorts = strings.TrimSpace(f.PassivePorts)
		f.Listen = make([]string, 0, len(d.FTP.Listen))
		for _, l := range d.FTP.Listen {
			if n, err := config.NormalizeListen(l); err == nil {
				l = n
			}
			f.Listen = append(f.Listen, l)
		}
		s.FTP = f
	}
	if d.HTTPFiles != nil { // 缺省沿用原设置
		s.HTTPFiles = *d.HTTPFiles
	}
	if d.Shell != nil { // 缺省沿用原设置
		s.Shell = *d.Shell
		s.Shell.Program = strings.ToLower(strings.TrimSpace(s.Shell.Program))
	}
	s.Consoles = make([]config.ConsoleMapping, 0, len(d.Consoles))
	for _, m := range d.Consoles {
		m.Port = strings.TrimSpace(m.Port)
		s.Consoles = append(s.Consoles, m)
	}
	reconnected, err := w.app.Save(&s)
	if err != nil {
		writeJSON(rw, 400, map[string]any{"ok": false, "error": err.Error(), "reconnected": reconnected})
		return
	}
	writeJSON(rw, 200, map[string]any{"ok": true, "reconnected": reconnected})
}

// handleSerialPorts 返回系统串口列表。列举失败时仍返回 200，带 error 字段和空列表。
func (w *Web) handleSerialPorts(rw http.ResponseWriter) {
	ports, err := w.app.SerialPorts()
	if ports == nil {
		ports = []console.PortInfo{}
	}
	out := map[string]any{"ports": ports}
	if err != nil {
		out["ports"] = []console.PortInfo{}
		out["error"] = err.Error()
	}
	writeJSON(rw, 200, out)
}

// handleInterfaces 返回本机网卡列表。列举失败时仍返回 200，带 error 字段和空列表。
func (w *Web) handleInterfaces(rw http.ResponseWriter) {
	list, err := w.app.Interfaces()
	if list == nil || err != nil {
		list = []netinfo.Interface{}
	}
	out := map[string]any{"interfaces": list}
	if err != nil {
		out["error"] = err.Error()
	}
	writeJSON(rw, 200, out)
}

func (w *Web) result(rw http.ResponseWriter, err error) {
	if err != nil {
		writeJSON(rw, 400, map[string]any{"ok": false, "error": err.Error()})
		return
	}
	writeJSON(rw, 200, map[string]any{"ok": true})
}

func writeJSON(rw http.ResponseWriter, code int, v any) {
	rw.Header().Set("Content-Type", "application/json; charset=utf-8")
	rw.WriteHeader(code)
	_ = json.NewEncoder(rw).Encode(v)
}

// Port 返回监听端口，便于测试。
func (w *Web) Port() int {
	_, p, _ := net.SplitHostPort(w.host)
	n, _ := strconv.Atoi(p)
	return n
}

var errNoWeb = errors.New("配置页未启动")

// Open 用系统浏览器打开配置页。
func (w *Web) Open(open func(string) error) error {
	if w.ln == nil {
		return errNoWeb
	}
	return open(w.URL())
}
