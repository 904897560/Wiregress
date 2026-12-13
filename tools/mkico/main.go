// mkico 把 assets/icon 下 16、32、48、256 四张 PNG 打包成 PNG-in-ICO，
// 生成 wiregress.ico（已连接）和 wiregress-off.ico（未连接）。只使用标准库。
//
// 用法：go run ./tools/mkico [-dir assets/icon]
package main

import (
	"bytes"
	"encoding/binary"
	"flag"
	"fmt"
	"image/png"
	"os"
	"path/filepath"
)

var sizes = []int{16, 32, 48, 256}

func main() {
	dir := flag.String("dir", "assets/icon", "图标素材目录")
	flag.Parse()

	jobs := []struct{ prefix, out string }{
		{"icon-connected", "wiregress.ico"},
		{"icon-disconnected", "wiregress-off.ico"},
	}
	for _, j := range jobs {
		var pngs [][]byte
		for _, s := range sizes {
			b, err := os.ReadFile(filepath.Join(*dir, fmt.Sprintf("%s-%d.png", j.prefix, s)))
			if err != nil {
				fatal(err)
			}
			pngs = append(pngs, b)
		}
		ico, err := buildICO(pngs)
		if err != nil {
			fatal(fmt.Errorf("%s: %w", j.out, err))
		}
		path := filepath.Join(*dir, j.out)
		if err := os.WriteFile(path, ico, 0o644); err != nil {
			fatal(err)
		}
		fmt.Printf("%s (%d 字节)\n", path, len(ico))
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "mkico:", err)
	os.Exit(1)
}

// buildICO 把若干 PNG 打包成 ICO。每张 PNG 必须是正方形且不超过 256 像素。
func buildICO(pngs [][]byte) ([]byte, error) {
	var out bytes.Buffer
	// ICONDIR：reserved=0, type=1(icon), count
	_ = binary.Write(&out, binary.LittleEndian, [3]uint16{0, 1, uint16(len(pngs))})

	offset := 6 + 16*len(pngs)
	for _, b := range pngs {
		cfg, err := png.DecodeConfig(bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		if cfg.Width != cfg.Height || cfg.Width < 1 || cfg.Width > 256 {
			return nil, fmt.Errorf("不支持的尺寸 %dx%d", cfg.Width, cfg.Height)
		}
		dim := byte(cfg.Width) // 256 记为 0
		if cfg.Width == 256 {
			dim = 0
		}
		// ICONDIRENTRY：宽、高、调色板数、保留、planes、bpp、数据长度、数据偏移
		out.Write([]byte{dim, dim, 0, 0})
		_ = binary.Write(&out, binary.LittleEndian, [2]uint16{1, 32})
		_ = binary.Write(&out, binary.LittleEndian, uint32(len(b)))
		_ = binary.Write(&out, binary.LittleEndian, uint32(offset))
		offset += len(b)
	}
	for _, b := range pngs {
		out.Write(b)
	}
	return out.Bytes(), nil
}
