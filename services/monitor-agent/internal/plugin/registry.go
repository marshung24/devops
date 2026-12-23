package plugin

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"runtime"
	"sync"
)

// builtins 是內建模組的註冊項，模組名→Registration；各模組檔在 init 時加入，之後唯讀。
var builtins = map[string]Registration{}

// Builtins 回傳內建模組註冊項的副本，供組裝正式註冊表。
func Builtins() map[string]Registration { return maps.Clone(builtins) }

// Ref 是 Reconcile 的引用：新快照中一個內建模組項目。
type Ref struct {
	ItemID string
	Module string
}

// genState 是註冊表的目前世代；世代比對與全部基準的讀寫共用這把鎖。
type genState struct {
	mu      sync.Mutex
	current uint64
}

// Baselines 是一個模組實例內各項目的前次樣本，以 item_id 區分，不跨項目共用。
type Baselines struct {
	g *genState
	m map[string]any
}

// With 以本次樣本 cur 換出前次樣本並交 calc 計算；只在取樣成功後呼叫。
// 世代不符（依舊快照派出）不回填、回 no_baseline；首次取樣只存基準、回 no_baseline。
// calc 收到 (prev, cur)，計算式屬各模組。
func (b *Baselines) With(req Request, cur any, calc func(prev, cur any) Outcome) Outcome {
	// 比對世代與換基準在同一把鎖內，舊世代輪次不論何時返回都寫不進新世代
	b.g.mu.Lock()
	if req.Generation != b.g.current {
		b.g.mu.Unlock()
		return Fail(KindNoBaseline, "no_baseline", "設定已換版")
	}
	prev, ok := b.m[req.ItemID]
	b.m[req.ItemID] = cur
	b.g.mu.Unlock()

	if !ok {
		return Fail(KindNoBaseline, "no_baseline", "首次取樣，下輪起有值")
	}
	return calc(prev, cur)
}

// instance 是常駐的模組實例；retired 後不再派發，inflight 歸零時呼叫 Close。
type instance struct {
	name     string
	mod      Module
	base     *Baselines
	inflight int
	retired  bool
}

// Registry 實作 D01-IF06：包住所有內建模組，按需建立、常駐，隔離 panic，並保存前次樣本。
// 用法：Config 層呼叫 Validate；Daemon 層在設定生效後呼叫 Reconcile，項目到點呼叫 Collect，停機呼叫 Close。
type Registry struct {
	regs    map[string]Registration // 建構後唯讀
	goos    string                  // 平台閘門所依平台，預設 runtime.GOOS；測試可改
	gen     genState
	mu      sync.Mutex // 保護 modules 與各 instance 的 inflight、retired
	modules map[string]*instance
}

// NewRegistry 以模組註冊項建立註冊表；正式組裝傳 Builtins()，測試可傳替身。
func NewRegistry(regs map[string]Registration) *Registry {
	return &Registry{regs: maps.Clone(regs), goos: runtime.GOOS, modules: map[string]*instance{}}
}

// darwinGate 是一個能力在 macOS 的閘門：all 為全欄 ✘，否則 fields 為 ✘ 欄
type darwinGate struct {
	all    bool
	fields []string
}

// darwinGates 是有 ✘ 欄的能力（<module>.<capability>）與其閘門，首次使用時由目錄算出
var darwinGates = sync.OnceValue(func() map[string]darwinGate {
	m := map[string]darwinGate{}
	for _, c := range Catalog() {
		if x := c.LinuxOnlyFields(); len(x) > 0 {
			m[c.FullName()] = darwinGate{all: len(x) == len(c.Fields), fields: x}
		}
	}
	return m
})

// Validate 驗證模組項目參數，回逐項錯誤，空表示合格；不建立模組、不做 I/O。
func (r *Registry) Validate(module, capability string, params map[string]any) []ParamError {
	reg, ok := r.regs[module]
	if !ok {
		return []ParamError{{Reason: ReasonUnknownCapability}}
	}
	return reg.Validate(capability, params)
}

