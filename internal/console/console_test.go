package console

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- 假串口 ----

type fakePort struct {
	in     chan []byte // 测试往这里放“串口输出”
	errc   chan error  // 测试往这里放读错误
	closed chan struct{}
	once   sync.Once

	mu      sync.Mutex
	written []byte
	chunks  int
	breaks  int
	order   []string // "w:<data>" / "break"，记录写入和 break 的相对顺序
}

func newFakePort() *fakePort {
	return &fakePort{in: make(chan []byte, 4096), errc: make(chan error, 1), closed: make(chan struct{})}
}

func (f *fakePort) Read(p []byte) (int, error) {
	select {
	case b := <-f.in:
		return copy(p, b), nil
	case err := <-f.errc:
		return 0, err
	case <-f.closed:
		return 0, io.EOF
	}
}

func (f *fakePort) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.written = append(f.written, p...)
	f.chunks++
	f.order = append(f.order, "w:"+string(p))
	return len(p), nil
}

func (f *fakePort) Break(time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.breaks++
	f.order = append(f.order, "break")
	return nil
}

func (f *fakePort) Close() error { f.once.Do(func() { close(f.closed) }); return nil }

func (f *fakePort) isClosed() bool {
	select {
	case <-f.closed:
		return true
	default:
		return false
	}
}

func (f *fakePort) Written() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return string(f.written)
}

func (f *fakePort) Breaks() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.breaks
}

// fakeSerial 是一个可编程的 Opener。
type fakeSerial struct {
	mu    sync.Mutex
	opens int
	err   error
	ports []*fakePort
}

func (s *fakeSerial) Open(name string, p Params) (Port, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.opens++
	if s.err != nil {
		return nil, s.err
	}
	fp := newFakePort()
	s.ports = append(s.ports, fp)
	return fp, nil
}

func (s *fakeSerial) Opens() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.opens
}

func (s *fakeSerial) SetErr(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}

func (s *fakeSerial) Last() *fakePort {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.ports) == 0 {
		return nil
	}
	return s.ports[len(s.ports)-1]
}

// ---- 辅助 ----

var testParams = Params{Baud: 9600, DataBits: 8, Parity: "none", StopBits: "1"}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second) // 与其他包的测试并行跑时机器可能很忙
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("等待超时: %s", what)
}

func startHub(t *testing.T, open Opener) (*Hub, string) {
	t.Helper()
	h := NewHub("COM3", testParams, open, nil)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go h.Serve(l)
	t.Cleanup(func() { l.Close(); h.Close() })
	return h, l.Addr().String()
}

// tclient 是测试用的 Telnet 客户端，累计收到的所有字节。
type tclient struct {
	t    *testing.T
	conn net.Conn
	mu   sync.Mutex
	buf  []byte
	done chan struct{}
}

