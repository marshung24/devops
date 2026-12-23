package plugin

import (
	"context"
	"fmt"
	"math/rand/v2"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
)

// sameOutcome 逐欄比較兩個 Outcome
func sameOutcome(a, b Outcome) bool { return reflect.DeepEqual(a, b) }

// vals 取逐欄結果中取得值的各欄；整次失敗回 nil
func vals(o Outcome) map[string]string {
	if o.Fields == nil {
		return nil
	}
	m := map[string]string{}
	for k, f := range o.Fields {
		if f.Kind == KindValue {
			m[k] = f.Value
		}
	}
	return m
}

// wantFields 比對逐欄結果：want 列出的欄須取得該值，其餘欄須未取得值；fails 列出未取得值欄的 kind 與 reason 前綴
func wantFields(t *testing.T, label string, got Outcome, want map[string]string, fails map[string]string) {
	t.Helper()
	if got.Fields == nil || len(got.Fields) != len(want)+len(fails) {
		t.Errorf("%s = %+v, want %d 欄", label, got, len(want)+len(fails))
		return
	}
	for k, v := range want {
		if f := got.Fields[k]; f.Kind != KindValue || f.Value != v {
			t.Errorf("%s.%s = %+v, want %s", label, k, f, v)
		}
	}
	for k, kr := range fails {
		kind, reason, _ := strings.Cut(kr, " ")
		if f, ok := got.Fields[k]; !ok || string(f.Kind) != kind || f.Value != "" || !strings.HasPrefix(f.Summary, reason+": ") {
			t.Errorf("%s.%s = %+v, want %s %s", label, k, f, kind, reason)
		}
	}
}

// val 取單值結果唯一欄位的值；不是單欄成功時回不可能出現的字串，讓比較失敗
func val(o Outcome) string {
	f, ok := o.Fields[SingleField]
	if len(o.Fields) != 1 || !ok || f.Kind != KindValue {
		return fmt.Sprintf("\x00%+v", o)
	}
	return f.Value
}

// fakeModule 是測試替身：計數建立與 Close，可設為 panic 或在 gate 上阻塞（忽略 ctx）。
// counter 能力以 Baselines 回傳與前次樣本的差，樣本值取自 params["sample"]。
type fakeModule struct {
	f    *fakeFactory
	base *Baselines
}

type fakeFactory struct {
	created atomic.Int32
	closed  atomic.Int32
	panic   atomic.Bool
	gate    chan struct{} // 非 nil 時 Collect 進入後通知 entered 並等 gate
	entered chan struct{}
}

func (f *fakeFactory) registration() Registration {
	return Registration{
		New: func(b *Baselines) Module {
			f.created.Add(1)
			return &fakeModule{f: f, base: b}
		},
		Validate: func(capability string, params map[string]any) []ParamError {
			if capability != "counter" {
				return []ParamError{{Reason: ReasonUnknownCapability}}
			}
			return nil
		},
	}
}

func (m *fakeModule) Collect(_ context.Context, req Request) Outcome {
	if m.f.gate != nil {
		m.f.entered <- struct{}{}
		<-m.f.gate
	}
	if m.f.panic.Load() {
		panic("boom")
	}
	cur := req.Params["sample"].(int)
	return m.base.With(req, cur, func(prev, cur any) Outcome {
		return Value(strconv.Itoa(cur.(int) - prev.(int)))
	})
}

func (m *fakeModule) Close() { m.f.closed.Add(1) }

func req(gen uint64, sample int) Request {
	return Request{ItemID: "a", Generation: gen, Module: "fake", Capability: "counter",
		Params: map[string]any{"sample": sample}}
}

// T01-TC46：被引用才建立；panic 轉為錯誤並重建；釋放等進行中的呼叫返回
func TestTC46CreateOnDemandPanicIsolationRelease(t *testing.T) {
	ctx := context.Background()
	f := &fakeFactory{}
	r := NewRegistry(map[string]Registration{"fake": f.registration()})

	// 1. 只呼叫 Validate 不建立模組（Catalog() 屬 D01-WI14，由其測試補驗）
	if errs := r.Validate("fake", "counter", nil); len(errs) != 0 {
		t.Fatalf("Validate = %v", errs)
	}
	if n := f.created.Load(); n != 0 {
		t.Fatalf("created after Validate = %d, want 0", n)
	}

	// 2. 先建立並留下基準，再 panic，之後恢復正常
	if out := r.Collect(ctx, req(0, 10)); out.Kind != KindNoBaseline {
		t.Fatalf("first = %+v", out)
	}
	f.panic.Store(true)
	out := r.Collect(ctx, req(0, 20))
	if out.Kind != KindError || !strings.HasPrefix(out.Summary, ReasonModulePanic+": ") {
		t.Fatalf("panic outcome = %+v", out)
	}
	f.panic.Store(false)
	before := f.created.Load()
	out = r.Collect(ctx, req(0, 30))
	if got := f.created.Load(); got != before+1 {
		t.Fatalf("created = %d, want %d", got, before+1)
	}
	if out.Kind != KindNoBaseline { // 重建後前次樣本為空
		t.Fatalf("after panic = %+v, want no_baseline", out)
	}
	if n := f.closed.Load(); n != 1 {
		t.Fatalf("panicked instance closed = %d, want 1", n)
	}

	// 3. Reconcile 不再引用此模組時，進行中的呼叫返回後才 Close 一次
	f.gate, f.entered = make(chan struct{}), make(chan struct{})
	done := make(chan Outcome)
	go func() { done <- r.Collect(ctx, req(0, 40)) }()
	<-f.entered
	r.Reconcile(1, nil)
	if n := f.closed.Load(); n != 1 {
		t.Fatalf("closed before in-flight returned = %d, want 1", n)
	}
	close(f.gate)
	<-done
	if n := f.closed.Load(); n != 2 {
		t.Fatalf("closed after in-flight returned = %d, want 2", n)
	}
}

