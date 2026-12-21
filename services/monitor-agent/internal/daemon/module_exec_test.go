package daemon

// 模組呼叫（D01-FL06）的測試；替身另見 fake_test.go。

import (
	"context"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"monitor-agent/internal/api"
	"monitor-agent/internal/config"
	"monitor-agent/internal/plugin"
	"monitor-agent/internal/store"
)

// recCollector 記下收到的 Request，取值時推進假時鐘 cost 再回 out
type recCollector struct {
	clk  *FakeClock
	cost time.Duration
	out  plugin.Outcome
	reqs []plugin.Request
}

func (c *recCollector) Collect(_ context.Context, req plugin.Request) plugin.Outcome {
	c.reqs = append(c.reqs, req)
	c.clk.Advance(c.cost)
	return c.out
}

// blockingModule 忽略 ctx，通知 entered 後等 release 送來的 Outcome 才返回（T01-TH07 BlockingModule）
type blockingModule struct {
	entered chan struct{}
	release chan plugin.Outcome
}

func newBlockingModule() *blockingModule {
	return &blockingModule{entered: make(chan struct{}, 4), release: make(chan plugin.Outcome)}
}

func (m *blockingModule) Collect(_ context.Context, _ plugin.Request) plugin.Outcome {
	m.entered <- struct{}{}
	return <-m.release
}

func (m *blockingModule) Close() {}

// roundOf 建立帶收回計數的輪次；released 回傳 ReleaseSlot 實際生效次數
func roundOf(it config.Item, gen uint64) (r *Round, released func() int) {
	var mu sync.Mutex
	n := 0
	r = &Round{Item: it, Generation: gen, release: func() { mu.Lock(); n++; mu.Unlock() }}
	return r, func() int { mu.Lock(); defer mu.Unlock(); return n }
}

// moduleExec 是測試用執行器：經 CallModule 呼叫並記下原始結果，略過記進 recStore
type moduleExec struct {
	clk *FakeClock
	reg Collector
	st  *recStore

	mu      sync.Mutex
	results []ModuleResult
}

func (e *moduleExec) Execute(ctx context.Context, r *Round) {
	res := CallModule(ctx, e.clk, e.reg, r)
	e.mu.Lock()
	e.results = append(e.results, res)
	e.mu.Unlock()
}

func (e *moduleExec) Skip(_ context.Context, r *Round, reason string, _ time.Time) {
	e.st.add(event{Kind: "skip", Version: r.DefVersion, ItemID: r.Item.ID, SlotAt: r.SlotAt, Reason: reason})
}

func (e *moduleExec) snapshot() []ModuleResult {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]ModuleResult(nil), e.results...)
}

// 期限前返回：Request 依 D01-IF06 組成，Outcome 原樣交出，耗時以單調時鐘量，返回即收回名額
func TestCallModule_ReturnsBeforeDeadline(t *testing.T) {
	clk := NewFakeClock(t0)
	col := &recCollector{clk: clk, cost: 200 * time.Millisecond, out: plugin.Value("42")}
	params := map[string]any{"url": "https://wan.example.com/x", "headers": map[string]any{"A": "b"}}
	it := config.Item{ID: "a", TimeoutSeconds: 1, Module: "os", Capability: "cpu_usage", Params: params}
	r, released := roundOf(it, 7)

	res := CallModule(context.Background(), clk, col, r)
	if res.TimedOut || res.Outcome != plugin.Value("42") {
		t.Fatalf("result = %+v", res)
	}
	if !res.ObservedAt.Equal(t0) || res.Elapsed != 200*time.Millisecond {
		t.Fatalf("observed_at = %v, elapsed = %v", res.ObservedAt, res.Elapsed)
	}
	want := plugin.Request{ItemID: "a", Generation: 7, Module: "os", Capability: "cpu_usage", Params: params}
	if len(col.reqs) != 1 || !reflect.DeepEqual(col.reqs[0], want) {
		t.Fatalf("request = %+v", col.reqs)
	}
	waitFor(t, "slot released", func() bool { return released() == 1 })

	// 能力目錄語意欄為 item 者帶項目宣告的語意欄
	it = config.Item{ID: "j", TimeoutSeconds: 1, Module: "http", Capability: "json_value", Params: params,
		ValueType: "number", Kind: "gauge", Unit: "count", Window: "instant"}
	r, _ = roundOf(it, 7)
	CallModule(context.Background(), clk, col, r)
	d := col.reqs[1].Declared
	if d == nil || *d != (plugin.Declared{ValueType: "number", Kind: "gauge", Unit: "count", Window: "instant"}) {
		t.Fatalf("declared = %+v", d)
	}
}

