package console

import (
	"strings"
	"testing"
)

func TestFilterNAWS(t *testing.T) {
	tests := []struct {
		name   string
		chunks []string
		want   [][2]int
		data   string
	}{
		{"basic", []string{"\xff\xfa\x1f\x00\x50\x00\x18\xff\xf0"}, [][2]int{{80, 24}}, ""},
		{"escaped 0xff in width", []string{"\xff\xfa\x1f\x00\xff\xff\x00\x18\xff\xf0"}, [][2]int{{255, 24}}, ""},
		{"split everywhere", []string{"a\xff", "\xfa", "\x1f\x00", "\x78\x00", "\x28", "\xff", "\xf0", "b"}, [][2]int{{120, 40}}, "ab"},
		{"two in a row", []string{"\xff\xfa\x1f\x00\x50\x00\x18\xff\xf0\xff\xfa\x1f\x00\x64\x00\x32\xff\xf0"}, [][2]int{{80, 24}, {100, 50}}, ""},
		{"other suboption ignored", []string{"\xff\xfa\x18\x00xterm\xff\xf0x"}, nil, "x"},
		{"truncated naws ignored", []string{"\xff\xfa\x1f\x00\x50\xff\xf0"}, nil, ""},
		{"overlong naws ignored", []string{"\xff\xfa\x1f\x00\x50\x00\x18\x01\xff\xf0"}, nil, ""},
		{"huge junk subnegotiation", []string{"\xff\xfa\x1f" + strings.Repeat("A", 1000) + "\xff\xf0z"}, nil, "z"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got [][2]int
			f := InputFilter{OnNAWS: func(c, r int) { got = append(got, [2]int{c, r}) }}
			data, _ := feedAll(&f, tt.chunks...)
			if data != tt.data {
				t.Errorf("data = %q，期望 %q", data, tt.data)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("NAWS = %v，期望 %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Errorf("NAWS[%d] = %v，期望 %v", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestFilterNAWSNilCallback(t *testing.T) {
	var f inputFilter // 控制台映射不设置 OnNAWS，NAWS 照旧被丢弃
	data, _ := feedAll(&f, "a\xff\xfa\x1f\x00\x50\x00\x18\xff\xf0b")
	if data != "ab" {
		t.Fatalf("data = %q", data)
	}
}

func TestFilterCRLFToCR(t *testing.T) {
	tests := []struct {
		name   string
		chunks []string
		crlf   bool
		want   string
	}{
		{"crlf off keeps LF", []string{"a\r\nb"}, false, "a\r\nb"},
		{"crlf on", []string{"a\r\nb"}, true, "a\rb"},
		{"crnul on", []string{"a\r\x00b"}, true, "a\rb"},
		{"split between CR and LF", []string{"a\r", "\nb"}, true, "a\rb"},
		{"bare LF kept", []string{"a\nb"}, true, "a\nb"},
		{"CR CR LF", []string{"\r\r\n"}, true, "\r\r"},
		{"CR IAC IAC LF", []string{"\r\xff\xff\n"}, true, "\r\xff\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := InputFilter{CRLFToCR: tt.crlf}
			data, _ := feedAll(&f, tt.chunks...)
			if data != tt.want {
				t.Errorf("data = %q，期望 %q", data, tt.want)
			}
		})
	}
}
