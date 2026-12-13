// Package tunnel 管理 wireguard-go + netstack 的生命周期和状态。全部在用户态完成。
package tunnel

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.zx2c4.com/wireguard/conn"
	"golang.zx2c4.com/wireguard/device"
	"golang.zx2c4.com/wireguard/tun/netstack"

	"wiregress/internal/proxy"
	"wiregress/internal/wgconf"
)

// Status 是隧道的运行状态快照。
type Status struct {
	Running       bool
	LastHandshake time.Time // 零值表示尚未握手；多 peer 时取最近一次
	RxBytes       uint64
	TxBytes       uint64
}

// Tunnel 封装一个 wireguard-go 设备和它的 netstack。
type Tunnel struct {
	log proxy.Logger

	mu  sync.Mutex
	dev *device.Device
	net *netstack.Net
}

// New 创建 Tunnel。log 可为 nil。
func New(log proxy.Logger) *Tunnel { return &Tunnel{log: log} }

// Start 根据配置启动隧道。Endpoint 域名在这里先解析（resolve 为 nil 时用系统解析器）。
func (t *Tunnel) Start(ctx context.Context, cfg *wgconf.Config, resolve wgconf.Resolver) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.dev != nil {
		return errors.New("隧道已在运行")
	}

	uapi, err := cfg.UAPI(ctx, resolve)
	if err != nil {
		return err
	}
	tunDev, tnet, err := netstack.CreateNetTUN(cfg.ListenAddrs(), cfg.DNS, cfg.EffectiveMTU())
	if err != nil {
		return fmt.Errorf("创建 netstack 失败: %w", err)
	}
	logger := &device.Logger{
		Verbosef: func(string, ...any) {},
		Errorf: func(format string, args ...any) {
			proxy.Logf(t.log, "wireguard: "+format, args...)
		},
	}
	dev := device.NewDevice(tunDev, conn.NewDefaultBind(), logger)
	if err := dev.IpcSet(uapi); err != nil {
		dev.Close()
		return fmt.Errorf("应用 WireGuard 配置失败: %w", err)
	}
	if err := dev.Up(); err != nil {
		dev.Close()
		return fmt.Errorf("启动 WireGuard 设备失败: %w", err)
	}
	t.dev, t.net = dev, tnet
	return nil
}

// Net 返回 netstack，未运行时为 nil。
func (t *Tunnel) Net() *netstack.Net {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.net
}

// Stop 关闭隧道，可重复调用。
func (t *Tunnel) Stop() {
	t.mu.Lock()
	dev := t.dev
	t.dev, t.net = nil, nil
	t.mu.Unlock()
	if dev != nil {
		dev.Close()
	}
}

// Status 通过 IpcGet 读取握手时间和流量统计。
func (t *Tunnel) Status() Status {
	t.mu.Lock()
	dev := t.dev
	t.mu.Unlock()
	if dev == nil {
		return Status{}
	}
	out, err := dev.IpcGet()
	if err != nil {
		return Status{Running: true}
	}
	return parseStatus(out)
}

func parseStatus(ipc string) Status {
	st := Status{Running: true}
	var sec, nsec int64
	flush := func() {
		if sec > 0 {
			ts := time.Unix(sec, nsec)
			if ts.After(st.LastHandshake) {
				st.LastHandshake = ts
			}
		}
		sec, nsec = 0, 0
	}
	for _, line := range strings.Split(ipc, "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch k {
		case "public_key":
			flush()
		case "last_handshake_time_sec":
			sec, _ = strconv.ParseInt(v, 10, 64)
		case "last_handshake_time_nsec":
			nsec, _ = strconv.ParseInt(v, 10, 64)
		case "rx_bytes":
			n, _ := strconv.ParseUint(v, 10, 64)
			st.RxBytes += n
		case "tx_bytes":
			n, _ := strconv.ParseUint(v, 10, 64)
			st.TxBytes += n
		}
	}
	flush()
	return st
}

// FirstAddr 返回第一个地址，供需要单个隧道 IP 的场合使用。
func FirstAddr(cfg *wgconf.Config) (netip.Addr, bool) {
	a := cfg.ListenAddrs()
	if len(a) == 0 {
		return netip.Addr{}, false
	}
	return a[0], true
}
