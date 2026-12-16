// Package config 负责 config.json 的读写。WireGuard 配置（含私钥、预共享密钥）与代理密码
// 在落盘前用 platform.Protect 加密（Windows 为 DPAPI）。
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"wiregress/internal/acl"
	"wiregress/internal/platform"
	"wiregress/internal/wgconf"
)

const (
	DefaultSocksPort = 1080
	DefaultHTTPPort  = 8080

	// DefaultRemoteAdminPort 是隧道内远程管理页面的默认端口。
	DefaultRemoteAdminPort = 9090

	// DefaultFTPPort 是 FTP 控制端口的默认值。
	DefaultFTPPort = 21

	// FTPListenTunnel 是 FTP listen 列表里表示“每个隧道 IP”的取值。
	FTPListenTunnel = "tunnel"

	// DefaultHTTPFilesPort 是 HTTP 文件服务的默认端口。
	DefaultHTTPFilesPort = 8000

	// Telnet Shell 的默认值和取值范围。
	DefaultShellPort        = 2323
	DefaultShellProgram     = "powershell"
	DefaultShellMaxSessions = 5
	DefaultShellIdleMin     = 30
	MaxShellSessions        = 50
	MaxShellIdleMin         = 1440

	ShellProgramPowerShell = "powershell"
	ShellProgramCmd        = "cmd"
)

// HTTPFilesSettings 是 HTTP 文件服务的设置。根目录、监听地址和只读沿用 FTP 段。
type HTTPFilesSettings struct {
	Enabled bool `json:"enabled"`
	Port    int  `json:"port"`
}

// DefaultHTTPFiles 返回 HTTP 文件服务的默认设置（未启用）。
func DefaultHTTPFiles() HTTPFilesSettings {
	return HTTPFilesSettings{Port: DefaultHTTPFilesPort}
}

func (h *HTTPFilesSettings) applyDefaults() {
	if h.Port == 0 {
		h.Port = DefaultHTTPFilesPort
	}
}

// ShellSettings 是隧道内 Telnet Shell 的设置。
type ShellSettings struct {
	Enabled        bool   `json:"enabled"`
	Port           int    `json:"port"`
	Program        string `json:"program"`          // powershell 或 cmd
	MaxSessions    int    `json:"max_sessions"`     // 1-50
	IdleTimeoutMin int    `json:"idle_timeout_min"` // 1-1440，客户端无输入多久后断开
}

// DefaultShell 返回 Telnet Shell 的默认设置（未启用）。
func DefaultShell() ShellSettings {
	return ShellSettings{
		Port: DefaultShellPort, Program: DefaultShellProgram,
		MaxSessions: DefaultShellMaxSessions, IdleTimeoutMin: DefaultShellIdleMin,
	}
}

func (h *ShellSettings) applyDefaults() {
	d := DefaultShell()
	if h.Port == 0 {
		h.Port = d.Port
	}
	if h.Program == "" {
		h.Program = d.Program
	}
	if h.MaxSessions == 0 {
		h.MaxSessions = d.MaxSessions
	}
	if h.IdleTimeoutMin == 0 {
		h.IdleTimeoutMin = d.IdleTimeoutMin
	}
}

// FTPSettings 是匿名 FTP 服务器的设置。JSON 标签同时用于落盘（config.json 的 ftp 段）和配置页接口。
type FTPSettings struct {
	Enabled      bool     `json:"enabled"`
	Port         int      `json:"port"`
	Listen       []string `json:"listen"`        // tunnel、IPv4/IPv6 字面量、0.0.0.0、::
	Root         string   `json:"root"`          // 空表示 exe 所在目录
	ReadOnly     bool     `json:"read_only"`     // 只读：拒绝所有写操作
	PassivePorts string   `json:"passive_ports"` // 如 "50000-50100"，空表示由系统挑选
}

// DefaultFTP 返回 FTP 的默认设置（未启用）。
func DefaultFTP() FTPSettings {
	return FTPSettings{Port: DefaultFTPPort, Listen: []string{FTPListenTunnel}}
}

