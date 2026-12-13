//go:build !windows

package platform

import (
	"os/exec"
	"runtime"
)

// AutostartEnabled 在非 Windows 平台恒为 false。
func AutostartEnabled() bool { return false }

// MigrateAutostart 在非 Windows 平台无事可做。
func MigrateAutostart() error { return nil }

// SetAutostart 在非 Windows 平台不支持。
func SetAutostart(bool) error { return errUnsupported }

// SingleInstance 在非 Windows 平台不做限制。
func SingleInstance(string) (func(), bool, error) { return func() {}, true, nil }

// OpenBrowser 用系统默认浏览器打开 url。
func OpenBrowser(url string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.Command("open", url).Start()
	default:
		return exec.Command("xdg-open", url).Start()
	}
}