// 停機取消：不等忽略 ctx 的模組，立即交出 canceled；名額等模組真正返回才收回
func TestCallModule_CanceledDoesNotWait(t *testing.T) {
	clk := NewFakeClock(t0)
	m := newBlockingModule()
	reg := plugin.NewRegistry(map[string]plugin.Registration{"block": {New: func(*plugin.Baselines) plugin.Module { return m }}})
	r, released := roundOf(config.Item{ID: "a", TimeoutSeconds: 30, Module: "block"}, 1)

	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan ModuleResult)
	go func() { got <- CallModule(ctx, clk, reg, r) }()
	<-m.entered
	cancel()
	res := <-got
	if res.TimedOut || res.Outcome.Kind != plugin.KindError || !strings.HasPrefix(res.Outcome.Summary, plugin.ReasonCanceled+":") {
		t.Fatalf("result = %+v", res)
	}
	if released() != 0 {
		t.Fatal("slot released before the module returned")
	}
	m.release <- plugin.Value("1")
	waitFor(t, "slot released", func() bool { return released() == 1 })
}

// T01-TC38：卡住的模組到期即交出逾時，名額與執行資格等實際返回才收回，遲到結果被丟棄
func TestTC38_StuckModuleHoldsSlot(t *testing.T) {
	clk := NewFakeClock(t0)
	st := &recStore{}
	m := newBlockingModule()
	created := 0
	reg := plugin.NewRegistry(map[string]plugin.Registration{"block": {New: func(*plugin.Baselines) plugin.Module {
		created++
		return m
	}}})
	ex := &moduleExec{clk: clk, reg: reg, st: st}
	snap := snapOf("v1", "a", 1)
	snap.Items[0].Module, snap.Items[0].TimeoutSeconds = "block", 1 // 逾時以秒為單位，以 1 秒代 100 ms

	s := New(clk, st, &fakeReg{}, ex, 8)
	defer s.Stop()
	apply(t, s, clk, snap)
	if created != 0 {
		t.Fatal("module created before first Collect")
	}
	h := NewHealth(clk, "agent", api.BuildInfo{}, func() store.UsageStats { return store.UsageStats{} }, nil)
	h.Activate(snap)
	// held 以健康快照判定：scheduler.running 為 1 且 items[a].running 為 true
	held := func() bool {
		hs := h.Snapshot(s)
		return hs.Scheduler.Running == 1 && hs.Items[0].Running
	}

	// 步驟 1：10:01 派出 a，推進 1 秒到期，交出 timeout 且耗時 ≥ 逾時，名額與執行資格仍占著
	clk.Advance(30 * time.Second)
	<-m.entered
	waitFor(t, "loop and deadline sleeping", func() bool { return clk.Waiters() == 2 })
	clk.Advance(time.Second)
	waitFor(t, "timeout result", func() bool { return len(ex.snapshot()) == 1 })
	if res := ex.snapshot()[0]; !res.TimedOut || res.Elapsed < time.Second || res.Outcome != (plugin.Outcome{}) {
		t.Fatalf("result = %+v", res)
	}
	if !held() {
		t.Fatal("slot or running flag released while the module is stuck")
	}

	// 步驟 2：10:02 到點，上一輪仍未返回，記 previous_running
	clk.Advance(59 * time.Second)
	waitFor(t, "skip at 10:02", func() bool { return len(st.of("skip")) == 1 })
	if e := st.of("skip")[0]; e.Reason != "previous_running" || !e.SlotAt.Equal(t0.Add(90*time.Second)) {
		t.Fatalf("skip = %+v", e)
	}

	// 步驟 3：放行模組回傳 1，名額與執行資格收回，第一個格點只有那筆 timeout
	m.release <- plugin.Value("1")
	waitFor(t, "slot released", func() bool {
		hs := h.Snapshot(s)
		return hs.Scheduler.Running == 0 && !hs.Items[0].Running
	})
	if rs := ex.snapshot(); len(rs) != 1 || !rs[0].TimedOut || created != 1 {
		t.Fatalf("results = %+v, created = %d", rs, created)
	}
}
