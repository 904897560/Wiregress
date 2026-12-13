//go:build !windows

package ui

import "errors"

// RunTray 在非 Windows 平台不可用（托盘依赖 Windows 的原生 API，且要求无 CGO）。
func RunTray(app *App, web *Web) error {
	return errors.New("托盘只支持 Windows；请使用 wiregress-cli")
}
