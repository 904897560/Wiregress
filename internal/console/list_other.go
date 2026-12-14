//go:build !windows

package console

import "go.bug.st/serial"

// ListPorts 列出串口设备。非 Windows 平台只有名称（enumerator 在 darwin 上依赖 cgo，所以不使用）。
func ListPorts() ([]PortInfo, error) {
	names, err := serial.GetPortsList()
	if err != nil {
		return nil, err
	}
	out := make([]PortInfo, 0, len(names))
	for _, n := range names {
		out = append(out, PortInfo{Name: n, Description: n})
	}
	return out, nil
}
