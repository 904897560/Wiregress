package main

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/png"
	"testing"
)

func mkPNG(t *testing.T, n int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, n, n))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestBuildICO(t *testing.T) {
	var pngs [][]byte
	for _, s := range sizes {
		pngs = append(pngs, mkPNG(t, s))
	}
	ico, err := buildICO(pngs)
	if err != nil {
		t.Fatal(err)
	}
	if h := [3]uint16{binary.LittleEndian.Uint16(ico), binary.LittleEndian.Uint16(ico[2:]), binary.LittleEndian.Uint16(ico[4:])}; h != [3]uint16{0, 1, 4} {
		t.Fatalf("ICONDIR 不对: %v", h)
	}
	for i, s := range sizes {
		e := ico[6+16*i:]
		want := byte(s)
		if s == 256 {
			want = 0
		}
		if e[0] != want || e[1] != want {
			t.Fatalf("第 %d 项尺寸字节 = %d,%d，期望 %d", i, e[0], e[1], want)
		}
		length := binary.LittleEndian.Uint32(e[8:])
		off := binary.LittleEndian.Uint32(e[12:])
		if !bytes.Equal(ico[off:off+length], pngs[i]) {
			t.Fatalf("第 %d 项数据不一致", i)
		}
	}
}

func TestBuildICORejectsNonSquare(t *testing.T) {
	var b bytes.Buffer
	_ = png.Encode(&b, image.NewNRGBA(image.Rect(0, 0, 16, 32)))
	if _, err := buildICO([][]byte{b.Bytes()}); err == nil {
		t.Fatal("应拒绝非正方形")
	}
}