func dial(t *testing.T, addr string) *tclient {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	c := &tclient{t: t, conn: conn, done: make(chan struct{})}
	go func() {
		defer close(c.done)
		b := make([]byte, 4096)
		for {
			n, err := conn.Read(b)
			c.mu.Lock()
			c.buf = append(c.buf, b[:n]...)
			c.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	t.Cleanup(func() { conn.Close() })
	return c
}

func (c *tclient) Got() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return string(c.buf)
}

func (c *tclient) WaitFor(sub string) string {
	c.t.Helper()
	eventually(c.t, fmt.Sprintf("客户端收到 %q（现有 %q）", sub, c.Got()), func() bool { return strings.Contains(c.Got(), sub) })
	return c.Got()
}

func (c *tclient) Send(s string) {
	c.t.Helper()
	if _, err := c.conn.Write([]byte(s)); err != nil {
		c.t.Fatal(err)
	}
}

func (c *tclient) WaitClosed() {
	c.t.Helper()
	select {
	case <-c.done:
	case <-time.After(3 * time.Second):
		c.t.Fatal("连接没有被断开")
	}
}

func (c *tclient) Close() { c.conn.Close() }

// ---- Telnet 过滤 ----

func feedAll(f *inputFilter, chunks ...string) (data string, breaks int) {
	var sb strings.Builder
	for _, ch := range chunks {
		f.Feed([]byte(ch), func(b []byte) { sb.Write(b) }, func() { breaks++ })
	}
	return sb.String(), breaks
}

func TestInputFilter(t *testing.T) {
	cases := []struct {
		name   string
		chunks []string
		want   string
		breaks int
	}{
		{"plain", []string{"hello"}, "hello", 0},
		{"iac iac -> 0xff", []string{"a\xff\xffb"}, "a\xffb", 0},
		{"iac iac split", []string{"a\xff", "\xffb"}, "a\xffb", 0},
		{"negotiation dropped", []string{"a\xff\xfb\x01b\xff\xfd\x03c\xff\xfc\x00d\xff\xfe\x00e"}, "abcde", 0},
		{"negotiation split after iac", []string{"a\xff", "\xfb", "\x01b"}, "ab", 0},
		{"subnegotiation dropped", []string{"a\xff\xfa\x18\x00xterm\xff\xf0b"}, "ab", 0},
		{"subnegotiation split everywhere", []string{"a\xff", "\xfa", "\x1f\x00\x50", "\xff", "\xf0", "b"}, "ab", 0},
		{"subnegotiation with escaped 0xff", []string{"\xff\xfa\x1f\xff\xff\xff\xf0z"}, "z", 0},
		{"CR NUL -> CR", []string{"a\r\x00b"}, "a\rb", 0},
		{"CR NUL split", []string{"a\r", "\x00b"}, "a\rb", 0},
		{"CR LF kept", []string{"a\r\nb"}, "a\r\nb", 0},
		{"CR LF split", []string{"a\r", "\nb"}, "a\r\nb", 0},
		{"lone NUL kept", []string{"a\x00b"}, "a\x00b", 0},
		{"CR CR NUL", []string{"\r\r\x00"}, "\r\r", 0},
		{"other commands dropped", []string{"a\xff\xf1b\xff\xf6c"}, "abc", 0},
		{"break", []string{"a\xff\xf3b"}, "ab", 1},
		{"break split", []string{"a\xff", "\xf3", "b"}, "ab", 1},
	}
	for _, tc := range cases {
		var f inputFilter
		got, brks := feedAll(&f, tc.chunks...)
		if got != tc.want || brks != tc.breaks {
			t.Errorf("%s: got %q/%d, want %q/%d", tc.name, got, brks, tc.want, tc.breaks)
		}
	}
}

func TestInputFilterBreakOrder(t *testing.T) {
	var f inputFilter
	var order []string
	f.Feed([]byte("ab\xff\xf3cd"), func(b []byte) { order = append(order, "w:"+string(b)) }, func() { order = append(order, "break") })
	if got := strings.Join(order, ","); got != "w:ab,break,w:cd" {
		t.Fatalf("order = %s", got)
	}
}

func TestEscapeOutput(t *testing.T) {
	in := []byte("a\xffb\xff\xffc")
	got := escapeOutput(in)
	if !bytes.Equal(got, []byte("a\xff\xffb\xff\xff\xff\xffc")) {
		t.Fatalf("got %q", got)
	}
	plain := []byte("abc")
	out := escapeOutput(plain)
	out[0] = 'x'
	if plain[0] != 'a' {
		t.Fatal("escapeOutput 必须返回新切片")
	}
}

func TestParamsString(t *testing.T) {
	if got := (Params{Baud: 115200, DataBits: 7, Parity: "even", StopBits: "2"}).String(); got != "115200 7E2" {
		t.Fatal(got)
	}
	if got := testParams.String(); got != "9600 8N1" {
		t.Fatal(got)
	}
}

// ---- Hub ----

func TestHubGreetingBroadcastAndSharedInput(t *testing.T) {
	fs := &fakeSerial{}
	h, addr := startHub(t, fs.Open)

	if st := h.Status(); st.Open || st.Clients != 0 || st.Port != "COM3" {
		t.Fatalf("初始状态: %+v", st)
	}
	a := dial(t, addr)
	got := a.WaitFor("当前 1 人在线\r\n")
	if !strings.HasPrefix(got, string(negotiation)) {
		t.Fatalf("开头应是协商字节: %q", got)
	}
	if !strings.HasSuffix(got, "\r\nWiregress: COM3 9600 8N1，当前 1 人在线\r\n") {
		t.Fatalf("提示行: %q", got)
	}
	port := fs.Last()
	if port == nil || fs.Opens() != 1 {
		t.Fatalf("应打开一次串口: %d", fs.Opens())
	}

	b := dial(t, addr)
	b.WaitFor("当前 2 人在线\r\n")
	if fs.Opens() != 1 {
		t.Fatal("第二个连接不应重新打开串口")
	}
	if st := h.Status(); !st.Open || st.Clients != 2 {
		t.Fatalf("状态: %+v", st)
	}

	// 串口输出广播给所有人，0xFF 被转义
	port.in <- []byte("login: \xff")
	a.WaitFor("login: \xff\xff")
	b.WaitFor("login: \xff\xff")

	// 两个连接的输入都写入串口
	a.Send("root\r\x00")
	b.Send("pw\r\n")
	eventually(t, "串口收到两路输入", func() bool {
		w := port.Written()
		return strings.Contains(w, "root\r") && strings.Contains(w, "pw\r\n")
	})
	if strings.Contains(port.Written(), "\x00") {
		t.Fatalf("CR NUL 应还原为 CR: %q", port.Written())
	}

	st := h.Status()
	if st.RxBytes != 8 || st.TxBytes != uint64(len(port.Written())) {
		t.Fatalf("字节统计 rx=%d tx=%d written=%q", st.RxBytes, st.TxBytes, port.Written())
	}

	// 一个人离开，串口保持打开；最后一个人离开，串口关闭
	a.Close()
	eventually(t, "剩 1 人", func() bool { return h.Status().Clients == 1 })
	if port.isClosed() {
		t.Fatal("还有连接时不应关闭串口")
	}
	b.Close()
	eventually(t, "串口关闭", func() bool { return port.isClosed() && !h.Status().Open })

	// 之后再来连接会重新打开串口
	c := dial(t, addr)
	c.WaitFor("当前 1 人在线")
	if fs.Opens() != 2 || fs.Last() == port {
		t.Fatalf("应重新打开串口: opens=%d", fs.Opens())
	}
}

func TestHubReplay(t *testing.T) {
	fs := &fakeSerial{}
	h, addr := startHub(t, fs.Open)
	a := dial(t, addr)
	a.WaitFor("当前 1 人在线")
	port := fs.Last()

	// 先发 5000 字节（超过 4 KiB），再发带 0xFF 的尾巴
	head := strings.Repeat("x", 5000)
	for i := 0; i < 5; i++ {
		port.in <- []byte(head[i*1000 : (i+1)*1000])
	}
	port.in <- []byte("tail\xff")
	a.WaitFor("tail\xff\xff")
	eventually(t, "rx 统计", func() bool { return h.Status().RxBytes == 5005 })

	b := dial(t, addr)
	got := b.WaitFor("当前 2 人在线\r\n")
	body := strings.TrimPrefix(got, string(negotiation))
	idx := strings.Index(body, "\r\nWiregress:")
	if idx < 0 {
		t.Fatalf("没有提示行: %q", got)
	}
	replay := body[:idx]
	wantRaw := (head + "tail\xff")
	wantRaw = wantRaw[len(wantRaw)-replaySize:]
	want := string(escapeOutput([]byte(wantRaw)))
	if replay != want {
		t.Fatalf("回放内容不对: len=%d want len=%d", len(replay), len(want))
	}
}

func TestHubBreak(t *testing.T) {
	fs := &fakeSerial{}
	_, addr := startHub(t, fs.Open)
	a := dial(t, addr)
	a.WaitFor("当前 1 人在线")
	port := fs.Last()

	a.Send("ab\xff\xf3cd")
	eventually(t, "break", func() bool { return port.Breaks() == 1 && strings.Contains(port.Written(), "cd") })
	port.mu.Lock()
	order := strings.Join(port.order, ",")
	port.mu.Unlock()
	if order != "w:ab,break,w:cd" {
		t.Fatalf("顺序: %s", order)
	}
}

func TestHubIgnoresClientNegotiation(t *testing.T) {
	fs := &fakeSerial{}
	_, addr := startHub(t, fs.Open)
	a := dial(t, addr)
	a.WaitFor("当前 1 人在线")
	before := len(a.Got())

	// 客户端回应 DO ECHO / WILL SGA 等，服务端不应再回应
	a.Send("\xff\xfd\x01\xff\xfb\x03\xff\xfa\x1f\x00\x50\x00\x18\xff\xf0ok")
	eventually(t, "数据到达串口", func() bool { return strings.Contains(fs.Last().Written(), "ok") })
	time.Sleep(50 * time.Millisecond)
	if len(a.Got()) != before {
		t.Fatalf("服务端不应回应协商: %q", a.Got()[before:])
	}
	if w := fs.Last().Written(); w != "ok" {
		t.Fatalf("协商/子协商应被丢弃: %q", w)
	}
}

func TestHubOpenFailure(t *testing.T) {
	fs := &fakeSerial{err: errors.New("Access is denied")}
	h, addr := startHub(t, fs.Open)

	a := dial(t, addr)
	a.WaitClosed()
	if got := a.Got(); got != "\r\nWiregress: 打开 COM3 失败: Access is denied\r\n" {
		t.Fatalf("提示: %q", got)
	}
	st := h.Status()
	if st.Open || st.Clients != 0 || !strings.Contains(st.LastError, "Access is denied") {
		t.Fatalf("状态: %+v", st)
	}

	// 故障排除后，新连接可以重新打开
	fs.SetErr(nil)
	b := dial(t, addr)
	b.WaitFor("当前 1 人在线")
	if st := h.Status(); !st.Open || st.LastError != "" {
		t.Fatalf("恢复后状态: %+v", st)
	}
}

func TestHubPortReadErrorDisconnectsAll(t *testing.T) {
	fs := &fakeSerial{}
	h, addr := startHub(t, fs.Open)
	a := dial(t, addr)
	a.WaitFor("当前 1 人在线")
	b := dial(t, addr)
	b.WaitFor("当前 2 人在线")
	port := fs.Last()

	port.errc <- errors.New("device removed")
	a.WaitClosed()
	b.WaitClosed()
	for _, c := range []*tclient{a, b} {
		if !strings.HasSuffix(c.Got(), "\r\nWiregress: COM3 串口错误: device removed，连接已断开\r\n") {
			t.Fatalf("错误提示: %q", c.Got())
		}
	}
	eventually(t, "状态更新", func() bool {
		st := h.Status()
		return !st.Open && st.Clients == 0 && strings.Contains(st.LastError, "device removed")
	})
	if !port.isClosed() {
		t.Fatal("出错后应关闭串口")
	}

	// 下一个连接重新打开
	c := dial(t, addr)
	c.WaitFor("当前 1 人在线")
	if fs.Opens() != 2 {
		t.Fatalf("opens = %d", fs.Opens())
	}
	if st := h.Status(); !st.Open || st.LastError != "" {
		t.Fatalf("重新打开后: %+v", st)
	}
}

func TestHubSlowClientDroppedWithoutAffectingOthers(t *testing.T) {
	fs := &fakeSerial{}
	h, addr := startHub(t, fs.Open)

	fast := dial(t, addr)
	fast.WaitFor("当前 1 人在线")
	port := fs.Last()

	// 慢连接：net.Pipe 在对端不读取时写入会一直阻塞
	srv, cli := net.Pipe()
	defer cli.Close()
	go h.handle(srv)
	eventually(t, "慢连接加入", func() bool { return h.Status().Clients == 2 })

	// 分批推送，每批等快连接收完，避免机器繁忙时快连接自己的队列也被突发流量灌满。
	const chunks = queueSize + 50
	for i := 0; i < chunks; i++ {
		port.in <- []byte("0123456789")
		if (i+1)%20 == 0 || i == chunks-1 {
			n := i + 1
			eventually(t, "快连接跟上", func() bool { return strings.Count(fast.Got(), "0123456789") >= n })
		}
	}
	eventually(t, "慢连接被断开", func() bool { return h.Status().Clients == 1 })
	eventually(t, "快连接收到全部数据", func() bool {
		return strings.Count(fast.Got(), "0123456789") == chunks
	})
	if !h.Status().Open {
		t.Fatal("还有快连接，串口应保持打开")
	}
	// 慢连接确实被关了：读取应报错而不是永远阻塞
	cli.SetReadDeadline(time.Now().Add(3 * time.Second))
	for {
		if _, err := cli.Read(make([]byte, 4096)); err != nil {
			if ne, ok := err.(net.Error); ok && ne.Timeout() {
				t.Fatal("慢连接没有被关闭")
			}
			break
		}
	}
	// 快连接仍可输入
	fast.Send("still-alive")
	eventually(t, "快连接输入", func() bool { return strings.Contains(port.Written(), "still-alive") })
}

func TestHubCloseDisconnectsEveryoneAndClosesPort(t *testing.T) {
	fs := &fakeSerial{}
	h, addr := startHub(t, fs.Open)
	a := dial(t, addr)
	a.WaitFor("当前 1 人在线")
	h.Close()
	a.WaitClosed()
	if !fs.Last().isClosed() {
		t.Fatal("Close 应关闭串口")
	}
	// Close 之后到来的连接被直接关闭，不再打开串口
	b := dial(t, addr)
	b.WaitClosed()
	if fs.Opens() != 1 {
		t.Fatalf("opens = %d", fs.Opens())
	}
}