// applyDefaults 把缺失的字段填成默认值（旧配置文件没有 ftp 段，或段里缺字段）。
func (f *FTPSettings) applyDefaults() {
	if f.Port == 0 {
		f.Port = DefaultFTPPort
	}
	if len(f.Listen) == 0 {
		f.Listen = []string{FTPListenTunnel}
	}
}

// EffectiveRoot 返回实际使用的根目录：Root 为空时是 exeDir。
func (f FTPSettings) EffectiveRoot(exeDir string) string {
	if strings.TrimSpace(f.Root) == "" {
		return exeDir
	}
	return f.Root
}

// HasTunnel 报告 listen 是否包含 tunnel。
func (f FTPSettings) HasTunnel() bool {
	for _, l := range f.Listen {
		if strings.EqualFold(strings.TrimSpace(l), FTPListenTunnel) {
			return true
		}
	}
	return false
}

// ParsePassivePorts 解析 "a-b" 形式的被动端口范围。空串返回 (0, 0, nil)，表示没有限制。
func ParsePassivePorts(s string) (lo, hi int, err error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, 0, nil
	}
	a, b, ok := strings.Cut(s, "-")
	if !ok {
		return 0, 0, fmt.Errorf("被动端口范围 %q 格式应为 起始-结束，例如 50000-50100", s)
	}
	lo, err1 := strconv.Atoi(strings.TrimSpace(a))
	hi, err2 := strconv.Atoi(strings.TrimSpace(b))
	if err1 != nil || err2 != nil {
		return 0, 0, fmt.Errorf("被动端口范围 %q 格式应为 起始-结束，例如 50000-50100", s)
	}
	if lo < 1024 || hi > 65535 || lo > hi {
		return 0, 0, fmt.Errorf("被动端口范围 %q 无效（需要 1024 ≤ 起始 ≤ 结束 ≤ 65535）", s)
	}
	if hi-lo > 1000 {
		return 0, 0, fmt.Errorf("被动端口范围 %q 太大（结束 - 起始 不能超过 1000）", s)
	}
	return lo, hi, nil
}

// NormalizeListen 校验一个 listen 项并返回规范形式（tunnel 小写，IP 用标准文本）。
func NormalizeListen(s string) (string, error) {
	s = strings.TrimSpace(s)
	if strings.EqualFold(s, FTPListenTunnel) {
		return FTPListenTunnel, nil
	}
	a, err := netip.ParseAddr(s)
	if err != nil || a.Zone() != "" {
		return "", fmt.Errorf("FTP 监听地址 %q 无效（tunnel 或 IPv4/IPv6 地址）", s)
	}
	return a.Unmap().String(), nil
}

// Console 映射的默认值和上限。
const (
	DefaultConsoleBaud     = 9600
	MaxConsoleBaud         = 4000000
	DefaultConsoleDataBits = 8
	DefaultConsoleParity   = "none"
	DefaultConsoleStopBits = "1"
)

// ConsoleMapping 把一个 COM 口映射成隧道 IP 上的一个 Telnet 端口。
// JSON 标签同时用于落盘和配置页接口。
type ConsoleMapping struct {
	Enabled  bool   `json:"enabled"`
	Port     string `json:"port"`      // 如 COM3
	TCPPort  int    `json:"tcp_port"`  // 隧道 IP 上的监听端口
	Baud     int    `json:"baud"`      // 默认 9600
	DataBits int    `json:"data_bits"` // 5-8，默认 8
	Parity   string `json:"parity"`    // none/odd/even/mark/space，默认 none
	StopBits string `json:"stop_bits"` // "1"/"1.5"/"2"，默认 "1"
}

// applyDefaults 把零值字段填成默认值。
func (m *ConsoleMapping) applyDefaults() {
	if m.Baud == 0 {
		m.Baud = DefaultConsoleBaud
	}
	if m.DataBits == 0 {
		m.DataBits = DefaultConsoleDataBits
	}
	if m.Parity == "" {
		m.Parity = DefaultConsoleParity
	}
	if m.StopBits == "" {
		m.StopBits = DefaultConsoleStopBits
	}
}

