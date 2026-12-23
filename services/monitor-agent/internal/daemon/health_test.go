package daemon

// 健康彙整（D01-IF02、D01-FL09）的測試；替身另見 fake_test.go、executor_test.go。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"monitor-agent/internal/api"
	"monitor-agent/internal/config"
	"monitor-agent/internal/store"
)

// usageVar 是可由測試改值的 Usage 來源
type usageVar struct {
	mu sync.Mutex
	s  store.UsageStats
}

func (u *usageVar) get() store.UsageStats {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.s
}

func (u *usageVar) setWriteOK(ok bool) {
	u.mu.Lock()
	u.s.LastWriteOK = ok
	u.mu.Unlock()
}

// healthFixture 建立未開始排程的排程器與彙整器；log 寫進回傳的 buffer（debug 等級）
func healthFixture(clk *FakeClock) (*Health, *Scheduler, *usageVar, *syncBuf) {
	u := &usageVar{s: store.UsageStats{LastWriteOK: true, MaxBytes: 1 << 20}}
	buf := &syncBuf{}
	h := NewHealth(clk, "agent-1", api.BuildInfo{Version: "1.0.0", Platform: "linux/amd64"}, u.get,
		NewLogger(buf, slog.LevelDebug))
	s := New(clk, &recStore{}, &fakeReg{}, newFakeExec(&recStore{}), 4)
	return h, s, u, buf
}

// itemOf 回傳快照中 id 的那一列
func itemOf(t *testing.T, hs api.Health, id string) api.ItemHealth {
	t.Helper()
	for _, it := range hs.Items {
		if it.ItemID == id {
			return it
		}
	}
	t.Fatalf("item %s not in snapshot", id)
	return api.ItemHealth{}
}

// T01-TC42：新鮮度只看最近一次成功，超過兩倍週期加逾時就轉為不新鮮；reload 不重設 tracked_since
func TestTC42_Freshness(t *testing.T) {
	clk := NewFakeClock(t0)
	h, s, _, _ := healthFixture(clk)
	defer s.Stop()
	snap := snapOf("v1", "a", 1, "b", 1) // 週期 1 分鐘、逾時 30 秒：staleAfter 150 秒
	h.Activate(snap)
	rs := h.Results(&appendStore{})
	fresh := func(id string) string { return itemOf(t, h.Snapshot(s), id).Freshness }

	// 步驟 1：沒有成功紀錄，tracked_since＋149 秒為 pending，＋151 秒為 stale
	clk.Advance(149 * time.Second)
	if got := fresh("a"); got != "pending" {
		t.Fatalf("+149s = %s", got)
	}
	clk.Advance(2 * time.Second)
	if got := fresh("a"); got != "stale" {
		t.Fatalf("+151s = %s", got)
	}

	// 步驟 2：在 t 記一次成功，之後只記逾時；t＋150 秒為 fresh，t＋151 秒為 stale
	ctx := context.Background()
	v := "{}"
	tt := clk.Now()
	rs.Append(ctx, store.Result{ItemID: "a", ObservedAt: tt, Status: store.StatusSuccess, Values: &v, DurationMS: new(int64)})
	clk.Advance(60 * time.Second)
	rs.Append(ctx, store.Result{ItemID: "a", ObservedAt: clk.Now(), Status: store.StatusTimeout, DurationMS: new(int64)})
	clk.Advance(90 * time.Second)
	if got := fresh("a"); got != "fresh" {
		t.Fatalf("t+150s = %s", got)
	}
	clk.Advance(time.Second)
	if got := fresh("a"); got != "stale" {
		t.Fatalf("t+151s = %s", got)
	}

	// 步驟 3：reload 把週期改成 2 分鐘（staleAfter 270 秒）；t＋269 秒為 fresh，t＋271 秒為 stale
	h.Activate(snapOf("v2", "a", 2, "b", 2))
	clk.Advance(118 * time.Second)
	if got := fresh("a"); got != "fresh" {
		t.Fatalf("t+269s = %s", got)
	}
	clk.Advance(2 * time.Second)
	if got := fresh("a"); got != "stale" {
		t.Fatalf("t+271s = %s", got)
	}
	// b 從未成功：若 reload 重設 tracked_since，此時離 reload 僅 120 秒會是 pending
	if got := fresh("b"); got != "stale" {
		t.Fatalf("b after reload = %s; tracked_since was reset", got)
	}
}

