package daemon

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"monitor-agent/internal/config"
	"monitor-agent/internal/plugin"
	"monitor-agent/internal/store"
)

var t0 = time.Date(2026, 1, 1, 10, 0, 30, 0, time.UTC) // 整分鐘後 30 秒

// start 以 snap 建立並啟動排程器，等全部迴圈進入睡眠
func start(t *testing.T, clk *FakeClock, st *recStore, ex Executor, reg *fakeReg, maxConc int, snap *config.Snapshot) *Scheduler {
	t.Helper()
	s := New(clk, st, reg, ex, maxConc)
	apply(t, s, clk, snap)
	return s
}

// apply 模擬啟動或 reload：SwitchTo 成功後 Apply，等全部迴圈進入睡眠
func apply(t *testing.T, s *Scheduler, clk *FakeClock, snap *config.Snapshot) {
	t.Helper()
	if err := s.SwitchTo(context.Background(), snap); err != nil {
		t.Fatal(err)
	}
	s.Apply(snap)
	waitFor(t, "loops sleeping", func() bool { return clk.Waiters() == len(snap.Items) })
}

// applyWait 模擬 reload：SwitchTo 成功後 Apply，等 sleepers 個等待者（迴圈加排隊輪次的逾期計時）進入睡眠
func applyWait(t *testing.T, s *Scheduler, clk *FakeClock, snap *config.Snapshot, sleepers int) {
	t.Helper()
	if err := s.SwitchTo(context.Background(), snap); err != nil {
		t.Fatal(err)
	}
	s.Apply(snap)
	waitFor(t, "sleepers", func() bool { return clk.Waiters() == sleepers })
}

// T01-TC35：格點是週期的整數倍且嚴格晚於現在，程序停頓時跳格不補跑
func TestTC35_SlotsAndStall(t *testing.T) {
	// 步驟 1：整分鐘的 now 回下一分鐘；整 5 分鐘後 1 毫秒回下一個 300,000 整數倍
	now := time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC)
	if got := firstSlot(time.Minute, now); !got.Equal(now.Add(time.Minute)) {
		t.Fatalf("firstSlot(1, now) = %v", got)
	}
	now5 := time.Date(2026, 1, 1, 10, 5, 0, 1e6, time.UTC)
	if got := firstSlot(5*time.Minute, now5); !got.Equal(time.Date(2026, 1, 1, 10, 10, 0, 0, time.UTC)) {
		t.Fatalf("firstSlot(5, now') = %v", got)
	}

	clk := NewFakeClock(t0)
	st := &recStore{}
	s := start(t, clk, st, newFakeExec(st), &fakeReg{}, 8, snapOf("v1", "a", 1))

	// 步驟 2：一次推進 2.5 個週期，停頓期間不派工；下一次派工是嚴格晚於當時的最近格點 10:04
	clk.Advance(150 * time.Second)
	waitFor(t, "loop re-sleeps", func() bool { return clk.Waiters() == 1 })
	if n := len(st.of("append")) + len(st.of("skip")); n != 0 {
		t.Fatalf("records during stall = %d", n)
	}
	clk.Advance(60 * time.Second)
	waitFor(t, "dispatch at 10:04", func() bool { return len(st.of("append")) == 1 })
	if got := st.of("append")[0].SlotAt; !got.Equal(time.Date(2026, 1, 1, 10, 4, 0, 0, time.UTC)) {
		t.Fatalf("slot after stall = %v", got)
	}

	// 步驟 3：牆鐘倒退 1 小時，推進一個週期仍照單調時鐘派工，格點序列不變
	waitFor(t, "loop re-sleeps", func() bool { return clk.Waiters() == 1 })
	clk.SetWall(clk.Now().Add(-time.Hour))
	clk.Advance(60 * time.Second)
	waitFor(t, "dispatch after wall jump", func() bool { return len(st.of("append")) == 2 })
	if got := st.of("append")[1].SlotAt; !got.Equal(time.Date(2026, 1, 1, 10, 5, 0, 0, time.UTC)) {
		t.Fatalf("slot after wall jump = %v", got)
	}
	s.Stop()

	// 步驟 3 的寫入結果：真執行器記下格點與倒退後的牆鐘，觀測時間可早於格點
	clkJ, out, m := NewFakeClock(t0), &appendStore{}, newBlockingModule()
	reg := plugin.NewRegistry(map[string]plugin.Registration{"block": {New: func(*plugin.Baselines) plugin.Module { return m }}})
	snapJ := snapOf("v1", "a", 1)
	snapJ.Items[0].Module = "block"
	sJ := New(clkJ, &recStore{}, &fakeReg{}, NewExecutor(clkJ, reg, out, nil), 8)
	defer sJ.Stop()
	apply(t, sJ, clkJ, snapJ)
	clkJ.SetWall(t0.Add(-time.Hour))
	clkJ.Advance(30 * time.Second)
	<-m.entered
	m.release <- plugin.Value("1")
	waitFor(t, "result after wall jump", func() bool { return len(out.snapshot()) == 1 })
	slot, observed := t0.Add(30*time.Second), t0.Add(30*time.Second-time.Hour)
	if r := out.snapshot()[0]; r.Status != store.StatusSuccess || !r.SlotAt.Equal(slot) || !r.ObservedAt.Equal(observed) {
		t.Fatalf("record after wall jump = %+v", r)
	}

	// 步驟 4：以不同牆鐘重啟，重新定錨後格點仍是週期毫秒的整數倍
	clk2 := NewFakeClock(time.Date(2026, 1, 1, 13, 27, 41, 123e6, time.UTC))
	st2 := &recStore{}
	s2 := start(t, clk2, st2, newFakeExec(st2), &fakeReg{}, 8, snapOf("v1", "a", 1, "e", 5))
	defer s2.Stop()
	clk2.Advance(18877 * time.Millisecond) // 13:28:00
	for i, want := range []int{1, 2, 4} {  // 13:28、13:29 只有 a；13:30 a 與 e 都到點
		if i > 0 {
			waitFor(t, "loops sleeping", func() bool { return clk2.Waiters() == 2 })
			clk2.Advance(time.Minute)
		}
		waitFor(t, "dispatch after restart", func() bool { return len(st2.of("append")) == want })
	}
	for _, e := range append(st.of("append"), st2.of("append")...) {
		if e.SlotAt.UnixMilli()%60000 != 0 {
			t.Fatalf("slot %v is not a multiple of the period", e.SlotAt)
		}
	}
	for _, e := range st2.of("append") {
		if e.ItemID == "e" && !e.SlotAt.Equal(time.Date(2026, 1, 1, 13, 30, 0, 0, time.UTC)) {
			t.Fatalf("5-minute slot = %v", e.SlotAt)
		}
	}
}

