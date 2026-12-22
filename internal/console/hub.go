package console

import (
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"wiregress/internal/proxy"
)

const (
	queueSize     = 256     // 每个连接的发送队列长度（块）
	replaySize    = 4 << 10 // 新连接加入时回放的最近输出字节数
	breakDuration = 250 * time.Millisecond
	ioBufSize     = 4096
	writeTimeout  = 10 * time.Second // 单次向客户端写入的超时，防止对端不收数据时卡住写协程
)

// Status 是一个映射的运行状态。
type Status struct {
	Listen    []string
	Port      string
	Open      bool
	Clients   int
	RxBytes   uint64 // 串口 -> 网络
	TxBytes   uint64 // 网络 -> 串口
	LastError string
}

type client struct {
	conn   net.Conn
	remote string
	q      chan []byte
}

type openError struct{ err error }

func (e openError) Error() string { return e.err.Error() }

var errHubClosed = errors.New("console 已关闭")

// Hub 管理一个串口映射：一个串口，多个共享会话的 Telnet 连接。
type Hub struct {
	// Listen 是监听地址描述，由创建者在 Serve 之前设置，仅用于状态显示。
	Listen []string

	name   string
	params Params
	open   Opener
	log    proxy.Logger

	mu      sync.Mutex // 保护下面的字段；持有期间不会获取 wmu
	port    Port       // 串口打开时非 nil
	clients map[*client]struct{}
	replay  []byte
	closed  bool
	lastErr string

	wmu sync.Mutex // 串口写入和 break 串行化

	rx, tx atomic.Uint64
}

// NewHub 创建 Hub。串口只在第一个连接到来时才打开。
func NewHub(name string, p Params, open Opener, log proxy.Logger) *Hub {
	return &Hub{name: name, params: p, open: open, log: log, clients: map[*client]struct{}{}}
}

// Serve 在 l 上接受连接直到 l 关闭。
func (h *Hub) Serve(l net.Listener) error {
	for {
		conn, err := l.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			return err
		}
		go h.handle(conn)
	}
}

// ServeConn 在新的 goroutine 里处理一个已接受的连接，供自行管理监听器的调用者使用。
// Hub 已关闭时连接会被直接关闭。
func (h *Hub) ServeConn(conn net.Conn) { go h.handle(conn) }

// Status 返回状态快照。
func (h *Hub) Status() Status {
	h.mu.Lock()
	defer h.mu.Unlock()
	return Status{
		Listen:    append([]string(nil), h.Listen...),
		Port:      h.name,
		Open:      h.port != nil,
		Clients:   len(h.clients),
		RxBytes:   h.rx.Load(),
		TxBytes:   h.tx.Load(),
		LastError: h.lastErr,
	}
}

// Close 断开所有连接并关闭串口。之后到来的连接会被直接关闭。
func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	if h.port != nil {
		_ = h.port.Close()
		h.port = nil
	}
	for c := range h.clients {
		h.dropLocked(c, false)
	}
}

// Shutdown 与 Close 类似，但先向每个连接发送 msg（发完再断开），用于映射配置被修改时。
func (h *Hub) Shutdown(msg string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	if h.port != nil {
		_ = h.port.Close()
		h.port = nil
	}
	b := []byte(msg)
	for c := range h.clients {
		select {
		case c.q <- b:
		default:
		}
		h.dropLocked(c, true)
	}
}

func (h *Hub) handle(conn net.Conn) {
	c := &client{conn: conn, remote: conn.RemoteAddr().String(), q: make(chan []byte, queueSize)}
	p, err := h.join(c)
	if err != nil {
		var oe openError
		if errors.As(err, &oe) {
			_ = conn.SetWriteDeadline(time.Now().Add(3 * time.Second))
			_, _ = fmt.Fprintf(conn, "\r\nWiregress: 打开 %s 失败: %v\r\n", h.name, oe.err)
		}
		_ = conn.Close()
		return
	}
	proxy.Logf(h.log, "console %s: %s connected", h.name, c.remote)
	go h.writeLoop(c)
	h.readLoop(c, p)
	h.leave(c)
	proxy.Logf(h.log, "console %s: %s disconnected", h.name, c.remote)
}