// IF02：統計依狀態累計；略過只改 last_status，不算執行；script 合為 script；停機取消的寫入不計
func TestHealthStats(t *testing.T) {
	clk := NewFakeClock(t0)
	h, s, _, _ := healthFixture(clk)
	defer s.Stop()
	snap := snapOf("v1", "a", 1, "sc", 1)
	snap.Items[1].Module, snap.Items[1].Script = "", "/opt/s.sh"
	h.Activate(snap)
	next := &appendStore{errs: []error{nil, nil, nil, nil, nil, &store.Error{Code: store.CodeCanceled}, &store.Error{Code: store.CodeUnavailable}}}
	rs := h.Results(next)
	ms := func(n int64) *int64 { return &n }
	v := "{}"
	ctx := context.Background()
	at := func(sec int) time.Time { return t0.Add(time.Duration(sec) * time.Second) }
	for _, r := range []store.Result{
		{ItemID: "a", ObservedAt: at(1), Status: store.StatusSuccess, Values: &v, DurationMS: ms(10)},
		{ItemID: "a", ObservedAt: at(2), Status: store.StatusTimeout, DurationMS: ms(30)},
		{ItemID: "a", ObservedAt: at(3), Status: store.StatusUnsupported, DurationMS: ms(5)},
		{ItemID: "a", ObservedAt: at(4), Status: store.StatusSkipped, SkipReason: store.SkipPreviousRunning},
		{ItemID: "sc", ObservedAt: at(5), Status: store.StatusNonzeroExit, DurationMS: ms(7)},
		{ItemID: "sc", ObservedAt: at(6), Status: store.StatusSuccess, Values: &v, DurationMS: ms(99)}, // canceled：不計
		{ItemID: "sc", ObservedAt: at(7), Status: store.StatusModuleError, DurationMS: ms(3)},          // 寫入失敗仍計
		{ItemID: "gone", ObservedAt: at(8), Status: store.StatusSuccess, Values: &v, DurationMS: ms(1)},
	} {
		rs.Append(ctx, r)
	}
	if n := len(next.snapshot()); n != 8 {
		t.Fatalf("forwarded %d appends", n)
	}

	hs := h.Snapshot(s)
	a := itemOf(t, hs, "a")
	if a.Module != "os" || *a.LastStatus != store.StatusSkipped || time.Time(*a.LastRunAt) != at(3) ||
		time.Time(*a.LastSuccessAt) != at(1) {
		t.Fatalf("a = %+v", a)
	}
	sc := itemOf(t, hs, "sc")
	if sc.Module != "script" || *sc.LastStatus != store.StatusModuleError || sc.LastSuccessAt != nil {
		t.Fatalf("sc = %+v", sc)
	}
	want := []api.ModuleHealth{
		{Module: "os", RunsTotal: 3, ErrorsTotal: 1, TimeoutsTotal: 1, DurationMsSum: 45, DurationMsLast: 5},
		{Module: "script", RunsTotal: 2, ErrorsTotal: 2, DurationMsSum: 10, DurationMsLast: 3},
	}
	if len(hs.Modules) != 2 || hs.Modules[0] != want[0] || hs.Modules[1] != want[1] {
		t.Fatalf("modules = %+v", hs.Modules)
	}

	// 移出生效設定的項目不再列出，模組統計保留
	h.Activate(snapOf("v2", "a", 1))
	hs = h.Snapshot(s)
	if len(hs.Items) != 1 || len(hs.Modules) != 2 || hs.Config.ActiveVersion != "v2" ||
		time.Time(hs.Config.ActiveSince) != t0 {
		t.Fatalf("after reload: %+v", hs)
	}
}

// IF02：reload 結果與錯誤原因；失敗時生效版本不變，log 只帶白名單鍵
func TestHealthReload(t *testing.T) {
	clk := NewFakeClock(t0)
	h, s, _, buf := healthFixture(clk)
	defer s.Stop()
	h.Activate(snapOf("v1", "a", 1))
	if hs := h.Snapshot(s); hs.Config.LastReload != nil {
		t.Fatal("last_reload set before any reload")
	}

	clk.Advance(time.Minute)
	h.RecordReload([]config.Error{{Code: config.CodeInvalidValue, File: "/etc/m.toml", ItemID: "a", Key: "item.interval_minutes", Message: "out of range"}},
		nil)
	h.RecordReload(nil, &store.Error{Code: store.CodeCapacityExceeded})
	hs := h.Snapshot(s)
	lr := hs.Config.LastReload
	if hs.Config.ActiveVersion != "v1" || lr.Result != "failed" || time.Time(lr.At) != t0.Add(time.Minute) ||
		len(lr.Errors) != 1 || lr.Errors[0].Code != "capacity_exceeded" || lr.Errors[0].ItemID != nil {
		t.Fatalf("last_reload = %+v", lr)
	}
	if !strings.Contains(buf.String(), "code=invalid_value") || !strings.Contains(buf.String(), "item_id=a") {
		t.Fatalf("log = %s", buf.String())
	}

	h.Activate(snapOf("v2", "a", 1))
	h.RecordReload(nil, nil)
	hs = h.Snapshot(s)
	if hs.Config.ActiveVersion != "v2" || hs.Config.LastReload.Result != "ok" || len(hs.Config.LastReload.Errors) != 0 {
		t.Fatalf("after ok: %+v", hs.Config)
	}
	if !strings.Contains(buf.String(), `msg="daemon: reload ok" version=v2`) {
		t.Fatalf("log = %s", buf.String())
	}
}

