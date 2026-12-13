package ui

import (
	"bytes"
	"encoding/binary"
	"image/png"
	"testing"
)

func TestTrayIconSelection(t *testing.T) {
	if len(iconOn) == 0 || len(iconOff) == 0 || bytes.Equal(iconOn, iconOff) {
		t.Fatal("两个图标应非空且不同")
	}
	for _, ic := range [][]byte{iconOn, iconOff} {
		// ICO 头：reserved=0, type=1, count=4
		if !bytes.HasPrefix(ic, []byte{0, 0, 1, 0, 4, 0}) {
			t.Fatalf("不是包含 4 张图的 ICO: % x", ic[:6])
		}
	}
	// 每个目录项都指向一张有效的 PNG，尺寸与目录项一致。
	for _, ic := range [][]byte{iconOn, iconOff} {
		for i, want := range []int{16, 32, 48, 256} {
			e := ic[6+16*i:]
			size := int(binary.LittleEndian.Uint32(e[8:]))
			off := int(binary.LittleEndian.Uint32(e[12:]))
			cfg, err := png.DecodeConfig(bytes.NewReader(ic[off : off+size]))
			if err != nil || cfg.Width != want || cfg.Height != want {
				t.Fatalf("第 %d 项: %+v %v，期望 %d", i, cfg, err, want)
			}
		}
	}
	cases := []struct {
		cs   ConnState
		want []byte
	}{
		{ConnState{}, iconOff},                                // 未启动
		{ConnState{Running: true}, iconOff},                   // 已启动，等待握手
		{ConnState{Running: true, Handshake: true}, iconOn}, // 已握手
	}
	for i, c := range cases {
		if !bytes.Equal(trayIcon(c.cs), c.want) {
			t.Errorf("case %d: 图标选择错误", i)
		}
	}
}
