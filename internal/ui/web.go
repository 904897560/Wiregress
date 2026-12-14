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
	"wiregress/internal/config"
	"wiregress/internal/console"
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
}

// NewWeb 创建配置页服务（尚未监听）。
func NewWeb(app *App) (*Web, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	return &Web{app: app, token: hex.EncodeToString(b)}, nil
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
	out := map[string]any{
		"status": statusDTO{
			Running: cs.Running, Text: cs.Text, Handshake: cs.Last,
			RxBytes: st.RxBytes, TxBytes: st.TxBytes, Conns: st.Conns, Listen: st.Listen,
			Consoles: consoleStatuses(st),
		},
		"logs":    w.app.Log.Lines(200),
		"version": version.String(),
	}
	if withSettings {
		s := w.app.Settings()
		consoles := s.Consoles
		if consoles == nil {
			consoles = []config.ConsoleMapping{}
		}
		out["settings"] = settingsDTO{
			WGConfig:    wgconf.MaskSecrets(s.WGConfig),
			SocksPort:   s.SocksPort,
			HTTPPort:    s.HTTPPort,
			Username:    s.Username,
			Password:    s.Password,
			ACLAllow:    strings.Join(s.ACLAllow, "\n"),
			ACLDeny:     strings.Join(s.ACLDeny, "\n"),
			AutoConnect: s.AutoConnect,
			Consoles:    consoles,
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
	s.ACLAllow, s.ACLDeny = splitLines(d.ACLAllow), splitLines(d.ACLDeny)
	s.AutoConnect = d.AutoConnect
	s.Consoles = make([]config.ConsoleMapping, 0, len(d.Consoles))
	for _, m := range d.Consoles {
		m.Port = strings.TrimSpace(m.Port)
		s.Consoles = append(s.Consoles, m)
	}
	w.result(rw, w.app.Save(&s))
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
