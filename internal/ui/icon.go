package ui

import "wiregress/assets/icon"

// 托盘图标：隧道有握手、处于已连接状态时用 iconOn，其余状态用 iconOff。
var (
	iconOn  = icon.Connected
	iconOff = icon.Disconnected
)

// trayIcon 按连接状态选择托盘图标。
func trayIcon(cs ConnState) []byte {
	if cs.Handshake {
		return iconOn
	}
	return iconOff
}
