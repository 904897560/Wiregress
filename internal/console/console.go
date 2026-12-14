// Package console 把串口（COM 口）映射成 TCP 端口，用基础 Telnet 协商与客户端通信。
// 每个映射对应一个 Hub：第一个连接到来时打开串口，最后一个连接断开后关闭串口，
// 多个连接共享同一个串口会话。
package console

import (
	"fmt"
	"io"
	"time"

	"go.bug.st/serial"
)

// Params 是串口参数。字符串取值与 config.ConsoleMapping 一致。
type Params struct {
	Baud     int
	DataBits int    // 5-8
	Parity   string // none/odd/even/mark/space
	StopBits string // "1"/"1.5"/"2"
}

// String 返回形如 "9600 8N1" 的描述。
func (p Params) String() string {
	par := "N"
	switch p.Parity {
	case "odd":
		par = "O"
	case "even":
		par = "E"
	case "mark":
		par = "M"
	case "space":
		par = "S"
	}
	return fmt.Sprintf("%d %d%s%s", p.Baud, p.DataBits, par, p.StopBits)
}

// Port 是一个已打开的串口。
type Port interface {
	io.ReadWriteCloser
	Break(time.Duration) error
}

// Opener 打开串口。测试用假实现替换。
type Opener func(name string, p Params) (Port, error)

// PortInfo 描述系统里的一个串口。
type PortInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	VID         string `json:"vid"`
	PID         string `json:"pid"`
	USB         bool   `json:"usb"`
}

// Lister 列出系统里的串口。
type Lister func() ([]PortInfo, error)

// OpenSerial 是 Opener 的真实实现，基于 go.bug.st/serial。
func OpenSerial(name string, p Params) (Port, error) {
	mode := &serial.Mode{BaudRate: p.Baud, DataBits: p.DataBits}
	switch p.Parity {
	case "none", "":
		mode.Parity = serial.NoParity
	case "odd":
		mode.Parity = serial.OddParity
	case "even":
		mode.Parity = serial.EvenParity
	case "mark":
		mode.Parity = serial.MarkParity
	case "space":
		mode.Parity = serial.SpaceParity
	default:
		return nil, fmt.Errorf("不支持的校验方式 %q", p.Parity)
	}
	switch p.StopBits {
	case "1", "":
		mode.StopBits = serial.OneStopBit
	case "1.5":
		mode.StopBits = serial.OnePointFiveStopBits
	case "2":
		mode.StopBits = serial.TwoStopBits
	default:
		return nil, fmt.Errorf("不支持的停止位 %q", p.StopBits)
	}
	sp, err := serial.Open(name, mode)
	if err != nil {
		return nil, err
	}
	return sp, nil
}
