package plugin

import (
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// wantKinds 檢查 got 為逐欄結果且欄位集合等於 ItemFields：fails 列的欄（"<kind> <summary 前綴>"）未成功，其餘欄都有值
func wantKinds(t *testing.T, label, full string, params map[string]any, got Outcome, fails map[string]string) {
	t.Helper()
	module, capability, _ := strings.Cut(full, ".")
	want, _ := ItemFields(module, capability, params)
	if got.Fields == nil || len(got.Fields) != len(want) {
		t.Errorf("%s = %+v, want %d 欄", label, got, len(want))
		return
	}
	for name := range want {
		f := got.Fields[name]
		kr, failed := fails[name]
		if !failed {
			if f.Kind != KindValue {
				t.Errorf("%s.%s = %+v, want value", label, name, f)
			}
			continue
		}
		kind, prefix, _ := strings.Cut(kr, " ")
		if string(f.Kind) != kind || f.Value != "" || !strings.HasPrefix(f.Summary, prefix) {
			t.Errorf("%s.%s = %+v, want %s %q…", label, name, f, kind, prefix)
		}
	}
}

// T03-TC08：某欄讀不到或不支援時其他欄有值、該欄帶原因；網卡不存在整次失敗
func TestTC08PartialFields(t *testing.T) {
	root := copyTree(t, filepath.Join(p2Root, "host"))
	mergeTree(t, filepath.Join(p2Root, "inst"), root)
	noAvail, err := os.ReadFile("testdata/meminfo-no-available")
	if err != nil {
		t.Fatal(err)
	}
	// 舊核心（3.14 前）沒有 MemAvailable 但仍有 swap 列；fixture 只含記憶體列，補上 swap 列
	noAvail = append(noAvail, "SwapTotal:        2048 kB\nSwapFree:         1024 kB\n"...)
	if err := os.WriteFile(filepath.Join(root, "proc/meminfo"), noAvail, 0o644); err != nil {
		t.Fatal(err)
	}
	r := fixtureRegistry(root, filepath.Join(root, "proc/mounts"))
	eth := func(n string) map[string]any { return map[string]any{"interface": n} }

	// /proc/meminfo 缺 MemAvailable：可用量兩欄不支援，總量與 swap 有值（紀錄為 partial）
	wantKinds(t, "memory 缺 MemAvailable", "os.memory", nil, collectVia(r, "os.memory", nil), map[string]string{
		"available_bytes": "unsupported unsupported: ", "used_percent": "unsupported unsupported: "})
	// speed 為 -1（eth1）或不存在（eth2）：速率未知，其餘欄照常
	for _, n := range []string{"eth1", "eth2"} {
		wantKinds(t, "net_info "+n, "os.net_info", eth(n), collectVia(r, "os.net_info", eth(n)), map[string]string{
			"speed_mbps": "unsupported unsupported: 速率未知"})
	}
	// 網卡不存在：整次失敗、無逐欄值（紀錄為 module_error）
	if got := collectVia(r, "os.net_stats", eth("eth9")); got.Fields != nil || got.Kind != KindError {
		t.Errorf("net_stats eth9 = %+v, want whole error", got)
	}

	// 注入 darwin：部分 ✘ 的能力只覆寫 ✘ 欄，全欄 ✘ 的能力整次不支援
	host := filepath.Join(p2Root, "host")
	d := copyTree(t, host)
	mergeTree(t, filepath.Join(p2Root, "inst"), d)
	rd := fixtureRegistry(d, filepath.Join(d, "proc/mounts"))
	rd.goos = "darwin"
	linuxOnly := "unsupported unsupported: " + msgLinuxOnly
	wantKinds(t, "darwin memory", "os.memory", nil, collectVia(rd, "os.memory", nil), map[string]string{
		"swap_total_bytes": linuxOnly, "swap_free_bytes": linuxOnly})
	wantKinds(t, "darwin net_stats", "os.net_stats", eth("eth0"), collectVia(rd, "os.net_stats", eth("eth0")), map[string]string{
		"rx_dropped": linuxOnly, "tx_dropped": linuxOnly})
	if got := collectVia(rd, "os.cpu_stats", nil); got.Fields != nil || got.Kind != KindUnsupported || !strings.Contains(got.Summary, msgLinuxOnly) {
		t.Errorf("darwin cpu_stats = %+v, want whole unsupported", got)
	}
}

// T03-TC08：http.response 的 JSON 欄各自失敗，status_code 照常有值
func TestTC08HTTPPartial(t *testing.T) {
	var hdr atomic.Value
	srv := newHTTPTestServer(t, &hdr)
	num := func(ptr string) map[string]any {
		return map[string]any{"pointer": ptr, "value_type": "number", "kind": "gauge", "unit": "1"}
	}
	for _, tc := range []struct {
		name   string
		params map[string]any
		fails  map[string]string
	}{
		{"本文非 JSON", map[string]any{"url": srv.URL + "/notjson", "json_fields": map[string]any{"a": num("/a"), "b": num("/b")}},
			map[string]string{"a": "error json_invalid: ", "b": "error json_invalid: "}},
		{"pointer 不存在", map[string]any{"url": srv.URL + "/j", "json_fields": map[string]any{"n": num("/n"), "gone": num("/gone")}},
			map[string]string{"gone": "error json_pointer_not_found: "}},
		{"型別不符", map[string]any{"url": srv.URL + "/j", "json_fields": map[string]any{"n": num("/n"), "s": num("/s")}},
			map[string]string{"s": "type_mismatch type_mismatch: "}},
		{"本文超過 1 MiB", map[string]any{"url": srv.URL + "/big", "keyword": "KEY", "json_fields": map[string]any{"a": num("/a")}},
			map[string]string{"body_contains": "error body_too_large: ", "a": "error body_too_large: "}},
	} {
		wantKinds(t, tc.name, "http.response", tc.params, collectHTTP(t, tc.params), tc.fails)
	}
}
