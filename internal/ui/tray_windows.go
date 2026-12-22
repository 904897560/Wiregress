//go:build windows

package ui

import (
	"strings"
	"sync/atomic"
	"time"

	"fyne.io/systray"

	"wiregress/internal/platform"
	"wiregress/internal/proxy"
	"wiregress/internal/version"
)

// RunTray 显示托盘图标并阻塞，直到用户选择“退出”。
func RunTray(app *App, web *Web) error {
	systray.Run(func() { onReady(app, web) }, func() {})
	return nil
}

// truncate 把 s 截成最多 n 个字符，超出时以 … 结尾。
func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

func onReady(app *App, web *Web) {
	var connected atomic.Bool // 当前托盘图标是否为已连接；refresh 会被多个 goroutine 调用
	systray.SetIcon(iconOff)
	systray.SetTitle("Wiregress")
	title := "Wiregress " + version.String()
	systray.SetTooltip(title)

	mVer := systray.AddMenuItem(title, "")
	mVer.Disable()
	mState := systray.AddMenuItem("状态：未连接", "")
	mState.Disable()
	mHS := systray.AddMenuItem("最近握手：无", "")
	mHS.Disable()
	mAdmin := systray.AddMenuItem("远程管理：", "") // 连接后才显示
	mAdmin.Disable()
	mAdmin.Hide()
	mSidecar := systray.AddMenuItem("配置文件错误", "") // 同目录配置文件全部无效时显示
	mSidecar.Disable()
	mSidecar.Hide()
	systray.AddSeparator()
	mToggle := systray.AddMenuItem("连接", "连接或断开 WireGuard")
	mOpen := systray.AddMenuItem("打开配置", "在浏览器中打开配置页")
	mAuto := systray.AddMenuItemCheckbox("开机自启", "写入 HKCU\\...\\Run，不需要管理员权限", platform.AutostartEnabled())
	systray.AddSeparator()
	mQuit := systray.AddMenuItem("退出", "")

	refresh := func() {
		st := app.Svc.Status()
		cs := Describe(st, time.Now())
		mState.SetTitle("状态：" + cs.Text)
		mHS.SetTitle("最近握手：" + cs.Last)
		tip := title + " - " + cs.Text
		if len(st.AdminListen) > 0 {
			mAdmin.SetTitle("远程管理：" + strings.Join(st.AdminListen, " "))
			mAdmin.Show()
		} else {
			mAdmin.Hide()
		}
		if _, serr := app.Sidecar(); serr != "" {
			// systray 不支持气泡通知，错误显示在菜单行和托盘提示里。
			mSidecar.SetTitle("配置文件错误：" + truncate(serr, 60))
			mSidecar.Show()
			tip += "（同目录配置文件无效）"
		} else {
			mSidecar.Hide()
		}
		systray.SetTooltip(tip)
		if connected.Swap(cs.Handshake) != cs.Handshake { // 状态变化时才切换图标
			systray.SetIcon(trayIcon(cs))
		}
		if cs.Running {
			mToggle.SetTitle("断开")
		} else {
			mToggle.SetTitle("连接")
		}
	}
	refresh()

	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for range t.C {
			refresh()
		}
	}()

	go func() {
		for {
			select {
			case <-mToggle.ClickedCh:
				// 连接可能要解析域名，放到单独的 goroutine，避免卡住菜单。
				go func() {
					if app.Svc.Running() {
						app.Disconnect()
					} else if err := app.Connect(); err != nil {
						proxy.Logf(app.Logger, "tray connect failed: %v", err)
					}
					refresh()
				}()
			case <-mOpen.ClickedCh:
				if err := web.Open(platform.OpenBrowser); err != nil {
					proxy.Logf(app.Logger, "failed to open browser: %v", err)
				}
			case <-mAuto.ClickedCh:
				want := !mAuto.Checked()
				if err := platform.SetAutostart(want); err != nil {
					proxy.Logf(app.Logger, "failed to set autostart: %v", err)
					continue
				}
				if want {
					mAuto.Check()
				} else {
					mAuto.Uncheck()
				}
			case <-mQuit.ClickedCh:
				app.Disconnect()
				systray.Quit()
				return
			}
		}
	}()
}
