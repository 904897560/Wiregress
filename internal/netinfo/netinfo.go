// Package netinfo 列出本机网卡信息（状态、地址、网关、DNS、MAC 等），供配置页显示。
package netinfo

import (
	"sort"
	"strings"
)

// Interface 是一块网卡的信息。JSON 字段名是配置页接口（api/interfaces）的一部分，不要随意修改。
type Interface struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	MAC         string   `json:"mac"`
	Status      string   `json:"status"`    // "up"、"down" 或 "other"
	SpeedBps    uint64   `json:"speed_bps"` // 0 表示未知
	MTU         int      `json:"mtu"`
	DHCP        bool     `json:"dhcp"`
	Addrs       []string `json:"addrs"` // CIDR，如 192.168.1.10/24
	Gateways    []string `json:"gateways"`
	DNS         []string `json:"dns"`
	Loopback    bool     `json:"loopback"`
	Virtual     bool     `json:"virtual"`
}

// 状态取值。
const (
	StatusUp    = "up"
	StatusDown  = "down"
	StatusOther = "other"
)

// sortInterfaces 按“Up 在前，然后按名称（不区分大小写）”排序，并把 nil 切片换成空切片（JSON 输出 []）。
func sortInterfaces(list []Interface) {
	for i := range list {
		l := &list[i]
		if l.Addrs == nil {
			l.Addrs = []string{}
		}
		if l.Gateways == nil {
			l.Gateways = []string{}
		}
		if l.DNS == nil {
			l.DNS = []string{}
		}
	}
	sort.SliceStable(list, func(i, j int) bool {
		ui, uj := list[i].Status == StatusUp, list[j].Status == StatusUp
		if ui != uj {
			return ui
		}
		a, b := strings.ToLower(list[i].Name), strings.ToLower(list[j].Name)
		if a != b {
			return a < b
		}
		return list[i].Name < list[j].Name
	})
}

// virtualHints 是网卡名称或描述里常见的虚拟网卡关键字（小写）。
var virtualHints = []string{
	"virtual", "vmware", "virtualbox", "hyper-v", "vethernet", "tap-windows", "wintun", "wireguard",
	"loopback adapter", "npcap", "docker", "veth", "tailscale", "zerotier", "vpn", "tunnel",
}

func looksVirtual(name, desc string) bool {
	s := strings.ToLower(name + " " + desc)
	for _, h := range virtualHints {
		if strings.Contains(s, h) {
			return true
		}
	}
	return false
}
