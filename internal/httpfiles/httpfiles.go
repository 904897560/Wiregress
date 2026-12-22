// Package httpfiles 是一个匿名 HTTP 文件服务：下载、目录列表、PUT 和 multipart 上传。
//
// 所有文件访问都通过 *os.Root，URL 路径先解码再规范化，../、绝对路径和符号链接都不能逃出根目录。
// 上传先写同目录临时文件再 rename，传输中断不会留下不完整的目标文件。不认证，明文。
package httpfiles

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"mime"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"wiregress/internal/proxy"
)

// TempPrefix 是上传临时文件名的前缀；这些文件不出现在目录列表里。
const TempPrefix = ".wiregress-upload-"

// Server 是匿名 HTTP 文件服务。字段在开始服务前设置；运行中用 Update 修改的字段对之后的请求生效。
type Server struct {
	Root      string
	ReadOnly  bool
	HiddenDir string // exe 目录：其中以 .conf 结尾的文件被隐藏；空表示不隐藏
	Log       proxy.Logger

	mu sync.Mutex
}

// Update 原地修改根目录和只读，对之后的请求生效。
func (s *Server) Update(root string, readOnly bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Root, s.ReadOnly = root, readOnly
}

func (s *Server) snapshot() (root string, readOnly bool, hiddenDir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Root, s.ReadOnly, s.HiddenDir
}

// NewHTTPServer 返回使用本 Server 作为处理器的 http.Server（没有整体读写超时，大文件可以慢慢传）。
func (s *Server) NewHTTPServer() *http.Server {
	return &http.Server{
		Handler:           s,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
	}
}

// recorder 记录状态码和写出的字节数，用于日志。
type recorder struct {
	http.ResponseWriter
	status int
	n      int64 // 响应体字节数
	up     int64 // 收到并保存的上传字节数
}

func (r *recorder) WriteHeader(code int) {
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *recorder) Write(p []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	n, err := r.ResponseWriter.Write(p)
	r.n += int64(n)
	return n, err
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// req 是一个请求的处理上下文。
type req struct {
	s        *Server
	w        *recorder
	r        *http.Request
	root     *os.Root
	readOnly bool
	hiddenDr string

	hiddenInit bool
	hiddenFI   os.FileInfo
	confFIs    []os.FileInfo
}

// ServeHTTP 实现 http.Handler。
func (s *Server) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	rec := &recorder{ResponseWriter: rw}
	h := rec.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "sandbox")
	h.Set("Referrer-Policy", "no-referrer")
	defer func() {
		if rec.status == 0 {
			rec.status = http.StatusOK
		}
		size := rec.n
		kind := "bytes"
		if rec.up > 0 {
			size, kind = rec.up, "bytes uploaded"
		}
		proxy.Logf(s.Log, "HTTP files %s %s %s -> %d (%d %s)", r.RemoteAddr, r.Method, strconv.Quote(r.URL.Path), rec.status, size, kind)
	}()

	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodPut, http.MethodPost:
	default:
		rec.Header().Set("Allow", "GET, HEAD, PUT, POST")
		http.Error(rec, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	root, readOnly, hiddenDir := s.snapshot()
	if root == "" {
		http.Error(rec, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	or, err := os.OpenRoot(root)
	if err != nil {
		proxy.Logf(s.Log, "HTTP files: failed to open root directory %q: %v", root, err)
		http.Error(rec, "service unavailable", http.StatusServiceUnavailable)
		return
	}
	defer or.Close()

	q := &req{s: s, w: rec, r: r, root: or, readOnly: readOnly, hiddenDr: hiddenDir}
	vp, trailing, code := cleanURLPath(r)
	if code != 0 {
		http.Error(rec, http.StatusText(code), code)
		return
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead:
		q.get(vp, trailing)
	case http.MethodPut:
		q.put(vp, trailing)
	case http.MethodPost:
		q.post(vp)
	}
}

// cleanURLPath 把请求路径解码、规范化成以 / 为根的虚拟路径。出现 .. 段、NUL 或（Windows 上）反斜杠和冒号时返回 400。
func cleanURLPath(r *http.Request) (vp string, trailing bool, code int) {
	p, err := url.PathUnescape(r.URL.EscapedPath())
	if err != nil || strings.ContainsRune(p, 0) {
		return "", false, http.StatusBadRequest
	}
	if runtime.GOOS == "windows" && strings.ContainsAny(p, `\:`) {
		return "", false, http.StatusBadRequest
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return "", false, http.StatusBadRequest
		}
	}
	return path.Clean("/" + p), strings.HasSuffix(p, "/"), 0
}

// rel 把虚拟路径转成 os.Root 使用的相对路径。
func rel(vp string) string {
	if vp == "/" {
		return "."
	}
	return vp[1:]
}

func isConfName(name string) bool {
	if runtime.GOOS == "windows" {
		name = strings.TrimRight(name, " .") // Windows 会忽略文件名末尾的点和空格
	}
	return strings.HasSuffix(strings.ToLower(name), ".conf")
}

func (q *req) initHidden() {
	if q.hiddenInit {
		return
	}
	q.hiddenInit = true
	if q.hiddenDr == "" {
		return
	}
	fi, err := os.Stat(q.hiddenDr)
	if err != nil {
		return
	}
	q.hiddenFI = fi
	ents, err := os.ReadDir(q.hiddenDr)
	if err != nil {
		return
	}
	for _, e := range ents {
		if !isConfName(e.Name()) {
			continue
		}
		if cfi, err := os.Stat(filepath.Join(q.hiddenDr, e.Name())); err == nil && !cfi.IsDir() {
			q.confFIs = append(q.confFIs, cfi)
		}
	}
}

// inHiddenDir 报告虚拟目录 vdir 实际上是不是 HiddenDir。
func (q *req) inHiddenDir(vdir string) bool {
	q.initHidden()
	if q.hiddenFI == nil {
		return false
	}
	fi, err := q.root.Stat(rel(vdir))
	return err == nil && os.SameFile(fi, q.hiddenFI)
}

// hidden 报告 vp 是否是被隐藏的文件：位于 HiddenDir 且以 .conf 结尾，
// 或者（已存在时）与 HiddenDir 里某个 .conf 文件是同一个文件（符号链接、硬链接）。
func (q *req) hidden(vp string) bool {
	q.initHidden()
	if q.hiddenFI == nil || vp == "/" {
		return false
	}
	if isConfName(path.Base(vp)) && q.inHiddenDir(path.Dir(vp)) {
		return true
	}
	if len(q.confFIs) == 0 {
		return false
	}
	fi, err := q.root.Stat(rel(vp))
	if err != nil || fi.IsDir() {
		return false
	}
	for _, c := range q.confFIs {
		if os.SameFile(fi, c) {
			return true
		}
	}
	return false
}

func (q *req) fail(err error) {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		http.Error(q.w, "not found", http.StatusNotFound)
	case errors.Is(err, fs.ErrPermission):
		http.Error(q.w, "forbidden", http.StatusForbidden)
	default:
		proxy.Logf(q.s.Log, "HTTP files: internal error: %v", err)
		http.Error(q.w, "internal server error", http.StatusInternalServerError)
	}
}

