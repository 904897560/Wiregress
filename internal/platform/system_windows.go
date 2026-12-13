//go:build windows

package platform

import (
	"errors"
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const runKey = `Software\Microsoft\Windows\CurrentVersion\Run`
const runValue = "Wiregress"

// registryRun 把 HKCU Run 键适配成 runStore。
type registryRun struct{ k registry.Key }

func (r registryRun) Get(name string) (string, bool, error) {
	v, _, err := r.k.GetStringValue(name)
	if errors.Is(err, registry.ErrNotExist) {
		return "", false, nil
	}
	return v, err == nil, err
}

func (r registryRun) Set(name, value string) error { return r.k.SetStringValue(name, value) }

func (r registryRun) Delete(name string) error {
	err := r.k.DeleteValue(name)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	return err
}

// MigrateAutostart 清理旧版 wgproxy 的自启值；之前开启过自启的，改写成新值名并指向当前 exe。
func MigrateAutostart() error {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE|registry.SET_VALUE)
	if errors.Is(err, registry.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer k.Close()
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	_, err = migrateRunValue(registryRun{k}, runValue, exe)
	return err
}

// AutostartEnabled 返回 HKCU Run 中是否已有本程序条目。
func AutostartEnabled() bool {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer k.Close()
	_, _, err = k.GetStringValue(runValue)
	return err == nil
}

// SetAutostart 在 HKCU\...\Run 写入或删除启动项，不需要管理员权限。
func SetAutostart(enable bool) error {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()
	if !enable {
		err := k.DeleteValue(runValue)
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return k.SetStringValue(runValue, `"`+exe+`"`)
}

// SingleInstance 用命名互斥量保证只有一个实例。已有实例时返回 ok=false。
func SingleInstance(name string) (release func(), ok bool, err error) {
	n, err := windows.UTF16PtrFromString(`Local\` + name)
	if err != nil {
		return nil, false, err
	}
	h, err := windows.CreateMutex(nil, false, n)
	if err != nil {
		if errors.Is(err, windows.ERROR_ALREADY_EXISTS) {
			if h != 0 {
				windows.CloseHandle(h)
			}
			return func() {}, false, nil
		}
		return nil, false, err
	}
	return func() { windows.CloseHandle(h) }, true, nil
}

// OpenBrowser 用系统默认浏览器打开 url。
func OpenBrowser(url string) error {
	cmd := exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd.Start()
}
