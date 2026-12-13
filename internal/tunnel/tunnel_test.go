package tunnel

import (
	"testing"
	"time"
)

func TestParseStatus(t *testing.T) {
	ipc := "private_key=00\nlisten_port=1\n" +
		"public_key=aa\nendpoint=1.2.3.4:5\nlast_handshake_time_sec=100\nlast_handshake_time_nsec=7\ntx_bytes=10\nrx_bytes=20\n" +
		"public_key=bb\nlast_handshake_time_sec=200\nlast_handshake_time_nsec=0\ntx_bytes=1\nrx_bytes=2\n" +
		"public_key=cc\nlast_handshake_time_sec=0\nlast_handshake_time_nsec=0\ntx_bytes=0\nrx_bytes=0\n"
	st := parseStatus(ipc)
	if !st.Running || st.TxBytes != 11 || st.RxBytes != 22 {
		t.Fatalf("%+v", st)
	}
	if !st.LastHandshake.Equal(time.Unix(200, 0)) {
		t.Fatalf("latest handshake wrong: %v", st.LastHandshake)
	}
	if st := parseStatus("public_key=aa\nlast_handshake_time_sec=0\n"); !st.LastHandshake.IsZero() {
		t.Fatal("zero handshake must stay zero")
	}
}

func TestStopWithoutStart(t *testing.T) {
	tn := New(nil)
	tn.Stop()
	if tn.Status().Running || tn.Net() != nil {
		t.Fatal("should not be running")
	}
}
