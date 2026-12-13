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
)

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
	return s, nil
}

// Save 原子写入配置文件（权限 0600）。
func (s *Settings) Save(path string) error {
	f := file{
		Version:     1,
		SocksPort:   s.SocksPort,
		HTTPPort:    s.HTTPPort,
		Username:    s.Username,
		ACLAllow:    nonNil(s.ACLAllow),
		ACLDeny:     nonNil(s.ACLDeny),
		AutoConnect: s.AutoConnect,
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
