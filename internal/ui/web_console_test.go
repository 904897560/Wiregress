package ui

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"wiregress/internal/config"
	"wiregress/internal/console"
)

func TestWebSerialPorts(t *testing.T) {
	w, app := newTestWeb(t)
	app.SerialLister = func() ([]console.PortInfo, error) {
		return []console.PortInfo{
			{Name: "COM3", Description: "USB Serial Port (COM3)", VID: "0403", PID: "6001", USB: true},
			{Name: "COM1", Description: "COM1"},
		}, nil
	}
	code, body := do(t, "GET", w.URL()+"api/serial-ports", "", "", nil)
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	var got struct {
		Ports []map[string]any `json:"ports"`
		Error string           `json:"error"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	if got.Error != "" || len(got.Ports) != 2 {
		t.Fatalf("%s", body)
	}
	p := got.Ports[0]
	if p["name"] != "COM3" || p["description"] != "USB Serial Port (COM3)" || p["vid"] != "0403" || p["pid"] != "6001" || p["usb"] != true {
		t.Fatalf("字段: %v", p)
	}
	if got.Ports[1]["usb"] != false {
		t.Fatalf("usb 应为 false: %v", got.Ports[1])
	}

	// 列举失败：仍然 200，带 error 字段和空列表
	app.SerialLister = func() ([]console.PortInfo, error) { return nil, errors.New("枚举失败") }
	code, body = do(t, "GET", w.URL()+"api/serial-ports", "", "", nil)
	if code != 200 || !strings.Contains(body, `"ports":[]`) || !strings.Contains(body, "枚举失败") {
		t.Fatalf("列举失败: %d %s", code, body)
	}

	// 没有 token 不能访问；只接受 GET
	if code, _ := do(t, "GET", "http://"+w.host+"/wrong/api/serial-ports", "", "", nil); code != 404 {
		t.Fatalf("无 token: %d", code)
	}
	if code, _ := do(t, "POST", w.URL()+"api/serial-ports", "application/json", "{}", nil); code != 404 {
		t.Fatalf("POST: %d", code)
	}
}

func TestWebSaveConsoles(t *testing.T) {
	w, app := newTestWeb(t)
	save := func(d settingsDTO) (int, string) {
		b, _ := json.Marshal(d)
		return do(t, "POST", w.URL()+"api/save", "application/json", string(b), nil)
	}
	dto := settingsDTO{SocksPort: 1080, HTTPPort: 8080, AutoConnect: true, Consoles: []config.ConsoleMapping{
		{Enabled: true, Port: " COM3 ", TCPPort: 2001, Baud: 115200, DataBits: 7, Parity: "even", StopBits: "2"},
		{Enabled: false, Port: "COM4", TCPPort: 2002, Baud: 9600, DataBits: 8, Parity: "none", StopBits: "1"},
	}}
	if code, body := save(dto); code != 200 {
		t.Fatalf("save: %d %s", code, body)
	}

	// 读回
	_, body := do(t, "GET", w.URL()+"api/state", "", "", nil)
	var st struct {
		Settings settingsDTO `json:"settings"`
	}
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatal(err)
	}
	if len(st.Settings.Consoles) != 2 {
		t.Fatalf("consoles: %s", body)
	}
	want := config.ConsoleMapping{Enabled: true, Port: "COM3", TCPPort: 2001, Baud: 115200, DataBits: 7, Parity: "even", StopBits: "2"}
	if st.Settings.Consoles[0] != want {
		t.Fatalf("读回: %+v", st.Settings.Consoles[0])
	}

	// 已落盘
	loaded, err := config.Load(app.CfgPath)
	if err != nil || len(loaded.Consoles) != 2 || loaded.Consoles[0] != want {
		t.Fatalf("落盘: %v %+v", err, loaded.Consoles)
	}

	// 没有映射时返回空数组而不是 null
	dto.Consoles = nil
	if code, body := save(dto); code != 200 {
		t.Fatalf("save empty: %d %s", code, body)
	}
	_, body = do(t, "GET", w.URL()+"api/state", "", "", nil)
	if !strings.Contains(body, `"consoles":[]`) {
		t.Fatalf("空列表应为 []: %s", body)
	}

	// 校验失败：返回 400，错误指出第几条映射，且不改动已保存配置
	dto.Consoles = []config.ConsoleMapping{
		{Enabled: true, Port: "COM3", TCPPort: 2001, Baud: 9600, DataBits: 8, Parity: "none", StopBits: "1"},
		{Enabled: true, Port: "com3", TCPPort: 2002, Baud: 9600, DataBits: 8, Parity: "none", StopBits: "1"},
	}
	code, body := save(dto)
	if code != 400 || !strings.Contains(body, "#2") {
		t.Fatalf("重复 COM: %d %s", code, body)
	}
	dto.Consoles = []config.ConsoleMapping{{Enabled: true, Port: "COM3", TCPPort: 1080, Baud: 9600, DataBits: 8, Parity: "none", StopBits: "1"}}
	if code, body := save(dto); code != 400 || !strings.Contains(body, "SOCKS5") {
		t.Fatalf("端口冲突: %d %s", code, body)
	}
	if len(app.Settings().Consoles) != 0 {
		t.Fatal("校验失败不应改动已保存配置")
	}
}

func TestWebStatusIncludesConsoles(t *testing.T) {
	w, _ := newTestWeb(t)
	// 未运行：consoles 是空数组
	for _, path := range []string{"api/status", "api/state"} {
		_, body := do(t, "GET", w.URL()+path, "", "", nil)
		var got struct {
			Status struct {
				Consoles []consoleStatusDTO `json:"consoles"`
			} `json:"status"`
		}
		if err := json.Unmarshal([]byte(body), &got); err != nil {
			t.Fatal(err)
		}
		if got.Status.Consoles == nil || len(got.Status.Consoles) != 0 || !strings.Contains(body, `"consoles":[]`) {
			t.Fatalf("%s: %s", path, body)
		}
	}
}

func TestConsoleStatusDTOFields(t *testing.T) {
	b, err := json.Marshal(consoleStatusDTO{Listen: []string{"10.8.0.2:2001"}, Port: "COM3", Open: true, Clients: 2, RxBytes: 5, TxBytes: 7, LastError: "x"})
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{`"listen"`, `"port"`, `"open"`, `"clients"`, `"rx_bytes"`, `"tx_bytes"`, `"last_error"`} {
		if !strings.Contains(string(b), k) {
			t.Errorf("缺少字段 %s: %s", k, b)
		}
	}
}
