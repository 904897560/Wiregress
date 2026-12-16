// Package ui 包含托盘（仅 Windows）和本地配置页，二者共用 App 作为控制层。
package ui

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"wiregress/internal/auth"
	"wiregress/internal/config"
	"wiregress/internal/console"
	"wiregress/internal/logx"
	"wiregress/internal/netinfo"
	"wiregress/internal/proxy"
	"wiregress/internal/service"
)

// App 把配置持久化和 service 的启停绑在一起。
type App struct {
	Svc     *service.Service
	Log     *logx.Writer
	Logger  proxy.Logger
	CfgPath string
	// SerialLister 列出系统串口；nil 时使用 Svc 的 SerialLister（测试可注入假实现）。
	SerialLister console.Lister
	// NetLister 列出本机网卡；nil 时使用 netinfo.List（测试可注入假实现）。
	NetLister func() ([]netinfo.Interface, error)
	// ExeDir 是 exe 所在目录，配置页用它作为 FTP 根目录输入框的占位文字。
	ExeDir string
	// Limiter 是 PresharedKey 登录失败限速器，远程管理和 Telnet Shell 共用同一个实例。
	// NewApp 创建；main 把同一个实例交给 service.Service。
	Limiter *auth.Limiter

	// busy 防止并发的连接/断开/保存互相踩踏。
	busy sync.Mutex

	mu  sync.Mutex
	set *config.Settings

	// 同目录配置文件的状态：使用的文件名（不含目录）和全部无效时的错误。
	sidecarFile, sidecarErr string
}

// SetSidecar 记录同目录配置文件的导入结果，供配置页状态区和托盘显示。
func (a *App) SetSidecar(file, errMsg string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.sidecarFile, a.sidecarErr = file, errMsg
}

// Sidecar 返回使用的同目录配置文件名和错误信息。
func (a *App) Sidecar() (file, errMsg string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sidecarFile, a.sidecarErr
}

// NewApp 创建 App 并登记日志脱敏项。
func NewApp(svc *service.Service, logw *logx.Writer, logger proxy.Logger, cfgPath string, set *config.Settings) *App {
	a := &App{Svc: svc, Log: logw, Logger: logger, CfgPath: cfgPath, set: set, Limiter: auth.NewLimiter()}
	a.refreshSecrets()
	return a
}

func (a *App) refreshSecrets() {
	if a.Log != nil {
		a.Log.SetSecrets(a.set.Secrets()...)
	}
}

// Settings 返回当前设置的副本。
func (a *App) Settings() config.Settings {
	a.mu.Lock()
	defer a.mu.Unlock()
	c := *a.set
	c.ACLAllow = append([]string(nil), a.set.ACLAllow...)
	c.ACLDeny = append([]string(nil), a.set.ACLDeny...)
	c.Consoles = append([]config.ConsoleMapping(nil), a.set.Consoles...)
	c.FTP.Listen = append([]string(nil), a.set.FTP.Listen...)
	return c
}

// SerialPorts 列出系统串口。
func (a *App) SerialPorts() ([]console.PortInfo, error) {
	if a.SerialLister != nil {
		return a.SerialLister()
	}
	return a.Svc.ListSerialPorts()
}

// Interfaces 列出本机网卡。
func (a *App) Interfaces() ([]netinfo.Interface, error) {
	if a.NetLister != nil {
		return a.NetLister()
	}
	return netinfo.List()
}

// Connect 用当前设置启动。
func (a *App) Connect() error {
	a.busy.Lock()
	defer a.busy.Unlock()
	return a.connectLocked()
}

func (a *App) connectLocked() error {
	set := a.Settings()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err := a.Svc.Start(ctx, &set)
	if err != nil {
		proxy.Logf(a.Logger, "连接失败: %v", err)
	}
	return err
}

// Disconnect 停止服务。
func (a *App) Disconnect() {
	a.busy.Lock()
	defer a.busy.Unlock()
	a.Svc.Stop()
}

// Save 校验并保存设置；如果当前正在运行，则热应用新设置。
// 只有 WireGuard 配置变化才会重连（reconnected=true）。
// 配置先写盘；应用失败时返回的错误以“已保存，但应用失败”开头，此时配置已保存。
func (a *App) Save(s *config.Settings) (reconnected bool, err error) {
	if err := s.Validate(); err != nil {
		return false, err
	}
	a.busy.Lock()
	defer a.busy.Unlock()
	if err := s.Save(a.CfgPath); err != nil {
		return false, err
	}
	a.mu.Lock()
	a.set = s
	a.refreshSecrets()
	a.mu.Unlock()
	proxy.Logf(a.Logger, "配置已保存")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	reconnected, err = a.Svc.Apply(ctx, s)
	if err != nil {
		proxy.Logf(a.Logger, "应用配置失败: %v", err)
		return reconnected, fmt.Errorf("已保存，但应用失败: %w", err)
	}
	return reconnected, nil
}

// ConnState 描述连接状态，供托盘和配置页显示。
type ConnState struct {
	Running   bool
	Handshake bool
	Text      string // 已连接 / 等待握手 / 未连接
	Last      string // 最近握手的描述
}

// Describe 把 service.Status 转成可读文本。
func Describe(st service.Status, now time.Time) ConnState {
	switch {
	case !st.Running:
		return ConnState{Text: "未连接", Last: "无"}
	case st.LastHandshake.IsZero():
		return ConnState{Running: true, Text: "已启动，等待握手", Last: "尚未握手"}
	}
	return ConnState{Running: true, Handshake: true, Text: "已连接", Last: ago(now.Sub(st.LastHandshake)) + "（" + st.LastHandshake.Format("15:04:05") + "）"}
}

func ago(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d 秒前", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%d 分钟前", int(d.Minutes()))
	}
	return fmt.Sprintf("%d 小时前", int(d.Hours()))
}

// splitLines 把文本框内容拆成非空行。
func splitLines(s string) []string {
	var out []string
	for _, l := range strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	return out
}
