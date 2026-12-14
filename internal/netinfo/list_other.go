//go:build !windows

package netinfo

import (
	"net"
)

// List 返回本机网卡。非 Windows 平台只读取基础字段；网关、DNS、DHCP 留空。
func List() ([]Interface, error) {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	out := make([]Interface, 0, len(ifs))
	for _, ifc := range ifs {
		it := Interface{
			Name:     ifc.Name,
			MAC:      ifc.HardwareAddr.String(),
			MTU:      ifc.MTU,
			Loopback: ifc.Flags&net.FlagLoopback != 0,
			Status:   StatusDown,
		}
		if ifc.Flags&net.FlagUp != 0 {
			it.Status = StatusUp
		}
		if addrs, err := ifc.Addrs(); err == nil {
			for _, a := range addrs {
				it.Addrs = append(it.Addrs, a.String())
			}
		}
		it.Virtual = !it.Loopback && looksVirtual(ifc.Name, "")
		out = append(out, it)
	}
	sortInterfaces(out)
	return out, nil
}
