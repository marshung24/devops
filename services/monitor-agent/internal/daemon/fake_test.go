package daemon

// 測試替身（T01-TH07）：牆鐘與單調時鐘分開推進的 FakeClock、記錄呼叫序列的 recStore、
// 可卡住指定項目的 fakeExec 與記錄世代的 fakeReg。

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"monitor-agent/internal/config"
	"monitor-agent/internal/plugin"
	"monitor-agent/internal/store"
)

// valueOf 取 values 中單欄 value 的成功值；不是單欄成功時 ok 為 false
func valueOf(values *string) (v string, ok bool) {
	if values == nil {
		return "", false
	}
	var m map[string]struct {
		Status string
		Value  *string
	}
	if json.Unmarshal([]byte(*values), &m) != nil || len(m) != 1 || m["value"].Status != store.StatusSuccess || m["value"].Value == nil {
		return "", false
	}
	return *m["value"].Value, true
}

// FakeClock 的 Advance 同時推進牆鐘與單調時鐘，SetWall 只改牆鐘；SleepUntil 在單調時鐘達標時喚醒
type FakeClock struct {
	mu      sync.Mutex
	wall    time.Time
	mono    time.Duration
	waiters map[chan struct{}]time.Duration
}

func NewFakeClock(wall time.Time) *FakeClock {
	return &FakeClock{wall: wall, waiters: map[chan struct{}]time.Duration{}}
}

func (c *FakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wall
}

func (c *FakeClock) Mono() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.mono
}

func (c *FakeClock) SleepUntil(ctx context.Context, at time.Duration) bool {
	c.mu.Lock()
	if at <= c.mono {
		c.mu.Unlock()
		return ctx.Err() == nil
	}
	ch := make(chan struct{})
	c.waiters[ch] = at
	c.mu.Unlock()
	select {
	case <-ch:
		return true
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.waiters, ch)
		c.mu.Unlock()
		return false
	}
}

// Advance 推進兩個時鐘 d，喚醒已到期的等待者
func (c *FakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.wall = c.wall.Add(d)
	c.mono += d
	for ch, at := range c.waiters {
		if at <= c.mono {
			close(ch)
			delete(c.waiters, ch)
		}
	}
}

func (c *FakeClock) SetWall(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.wall = t
}

// Waiters 回傳正在 SleepUntil 的迴圈數
func (c *FakeClock) Waiters() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.waiters)
}

// waitFor 輪詢到 cond 成立，2 秒內不成立即失敗
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// event 是 recStore 依序記下的一次操作；Kind 為 save、active、append、skip
type event struct {
	Kind     string
	Version  string   // save：def_version；append、skip：結果引用的 def_version
	Versions []string // active：傳入集合
	ItemID   string
	SlotAt   time.Time
	Reason   string
}

// recStore 記錄 SaveDefinitions／SetActive 與執行器寫入的序列；saveGate 非 nil 時 SaveDefinitions 先通知 saveStarted 再等放行
type recStore struct {
	mu          sync.Mutex
	events      []event
	saveErr     error
	saveGate    chan struct{}
	saveStarted chan struct{}
}

func (s *recStore) add(e event) {
	s.mu.Lock()
	s.events = append(s.events, e)
	s.mu.Unlock()
}

func (s *recStore) SaveDefinitions(_ context.Context, v string, _ []store.DefinitionItem) error {
	s.add(event{Kind: "save", Version: v})
	s.mu.Lock()
	gate, started := s.saveGate, s.saveStarted
	s.mu.Unlock()
	if gate != nil {
		close(started)
		<-gate
	}
	return s.saveErr
}

func (s *recStore) SetActive(_ context.Context, vs []string) error {
	s.add(event{Kind: "active", Versions: slices.Clone(vs)})
	return nil
}

func (s *recStore) snapshot() []event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events)
}

// of 回傳指定種類的事件
func (s *recStore) of(kind string) []event {
	var out []event
	for _, e := range s.snapshot() {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

// fakeExec 把 Execute 與 Skip 記進 recStore；block 中的項目在 Execute 內通知 entered 並等 release 才寫入
type fakeExec struct {
	st      *recStore
	mu      sync.Mutex
	block   map[string]bool
	entered chan string
	release chan struct{}
}

func newFakeExec(st *recStore, blocked ...string) *fakeExec {
	e := &fakeExec{st: st, block: map[string]bool{}, entered: make(chan string, 16), release: make(chan struct{})}
	for _, id := range blocked {
		e.block[id] = true
	}
	return e
}

func (e *fakeExec) Execute(_ context.Context, r *Round) {
	e.mu.Lock()
	blocked := e.block[r.Item.ID]
	e.mu.Unlock()
	if blocked {
		e.entered <- r.Item.ID
		<-e.release
	}
	e.st.add(event{Kind: "append", Version: r.DefVersion, ItemID: r.Item.ID, SlotAt: r.SlotAt})
	r.ReleaseSlot()
}

func (e *fakeExec) Skip(_ context.Context, r *Round, reason string, _ time.Time) {
	e.st.add(event{Kind: "skip", Version: r.DefVersion, ItemID: r.Item.ID, SlotAt: r.SlotAt, Reason: reason})
}

// fakeReg 記錄每次 Reconcile 的世代
type fakeReg struct {
	mu   sync.Mutex
	gens []uint64
}

func (r *fakeReg) Reconcile(gen uint64, _ []plugin.Ref) {
	r.mu.Lock()
	r.gens = append(r.gens, gen)
	r.mu.Unlock()
}

func (r *fakeReg) last() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.gens[len(r.gens)-1]
}

// snapOf 建立版本 ver 的快照；items 依序為 id、週期分鐘，參數以 ver 區分內容
func snapOf(ver string, items ...any) *config.Snapshot {
	s := &config.Snapshot{DefVersion: ver, Effective: config.Effective{DefVersion: ver}}
	for i := 0; i < len(items); i += 2 {
		id := items[i].(string)
		it := config.Item{ID: id, IntervalMinutes: items[i+1].(int), TimeoutSeconds: 30, Module: "os",
			Capability: "cpu_usage", Params: map[string]any{"v": ver}}
		s.Items = append(s.Items, it)
		s.Effective.Items = append(s.Effective.Items, config.EffectiveItem{ItemID: id, Body: []byte(fmt.Sprintf(`{"v":%q}`, ver))})
	}
	return s
}
