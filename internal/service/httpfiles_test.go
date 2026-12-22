package service

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"wiregress/internal/config"
)

const httpFilesTestPort = 8765

func tunnelHTTPFilesAddr(port int) string { return fmt.Sprintf("%s:%d", proxyIP, port) }
func localHTTPFilesAddr(port int) string  { return fmt.Sprintf("127.0.0.1:%d", port) }

// hfEnv 启动一个开启了 HTTP 文件服务（隧道 + 127.0.0.1）的环境；exe 目录里有 a.txt 和 wiregress.conf。
func hfEnv(t *testing.T, mod func(*config.Settings)) (*applyEnv, string) {
	t.Helper()
	exe := t.TempDir()
	if err := os.WriteFile(filepath.Join(exe, "a.txt"), []byte("hello-http"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(exe, "wiregress.conf"), []byte("SECRET-CONF"), 0o644); err != nil {
		t.Fatal(err)
	}
	e := newApplyEnvWith(t, func(set *config.Settings, svc *Service) {
		svc.ExeDir = exe
		set.FTP.Listen = []string{"tunnel", "127.0.0.1"}
		set.HTTPFiles = config.HTTPFilesSettings{Enabled: true, Port: httpFilesTestPort}
		if mod != nil {
			mod(set)
		}
	})
	return e, exe
}

// httpClient 返回经隧道（tunnel=true）或本机网络访问的客户端；不跟随重定向，不复用连接。
func (e *applyEnv) httpClient(tunnel bool) *http.Client {
	tr := &http.Transport{DisableKeepAlives: true}
	if tunnel {
		tr.DialContext = e.rnet.DialContext
	}
	return &http.Client{Timeout: 10 * time.Second, Transport: tr}
}

func httpDo(t *testing.T, c *http.Client, method, url, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestHTTPFilesTunnelAndLocal(t *testing.T) {
	e, exe := hfEnv(t, nil)
	tc, lc := e.httpClient(true), e.httpClient(false)
	tURL := "http://" + tunnelHTTPFilesAddr(httpFilesTestPort)
	lURL := "http://" + localHTTPFilesAddr(httpFilesTestPort)

	// 隧道下载、上传
	if code, body := httpDo(t, tc, "GET", tURL+"/a.txt", ""); code != 200 || body != "hello-http" {
		t.Fatalf("隧道下载: %d %q", code, body)
	}
	if code, _ := httpDo(t, tc, "PUT", tURL+"/up-tunnel.bin", "via-tunnel"); code != 201 {
		t.Fatalf("隧道上传: %d", code)
	}
	if b, _ := os.ReadFile(filepath.Join(exe, "up-tunnel.bin")); string(b) != "via-tunnel" {
		t.Fatalf("上传内容: %q", b)
	}
	// 本机下载、上传
	if code, body := httpDo(t, lc, "GET", lURL+"/up-tunnel.bin", ""); code != 200 || body != "via-tunnel" {
		t.Fatalf("本机下载: %d %q", code, body)
	}
	if code, _ := httpDo(t, lc, "PUT", lURL+"/up-local.bin", "via-local"); code != 201 {
		t.Fatalf("本机上传: %d", code)
	}
	if code, body := httpDo(t, tc, "GET", tURL+"/up-local.bin", ""); code != 200 || body != "via-local" {
		t.Fatalf("隧道下载本机上传的文件: %d %q", code, body)
	}
	// 列表隐藏 .conf，访问 404，上传 403
	if code, body := httpDo(t, tc, "GET", tURL+"/", ""); code != 200 || !strings.Contains(body, "a.txt") || strings.Contains(body, "wiregress.conf") {
		t.Fatalf("列表: %d\n%s", code, body)
	}
	if code, body := httpDo(t, lc, "GET", lURL+"/wiregress.conf", ""); code != 404 || strings.Contains(body, "SECRET") {
		t.Fatalf("conf 下载: %d %q", code, body)
	}
	if code, _ := httpDo(t, tc, "PUT", tURL+"/wiregress.conf", "pwn"); code != 403 {
		t.Fatalf("conf 上传: %d", code)
	}
	if b, _ := os.ReadFile(filepath.Join(exe, "wiregress.conf")); string(b) != "SECRET-CONF" {
		t.Fatalf("conf 被改写: %q", b)
	}
	// 不受出站 ACL 约束（ACL 只放行 127.0.0.1），不要求认证（Apply 测试里用的代理账号与此无关）。
	st := e.svc.Status().HTTPFiles
	want := []string{tunnelHTTPFilesAddr(httpFilesTestPort) + " (HTTP Files)", localHTTPFilesAddr(httpFilesTestPort) + " (HTTP Files)"}
	if fmt.Sprint(st.Listen) != fmt.Sprint(want) || st.LastError != "" {
		t.Fatalf("Status.HTTPFiles = %+v，期望监听 %v", st, want)
	}
}

func TestHTTPFilesApplyHotUpdate(t *testing.T) {
	e, exe := hfEnv(t, nil)
	tun := e.svc.Tunnel()
	tc, lc := e.httpClient(true), e.httpClient(false)
	tURL := "http://" + tunnelHTTPFilesAddr(httpFilesTestPort)
	lURL := "http://" + localHTTPFilesAddr(httpFilesTestPort)

	// 只读：就地更新，不重连。
	s := e.next()
	s.FTP.ReadOnly = true
	e.mustApply(s)
	if code, _ := httpDo(t, tc, "PUT", tURL+"/ro.bin", "x"); code != 403 {
		t.Fatalf("只读 PUT: %d", code)
	}
	if code, body := httpDo(t, lc, "GET", lURL+"/a.txt", ""); code != 200 || body != "hello-http" {
		t.Fatalf("只读下载: %d %q", code, body)
	}
	// 根目录变化
	other := t.TempDir()
	os.WriteFile(filepath.Join(other, "b.txt"), []byte("other-root"), 0o644)
	s = e.next()
	s.FTP.ReadOnly = false
	s.FTP.Root = other
	e.mustApply(s)
	if code, body := httpDo(t, tc, "GET", tURL+"/b.txt", ""); code != 200 || body != "other-root" {
		t.Fatalf("新根目录: %d %q", code, body)
	}
	if code, _ := httpDo(t, tc, "GET", tURL+"/a.txt", ""); code != 404 {
		t.Fatalf("旧根目录的文件应 404: %d", code)
	}
	if code, _ := httpDo(t, tc, "PUT", tURL+"/c.txt", "new"); code != 201 {
		t.Fatalf("可写: %d", code)
	}
	if _, err := os.Stat(filepath.Join(other, "c.txt")); err != nil {
		t.Fatal("文件应写到新根目录")
	}
	_ = exe

	// 去掉 127.0.0.1：本机监听关闭，隧道监听保留
	s = e.next()
	s.FTP.Listen = []string{"tunnel"}
	e.mustApply(s)
	mustRefuse(t, localDial, localHTTPFilesAddr(httpFilesTestPort))
	if code, _ := httpDo(t, tc, "GET", tURL+"/b.txt", ""); code != 200 {
		t.Fatalf("隧道监听应保留: %d", code)
	}
	// 换端口
	s = e.next()
	s.HTTPFiles.Port = httpFilesTestPort + 1
	e.mustApply(s)
	nURL := "http://" + tunnelHTTPFilesAddr(httpFilesTestPort+1)
	if code, body := httpDo(t, tc, "GET", nURL+"/b.txt", ""); code != 200 || body != "other-root" {
		t.Fatalf("新端口: %d %q", code, body)
	}
	mustRefuse(t, e.dial, tunnelHTTPFilesAddr(httpFilesTestPort))
	// 加回本机监听（新端口）
	s = e.next()
	s.FTP.Listen = []string{"tunnel", "127.0.0.1"}
	e.mustApply(s)
	if code, body := httpDo(t, lc, "GET", fmt.Sprintf("http://%s/b.txt", localHTTPFilesAddr(httpFilesTestPort+1)), ""); code != 200 || body != "other-root" {
		t.Fatalf("本机新端口: %d %q", code, body)
	}
	if e.svc.Tunnel() != tun {
		t.Fatal("隧道被重建")
	}
}

func TestHTTPFilesDisableAndEnable(t *testing.T) {
	e, _ := hfEnv(t, nil)
	tun := e.svc.Tunnel()
	tc := e.httpClient(true)
	tURL := "http://" + tunnelHTTPFilesAddr(httpFilesTestPort)

	s := e.next()
	s.HTTPFiles.Enabled = false
	e.mustApply(s)
	mustRefuse(t, e.dial, tunnelHTTPFilesAddr(httpFilesTestPort))
	mustRefuse(t, localDial, localHTTPFilesAddr(httpFilesTestPort))
	if st := e.svc.Status().HTTPFiles; len(st.Listen) != 0 {
		t.Fatalf("关闭后 Listen = %v", st.Listen)
	}

	// netstack 不允许在刚关闭、仍有残留连接的端口上立即重新监听（已知限制），换一个端口开启。
	s = e.next()
	s.HTTPFiles = config.HTTPFilesSettings{Enabled: true, Port: httpFilesTestPort + 7}
	e.mustApply(s)
	if code, body := httpDo(t, tc, "GET", "http://"+tunnelHTTPFilesAddr(httpFilesTestPort+7)+"/a.txt", ""); code != 200 || body != "hello-http" {
		t.Fatalf("重新开启: %d %q", code, body)
	}
	// 关闭状态下改其他字段不会启动
	s = e.next()
	s.HTTPFiles.Enabled = false
	e.mustApply(s)
	s = e.next()
	s.HTTPFiles.Port = httpFilesTestPort + 9
	s.FTP.ReadOnly = true
	e.mustApply(s)
	mustRefuse(t, localDial, localHTTPFilesAddr(httpFilesTestPort+9))
	_ = tURL
	if e.svc.Tunnel() != tun {
		t.Fatal("隧道被重建")
	}
}

func TestHTTPFilesApplyFailureRollsBack(t *testing.T) {
	e, _ := hfEnv(t, nil)
	tc := e.httpClient(true)
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	busyPort := busy.Addr().(*net.TCPAddr).Port

	s := e.next()
	s.HTTPFiles.Port = busyPort // 隧道地址可以，127.0.0.1 已被占用
	s.SocksPort = 1099          // 同一次保存里还有别的修改
	if _, err := e.svc.Apply(context.Background(), s); err == nil {
		t.Fatal("端口被占用，Apply 应该失败")
	}
	if st := e.svc.Status().HTTPFiles; st.LastError == "" {
		t.Error("LastError 应记录失败原因")
	}
	if code, body := httpDo(t, tc, "GET", "http://"+tunnelHTTPFilesAddr(httpFilesTestPort)+"/a.txt", ""); code != 200 || body != "hello-http" {
		t.Errorf("回滚后下载: %d %q", code, body)
	}
	if _, err := e.dial(tunnelHTTPFilesAddr(busyPort)); err == nil {
		t.Error("新开的隧道监听应已关闭")
	}
	if _, err := e.dial(e.socksAddr(1099)); err == nil {
		t.Error("SOCKS 新端口应该已关闭")
	}
	s = e.next()
	s.FTP.ReadOnly = true
	e.mustApply(s)
	if st := e.svc.Status().HTTPFiles; st.LastError != "" {
		t.Errorf("成功后 LastError 应清空: %q", st.LastError)
	}

	// 开启失败：保持关闭
	e2, _ := hfEnv(t, func(set *config.Settings) { set.HTTPFiles.Enabled = false })
	s = e2.next()
	s.HTTPFiles = config.HTTPFilesSettings{Enabled: true, Port: busyPort}
	if _, err := e2.svc.Apply(context.Background(), s); err == nil {
		t.Fatal("开启应因端口占用失败")
	}
	if st := e2.svc.Status().HTTPFiles; len(st.Listen) != 0 || st.LastError == "" {
		t.Fatalf("失败后状态: %+v", st)
	}
	e2.mustApply(e2.next()) // 设置没有变化的 Apply 仍然成功
}

func TestHTTPFilesStartFailureAndStop(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer busy.Close()
	busyPort := busy.Addr().(*net.TCPAddr).Port

	// 根目录不存在：Start 失败，状态里带错误。
	func() {
		exe := t.TempDir()
		relay := newApplyEnvWith(t, func(set *config.Settings, svc *Service) {
			svc.ExeDir = exe
			set.HTTPFiles = config.HTTPFilesSettings{Enabled: false, Port: httpFilesTestPort}
		})
		relay.svc.Stop()
		s := relay.next()
		s.HTTPFiles = config.HTTPFilesSettings{Enabled: true, Port: busyPort}
		s.FTP.Listen = []string{"tunnel", "127.0.0.1"}
		if err := relay.svc.Start(context.Background(), s); err == nil {
			t.Fatal("本机端口被占用，Start 应失败")
		}
		if relay.svc.Running() {
			t.Fatal("Start 失败后不应在运行")
		}
		if st := relay.svc.Status().HTTPFiles; st.LastError == "" {
			t.Fatalf("Start 失败应记录 LastError: %+v", st)
		}
	}()

	e, _ := hfEnv(t, nil)
	e.svc.Stop()
	mustRefuse(t, localDial, localHTTPFilesAddr(httpFilesTestPort))
	if st := e.svc.Status(); len(st.HTTPFiles.Listen) != 0 {
		t.Fatalf("Stop 后 Listen = %v", st.HTTPFiles.Listen)
	}
}

func TestHTTPFilesNoACLNoAuth(t *testing.T) {
	// ACL 里没有放行 127.0.0.1 之外的任何地址，且代理开了认证；文件服务两者都不受影响。
	e, _ := hfEnv(t, func(set *config.Settings) {
		set.ACLDeny = []string{"0.0.0.0/0"}
		set.Username, set.Password = "u", "p"
	})
	if code, body := httpDo(t, e.httpClient(true), "GET", "http://"+tunnelHTTPFilesAddr(httpFilesTestPort)+"/a.txt", ""); code != 200 || body != "hello-http" {
		t.Fatalf("匿名访问: %d %q", code, body)
	}
}

func TestHTTPFilesOnlyChangeDoesNotReconnect(t *testing.T) {
	e, _ := hfEnv(t, nil)
	tun := e.svc.Tunnel()
	s := e.next()
	s.HTTPFiles.Port = httpFilesTestPort + 3
	re, err := e.apply(s)
	if err != nil || re {
		t.Fatalf("reconnected=%v err=%v", re, err)
	}
	if e.svc.Tunnel() != tun {
		t.Fatal("隧道被重建")
	}
}
