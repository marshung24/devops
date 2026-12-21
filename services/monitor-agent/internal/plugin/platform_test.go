package plugin

import (
	"context"
	"sync"
	"testing"
)

// gateFactory 把內建註冊項的 New 換成計數替身：建出的模組只記呼叫並回固定值，Validate 沿用正式實作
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
	return Value("ok")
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

// T02-TC12：注入 darwin 時 ✘ 能力回 unsupported 且不建模組，取消優先於閘門
func TestTC12PlatformGate(t *testing.T) {
	ctx := context.Background()
	r, f := newGateRegistry("darwin")

	// 1、2. 每項能力：Validate 都通過；✘ 回固定摘要且不進模組，✔ 照常進模組
	for _, c := range Catalog() {
		n := c.FullName()
		p := sampleParams(c)
		if errs := r.Validate(c.Module, c.Name, p); len(errs) != 0 {
			t.Errorf("%s Validate = %v", n, errs)
		}
		before := f.created[c.Module]
		out := r.Collect(ctx, Request{ItemID: n, Module: c.Module, Capability: c.Name, Params: p})
		if c.Darwin.Level == LevelUnsupported {
			if out.Kind != KindUnsupported || out.Summary != "unsupported: 本能力只支援 Linux" || out.Value != "" ||
				f.calls[n] != 0 || f.created[c.Module] != before {
				t.Errorf("%s (✘) = %+v, calls %d, created %d→%d", n, out, f.calls[n], before, f.created[c.Module])
			}
			continue
		}
		if out != Value("ok") || f.calls[n] != 1 {
			t.Errorf("%s (✔) = %+v, calls %d", n, out, f.calls[n])
		}
	}
	if c, ok := CatalogLookup("file", "sha256"); !ok || c.Darwin.Level != LevelSupported {
		t.Errorf("file.sha256 應為 macOS ✔：%+v", c.Darwin)
	}

	// 3. 已取消的 ctx 先回 canceled；平台為 linux 時 ✘ 能力進模組
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	lr, lf := newGateRegistry("linux")
	for n := range linuxOnly() {
		c, _ := catalogByName(n)
		req := Request{ItemID: n, Module: c.Module, Capability: c.Name, Params: sampleParams(c)}
		if out := r.Collect(canceled, req); out.Kind != KindError || out.Summary[:len(ReasonCanceled)] != ReasonCanceled {
			t.Errorf("%s 已取消 = %+v, want canceled", n, out)
		}
		if out := lr.Collect(ctx, req); out != Value("ok") || lf.calls[n] != 1 {
			t.Errorf("%s 在 linux = %+v, calls %d", n, out, lf.calls[n])
		}
		break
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
