// Package platform 封装平台相关能力：数据目录、DPAPI、开机自启、单实例、打开浏览器。
package platform

import (
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const appDir = "Wiregress"

// DataDir 返回数据目录：Windows 为 %APPDATA%\Wiregress，其他平台为用户配置目录下的 Wiregress。
func DataDir() (string, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, appDir), nil
}

const (
	prefixDPAPI = "dpapi:"
	prefixPlain = "plain:"
)

// Protect 加密敏感数据并返回可存入 JSON 的字符串。
// Windows 使用 DPAPI；其他平台只做 base64（仅供测试，不是加密）。
func Protect(data []byte) (string, error) {
	enc, prefix, err := protect(data)
	if err != nil {
		return "", err
	}
	return prefix + base64.StdEncoding.EncodeToString(enc), nil
}

// Unprotect 是 Protect 的逆操作。
func Unprotect(s string) ([]byte, error) {
	switch {
	case strings.HasPrefix(s, prefixDPAPI):
		raw, err := base64.StdEncoding.DecodeString(s[len(prefixDPAPI):])
		if err != nil {
			return nil, err
		}
		return unprotectDPAPI(raw)
	case strings.HasPrefix(s, prefixPlain):
		return base64.StdEncoding.DecodeString(s[len(prefixPlain):])
	}
	return nil, errors.New("未知的密文格式")
}