// FL09：探測立即一次、之後每 60 秒一次；暫存位置不可寫或暫存最近寫入失敗即不可寫，轉換時各記一次 log
func TestHealthProbe(t *testing.T) {
	clk := NewFakeClock(t0)
	h, s, u, buf := healthFixture(clk)
	defer s.Stop()
	dir := t.TempDir()
	if hs := h.Snapshot(s); hs.Storage.Writable != nil || hs.Storage.ProbedAt != nil {
		t.Fatal("probe result before first probe")
	}
	writable := func() (bool, time.Time) {
		hs := h.Snapshot(s)
		if hs.Storage.Writable == nil {
			return false, time.Time{}
		}
		return *hs.Storage.Writable, time.Time(*hs.Storage.ProbedAt)
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { h.RunProbe(ctx, dir); close(done) }()
	defer func() { cancel(); <-done }()
	waitFor(t, "first probe", func() bool { ok, at := writable(); return ok && at.Equal(t0) })
	if _, err := os.Stat(filepath.Join(dir, probeFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("probe file left behind: %v", err)
	}

	// 暫存最近寫入失敗：下一次探測起不可寫
	u.setWriteOK(false)
	waitFor(t, "probe sleeping", func() bool { return clk.Waiters() == 1 })
	clk.Advance(probeInterval)
	waitFor(t, "probe unwritable", func() bool { ok, at := writable(); return !ok && at.Equal(t0.Add(probeInterval)) })

	// 暫存恢復但目錄消失：仍不可寫，不重複記 log；目錄恢復後轉為可寫
	u.setWriteOK(true)
	h.probe(filepath.Join(dir, "missing"))
	if ok, _ := writable(); ok {
		t.Fatal("missing dir probed writable")
	}
	h.probe(dir)
	if ok, _ := writable(); !ok {
		t.Fatal("not recovered")
	}
	log := buf.String()
	if strings.Count(log, "storage probe failed") != 1 || strings.Count(log, "storage probe recovered") != 1 {
		t.Fatalf("log = %s", log)
	}
}

// stuckStore 的 Append 卡到 release 關閉
type stuckStore struct{ entered, release chan struct{} }

func (s stuckStore) Append(context.Context, store.Result) (store.Identity, error) {
	s.entered <- struct{}{}
	<-s.release
	return store.Identity{}, nil
}

// IF02：暫存卡住時快照照常產出；快照不含項目參數、環境變數與 script 參數
func TestHealthSnapshotNotBlockedAndNoSecrets(t *testing.T) {
	clk := NewFakeClock(t0)
	h, s, _, _ := healthFixture(clk)
	defer s.Stop()
	snap := snapOf("v1", "a", 1, "sc", 1)
	snap.Items[0].Params = map[string]any{"password": "s3cret-param"}
	snap.Items[1].Module, snap.Items[1].Script = "", "/opt/s.sh"
	snap.Items[1].Args, snap.Items[1].Env = []string{"s3cret-arg"}, map[string]any{"TOKEN": "s3cret-env"}
	h.Activate(snap)

	st := stuckStore{entered: make(chan struct{}), release: make(chan struct{})}
	defer close(st.release)
	go h.Results(st).Append(context.Background(), store.Result{ItemID: "a", Status: store.StatusTimeout})
	<-st.entered

	got := make(chan api.Health)
	go func() { got <- h.Snapshot(s) }()
	select {
	case hs := <-got:
		b, err := json.Marshal(hs)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte("s3cret")) {
			t.Fatalf("snapshot leaks secret: %s", b)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("snapshot blocked by stuck store")
	}
}
