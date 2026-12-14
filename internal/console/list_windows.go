//go:build windows

package console

import (
	"sort"

	"go.bug.st/serial/enumerator"
)

// ListPorts 列出 Windows 上的 COM 口，包含友好名称和 USB 的 VID/PID。
// 不传探测过滤器，所以不会对 USB 设备做主动探测。
func ListPorts() ([]PortInfo, error) {
	ports, err := enumerator.GetDetailedPortsList()
	if err != nil {
		return nil, err
	}
	out := make([]PortInfo, 0, len(ports))
	for _, p := range ports {
		desc := p.Product
		if desc == "" {
			desc = p.Name
		}
		out = append(out, PortInfo{Name: p.Name, Description: desc, VID: p.VID, PID: p.PID, USB: p.IsUSB})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}