func (q *req) notFound() { http.Error(q.w, "not found", http.StatusNotFound) }

// ---- 下载和目录列表 ----

func (q *req) get(vp string, trailing bool) {
	if q.hidden(vp) {
		q.notFound()
		return
	}
	f, err := q.root.Open(rel(vp))
	if err != nil {
		q.fail(err)
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		q.fail(err)
		return
	}
	if fi.IsDir() {
		if !trailing && vp != "/" {
			u := url.URL{Path: vp + "/", RawQuery: q.r.URL.RawQuery}
			http.Redirect(q.w, q.r, u.String(), http.StatusMovedPermanently)
			return
		}
		q.list(f, vp)
		return
	}
	if trailing || !fi.Mode().IsRegular() {
		q.notFound()
		return
	}
	http.ServeContent(q.w, q.r, fi.Name(), fi.ModTime(), f)
}

type entry struct {
	name  string
	isDir bool
	size  int64
	mod   time.Time
}

func (q *req) list(d *os.File, vp string) {
	ents, err := d.ReadDir(-1)
	if err != nil {
		q.fail(err)
		return
	}
	var list []entry
	for _, e := range ents {
		name := e.Name()
		if strings.HasPrefix(name, TempPrefix) {
			continue
		}
		child := path.Join(vp, name)
		fi, err := q.root.Stat(rel(child)) // 跟随根内的符号链接；逃出根的链接会失败，不列出
		if err != nil || q.hidden(child) {
			continue
		}
		list = append(list, entry{name: name, isDir: fi.IsDir(), size: fi.Size(), mod: fi.ModTime()})
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].isDir != list[j].isDir {
			return list[i].isDir
		}
		return list[i].name < list[j].name
	})

	var b strings.Builder
	title := html.EscapeString(vp)
	fmt.Fprintf(&b, "<!DOCTYPE html>\n<html><head><meta charset=\"utf-8\"><title>Index of %s</title></head><body>\n<h1>Index of %s</h1>\n", title, title)
	b.WriteString("<table>\n<tr><th align=\"left\">名称</th><th align=\"right\">大小</th><th align=\"left\">修改时间</th></tr>\n")
	if vp != "/" {
		b.WriteString("<tr><td><a href=\"../\">../</a></td><td></td><td></td></tr>\n")
	}
	for _, e := range list {
		name := e.name
		size := strconv.FormatInt(e.size, 10)
		if e.isDir {
			name += "/"
			size = "-"
		}
		href := "./" + (&url.URL{Path: name}).EscapedPath()
		fmt.Fprintf(&b, "<tr><td><a href=\"%s\">%s</a></td><td align=\"right\">%s</td><td>%s</td></tr>\n",
			html.EscapeString(href), html.EscapeString(name), size, e.mod.Format("2006-01-02 15:04:05"))
	}
	b.WriteString("</table>\n")
	if !q.readOnly {
		b.WriteString("<hr>\n<form method=\"post\" enctype=\"multipart/form-data\">\n<input type=\"file\" name=\"file\" multiple> <input type=\"submit\" value=\"上传\">\n</form>\n")
	}
	b.WriteString("</body></html>\n")

	h := q.w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Length", strconv.Itoa(b.Len()))
	h.Set("Cache-Control", "no-store")
	q.w.WriteHeader(http.StatusOK)
	if q.r.Method != http.MethodHead {
		_, _ = io.WriteString(q.w, b.String())
	}
}

