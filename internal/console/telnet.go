package console

// Telnet 命令字节（RFC 854）和选项号。
const (
	iac  = 255
	dont = 254
	do   = 253
	wont = 252
	will = 251
	sb   = 250
	se   = 240
	brk  = 243

	optBinary = 0
	optEcho   = 1
	optSGA    = 3
)

// negotiation 是连接建立后服务端发送的协商字节。
var negotiation = []byte{
	iac, will, optEcho,
	iac, will, optSGA,
	iac, do, optSGA,
	iac, will, optBinary,
	iac, do, optBinary,
}

// escapeOutput 把串口输出里的 0xFF 转义成 IAC IAC。总是返回新切片。
func escapeOutput(p []byte) []byte {
	out := make([]byte, 0, len(p)+8)
	for _, b := range p {
		out = append(out, b)
		if b == iac {
			out = append(out, iac)
		}
	}
	return out
}

type filterState int

const (
	stData   filterState = iota
	stCR                 // 刚收到 CR，紧随其后的 NUL 要被吞掉
	stIAC                // 刚收到 IAC
	stOption             // IAC WILL/WONT/DO/DONT，等待选项字节
	stSB                 // 子协商内部
	stSBIAC              // 子协商内部收到 IAC
)

// inputFilter 过滤客户端→串口方向的 Telnet 流。状态在多次 Feed 之间保留，
// 所以 IAC 序列被读取边界切开也能正确处理。
type inputFilter struct{ st filterState }

// Feed 处理 src。data 对每一段要写入串口的连续字节调用一次，
// onBreak 在收到 IAC BRK 时调用，二者按输入中出现的顺序触发。
func (f *inputFilter) Feed(src []byte, data func([]byte), onBreak func()) {
	out := make([]byte, 0, len(src))
	flush := func() {
		if len(out) > 0 {
			data(out)
			out = make([]byte, 0, len(src))
		}
	}
	for _, b := range src {
		switch f.st {
		case stData, stCR:
			switch {
			case f.st == stCR && b == 0:
				f.st = stData // CR NUL -> CR（CR 已经输出）
			case b == iac:
				f.st = stIAC
			default:
				out = append(out, b)
				if b == '\r' {
					f.st = stCR
				} else {
					f.st = stData
				}
			}
		case stIAC:
			switch b {
			case iac:
				out = append(out, iac)
				f.st = stData
			case will, wont, do, dont:
				f.st = stOption
			case sb:
				f.st = stSB
			case brk:
				flush()
				onBreak()
				f.st = stData
			default: // NOP、AYT 等其他命令一律丢弃
				f.st = stData
			}
		case stOption:
			f.st = stData
		case stSB:
			if b == iac {
				f.st = stSBIAC
			}
		case stSBIAC:
			if b == se {
				f.st = stData
			} else { // IAC IAC（转义的 0xFF）或异常序列，继续留在子协商里
				f.st = stSB
			}
		}
	}
	flush()
}