// Settings 是内存中的明文配置。
type Settings struct {
	WGConfig    string // 完整 wg-quick 文本（含密钥）
	SocksPort   int
	HTTPPort    int
	Username    string
	Password    string
	ACLAllow    []string // 每项一个 CIDR 或 IP
	ACLDeny     []string
	AutoConnect bool
	Consoles    []ConsoleMapping

	// RemoteAdmin 控制是否在隧道 IP 上提供远程管理页面；旧配置文件缺该字段时为 true。
	RemoteAdmin     bool
	RemoteAdminPort int
	// FTP 是匿名 FTP 服务器设置。
	FTP FTPSettings
	// HTTPFiles 是 HTTP 文件服务设置；根目录、监听地址和只读沿用 FTP 段。
	HTTPFiles HTTPFilesSettings
	// Shell 是隧道内 Telnet Shell 设置。
	Shell ShellSettings
	// SidecarHash 是最近一次导入的同目录配置文件内容的 SHA-256（hex）。
	SidecarHash string
}

// file 是落盘格式。敏感字段是密文。
type file struct {
	Version     int      `json:"version"`
	WGConfigEnc string   `json:"wg_config_enc,omitempty"`
	SocksPort   int      `json:"socks_port"`
	HTTPPort    int      `json:"http_port"`
	Username    string   `json:"username"`
	PasswordEnc string   `json:"password_enc"`
	ACLAllow    []string `json:"acl_allow"`
	ACLDeny     []string `json:"acl_deny"`
	AutoConnect bool     `json:"auto_connect"`

	Consoles []ConsoleMapping `json:"consoles"`

	RemoteAdmin     *bool  `json:"remote_admin,omitempty"` // nil（旧配置）按 true 处理
	RemoteAdminPort int    `json:"remote_admin_port,omitempty"`
	SidecarHash     string `json:"sidecar_hash,omitempty"`

	FTP       *FTPSettings       `json:"ftp,omitempty"`        // nil（旧配置）按默认值处理
	HTTPFiles *HTTPFilesSettings `json:"http_files,omitempty"` // 同上
	Shell     *ShellSettings     `json:"shell,omitempty"`      // 同上
}

// DefaultPath 返回默认配置文件路径。
func DefaultPath() (string, error) {
	d, err := platform.DataDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(d, "config.json"), nil
}

// Defaults 返回首次运行的默认配置。用户名和密码为空，表示不启用代理认证。
func Defaults() *Settings {
	return &Settings{
		SocksPort:   DefaultSocksPort,
		HTTPPort:    DefaultHTTPPort,
		AutoConnect: true,

		RemoteAdmin:     true,
		RemoteAdminPort: DefaultRemoteAdminPort,
		FTP:             DefaultFTP(),
		HTTPFiles:       DefaultHTTPFiles(),
		Shell:           DefaultShell(),
	}
}

// AuthEnabled 报告是否启用代理认证（用户名和密码都已填写）。
func (s *Settings) AuthEnabled() bool {
	return s.Username != "" && s.Password != ""
}

