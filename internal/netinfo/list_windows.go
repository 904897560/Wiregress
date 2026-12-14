//go:build windows

package netinfo

import (
	"fmt"
	"net/netip"
	"unsafe"

	"golang.org/x/sys/windows"
)

const ipAdapterDHCPEnabled = 0x4 // IP_ADAPTER_DHCP_ENABLED（Flags 里的 Dhcpv4Enabled 位）

func sockaddrIP(sa windows.SocketAddress) (netip.Addr, bool) {
	if sa.Sockaddr == nil {
		return netip.Addr{}, false
	}
	ip := sa.IP()
	if ip == nil {
		return netip.Addr{}, false
	}
	a, ok := netip.AddrFromSlice(ip)
	if !ok {
		return netip.Addr{}, false
	}
	return a.Unmap(), true
}

// List 用 GetAdaptersAddresses 读取本机网卡（含网关、DNS）。
func List() ([]Interface, error) {
	const flags = windows.GAA_FLAG_INCLUDE_GATEWAYS
	size := uint32(15 * 1024)
	var buf []byte
	for i := 0; ; i++ {
		buf = make([]byte, size)
		err := windows.GetAdaptersAddresses(windows.AF_UNSPEC, flags, 0, (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])), &size)
		if err == nil {
			break
		}
		if err != windows.ERROR_BUFFER_OVERFLOW || i >= 4 {
			return nil, fmt.Errorf("GetAdaptersAddresses: %w", err)
		}
	}

	var out []Interface
	for aa := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buf[0])); aa != nil; aa = aa.Next {
		it := Interface{
			Name:        windows.UTF16PtrToString(aa.FriendlyName),
			Description: windows.UTF16PtrToString(aa.Description),
			MTU:         int(aa.Mtu),
			DHCP:        aa.Flags&ipAdapterDHCPEnabled != 0,
			Loopback:    aa.IfType == windows.IF_TYPE_SOFTWARE_LOOPBACK,
		}
		if n := int(aa.PhysicalAddressLength); n > 0 && n <= len(aa.PhysicalAddress) {
			mac := make([]byte, 0, n*3)
			for i := 0; i < n; i++ {
				if i > 0 {
					mac = append(mac, ':')
				}
				mac = append(mac, fmt.Sprintf("%02x", aa.PhysicalAddress[i])...)
			}
			it.MAC = string(mac)
		}
		switch aa.OperStatus {
		case windows.IfOperStatusUp:
			it.Status = StatusUp
		case windows.IfOperStatusDown, windows.IfOperStatusNotPresent, windows.IfOperStatusLowerLayerDown:
			it.Status = StatusDown
		default:
			it.Status = StatusOther
		}
		// 速率全 1 表示未知。
		if aa.TransmitLinkSpeed != ^uint64(0) {
			it.SpeedBps = aa.TransmitLinkSpeed
		}
		for u := aa.FirstUnicastAddress; u != nil; u = u.Next {
			if a, ok := sockaddrIP(u.Address); ok {
				bits := int(u.OnLinkPrefixLength)
				if m := a.BitLen(); bits > m {
					bits = m
				}
				it.Addrs = append(it.Addrs, netip.PrefixFrom(a, bits).String())
			}
		}
		for g := aa.FirstGatewayAddress; g != nil; g = g.Next {
			if a, ok := sockaddrIP(g.Address); ok {
				it.Gateways = append(it.Gateways, a.String())
			}
		}
		for d := aa.FirstDnsServerAddress; d != nil; d = d.Next {
			if a, ok := sockaddrIP(d.Address); ok {
				// fec0:0:0:ffff::1 等站点本地占位 DNS 对用户没有意义，跳过。
				if a.Is6() {
					b := a.As16()
					if b[0] == 0xfe && b[1]&0xc0 == 0xc0 {
						continue
					}
				}
				it.DNS = append(it.DNS, a.String())
			}
		}
		it.Virtual = !it.Loopback && (aa.IfType == windows.IF_TYPE_TUNNEL || looksVirtual(it.Name, it.Description))
		out = append(out, it)
	}
	sortInterfaces(out)
	return out, nil
}