// T01-TC36：上一輪未結束記 previous_running，額滿者排隊、名額收回即出隊；執行資格跨 reload 保留
func TestTC36_GateOrder(t *testing.T) {
	clk := NewFakeClock(t0)
	st := &recStore{}
	ex := newFakeExec(st, "a")
	reg := &fakeReg{}
	s := start(t, clk, st, ex, reg, 1, snapOf("v1", "a", 1))
	defer s.Stop()

	// 步驟 1：a 卡住並占用唯一名額；b 隨後加入，與 a 同格點
	clk.Advance(30 * time.Second)
	<-ex.entered
	apply(t, s, clk, snapOf("v2", "a", 1, "b", 1))

	// 步驟 2：a 記 previous_running，b 進隊列不記略過
	clk.Advance(time.Minute)
	waitFor(t, "a skipped, b queued", func() bool { return len(st.of("skip")) == 1 && clk.Waiters() == 3 })
	assertSkips(t, st.of("skip"), map[string]string{"a": store.SkipPreviousRunning})

	// 步驟 3：a 仍卡住時只改 a 的參數並 reload，執行資格跨 reload 保留；b 的 v2 輪次到期逾期，v3 輪次重新入列
	applyWait(t, s, clk, snapOf("v3", "a", 1, "b", 1), 3)
	clk.Advance(time.Minute)
	waitFor(t, "three skips", func() bool { return len(st.of("skip")) == 3 })
	skips := st.of("skip")[1:]
	assertSkips(t, skips, map[string]string{"a": store.SkipPreviousRunning, "b": store.SkipQueueExpired})
	for _, e := range skips {
		if want := map[string]string{"a": "v3", "b": "v2"}[e.ItemID]; e.Version != want {
			t.Fatalf("%s skip references %s, want %s", e.ItemID, e.Version, want)
		}
	}

	// 步驟 4：放行 a，名額收回後 b 的 v3 輪次隨即出隊，不等下一格點
	close(ex.release)
	waitFor(t, "b executed", func() bool { return len(st.of("append")) == 2 && len(s.sem) == 0 })
	if b := st.of("append")[1]; b.ItemID != "b" || b.Version != "v3" || !b.SlotAt.Equal(t0.Add(150*time.Second)) {
		t.Fatalf("b append = %+v", b)
	}
}

// T01-TC37：reload 只重排週期改變的項目，每次 SetActive 都保留執行中輪次的舊版與待啟用版本
func TestTC37_ReloadActiveSet(t *testing.T) {
	for round := 0; round < 500; round++ {
		tc37Round(t)
		if t.Failed() {
			t.Fatalf("failed at round %d", round)
		}
	}
}