// Load 读取配置；文件不存在时生成默认配置并保存。
func Load(path string) (*Settings, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		s := Defaults()
		if err := s.Save(path); err != nil {
			return nil, err
		}
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	var f file
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("config.json 解析失败: %w", err)
	}
	s := &Settings{
		SocksPort:   f.SocksPort,
		HTTPPort:    f.HTTPPort,
		Username:    f.Username,
		ACLAllow:    f.ACLAllow,
		ACLDeny:     f.ACLDeny,
		AutoConnect: f.AutoConnect,
		Consoles:    f.Consoles, // 旧配置文件没有该字段时为空列表

		RemoteAdmin:     f.RemoteAdmin == nil || *f.RemoteAdmin,
		RemoteAdminPort: f.RemoteAdminPort,
		SidecarHash:     f.SidecarHash,
		FTP:             DefaultFTP(),
		HTTPFiles:       DefaultHTTPFiles(),
		Shell:           DefaultShell(),
	}
	if f.HTTPFiles != nil {
		s.HTTPFiles = *f.HTTPFiles
		s.HTTPFiles.applyDefaults()
	}
	if f.Shell != nil {
		s.Shell = *f.Shell
		s.Shell.applyDefaults()
	}
	if f.FTP != nil {
		s.FTP = *f.FTP
		s.FTP.Listen = append([]string(nil), f.FTP.Listen...)
		s.FTP.applyDefaults()
	}
	for i := range s.Consoles {
		s.Consoles[i].applyDefaults()
	}
	if f.WGConfigEnc != "" {
		b, err := platform.Unprotect(f.WGConfigEnc)
		if err != nil {
			return nil, fmt.Errorf("解密 WireGuard 配置失败（换了用户或机器？）: %w", err)
		}
		s.WGConfig = string(b)
	}
	if f.PasswordEnc != "" {
		b, err := platform.Unprotect(f.PasswordEnc)
		if err != nil {
			return nil, fmt.Errorf("解密代理密码失败: %w", err)
		}
		s.Password = string(b)
	}
	if s.SocksPort == 0 {
		s.SocksPort = DefaultSocksPort
	}
	if s.HTTPPort == 0 {
		s.HTTPPort = DefaultHTTPPort
	}
	if s.RemoteAdminPort == 0 {
		s.RemoteAdminPort = DefaultRemoteAdminPort
	}
	return s, nil
}

