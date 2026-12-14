package service

import (
	"testing"
	"time"
)

// TestFTPConnCount 检查 Status().FTP.Conns 随会话建立和结束变化（隧道和本机会话都计入）。
func TestFTPConnCount(t *testing.T) {
	e, _ := ftpEnv(t, nil)
	waitConns := func(want int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for e.svc.Status().FTP.Conns != want {
			if time.Now().After(deadline) {
				t.Fatalf("FTP.Conns = %d，期望 %d", e.svc.Status().FTP.Conns, want)
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	waitConns(0)
	a := ftpLogin(t, e.tunnelDial(), tunnelFTPAddr())
	b := ftpLogin(t, localDial, localFTPAddr())
	waitConns(2)
	a.expect(221, "QUIT")
	waitConns(1)
	b.expect(221, "QUIT")
	waitConns(0)
}
