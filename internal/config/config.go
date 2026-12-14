// Package config 负责 config.json 的读写。WireGuard 配置（含私钥、预共享密钥）与代理密码
// 在落盘前用 platform.Protect 加密（Windows 为 DPAPI）。
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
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
)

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
