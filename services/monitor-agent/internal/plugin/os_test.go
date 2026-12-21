package plugin

import (
	"context"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakeSampler 是 osSampler 替身：回傳固定樣本，cpu 依序吐出 cpus
type fakeSampler struct {
	linuxOnlyMethods
	cpus []cpuSample
	st   diskStat
	err  error // 非 nil 時每個方法都回此錯誤
}

func (f *fakeSampler) cpu() (cpuSample, error) {
	if f.err != nil {
		return cpuSample{}, f.err
	}
	c := f.cpus[0]
	f.cpus = f.cpus[1:]
	return c, nil
}
func (f *fakeSampler) memTotal() (uint64, error)             { return 2048, f.err }
func (f *fakeSampler) memAvailable() (uint64, uint64, error) { return 2048, 512, f.err }
func (f *fakeSampler) disk(string) (diskStat, error)         { return f.st, f.err }
func (f *fakeSampler) loadavg() ([3]float64, error)          { return [3]float64{0.5, 1.25, 2}, f.err }
func (f *fakeSampler) uptime() (float64, error)              { return 12.5, f.err }
func (f *fakeSampler) netDev(string) (netCounters, error) {
	return netCounters{RxBytes: 1, RxPackets: 2, RxErrors: 3, TxBytes: 4, TxPackets: 5, TxErrors: 6}, f.err
}

// osCollect 建立 os 模組並取一次值；generation 固定為 0（註冊表初始世代）
func osCollect(s osSampler, b *Baselines, capability string, params map[string]any) Outcome {
	return newOSModule(s, b).Collect(context.Background(),
		Request{ItemID: "a", Module: "os", Capability: capability, Params: params})
}

func newBaselines() *Baselines { return &Baselines{g: &genState{}, m: map[string]any{}} }

// T01-TC48 步驟 1、2：CPU 差值處理繞回與不連續
func TestTC48CPUUsage(t *testing.T) {
	// 1. width 32：user 從 2^32−10 繞回到 90，idle 增加 300 → 100 / 400
	prev := cpuSample{Ticks: []uint64{1<<32 - 10, 0, 0, 1000}, Idle: 3, IOWait: -1, Width: 32}
	cur := cpuSample{Ticks: []uint64{90, 0, 0, 1300}, Idle: 3, IOWait: -1, Width: 32}
	if got := cpuUsage(prev, cur); got != Value("25") {
		t.Errorf("繞回 = %+v, want value 25", got)
	}

	// 2. 總差為 0；Linux 分量下降
	lin := func(t ...uint64) cpuSample { return cpuSample{Ticks: t, Idle: 3, IOWait: 4, Width: 64} }
	cases := map[string][2]cpuSample{
		"總差為 0": {lin(1, 2, 3, 4, 5, 6, 7, 8), lin(1, 2, 3, 4, 5, 6, 7, 8)},
		"分量下降":  {lin(10, 2, 3, 4, 5, 6, 7, 8), lin(9, 2, 3, 400, 5, 6, 7, 8)},
	}
	for name, c := range cases {
		if got := cpuUsage(c[0], c[1]); got.Kind != KindNoBaseline || !strings.HasPrefix(got.Summary, "no_baseline: ") {
			t.Errorf("%s = %+v, want no_baseline", name, got)
		}
	}

	// iowait 與 idle 一起扣除：busy 100、idle 200、iowait 100 → 25
	if got := cpuUsage(lin(0, 0, 0, 0, 0, 0, 0, 0), lin(100, 0, 0, 200, 100, 0, 0, 0)); got != Value("25") {
		t.Errorf("iowait = %+v, want value 25", got)
	}
}

// cpu_usage 經 Baselines：首次 no_baseline，第二次起有值
func TestOSCPUUsageBaseline(t *testing.T) {
	s := &fakeSampler{cpus: []cpuSample{
		{Ticks: []uint64{0, 0}, Idle: 1, IOWait: -1, Width: 64},
		{Ticks: []uint64{30, 70}, Idle: 1, IOWait: -1, Width: 64},
	}}
	b := newBaselines()
	if got := osCollect(s, b, "cpu_usage", nil); got.Kind != KindNoBaseline {
		t.Fatalf("首次 = %+v, want no_baseline", got)
	}
	if got := osCollect(s, b, "cpu_usage", nil); got != Value("30") {
		t.Fatalf("第二次 = %+v, want value 30", got)
	}
}

// blockingSampler 是可阻塞的 CPU 取樣器（T01-TH07）：cpu 通知 entered 後等 next 送來的 ticks 才返回
type blockingSampler struct {
	fakeSampler
	entered chan struct{}
	next    chan cpuSample
}

func (s *blockingSampler) cpu() (cpuSample, error) {
	s.entered <- struct{}{}
	return <-s.next, nil
}

// T01-TC47：os 模組經註冊表，舊世代的 cpu_usage 跨越 Reconcile 才返回不回填；新世代首輪 no_baseline、次輪有值。
// 舊世代樣本若被回填，步驟 3 會算出 25 而非 no_baseline。os 模組不讀時鐘，故不需 FakeClock。
func TestTC47OSBaselineGeneration(t *testing.T) {
	ctx := context.Background()
	s := &blockingSampler{entered: make(chan struct{}, 1), next: make(chan cpuSample, 1)}
	r := NewRegistry(map[string]Registration{"os": {
		New:      func(b *Baselines) Module { return newOSModule(s, b) },
		Validate: validateOS,
	}})
	refs := []Ref{{ItemID: "a", Module: "os"}}
	ticks := func(user, idle uint64) cpuSample {
		return cpuSample{Ticks: []uint64{user, 0, 0, idle}, Idle: 3, IOWait: -1, Width: 64}
	}
	reqOf := func(gen uint64) Request {
		return Request{ItemID: "a", Generation: gen, Module: "os", Capability: "cpu_usage"}
	}
	// collect 預先放好 ticks 再同步呼叫一次
	collect := func(gen uint64, c cpuSample) Outcome {
		s.next <- c
		out := r.Collect(ctx, reqOf(gen))
		<-s.entered
		return out
	}

	for round := range 500 {
		g1, g2 := uint64(2*round+1), uint64(2*round+2)
		r.Reconcile(g1, refs)
		collect(g1, ticks(0, 0)) // 世代 1 的基準

		// 1～2. 世代 1 的呼叫卡在取樣器，Reconcile 到世代 2 後才放行
		done := make(chan Outcome, 1)
		go func() { done <- r.Collect(ctx, reqOf(g1)) }()
		<-s.entered
		time.Sleep(time.Duration(rand.IntN(21)) * time.Millisecond)
		r.Reconcile(g2, refs)
		s.next <- ticks(900, 1700)
		if out := <-done; out.Kind != KindNoBaseline || !strings.Contains(out.Summary, "設定已換版") {
			t.Fatalf("round %d stale = %+v", round, out)
		}

		// 3. 世代 2 首次取樣
		if out := collect(g2, ticks(1000, 2000)); out.Kind != KindNoBaseline || !strings.Contains(out.Summary, "首次取樣") {
			t.Fatalf("round %d first = %+v", round, out)
		}
		// 4. user +100、idle +300 → 25
		if out := collect(g2, ticks(1100, 2300)); out != Value("25") {
			t.Fatalf("round %d second = %+v", round, out)
		}
	}
}

// T01-TC48 步驟 4：disk_used_percent 依 df 公式，free 不含 root 保留區
func TestTC48DiskUsedPercent(t *testing.T) {
	s := &fakeSampler{st: diskStat{Blocks: 1000, Bfree: 300, Bavail: 200, Bsize: 4096}}
	p := map[string]any{"path": "/"}
	want := map[string]string{
		"disk_used_percent": strconv.FormatFloat(700.0/900*100, 'f', -1, 64),
		"disk_total_bytes":  "4096000",
		"disk_free_bytes":   "819200",
	}
	for capability, w := range want {
		if got := osCollect(s, newBaselines(), capability, p); got != Value(w) {
			t.Errorf("%s = %+v, want %s", capability, got, w)
		}
	}
	s.st = diskStat{}
	if got := osCollect(s, newBaselines(), "disk_used_percent", p); got.Kind != KindError ||
		!strings.HasPrefix(got.Summary, ReasonSourceUnreadable+": ") {
		t.Errorf("容量為 0 = %+v, want source_unreadable", got)
	}
}

// 其他能力的取值字面與錯誤分類
func TestOSCollectValuesAndErrors(t *testing.T) {
	s := &fakeSampler{}
	iface := map[string]any{"interface": "eth0"}
	want := []struct {
		capability string
		params     map[string]any
		value      string
	}{
		{"mem_total_bytes", nil, "2048"},
		{"mem_available_bytes", nil, "512"},
		{"mem_used_percent", nil, "75"},
		{"load_1m", nil, "0.5"},
		{"load_5m", nil, "1.25"},
		{"load_15m", nil, "2"},
		{"uptime_seconds", nil, "12.5"},
		{"net_rx_bytes", iface, "1"},
		{"net_rx_packets", iface, "2"},
		{"net_rx_errors", iface, "3"},
		{"net_tx_bytes", iface, "4"},
		{"net_tx_packets", iface, "5"},
		{"net_tx_errors", iface, "6"},
	}
	for _, w := range want {
		if got := osCollect(s, newBaselines(), w.capability, w.params); got != Value(w.value) {
			t.Errorf("%s = %+v, want %s", w.capability, got, w.value)
		}
	}

	// 已分類錯誤保留種類與 reason；未分類者為 source_unreadable
	errs := []struct {
		err    error
		kind   Kind
		reason string
	}{
		{errUnsupported("x"), KindUnsupported, reasonUnsupported},
		{errPathNotFound("x"), KindError, ReasonPathNotFound},
		{errInterfaceNotFound(), KindError, ReasonInterfaceNotFound},
		{strconv.ErrSyntax, KindError, ReasonSourceUnreadable},
	}
	for _, e := range errs {
		s.err = e.err
		got := osCollect(s, newBaselines(), "uptime_seconds", nil)
		if got.Kind != e.kind || got.Value != "" || !strings.HasPrefix(got.Summary, e.reason+": ") {
			t.Errorf("%v = %+v, want %s %s", e.err, got, e.kind, e.reason)
		}
	}
}

// validateOS：必填、型別、絕對路徑、非空；錯誤不回顯參數值
func TestOSValidate(t *testing.T) {
	cases := []struct {
		capability string
		params     map[string]any
		want       string // 期望的 ParamError.Param；空字串表示合格
	}{
		{"cpu_usage", nil, ""},
		{"disk_free_bytes", map[string]any{"path": "/var"}, ""},
		{"disk_free_bytes", nil, "path"},
		{"disk_free_bytes", map[string]any{"path": "rel/P-SECRET"}, "path"},
		{"disk_free_bytes", map[string]any{"path": 1}, "path"},
		{"net_rx_bytes", map[string]any{"interface": "eth0"}, ""},
		{"net_rx_bytes", map[string]any{"interface": ""}, "interface"},
	}
	for _, c := range cases {
		errs := validateOS(c.capability, c.params)
		if c.want == "" {
			if len(errs) != 0 {
				t.Errorf("%s %v = %v, want 合格", c.capability, c.params, errs)
			}
			continue
		}
		if len(errs) != 1 || errs[0].Param != c.want || strings.Contains(errs[0].Reason, "P-SECRET") {
			t.Errorf("%s %v = %v, want 一項 %s", c.capability, c.params, errs, c.want)
		}
	}
	if errs := validateOS("nope", nil); len(errs) != 1 || errs[0].Reason != ReasonUnknownCapability {
		t.Errorf("未知能力 = %v", errs)
	}
	if _, ok := Builtins()["os"]; !ok {
		t.Error("os 未註冊")
	}
}
