// Package logx 提供带大小轮转、敏感信息脱敏和内存环形缓冲的日志输出。
package logx

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
)

// keyPattern 匹配 44 字符的 base64 密钥（32 字节）。
var keyPattern = regexp.MustCompile(`[A-Za-z0-9+/]{43}=`)

// hexKeyPattern 匹配 64 位 hex（IpcSet 使用的密钥格式）。
var hexKeyPattern = regexp.MustCompile(`\b[0-9a-fA-F]{64}\b`)

// Writer 实现 io.Writer：脱敏后写入轮转文件和内存缓冲。
type Writer struct {
	mu       sync.Mutex
	path     string
	maxSize  int64
	maxFiles int
	f        *os.File
	size     int64
	secrets  []string
	ring     []string
	ringCap  int
}

// Options 配置 Writer。
type Options struct {
	Path     string // 为空则只写内存缓冲
	MaxSize  int64  // 单文件上限，默认 1MiB
	MaxFiles int    // 保留的历史文件数，默认 3
	RingSize int    // 内存中保留的行数，默认 500
}

// New 创建 Writer。
func New(o Options) (*Writer, error) {
	if o.MaxSize <= 0 {
		o.MaxSize = 1 << 20
	}
	if o.MaxFiles <= 0 {
		o.MaxFiles = 3
	}
	if o.RingSize <= 0 {
		o.RingSize = 500
	}
	w := &Writer{path: o.Path, maxSize: o.MaxSize, maxFiles: o.MaxFiles, ringCap: o.RingSize}
	if o.Path != "" {
		if err := os.MkdirAll(filepath.Dir(o.Path), 0o700); err != nil {
			return nil, err
		}
		if err := w.open(); err != nil {
			return nil, err
		}
	}
	return w, nil
}

func (w *Writer) open() error {
	f, err := os.OpenFile(w.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	w.f, w.size = f, st.Size()
	return nil
}

// SetSecrets 登记需要脱敏的字符串（如密码）。过短的值会被忽略以避免误伤。
func (w *Writer) SetSecrets(secrets ...string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.secrets = w.secrets[:0]
	for _, s := range secrets {
		if len(s) >= 4 {
			w.secrets = append(w.secrets, s)
		}
	}
}

// Redact 对一段文本脱敏。
func (w *Writer) Redact(s string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.redact(s)
}

func (w *Writer) redact(s string) string {
	for _, sec := range w.secrets {
		s = strings.ReplaceAll(s, sec, "[redacted]")
	}
	s = keyPattern.ReplaceAllString(s, "[redacted key]")
	s = hexKeyPattern.ReplaceAllString(s, "[redacted key]")
	return s
}

// Write 实现 io.Writer。
func (w *Writer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	line := w.redact(string(p))
	for _, l := range strings.Split(strings.TrimRight(line, "\n"), "\n") {
		w.ring = append(w.ring, l)
	}
	if over := len(w.ring) - w.ringCap; over > 0 {
		w.ring = append([]string(nil), w.ring[over:]...)
	}
	if w.f != nil {
		if w.size+int64(len(line)) > w.maxSize {
			if err := w.rotate(); err != nil {
				return len(p), nil // 日志失败不应影响主流程
			}
		}
		n, _ := w.f.WriteString(line)
		w.size += int64(n)
	}
	return len(p), nil
}

func (w *Writer) rotate() error {
	w.f.Close()
	w.f = nil
	// path.(i) -> path.(i+1)，最旧的被覆盖，然后当前文件变为 path.1
	for i := w.maxFiles - 1; i >= 1; i-- {
		src := fmt.Sprintf("%s.%d", w.path, i)
		if _, err := os.Stat(src); err == nil {
			_ = os.Rename(src, fmt.Sprintf("%s.%d", w.path, i+1))
		}
	}
	if err := os.Rename(w.path, w.path+".1"); err != nil && !os.IsNotExist(err) {
		_ = w.open()
		return err
	}
	return w.open()
}

// Lines 返回最近 n 行日志（n<=0 表示全部缓冲）。
func (w *Writer) Lines(n int) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	src := w.ring
	if n > 0 && len(src) > n {
		src = src[len(src)-n:]
	}
	return append([]string(nil), src...)
}

// Close 关闭文件。
func (w *Writer) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.f != nil {
		err := w.f.Close()
		w.f = nil
		return err
	}
	return nil
}

// Logger 返回使用该 Writer 的标准 Logger。
func (w *Writer) Logger() *log.Logger {
	return log.New(w, "", log.LstdFlags)
}