// D01-FL14 世代隔離（T01-TC47 的註冊表部分；os 模組 CPU 取樣器版本見 os_test.go）：
// 舊世代呼叫跨越 Reconcile 才返回不回填；新世代首輪 no_baseline、次輪有值。
func TestBaselineGenerationIsolation(t *testing.T) {
	ctx := context.Background()
	for round := range 500 {
		f := &fakeFactory{}
		r := NewRegistry(map[string]Registration{"fake": f.registration()})
		r.Reconcile(1, []Ref{{ItemID: "a", Module: "fake"}})
		r.Collect(ctx, req(1, 0)) // 世代 1 的基準

		f.gate, f.entered = make(chan struct{}), make(chan struct{})
		done := make(chan Outcome)
		go func() { done <- r.Collect(ctx, req(1, 1000)) }()
		<-f.entered
		time.Sleep(time.Duration(rand.IntN(21)) * time.Millisecond)
		r.Reconcile(2, []Ref{{ItemID: "a", Module: "fake"}})
		close(f.gate)
		stale := <-done
		f.gate = nil

		if stale.Kind != KindNoBaseline || !strings.Contains(stale.Summary, "設定已換版") {
			t.Fatalf("round %d stale = %+v", round, stale)
		}
		if out := r.Collect(ctx, req(2, 100)); out.Kind != KindNoBaseline || !strings.Contains(out.Summary, "首次取樣") {
			t.Fatalf("round %d first = %+v", round, out)
		}
		if out := r.Collect(ctx, req(2, 125)); !sameOutcome(out, Value("25")) {
			t.Fatalf("round %d second = %+v", round, out)
		}
	}
}

// D01-FL14 並行：多項目同時呼叫與 Reconcile 交錯，-race 不得回報
func TestConcurrentCollectReconcile(t *testing.T) {
	ctx := context.Background()
	f := &fakeFactory{}
	r := NewRegistry(map[string]Registration{"fake": f.registration()})
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range 200 {
				q := req(uint64(j/50), j)
				q.ItemID = strconv.Itoa(i)
				r.Collect(ctx, q)
			}
		}()
	}
	for g := range uint64(4) {
		r.Reconcile(g, []Ref{{ItemID: "0", Module: "fake"}})
	}
	wg.Wait()
	r.Close()
	if c, d := f.created.Load(), f.closed.Load(); c != d {
		t.Fatalf("created %d, closed %d", c, d)
	}
}

// D01-ERR03：canceled、unknown_capability 由註冊表產出
func TestRegistryReasons(t *testing.T) {
	f := &fakeFactory{}
	r := NewRegistry(map[string]Registration{"fake": f.registration()})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if out := r.Collect(ctx, req(0, 1)); out.Kind != KindError || !strings.HasPrefix(out.Summary, ReasonCanceled+": ") {
		t.Fatalf("canceled = %+v", out)
	}
	if f.created.Load() != 0 {
		t.Fatal("canceled call created module")
	}

	q := req(0, 1)
	q.Module = "nope"
	if out := r.Collect(context.Background(), q); out.Kind != KindError || !strings.HasPrefix(out.Summary, ReasonUnknownCapability+": ") {
		t.Fatalf("unknown module = %+v", out)
	}
	if errs := r.Validate("nope", "x", nil); len(errs) != 1 || errs[0].Reason != ReasonUnknownCapability {
		t.Fatalf("Validate unknown = %v", errs)
	}
}

// D01-IF06：summary 不超過 1,024 bytes 且不切斷 UTF-8
func TestFailSummaryLimit(t *testing.T) {
	out := Fail(KindError, "x", strings.Repeat("中", 600))
	if len(out.Summary) > summaryMax || !strings.HasPrefix(out.Summary, "x: ") {
		t.Fatalf("len = %d", len(out.Summary))
	}
	if !utf8.ValidString(out.Summary) {
		t.Fatal("summary not valid UTF-8")
	}
}
