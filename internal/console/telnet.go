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
	optNAWS   = 31 // 窗口大小（RFC 1073）
)

// InputFilter 是客户端输入方向的 Telnet 过滤器，导出给 Telnet Shell 复用。
// 可选字段：OnNAWS 在收到窗口大小子协商时调用；CRLFToCR 为 true 时 CR LF 也转为 CR（CR NUL 总是转为 CR）。
type InputFilter = inputFilter

// EscapeOutput 把输出里的 0xFF 转义成 IAC IAC。总是返回新切片。
func EscapeOutput(p []byte) []byte { return escapeOutput(p) }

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
type inputFilter struct {
	// OnNAWS 在收到 IAC SB NAWS w1 w0 h1 h0 IAC SE 时调用（列数、行数），nil 表示忽略。
	OnNAWS func(cols, rows int)
	// CRLFToCR 为 true 时，CR 后面紧跟的 LF 被丢弃（CR LF -> CR）。
	CRLFToCR bool

	st filterState
	sb []byte // 当前子协商的内容（选项号加数据，已去掉 IAC 转义），最多保留 sbMax 字节
}

const sbMax = 16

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
			case f.st == stCR && (b == 0 || (f.CRLFToCR && b == '\n')):
				f.st = stData // CR NUL -> CR，CR LF -> CR（CR 已经输出）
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
				f.sb = f.sb[:0]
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
			} else if len(f.sb) < sbMax {
				f.sb = append(f.sb, b)
			}
		case stSBIAC:
			switch b {
			case se:
				f.st = stData
				f.endSB()
			case iac: // 转义的 0xFF，是子协商数据
				if len(f.sb) < sbMax {
					f.sb = append(f.sb, iac)
				}
				f.st = stSB
			default: // 异常序列，继续留在子协商里
				f.st = stSB
			}
		}
	}
	flush()
}

// endSB 在子协商结束时处理收集到的内容；目前只认 NAWS（选项号 + 宽高各两字节）。
func (f *inputFilter) endSB() {
	if f.OnNAWS != nil && len(f.sb) == 5 && f.sb[0] == optNAWS {
		cols := int(f.sb[1])<<8 | int(f.sb[2])
		rows := int(f.sb[3])<<8 | int(f.sb[4])
		f.OnNAWS(cols, rows)
	}
	f.sb = f.sb[:0]
}
