package daemon

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"monitor-agent/internal/config"
	"monitor-agent/internal/plugin"
	"monitor-agent/internal/store"
)

// stepExec 記下輪次開始執行的順序；hold 過的項目在 Execute 內等 open 才寫入並收回名額
type stepExec struct {
	st      *recStore
	mu      sync.Mutex
	started []string
	gates   map[string]chan struct{}
}

func newStepExec(st *recStore, held ...string) *stepExec {
	e := &stepExec{st: st, gates: map[string]chan struct{}{}}
	for _, id := range held {
		e.gates[id] = make(chan struct{})
	}
	return e
}

func (e *stepExec) Execute(_ context.Context, r *Round) {
	e.mu.Lock()
	e.started = append(e.started, r.Item.ID)
	g := e.gates[r.Item.ID]
	e.mu.Unlock()
	if g != nil {
		<-g
	}
	e.st.add(event{Kind: "append", Version: r.DefVersion, ItemID: r.Item.ID, SlotAt: r.SlotAt})
	r.ReleaseSlot()
}

func (e *stepExec) Skip(_ context.Context, r *Round, reason string, _ time.Time) {
	e.st.add(event{Kind: "skip", Version: r.DefVersion, ItemID: r.Item.ID, SlotAt: r.SlotAt, Reason: reason})
}

// open 放行 id 目前與之後的執行
func (e *stepExec) open(id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if g := e.gates[id]; g != nil {
		close(g)
		delete(e.gates, id)
	}
}

func (e *stepExec) order() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.started)
}

func skipsOf(st *recStore) map[string]event {
	out := map[string]event{}
	for _, e := range st.of("skip") {
		out[e.ItemID+"@"+e.SlotAt.Format("15:04")] = e
	}
	return out
}

func wantSkip(t *testing.T, st *recStore, key, reason, ver string) {
	t.Helper()
	e, ok := skipsOf(st)[key]
	if !ok || e.Reason != reason || e.Version != ver {
		t.Fatalf("skip %s = %+v (found %v), want %s@%s; all %+v", key, e, ok, reason, ver, st.of("skip"))
	}
}

// T03-TC11：同格點依 item_id 出隊，名額收回即出隊下一筆；健康快照的排隊數與隊首等待時間
func TestTC11_QueueOrder(t *testing.T) {
	for round := 0; round < 200; round++ {
		clk := NewFakeClock(t0)
		st := &recStore{}
		ex := newStepExec(st, "a", "b", "c")
		s := start(t, clk, st, ex, &fakeReg{}, 1, snapOf("v1", "c", 1, "a", 1, "b", 1))

		clk.Advance(30 * time.Second)
		waitFor(t, "a started", func() bool { return len(ex.order()) == 1 })
		waitFor(t, "loops and queue timers sleeping", func() bool { return clk.Waiters() == 5 })
		if got := ex.order(); got[0] != "a" {
			t.Fatalf("round %d: first started = %v, want a", round, got)
		}
		clk.Advance(10 * time.Second)
		o := s.Occupancy()
		if o.QueueLen != 2 || !o.Queued["b"] || !o.Queued["c"] || o.Queued["a"] || !o.Running["a"] || o.OldestWait == nil || *o.OldestWait != 10*time.Second {
			t.Fatalf("occupancy = %+v", o)
		}
		ex.open("a")
		waitFor(t, "b started", func() bool { return len(ex.order()) == 2 })
		ex.open("b")
		waitFor(t, "c started", func() bool { return len(ex.order()) == 3 })
		ex.open("c")
		waitFor(t, "three appends", func() bool { return len(st.of("append")) == 3 })
		if got := ex.order(); !slices.Equal(got, []string{"a", "b", "c"}) {
			t.Fatalf("round %d: order = %v", round, got)
		}
		if o := s.Occupancy(); o.QueueLen != 0 || o.OldestWait != nil || len(o.Queued) != 0 {
			t.Fatalf("occupancy after drain = %+v", o)
		}
		if n := len(st.of("skip")); n != 0 {
			t.Fatalf("skips = %+v", st.of("skip"))
		}
		s.Stop()
	}
}