// Save 原子写入配置文件（权限 0600）。
func (s *Settings) Save(path string) error {
	remote := s.RemoteAdmin
	f := file{
		Version:     1,
		SocksPort:   s.SocksPort,
		HTTPPort:    s.HTTPPort,
		Username:    s.Username,
		ACLAllow:    nonNil(s.ACLAllow),
		ACLDeny:     nonNil(s.ACLDeny),
		AutoConnect: s.AutoConnect,
		Consoles:    append([]ConsoleMapping{}, s.Consoles...),

		RemoteAdmin:     &remote,
		RemoteAdminPort: s.RemoteAdminPort,
		SidecarHash:     s.SidecarHash,
	}
	ftp := s.FTP
	ftp.Listen = nonNil(ftp.Listen)
	f.FTP = &ftp
	hf := s.HTTPFiles
	f.HTTPFiles = &hf
	sh := s.Shell
	f.Shell = &sh
	var err error
	if s.WGConfig != "" {
		if f.WGConfigEnc, err = platform.Protect([]byte(s.WGConfig)); err != nil {
			return fmt.Errorf("加密 WireGuard 配置失败: %w", err)
		}
	}
	if s.Password != "" {
		if f.PasswordEnc, err = platform.Protect([]byte(s.Password)); err != nil {
			return fmt.Errorf("加密代理密码失败: %w", err)
		}
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Chmod(tmpName, 0o600); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// Validate 检查设置是否合法；WGConfig 为空是允许的（尚未导入）。
func (s *Settings) Validate() error {
	if err := checkPort("SOCKS5 端口", s.SocksPort); err != nil {
		return err
	}
	if err := checkPort("HTTP 代理端口", s.HTTPPort); err != nil {
		return err
	}
	if s.SocksPort == s.HTTPPort {
		return errors.New("SOCKS5 与 HTTP 代理端口不能相同")
	}
	if err := s.validateRemoteAdmin(); err != nil {
		return err
	}
	if err := s.validateFTP(); err != nil {
		return err
	}
	if err := s.validateHTTPFiles(); err != nil {
		return err
	}
	if err := s.validateShell(); err != nil {
		return err
	}
	if (s.Username == "") != (s.Password == "") {
		return errors.New("用户名和密码需同时填写或同时留空")
	}
	if s.Username != "" && strings.TrimSpace(s.Username) == "" {
		return errors.New("用户名不能只包含空白字符")
	}
	if strings.Contains(s.Username, ":") {
		return errors.New("用户名不能包含冒号")
	}
	if len(s.Username) > 255 || len(s.Password) > 255 {
		return errors.New("用户名和密码不能超过 255 字节")
	}
	if _, err := acl.ParseList(s.ACLAllow); err != nil {
		return fmt.Errorf("允许列表: %w", err)
	}
	if _, err := acl.ParseList(s.ACLDeny); err != nil {
		return fmt.Errorf("拒绝列表: %w", err)
	}
	if strings.TrimSpace(s.WGConfig) != "" {
		if _, err := wgconf.Parse(s.WGConfig); err != nil {
			return fmt.Errorf("WireGuard 配置: %w", err)
		}
	}
	return s.validateConsoles()
}

// validateRemoteAdmin 检查远程管理端口：范围，以及不与代理端口、任何 console 的 TCP 端口冲突
// （已启用和未启用的 console 都检查）。
func (s *Settings) validateRemoteAdmin() error {
	if err := checkPort("远程管理端口", s.RemoteAdminPort); err != nil {
		return err
	}
	if s.RemoteAdminPort == s.SocksPort {
		return fmt.Errorf("远程管理端口 %d 与 SOCKS5 端口冲突", s.RemoteAdminPort)
	}
	if s.RemoteAdminPort == s.HTTPPort {
		return fmt.Errorf("远程管理端口 %d 与 HTTP 代理端口冲突", s.RemoteAdminPort)
	}
	for i, m := range s.Consoles {
		if m.TCPPort == s.RemoteAdminPort {
			return fmt.Errorf("远程管理端口 %d 与 Console 映射 #%d 的 TCP 端口冲突", s.RemoteAdminPort, i+1)
		}
	}
	return nil
}

// validateFTP 检查 FTP 设置。格式类字段（端口范围、listen 项、被动端口格式）始终检查；
// 运行相关的项（与其他端口冲突、根目录是否存在）只在 enabled 时检查。
func (s *Settings) validateFTP() error {
	f := s.FTP
	if err := checkPort("FTP 端口", f.Port); err != nil {
		return err
	}
	if len(f.Listen) == 0 {
		return errors.New("FTP 监听地址不能为空")
	}
	seen := map[string]bool{}
	for _, l := range f.Listen {
		n, err := NormalizeListen(l)
		if err != nil {
			return err
		}
		if seen[n] {
			return fmt.Errorf("FTP 监听地址 %q 重复", l)
		}
		seen[n] = true
	}
	lo, hi, err := ParsePassivePorts(f.PassivePorts)
	if err != nil {
		return err
	}
	if hi != 0 && f.Port >= lo && f.Port <= hi {
		return fmt.Errorf("FTP 被动端口范围 %s 不能包含 FTP 控制端口 %d", f.PassivePorts, f.Port)
	}
	if !f.Enabled {
		return nil
	}
	if f.HasTunnel() {
		type used struct {
			name string
			port int
		}
		others := []used{{"SOCKS5 端口", s.SocksPort}, {"HTTP 代理端口", s.HTTPPort}, {"远程管理端口", s.RemoteAdminPort}}
		for i, m := range s.Consoles {
			others = append(others, used{fmt.Sprintf("Console 映射 #%d 的 TCP 端口", i+1), m.TCPPort})
		}
		if s.HTTPFiles.Enabled {
			others = append(others, used{"HTTP 文件服务端口", s.HTTPFiles.Port})
		}
		if s.Shell.Enabled {
			others = append(others, used{"Telnet Shell 端口", s.Shell.Port})
		}
		for _, o := range others {
			if f.Port == o.port {
				return fmt.Errorf("FTP 端口 %d 与%s冲突", f.Port, o.name)
			}
			if hi != 0 && o.port >= lo && o.port <= hi {
				return fmt.Errorf("FTP 被动端口范围 %s 包含%s %d", f.PassivePorts, o.name, o.port)
			}
		}
	}
	if strings.TrimSpace(f.Root) != "" {
		fi, err := os.Stat(f.Root)
		if err != nil {
			return fmt.Errorf("FTP 根目录 %q 不可用: %w", f.Root, err)
		}
		if !fi.IsDir() {
			return fmt.Errorf("FTP 根目录 %q 不是目录", f.Root)
		}
	}
	return nil
}

type usedPort struct {
	name string
	port int
}

// tunnelPorts 列出隧道 IP 上其他服务占用的端口，用于冲突检查。
// 代理、远程管理和 Console 不论是否启用都算；HTTP 文件服务在启用且 FTP 段的监听含 tunnel 时才算。
func (s *Settings) tunnelPorts(withHTTPFiles bool) []usedPort {
	ports := []usedPort{{"SOCKS5 端口", s.SocksPort}, {"HTTP 代理端口", s.HTTPPort}, {"远程管理端口", s.RemoteAdminPort}}
	for i, m := range s.Consoles {
		ports = append(ports, usedPort{fmt.Sprintf("Console 映射 #%d 的 TCP 端口", i+1), m.TCPPort})
	}
	if withHTTPFiles && s.HTTPFiles.Enabled && s.FTP.HasTunnel() {
		ports = append(ports, usedPort{"HTTP 文件服务端口", s.HTTPFiles.Port})
	}
	return ports
}

// checkAgainstFTP 检查 port 与 FTP 控制端口和被动范围（FTP 启用且监听含 tunnel 时）是否冲突。
func (s *Settings) checkAgainstFTP(label string, port int) error {
	f := s.FTP
	if !f.Enabled || !f.HasTunnel() {
		return nil
	}
	if port == f.Port {
		return fmt.Errorf("%s %d 与 FTP 端口冲突", label, port)
	}
	if lo, hi, _ := ParsePassivePorts(f.PassivePorts); hi != 0 && port >= lo && port <= hi {
		return fmt.Errorf("%s %d 落在 FTP 被动端口范围 %s 内", label, port, f.PassivePorts)
	}
	return nil
}

// validateHTTPFiles 检查 HTTP 文件服务设置。端口范围始终检查；冲突和根目录只在 enabled 时检查。
func (s *Settings) validateHTTPFiles() error {
	h := s.HTTPFiles
	if err := checkPort("HTTP 文件服务端口", h.Port); err != nil {
		return err
	}
	if !h.Enabled {
		return nil
	}
	if s.FTP.HasTunnel() {
		for _, o := range s.tunnelPorts(false) {
			if h.Port == o.port {
				return fmt.Errorf("HTTP 文件服务端口 %d 与%s冲突", h.Port, o.name)
			}
		}
		if s.Shell.Enabled && h.Port == s.Shell.Port {
			return fmt.Errorf("HTTP 文件服务端口 %d 与 Telnet Shell 端口冲突", h.Port)
		}
		if err := s.checkAgainstFTP("HTTP 文件服务端口", h.Port); err != nil {
			return err
		}
	}
	if strings.TrimSpace(s.FTP.Root) != "" {
		fi, err := os.Stat(s.FTP.Root)
		if err != nil {
			return fmt.Errorf("HTTP 文件服务根目录 %q 不可用: %w", s.FTP.Root, err)
		}
		if !fi.IsDir() {
			return fmt.Errorf("HTTP 文件服务根目录 %q 不是目录", s.FTP.Root)
		}
	}
	return nil
}

// validateShell 检查 Telnet Shell 设置。取值范围始终检查；端口冲突只在 enabled 时检查
// （Shell 只监听隧道 IP，所以与所有隧道端口比较）。
func (s *Settings) validateShell() error {
	sh := s.Shell
	if err := checkPort("Telnet Shell 端口", sh.Port); err != nil {
		return err
	}
	switch sh.Program {
	case ShellProgramPowerShell, ShellProgramCmd:
	default:
		return fmt.Errorf("Telnet Shell 程序 %q 无效（powershell 或 cmd）", sh.Program)
	}
	if sh.MaxSessions < 1 || sh.MaxSessions > MaxShellSessions {
		return fmt.Errorf("Telnet Shell 最大会话数 %d 无效（1-%d）", sh.MaxSessions, MaxShellSessions)
	}
	if sh.IdleTimeoutMin < 1 || sh.IdleTimeoutMin > MaxShellIdleMin {
		return fmt.Errorf("Telnet Shell 空闲超时 %d 分钟无效（1-%d）", sh.IdleTimeoutMin, MaxShellIdleMin)
	}
	if !sh.Enabled {
		return nil
	}
	for _, o := range s.tunnelPorts(true) {
		if sh.Port == o.port {
			return fmt.Errorf("Telnet Shell 端口 %d 与%s冲突", sh.Port, o.name)
		}
	}
	return s.checkAgainstFTP("Telnet Shell 端口", sh.Port)
}

// validateConsoles 检查所有映射（不论是否启用）。错误信息指出是第几条映射。
func (s *Settings) validateConsoles() error {
	tcpPorts := map[int]int{}    // TCP 端口 -> 第一次出现的映射序号
	comPorts := map[string]int{} // 大写 COM 口名 -> 序号
	for i, m := range s.Consoles {
		n := i + 1
		if strings.TrimSpace(m.Port) == "" {
			return fmt.Errorf("Console 映射 #%d: COM 口不能为空", n)
		}
		if m.TCPPort < 1 || m.TCPPort > 65535 {
			return fmt.Errorf("Console 映射 #%d: TCP 端口 %d 无效（1-65535）", n, m.TCPPort)
		}
		if m.TCPPort == s.SocksPort {
			return fmt.Errorf("Console 映射 #%d: TCP 端口 %d 与 SOCKS5 端口冲突", n, m.TCPPort)
		}
		if m.TCPPort == s.HTTPPort {
			return fmt.Errorf("Console 映射 #%d: TCP 端口 %d 与 HTTP 代理端口冲突", n, m.TCPPort)
		}
		if first, ok := tcpPorts[m.TCPPort]; ok {
			return fmt.Errorf("Console 映射 #%d: TCP 端口 %d 与映射 #%d 重复", n, m.TCPPort, first)
		}
		tcpPorts[m.TCPPort] = n
		key := strings.ToUpper(strings.TrimSpace(m.Port))
		if first, ok := comPorts[key]; ok {
			return fmt.Errorf("Console 映射 #%d: %s 与映射 #%d 重复，同一个 COM 口只能映射一次", n, m.Port, first)
		}
		comPorts[key] = n
		if m.Baud < 1 || m.Baud > MaxConsoleBaud {
			return fmt.Errorf("Console 映射 #%d: 波特率 %d 无效（1-%d）", n, m.Baud, MaxConsoleBaud)
		}
		if m.DataBits < 5 || m.DataBits > 8 {
			return fmt.Errorf("Console 映射 #%d: 数据位 %d 无效（5-8）", n, m.DataBits)
		}
		switch m.Parity {
		case "none", "odd", "even", "mark", "space":
		default:
			return fmt.Errorf("Console 映射 #%d: 校验 %q 无效（none/odd/even/mark/space）", n, m.Parity)
		}
		switch m.StopBits {
		case "1", "1.5", "2":
		default:
			return fmt.Errorf("Console 映射 #%d: 停止位 %q 无效（1/1.5/2）", n, m.StopBits)
		}
	}
	return nil
}

func checkPort(name string, p int) error {
	if p < 1 || p > 65535 {
		return fmt.Errorf("%s 无效（1-65535）", name)
	}
	return nil
}

// ACL 构造 ACL 对象。
func (s *Settings) ACL() (*acl.ACL, error) {
	allow, err := acl.ParseList(s.ACLAllow)
	if err != nil {
		return nil, err
	}
	deny, err := acl.ParseList(s.ACLDeny)
	if err != nil {
		return nil, err
	}
	return acl.New(allow, deny), nil
}

// Secrets 返回需要在日志中脱敏的字符串。
func (s *Settings) Secrets() []string {
	var out []string
	if s.Password != "" {
		out = append(out, s.Password)
	}
	if c, err := wgconf.Parse(s.WGConfig); err == nil {
		out = append(out, c.PrivateKey)
		for _, p := range c.Peers {
			if p.PresharedKey != "" {
				out = append(out, p.PresharedKey)
			}
		}
	}
	return out
}
