package netinfo

import (
	"encoding/json"
	"runtime"
	"slices"
	"testing"
)

func TestListHasLoopback(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 上不一定有环回接口")
	}
	list, err := List()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) == 0 {
		t.Fatal("没有返回任何接口")
	}
	found := false
	for _, it := range list {
		if it.Loopback {
			found = true
		}
		if it.Addrs == nil || it.Gateways == nil || it.DNS == nil {
			t.Errorf("%s: 切片应为空切片而不是 nil", it.Name)
		}
	}
	if !found {
		t.Errorf("没有环回接口: %+v", list)
	}
}

func TestSortUpFirstThenName(t *testing.T) {
	l := []Interface{
		{Name: "b", Status: StatusDown}, {Name: "z", Status: StatusUp},
		{Name: "A", Status: StatusOther}, {Name: "c", Status: StatusUp}, {Name: "a", Status: StatusDown},
	}
	sortInterfaces(l)
	var got []string
	for _, i := range l {
		got = append(got, i.Name)
	}
	// Up 在前（c、z）；其余按名称不区分大小写，同名时按字节序（A 在 a 前）。
	if want := []string{"c", "z", "A", "a", "b"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestJSONFieldNames(t *testing.T) {
	b, err := json.Marshal(Interface{})
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"name", "description", "mac", "status", "speed_bps", "mtu", "dhcp", "addrs", "gateways", "dns", "loopback", "virtual"} {
		if _, ok := m[k]; !ok {
			t.Errorf("缺少 JSON 字段 %q", k)
		}
	}
	if len(m) != 12 {
		t.Errorf("字段数 %d，应为 12: %v", len(m), m)
	}
}