func tc37Round(t *testing.T) {
	at := func(m int) time.Time { return time.Date(2026, 1, 1, 0, m, 0, 0, time.UTC) }
	clk := NewFakeClock(at(0).Add(30 * time.Second))
	st := &recStore{}
	ex := newFakeExec(st, "a")
	reg := &fakeReg{}
	s := start(t, clk, st, ex, reg, 8, snapOf("v1", "a", 1, "b", 1, "c", 1))
	defer s.Stop()
	v1Gen := reg.last()

	// 步驟 1：推進到格點 00:01，a 卡住
	clk.Advance(30 * time.Second)
	<-ex.entered

	// 步驟 2：v2 的 a 只改參數、b 改週期、刪 c、增 d；在另一個 goroutine reload，等 SaveDefinitions 開始
	v2 := snapOf("v2", "a", 1, "b", 3, "d", 1)
	st.mu.Lock()
	st.saveGate, st.saveStarted = make(chan struct{}), make(chan struct{})
	gate, started := st.saveGate, st.saveStarted
	st.mu.Unlock()
	done := make(chan struct{})
	go func() {
		if err := s.SwitchTo(context.Background(), v2); err != nil {
			t.Error(err)
		}
		s.Apply(v2)
		close(done)
	}()
	<-started

	// 步驟 3：放行 a，等它引用 v1 的結果寫入
	close(ex.release)
	waitFor(t, "a@v1 appended", func() bool { return indexOf(st.snapshot(), "append", "a", "v1") >= 0 })

	// 步驟 4：放行 SaveDefinitions，等 reload 完成、舊版保留全部釋放
	close(gate)
	<-done
	waitFor(t, "active set {v2}", func() bool {
		a := st.of("active")
		return slices.Equal(a[len(a)-1].Versions, []string{"v2"})
	})

	// EXP2：SaveDefinitions(v2) 之後每次集合含 v2；a@v1 寫入前每次集合含 v1
	evs := st.snapshot()
	saveAt := indexOf(evs, "save", "", "v2")
	appendAt := indexOf(evs, "append", "a", "v1")
	for i, e := range evs {
		if e.Kind != "active" {
			continue
		}
		if i > saveAt && !slices.Contains(e.Versions, "v2") {
			t.Errorf("SetActive %v after save(v2) lacks v2", e.Versions)
		}
		if i < appendAt && !slices.Contains(e.Versions, "v1") {
			t.Errorf("SetActive %v before a@v1 append lacks v1", e.Versions)
		}
	}
	// EXP3：Reconcile 世代比 v1 啟用時大 1
	if g := reg.last(); g != v1Gen+1 {
		t.Errorf("reconcile generation = %d, want %d", g, v1Gen+1)
	}

	// EXP1：a 格點不變（00:02）、d 從新格點 00:02、b 從新週期格點 00:03、c 不再派工
	waitFor(t, "loops sleeping", func() bool { return clk.Waiters() == 3 })
	clk.Advance(time.Minute)
	waitFor(t, "a,d @00:02", func() bool { return countAt(st, at(2)) == 2 })
	waitFor(t, "loops sleeping", func() bool { return clk.Waiters() == 3 })
	clk.Advance(time.Minute)
	waitFor(t, "a,b,d @00:03", func() bool { return countAt(st, at(3)) == 3 })
	for _, e := range st.of("append") {
		switch {
		case e.ItemID == "c" && e.SlotAt.After(at(1)):
			t.Errorf("c dispatched after removal at %v", e.SlotAt)
		case e.ItemID == "b" && e.SlotAt.Equal(at(2)):
			t.Errorf("b dispatched on the old grid")
		case e.SlotAt.After(at(1)) && e.Version != "v2":
			t.Errorf("%s@%v references %s", e.ItemID, e.SlotAt, e.Version)
		}
	}
}

// 失敗的 SaveDefinitions 不啟用新版本：不換世代、不呼叫 Reconcile 與 SetActive；版本相同時不重存
func TestSwitchTo_SaveFailureKeepsCurrent(t *testing.T) {
	st := &recStore{}
	reg := &fakeReg{}
	s := New(NewFakeClock(t0), st, reg, newFakeExec(st), 8)
	defer s.Stop()
	if err := s.SwitchTo(context.Background(), snapOf("v1", "a", 1)); err != nil {
		t.Fatal(err)
	}
	st.saveErr = errors.New("capacity_exceeded")
	if err := s.SwitchTo(context.Background(), snapOf("v2", "a", 1)); err == nil {
		t.Fatal("want error")
	}
	if len(reg.gens) != 1 || s.cur.snap.DefVersion != "v1" || len(st.of("active")) != 1 {
		t.Fatalf("failed switch changed state: gens=%v cur=%s active=%v", reg.gens, s.cur.snap.DefVersion, st.of("active"))
	}
	if err := s.SwitchTo(context.Background(), snapOf("v1", "a", 1)); err != nil {
		t.Fatalf("same version must not save again: %v", err)
	}
	if n := len(st.of("save")); n != 2 || reg.last() != 2 {
		t.Fatalf("saves=%d gen=%d, want 2 saves and generation 2", n, reg.last())
	}
}

func assertSkips(t *testing.T, got []event, want map[string]string) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("skips = %+v", got)
	}
	for _, e := range got {
		if want[e.ItemID] != e.Reason {
			t.Fatalf("%s skipped with %q, want %q", e.ItemID, e.Reason, want[e.ItemID])
		}
	}
}

func indexOf(evs []event, kind, item, ver string) int {
	for i, e := range evs {
		if e.Kind == kind && e.ItemID == item && e.Version == ver {
			return i
		}
	}
	return -1
}

func countAt(st *recStore, slot time.Time) int {
	n := 0
	for _, e := range st.of("append") {
		if e.SlotAt.Equal(slot) {
			n++
		}
	}
	return n
}