// T03-TC11：同格點最後到點者因上一輪執行中被略過時，仍要驅動出隊，先入列者用空閒名額執行
func TestTC11_SkipStillDrains(t *testing.T) {
	for round := 0; round < 200; round++ {
		clk := NewFakeClock(t0)
		st := &recStore{}
		ex := newStepExec(st, "z")
		s := start(t, clk, st, ex, &fakeReg{}, 2, snapOf("v1", "a", 1, "z", 1))

		clk.Advance(30 * time.Second) // 10:01：a 執行完成，z 占著名額
		waitFor(t, "a done, z running", func() bool {
			return countAt(st, t0.Add(30*time.Second)) == 1 && len(ex.order()) == 2 && clk.Waiters() == 2
		})
		clk.Advance(time.Minute) // 10:02：z 略過，a 須在空閒名額上執行
		waitFor(t, "a@10:02 executed", func() bool { return countAt(st, t0.Add(90*time.Second)) == 1 })
		wantSkip(t, st, "z@10:02", store.SkipPreviousRunning, "v1")
		ex.open("z")
		s.Stop()
	}
}

// T03-TC11：下一格點到點時上一輪仍排隊記 queue_expired 並重新入列；執行中的項目記 previous_running
func TestTC11_ExpireAtNextSlot(t *testing.T) {
	clk := NewFakeClock(t0)
	st := &recStore{}
	ex := newStepExec(st, "a")
	s := start(t, clk, st, ex, &fakeReg{}, 1, snapOf("v1", "a", 1, "b", 1))
	defer s.Stop()

	clk.Advance(30 * time.Second) // 10:01：a 執行、b 排隊
	waitFor(t, "a started, b queued", func() bool { return len(ex.order()) == 1 && clk.Waiters() == 3 })
	clk.Advance(time.Minute) // 10:02
	waitFor(t, "two skips", func() bool { return len(st.of("skip")) == 2 })
	wantSkip(t, st, "a@10:02", store.SkipPreviousRunning, "v1")
	wantSkip(t, st, "b@10:01", store.SkipQueueExpired, "v1")
	if o := s.Occupancy(); !o.Queued["b"] || o.QueueLen != 1 {
		t.Fatalf("b@10:02 should be queued: %+v", o)
	}

	// 放行 a：b@10:02 隨即出隊，不等下一格點
	ex.open("a")
	waitFor(t, "b executed", func() bool { return countAt(st, t0.Add(90*time.Second)) == 1 })
	if got := ex.order(); !slices.Equal(got, []string{"a", "b"}) {
		t.Fatalf("order = %v", got)
	}
}

// T03-TC11：名額被長期占住時，刪除或改週期的項目已排隊者仍在入列時的期限逾期
func TestTC11_ExpireAfterReload(t *testing.T) {
	for _, tc := range []struct {
		name string
		v2   *config.Snapshot
		n    int // reload 後的等待者：迴圈數＋排隊輪次的逾期計時
	}{
		{"removed", snapOf("v2", "a", 1), 2},
		{"period changed", snapOf("v2", "a", 1, "b", 5), 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clk := NewFakeClock(t0)
			st := &recStore{}
			ex := newStepExec(st, "a")
			s := start(t, clk, st, ex, &fakeReg{}, 1, snapOf("v1", "a", 1, "b", 1))
			defer s.Stop()
			defer ex.open("a")

			clk.Advance(30 * time.Second) // 10:01：a 執行、b 排隊（期限 10:02）
			waitFor(t, "b queued", func() bool { return len(ex.order()) == 1 && clk.Waiters() == 3 })
			applyWait(t, s, clk, tc.v2, tc.n)
			clk.Advance(time.Minute) // 10:02
			waitFor(t, "two skips", func() bool { return len(st.of("skip")) == 2 })
			wantSkip(t, st, "b@10:01", store.SkipQueueExpired, "v1")
			wantSkip(t, st, "a@10:02", store.SkipPreviousRunning, "v2")
			if o := s.Occupancy(); o.QueueLen != 0 {
				t.Fatalf("queue after expiry = %+v", o)
			}
		})
	}
}

