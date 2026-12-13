// Package icon 用 go:embed 嵌入托盘图标和配置页 favicon。
// wiregress.ico / wiregress-off.ico 由 tools/mkico 生成。
package icon

import _ "embed"

// Connected 是已连接状态的托盘图标（ICO）。
//
//go:embed wiregress.ico
var Connected []byte

// Disconnected 是未连接状态的托盘图标（ICO）。
//
//go:embed wiregress-off.ico
var Disconnected []byte

// Favicon 是配置页使用的 32px PNG。
//
//go:embed icon-connected-32.png
var Favicon []byte
