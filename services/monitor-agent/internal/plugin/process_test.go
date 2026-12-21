package plugin

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
)

// fakeProcs 建立回傳固定程序表的取樣替身；err 非 nil 時直接回錯
func fakeProcs(err error, procs ...struct {
	comm   string
	zombie bool
}) procScan {
	return func(visit func(string, bool, bool) bool) error {
		if err != nil {
			return err
		}
		for _, p := range procs {
			if visit(p.comm, p.zombie, false) {
				return nil
			}
		}
		return nil
	}
}

// TestProcessAliveFake 以替身驗證比對規則與錯誤分流（D01-FL17）
func TestProcessAliveFake(t *testing.T) {
	procs := []struct {
		comm   string
		zombie bool
	}{{"zomb", true}, {"live", false}, {"both", true}, {"both", false}}
	req := func(name string) Request {
		return Request{Module: "process", Capability: "alive", Params: map[string]any{"name": name}}
	}
	m := &processModule{scan: fakeProcs(nil, procs...)}
	for name, want := range map[string]string{"zomb": "false", "live": "true", "both": "true", "liv": "false", "none": "false"} {
		if out := m.Collect(context.Background(), req(name)); out.Kind != KindValue || out.Value != want {
			t.Errorf("alive(%s) = %+v，期望 %s", name, out, want)
		}
	}

	hidden := &processModule{scan: fakeProcs(fmt.Errorf("%w：x", errProcessHidden))}
	if out := hidden.Collect(context.Background(), req("live")); out.Kind != KindError ||
		!strings.HasPrefix(out.Summary, reasonProcessVisibility+": ") {
		t.Errorf("可見性受限應回 error/%s，得 %+v", reasonProcessVisibility, out)
	}
	broken := &processModule{scan: fakeProcs(errors.New("io"))}
	if out := broken.Collect(context.Background(), req("live")); out.Kind != KindError ||
		!strings.HasPrefix(out.Summary, reasonProcessUnreadable+": ") {
		t.Errorf("讀取失敗應回 error/%s，得 %+v", reasonProcessUnreadable, out)
	}
}

// TestValidateProcess 檢查 name 的必填、型別、長度與未知參數
func TestValidateProcess(t *testing.T) {
	cases := []struct {
		capability string
		params     map[string]any
		wantParams []string // 期望出錯的參數名，nil 表示合格
	}{
		{"alive", map[string]any{"name": "nginx"}, nil},
		{"alive", map[string]any{"name": strings.Repeat("a", 15)}, nil},
		{"alive", map[string]any{"name": strings.Repeat("a", 16)}, []string{"name"}},
		{"alive", map[string]any{"name": ""}, []string{"name"}},
		{"alive", map[string]any{"name": int64(1)}, []string{"name"}},
		{"alive", map[string]any{}, []string{"name"}},
		{"alive", map[string]any{"name": "x", "pid": int64(1)}, []string{"pid"}},
		{"dead", map[string]any{"name": "x"}, []string{""}},
	}
	for _, c := range cases {
		assertParamErrors(t, "process."+c.capability, validateProcess(c.capability, c.params), c.wantParams)
	}
}

// assertParamErrors 比對 ParamError 的參數名集合（順序不拘）
func assertParamErrors(t *testing.T, label string, got []ParamError, want []string) {
	t.Helper()
	g := map[string]bool{}
	for _, e := range got {
		if e.Reason == "" {
			t.Errorf("%s: %q 缺 reason", label, e.Param)
		}
		g[e.Param] = true
	}
	w := map[string]bool{}
	for _, p := range want {
		w[p] = true
	}
	if len(g) != len(w) || len(got) != len(want) {
		t.Errorf("%s: 錯誤 %+v，期望參數 %v", label, got, want)
		return
	}
	for p := range w {
		if !g[p] {
			t.Errorf("%s: 錯誤 %+v，期望參數 %v", label, got, want)
		}
	}
}

// TestProcessNetworkRegistered 確認兩模組已註冊且能力與目錄一致
func TestProcessNetworkRegistered(t *testing.T) {
	for mod, capability := range map[string]string{"process": "alive", "network": "tcp_connect"} {
		if _, ok := Builtins()[mod]; !ok {
			t.Errorf("%s 未註冊", mod)
		}
		if _, ok := CatalogLookup(mod, capability); !ok {
			t.Errorf("%s.%s 不在目錄", mod, capability)
		}
	}
}