// join 登记连接；必要时打开串口。成功时 c.q 里已有协商字节、回放和提示行。
func (h *Hub) join(c *client) (Port, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, errHubClosed
	}
	if h.port == nil {
		p, err := h.open(h.name, h.params)
		if err != nil {
			h.lastErr = fmt.Sprintf("打开 %s 失败: %v", h.name, err)
			proxy.Logf(h.log, "console %s: %s failed to open serial port: %v", h.name, c.remote, err)
			return nil, openError{err}
		}
		h.port = p
		h.replay = h.replay[:0]
		h.lastErr = ""
		proxy.Logf(h.log, "console %s: serial port opened (%s)", h.name, h.params)
		go h.readPort(p)
	}
	h.clients[c] = struct{}{}

	greeting := append([]byte(nil), negotiation...)
	greeting = append(greeting, escapeOutput(h.replay)...)
	greeting = append(greeting, fmt.Sprintf("\r\nWiregress: %s %s，当前 %d 人在线\r\n", h.name, h.params, len(h.clients))...)
	c.q <- greeting
	return h.port, nil
}

// leave 在连接结束时调用；最后一个连接离开后关闭串口。
func (h *Hub) leave(c *client) {
	h.mu.Lock()
	if _, ok := h.clients[c]; ok {
		h.dropLocked(c, false)
		if len(h.clients) == 0 && h.port != nil {
			_ = h.port.Close()
			h.port = nil
			proxy.Logf(h.log, "console %s: last client disconnected, serial port closed", h.name)
		}
	}
	h.mu.Unlock()
	_ = c.conn.Close()
}

// dropLocked 把 c 从连接表里移除。flush 为 true 时让写协程先把队列发完再关闭连接，
// 为 false 时立即关闭连接（用于慢连接和关闭）。调用者必须持有 h.mu。
func (h *Hub) dropLocked(c *client, flush bool) {
	delete(h.clients, c)
	if !flush {
		_ = c.conn.Close()
	}
	close(c.q)
}

func (h *Hub) writeLoop(c *client) {
	for chunk := range c.q {
		_ = c.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
		if _, err := c.conn.Write(chunk); err != nil {
			break
		}
	}
	_ = c.conn.Close()
}

// readLoop 读取客户端输入，过滤 Telnet 命令后写入串口。
func (h *Hub) readLoop(c *client, _ Port) {
	var f inputFilter
	buf := make([]byte, ioBufSize)
	for {
		n, err := c.conn.Read(buf)
		if n > 0 {
			var werr error
			f.Feed(buf[:n], func(b []byte) {
				if werr == nil {
					werr = h.writePort(b)
				}
			}, func() {
				if werr == nil {
					werr = h.sendBreak()
				}
			})
			if werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

var errPortClosed = errors.New("串口已关闭")

func (h *Hub) currentPort() Port {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.port
}

func (h *Hub) writePort(b []byte) error {
	p := h.currentPort()
	if p == nil {
		return errPortClosed
	}
	h.wmu.Lock()
	_, err := p.Write(b)
	h.wmu.Unlock()
	if err != nil {
		h.fail(p, err)
		return err
	}
	h.tx.Add(uint64(len(b)))
	return nil
}

func (h *Hub) sendBreak() error {
	p := h.currentPort()
	if p == nil {
		return errPortClosed
	}
	h.wmu.Lock()
	err := p.Break(breakDuration)
	h.wmu.Unlock()
	if err != nil {
		proxy.Logf(h.log, "console %s: failed to send break: %v", h.name, err)
	}
	return nil // break 失败不影响会话
}

// readPort 持续读取串口并广播，直到出错或串口被关闭。
func (h *Hub) readPort(p Port) {
	buf := make([]byte, ioBufSize)
	for {
		n, err := p.Read(buf)
		if n > 0 {
			h.broadcast(p, buf[:n])
		}
		if err != nil {
			h.fail(p, err)
			return
		}
	}
}

func (h *Hub) broadcast(p Port, data []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.port != p {
		return
	}
	h.rx.Add(uint64(len(data)))
	h.replay = append(h.replay, data...)
	if len(h.replay) > replaySize {
		h.replay = append(h.replay[:0], h.replay[len(h.replay)-replaySize:]...)
	}
	chunk := escapeOutput(data) // 总是返回新切片，可以安全地在各连接之间共享
	for c := range h.clients {
		select {
		case c.q <- chunk:
		default:
			proxy.Logf(h.log, "console %s: %s too slow, disconnected", h.name, c.remote)
			h.dropLocked(c, false)
		}
	}
}

// fail 处理串口读写出错：通知并断开所有连接，关闭串口。p 已经不是当前串口时什么也不做。
func (h *Hub) fail(p Port, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.port != p {
		return
	}
	h.port = nil
	_ = p.Close()
	h.lastErr = fmt.Sprintf("串口错误: %v", err)
	proxy.Logf(h.log, "console %s: serial port error, disconnecting all clients: %v", h.name, err)
	msg := []byte(fmt.Sprintf("\r\nWiregress: %s 串口错误: %v，连接已断开\r\n", h.name, err))
	for c := range h.clients {
		select {
		case c.q <- msg:
		default:
		}
		h.dropLocked(c, true)
	}
}