// T03-TC11：reload 縮短週期後舊輪次仍排隊未到期，新輪記 previous_running
func TestTC11_ShortenedPeriodStillQueued(t *testing.T) {
	clk := NewFakeClock(time.Date(2026, 1, 1, 10, 4, 30, 0, time.UTC))
	st := &recStore{}
	ex := newStepExec(st, "a")
	s := start(t, clk, st, ex, &fakeReg{}, 1, snapOf("v1", "a", 1, "b", 5))
	defer s.Stop()
	defer ex.open("a")

	clk.Advance(30 * time.Second) // 10:05：a 執行、b 排隊（期限 10:10）
	waitFor(t, "b queued", func() bool { return len(ex.order()) == 1 && clk.Waiters() == 3 })
	applyWait(t, s, clk, snapOf("v2", "a", 1, "b", 1), 3)
	clk.Advance(time.Minute) // 10:06
	waitFor(t, "two skips", func() bool { return len(st.of("skip")) == 2 })
	wantSkip(t, st, "b@10:06", store.SkipPreviousRunning, "v2")
	wantSkip(t, st, "a@10:06", store.SkipPreviousRunning, "v2")
	if o := s.Occupancy(); !o.Queued["b"] {
		t.Fatalf("b@10:05 should still be queued: %+v", o)
	}
}

// T03-TC11：停機時排隊輪次不寫入，並釋放其版本保留
func TestTC11_StopDropsQueue(t *testing.T) {
	clk := NewFakeClock(t0)
	st := &recStore{}
	ex := newStepExec(st, "a")
	s := start(t, clk, st, ex, &fakeReg{}, 1, snapOf("v1", "a", 1, "b", 1))

	clk.Advance(30 * time.Second)
	waitFor(t, "b queued", func() bool { return len(ex.order()) == 1 && clk.Waiters() == 3 })
	s.Stop()
	s.mu.Lock()
	held, q := s.holds["v1"], len(s.queue)
	s.mu.Unlock()
	if held != 2 || q != 0 { // 只剩執行中 a 的結果保留與呼叫保留
		t.Fatalf("holds[v1] = %d, queue = %d after stop", held, q)
	}
	ex.open("a")
	waitFor(t, "a appended", func() bool { return len(st.of("append")) == 1 })
	waitFor(t, "no sleepers", func() bool { return clk.Waiters() == 0 })
	if n := len(st.of("skip")); n != 0 {
		t.Fatalf("skips = %+v", st.of("skip"))
	}
}

// T03-TC11：逾時自實際開始起算，observed_at 為出隊開始執行的時刻
func TestTC11_TimeoutFromStart(t *testing.T) {
	clk := NewFakeClock(t0)
	out := &appendStore{}
	m := newBlockingModule()
	reg := plugin.NewRegistry(map[string]plugin.Registration{"block": {New: func(*plugin.Baselines) plugin.Module { return m }}})
	snap := snapOf("v1", "a", 1, "b", 1)
	for i := range snap.Items {
		snap.Items[i].Module = "block"
	}
	snap.Items[1].TimeoutSeconds = 1
	s := New(clk, &recStore{}, &fakeReg{}, NewExecutor(clk, reg, out, nil), 1)
	defer s.Stop()
	apply(t, s, clk, snap)

	clk.Advance(30 * time.Second) // 10:01：a 執行、b 排隊
	<-m.entered
	waitFor(t, "loops, a deadline and b queue timer sleeping", func() bool { return clk.Waiters() == 4 })
	clk.Advance(20 * time.Second)
	m.release <- plugin.Value("1") // a 返回，b 出隊開始
	<-m.entered
	waitFor(t, "loops and b deadline sleeping", func() bool { return clk.Waiters() == 3 })
	clk.Advance(time.Second)
	waitFor(t, "b timeout", func() bool { return len(out.snapshot()) == 2 })
	var r store.Result
	for _, x := range out.snapshot() {
		if x.ItemID == "b" {
			r = x
		}
	}
	start := t0.Add(50 * time.Second)
	if r.ItemID != "b" || r.Status != store.StatusTimeout || !r.ObservedAt.Equal(start) || *r.DurationMS != 1000 {
		t.Fatalf("b record = %+v (duration %d)", r, *r.DurationMS)
	}
	m.release <- plugin.Value("1")
}
