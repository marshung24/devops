package plugin

import (
	"context"
	"slices"
	"sync"
	"testing"
)

// gateFactory 把內建註冊項的 New 換成計數替身：建出的模組只記呼叫並對目錄的每欄回 ok，Validate 沿用正式實作
type gateFactory struct {
	mu      sync.Mutex
	created map[string]int // 模組名 → 建立次數
	calls   map[string]int // <module>.<capability> → Collect 次數
}

type gateModule struct {
	f    *gateFactory
	name string
}

func (m *gateModule) Collect(_ context.Context, req Request) Outcome {
	m.f.mu.Lock()
	m.f.calls[req.Module+"."+req.Capability]++
	m.f.mu.Unlock()
	fs, _ := ItemFields(req.Module, req.Capability, req.Params)
	out := map[string]FieldResult{}
	for name := range fs {
		out[name] = FieldValue("ok")
	}
	return Fields(out)
}

func (m *gateModule) Close() {}

func newGateRegistry(goos string) (*Registry, *gateFactory) {
	f := &gateFactory{created: map[string]int{}, calls: map[string]int{}}
	regs := map[string]Registration{}
	for name, reg := range Builtins() {
		regs[name] = Registration{
			New: func(*Baselines) Module {
				f.mu.Lock()
				f.created[name]++
				f.mu.Unlock()
				return &gateModule{f: f, name: name}
			},
			Validate: reg.Validate,
		}
	}
	r := NewRegistry(regs)
	r.goos = goos
	return r, f
}

// sampleParams 依目錄的必填參數組出一份可通過 Validate 的參數
func sampleParams(c CatalogEntry) map[string]any {
	values := map[string]any{
		"path": "/", "interface": "eth0", "device": "sda", "mode": "user", "name": "sshd",
		"host": "app.lan.example.com", "port": int64(443), "url": "https://app.lan.example.com/health",
		"keyword": "ok", "json_pointer": "/status", "base_url": "https://app.lan.example.com:8443",
		"pg_id": "01234567-89ab-cdef-0123-456789abcdef", "repository": "flowfile",
	}
	p := map[string]any{}
	for _, s := range c.Params {
		if s.Required {
			p[s.Name] = values[s.Name]
		}
	}
	return p
}

// 注入 darwin 時全欄 ✘ 能力回 unsupported 且不建模組，部分欄 ✘ 能力照常呼叫並覆寫 ✘ 欄，取消優先於閘門；Validate 不看平台
func TestTC12PlatformGate(t *testing.T) {
	ctx := context.Background()
	r, f := newGateRegistry("darwin")
	lr, lf := newGateRegistry("linux")
	partial := 0

	for _, c := range Catalog() {
		n := c.FullName()
		p := sampleParams(c)
		if errs, lerrs := r.Validate(c.Module, c.Name, p), lr.Validate(c.Module, c.Name, p); len(errs) != 0 || len(lerrs) != 0 {
			t.Errorf("%s Validate darwin %v、linux %v", n, errs, lerrs)
		}
		before := f.created[c.Module]
		out := r.Collect(ctx, Request{ItemID: n, Module: c.Module, Capability: c.Name, Params: p})
		linuxOnly := c.LinuxOnlyFields()
		switch {
		case len(linuxOnly) == len(c.Fields):
			if out.Kind != KindUnsupported || out.Summary != "unsupported: 本能力只支援 Linux" || out.Fields != nil ||
				f.calls[n] != 0 || f.created[c.Module] != before {
				t.Errorf("%s (全欄 ✘) = %+v, calls %d, created %d→%d", n, out, f.calls[n], before, f.created[c.Module])
			}
			continue
		case len(linuxOnly) > 0:
			partial++
		}
		if fs, _ := ItemFields(c.Module, c.Name, p); f.calls[n] != 1 || len(out.Fields) != len(fs) {
			t.Errorf("%s = %+v, calls %d", n, out, f.calls[n])
			continue
		}
		for name, fr := range out.Fields {
			want := FieldValue("ok")
			if slices.Contains(linuxOnly, name) {
				want = FieldResult{Kind: KindUnsupported, Summary: "unsupported: 本能力只支援 Linux"}
			}
			if fr != want {
				t.Errorf("%s.%s = %+v, want %+v", n, name, fr, want)
			}
		}
	}
	if partial == 0 {
		t.Error("目錄沒有部分欄 ✘ 的能力")
	}
	if c, ok := CatalogLookup("file", "sha256"); !ok || c.Fields[0].Darwin.Level != LevelSupported {
		t.Errorf("file.sha256 應為 macOS ✔：%+v", c.Fields)
	}

	// 已取消的 ctx 先回 canceled；平台為 linux 時 ✘ 能力照常進模組、不覆寫
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	for n := range darwinGates() {
		c, _ := catalogByName(n)
		req := Request{ItemID: n, Module: c.Module, Capability: c.Name, Params: sampleParams(c)}
		if out := r.Collect(canceled, req); out.Kind != KindError || out.Summary[:len(ReasonCanceled)] != ReasonCanceled {
			t.Errorf("%s 已取消 = %+v, want canceled", n, out)
		}
		if out := lr.Collect(ctx, req); len(vals(out)) != len(c.Fields) || lf.calls[n] != 1 {
			t.Errorf("%s 在 linux = %+v, calls %d", n, out, lf.calls[n])
		}
	}
}

// catalogByName 依 <module>.<capability> 查目錄
func catalogByName(full string) (CatalogEntry, bool) {
	for _, c := range Catalog() {
		if c.FullName() == full {
			return c, true
		}
	}
	return CatalogEntry{}, false
}