// ---- 上传 ----

// validUploadName 检查上传的文件名：不能为空、"."、".."，不能含 / 或 \，也不能占用临时文件名前缀。
func validUploadName(name string) bool {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") {
		return false
	}
	return !strings.HasPrefix(name, TempPrefix)
}

type httpError struct {
	code int
	msg  string
}

func (e *httpError) Error() string { return e.msg }

// store 把 src 写入 dirVP 目录下的 name。先写同目录临时文件，写完再 rename 覆盖；出错时删除临时文件。
// 返回是否新建了文件和写入的字节数。
func (q *req) store(dirVP, name string, src io.Reader) (created bool, n int64, err error) {
	if !validUploadName(name) {
		return false, 0, &httpError{http.StatusBadRequest, "invalid file name"}
	}
	di, err := q.root.Stat(rel(dirVP))
	if err != nil || !di.IsDir() {
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, 0, err
		}
		return false, 0, &httpError{http.StatusConflict, "parent directory does not exist"}
	}
	target := path.Join(dirVP, name)
	if q.hidden(target) {
		return false, 0, &httpError{http.StatusForbidden, "forbidden"}
	}
	created = true
	if ti, err := q.root.Lstat(rel(target)); err == nil {
		if ti.IsDir() {
			return false, 0, &httpError{http.StatusConflict, "target is a directory"}
		}
		created = false
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, 0, err
	}

	var rnd [8]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return false, 0, err
	}
	tmp := path.Join(dirVP, TempPrefix+hex.EncodeToString(rnd[:]))
	f, err := q.root.OpenFile(rel(tmp), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return false, 0, err
	}
	n, err = io.Copy(f, src)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = q.root.Rename(rel(tmp), rel(target))
	}
	if err != nil {
		_ = q.root.Remove(rel(tmp))
		return false, 0, err
	}
	return created, n, nil
}

func (q *req) uploadFail(err error) {
	var he *httpError
	if errors.As(err, &he) {
		http.Error(q.w, he.msg, he.code)
		return
	}
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		http.Error(q.w, "request too large", http.StatusRequestEntityTooLarge)
		return
	}
	if isBodyError(err) {
		http.Error(q.w, "bad request", http.StatusBadRequest)
		return
	}
	q.fail(err)
}

// isBodyError 判断错误是不是读请求体失败（客户端中断、格式错误），这类不是服务器的问题。
func isBodyError(err error) bool {
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) || errors.Is(err, multipart.ErrMessageTooLarge) {
		return true
	}
	var ne net.Error
	return errors.As(err, &ne)
}

func (q *req) put(vp string, trailing bool) {
	if q.readOnly {
		http.Error(q.w, "read-only", http.StatusForbidden)
		return
	}
	if trailing || vp == "/" {
		q.w.Header().Set("Allow", "GET, HEAD, POST")
		http.Error(q.w, "PUT needs a file path", http.StatusMethodNotAllowed)
		return
	}
	created, n, err := q.store(path.Dir(vp), path.Base(vp), q.r.Body)
	if err != nil {
		q.uploadFail(err)
		return
	}
	q.w.up = n
	if created {
		q.w.WriteHeader(http.StatusCreated)
	} else {
		q.w.WriteHeader(http.StatusNoContent)
	}
}

func (q *req) post(vp string) {
	if q.readOnly {
		http.Error(q.w, "read-only", http.StatusForbidden)
		return
	}
	di, err := q.root.Stat(rel(vp))
	if err != nil {
		q.fail(err)
		return
	}
	if !di.IsDir() {
		http.Error(q.w, "POST target must be a directory", http.StatusConflict)
		return
	}
	mr, err := q.r.MultipartReader()
	if err != nil {
		http.Error(q.w, "expected multipart/form-data", http.StatusBadRequest)
		return
	}
	files := 0
	for {
		part, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			q.uploadFail(err)
			return
		}
		if part.FormName() != "file" {
			_, _ = io.Copy(io.Discard, part)
			continue
		}
		_, params, _ := mime.ParseMediaType(part.Header.Get("Content-Disposition"))
		name := path.Base(params["filename"]) // 只取 base；路径分隔符之外的非法名字由 store 拒绝
		if _, ok := params["filename"]; !ok {
			name = ""
		}
		_, n, err := q.store(vp, name, part)
		if err != nil {
			q.uploadFail(err)
			return
		}
		q.w.up += n
		files++
	}
	if files == 0 {
		http.Error(q.w, "no file field", http.StatusBadRequest)
		return
	}
	loc := vp
	if loc != "/" {
		loc += "/"
	}
	http.Redirect(q.w, q.r, (&url.URL{Path: loc}).String(), http.StatusSeeOther)
}