// Collect 呼叫模組取值；不外拋 panic，ctx 已結束時回 error（reason canceled）。
// 平台閘門（D03-FL02）：macOS 上全欄只支援 Linux 的能力不建模組、整次回 unsupported；部分欄者照常呼叫，再把那些欄覆寫為 unsupported。
func (r *Registry) Collect(ctx context.Context, req Request) (out Outcome) {
	if ctx.Err() != nil {
		return Fail(KindError, ReasonCanceled, ctx.Err().Error())
	}
	gate, gated := darwinGates()[req.Module+"."+req.Capability]
	gated = gated && r.goos == "darwin"
	if gated && gate.all {
		return Fail(KindUnsupported, reasonUnsupported, msgLinuxOnly)
	}
	if gated {
		defer func() {
			for _, name := range gate.fields {
				if _, ok := out.Fields[name]; ok {
					out.Fields[name] = FieldFail(KindUnsupported, reasonUnsupported, msgLinuxOnly)
				}
			}
		}()
	}

	// panic 隔離：作廢該實例（前次樣本隨之清空），下次呼叫重建；建立時 panic 則 inst 為 nil
	var inst *instance
	defer func() {
		if p := recover(); p != nil {
			if inst != nil {
				r.mu.Lock()
				r.retire(inst)
				r.mu.Unlock()
			}
			slog.Error("plugin: module panic", "module", req.Module, "item_id", req.ItemID,
				"code", ReasonModulePanic, "message", fmt.Sprintf("%T", p))
			out = Fail(KindError, ReasonModulePanic, fmt.Sprintf("%T", p))
		}
		if inst != nil {
			r.release(inst)
		}
	}()

	inst = r.acquire(req.Module)
	if inst == nil {
		return Fail(KindError, ReasonUnknownCapability, "未註冊的模組")
	}
	out = inst.mod.Collect(ctx, req)
	if ctx.Err() != nil {
		return Fail(KindError, ReasonCanceled, ctx.Err().Error())
	}
	return out
}

// Reconcile 在設定生效後、派出新世代 Request 前呼叫：換世代、釋放未引用模組、清空全部前次樣本。
func (r *Registry) Reconcile(generation uint64, refs []Ref) {
	used := map[string]bool{}
	for _, ref := range refs {
		used[ref.Module] = true
	}

	// 先換世代再清基準，同一把鎖內完成
	r.gen.mu.Lock()
	r.gen.current = generation
	r.mu.Lock()
	var idle []*instance
	for name, inst := range r.modules {
		if !used[name] {
			if r.retire(inst) {
				idle = append(idle, inst)
			}
			continue
		}
		clear(inst.base.m)
	}
	r.mu.Unlock()
	r.gen.mu.Unlock()

	// 有進行中呼叫者由最後一個 release 關閉，這裡不等待
	for _, inst := range idle {
		closeModule(inst)
	}
}

// Close 在停機時釋放全部模組；不等待卡住的呼叫，其實例在呼叫返回後才關閉。
func (r *Registry) Close() {
	r.mu.Lock()
	var idle []*instance
	for _, inst := range r.modules {
		if r.retire(inst) {
			idle = append(idle, inst)
		}
	}
	r.mu.Unlock()
	for _, inst := range idle {
		closeModule(inst)
	}
}

// acquire 取得或建立模組實例並計入進行中；未註冊回 nil。
func (r *Registry) acquire(name string) *instance {
	r.mu.Lock()
	defer r.mu.Unlock()
	inst, ok := r.modules[name]
	if !ok {
		reg, known := r.regs[name]
		if !known {
			return nil
		}
		base := &Baselines{g: &r.gen, m: map[string]any{}}
		inst = &instance{name: name, mod: reg.New(base), base: base}
		r.modules[name] = inst
	}
	inst.inflight++
	return inst
}

// release 結束一次呼叫；已作廢且無進行中呼叫時關閉實例。
func (r *Registry) release(inst *instance) {
	r.mu.Lock()
	inst.inflight--
	idle := inst.retired && inst.inflight == 0
	r.mu.Unlock()
	if idle {
		closeModule(inst)
	}
}

// retire 把實例移出註冊表並標為作廢，回傳是否已可立即關閉；呼叫者須持有 r.mu。
func (r *Registry) retire(inst *instance) bool {
	if r.modules[inst.name] == inst {
		delete(r.modules, inst.name)
	}
	inst.retired = true
	return inst.inflight == 0
}

// closeModule 呼叫模組 Close；其 panic 只記 log，不外拋。
func closeModule(inst *instance) {
	defer func() {
		if p := recover(); p != nil {
			slog.Error("plugin: module close panic", "module", inst.name, "code", ReasonModulePanic, "message", fmt.Sprintf("%T", p))
		}
	}()
	inst.mod.Close()
}
