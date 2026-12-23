package daemon

// 排程器（D01-FL03、D01-FL05 Apply）：每個項目一個迴圈，格點對齊 Unix 時間的週期整數倍；
// 啟動或重排時以牆鐘定錨一次，之後只看單調時鐘推進，不重疊、不補跑。到點交給派工閘門（gate.go）排隊。

import (
	"context"
	"sync"
	"time"

	"monitor-agent/internal/config"
	"monitor-agent/internal/plugin"
	"monitor-agent/internal/store"
)

// DefinitionStore 是排程器用到的暫存操作（D01-IF10）；store.Store 滿足此介面。
type DefinitionStore interface {
	SaveDefinitions(ctx context.Context, defVersion string, items []store.DefinitionItem) error
	SetActive(ctx context.Context, versions []string) error
}

// Reconciler 是設定生效時通知內建模組註冊表的操作（D01-IF06）；*plugin.Registry 滿足此介面。
type Reconciler interface {
	Reconcile(generation uint64, refs []plugin.Ref)
}

// Scheduler 依生效快照排程並派工。用法：啟動時 SwitchTo 存定義並啟用，API 就緒後 Apply 開始排程；
// reload 時 SwitchTo 成功才 Apply；停機呼叫 Stop。SwitchTo 與 Apply 由呼叫端依序呼叫，不並行。
type Scheduler struct {
	clock Clock
	store DefinitionStore
	reg   Reconciler
	exec  Executor
	sem   chan struct{} // 並行名額，容量為 exec.max_concurrency

	ctx    context.Context // 派工與執行用；Stop 時取消
	cancel context.CancelFunc

	actMu sync.Mutex // 啟用鎖：序列化 SwitchTo 與 SetActive，存定義到 SetActive 之間不插入別的同步

	mu      sync.Mutex // 保護以下欄位；讀生效快照與加保留計數須在同一段鎖內，見 gate.go
	cur     *active
	gen     uint64
	pending string                   // 待啟用版本；空字串表示無
	holds   map[string]int           // def_version → 保留計數
	running map[string]bool          // item id → 是否占著執行資格；跨 reload 保留
	queue   []*queuedRound           // 排隊中的輪次，依（格點, item_id）排序；跨 reload 保留
	queued  map[string]*queuedRound  // item id → 該項目排隊中的輪次
	due     map[string]time.Duration // item id → 迴圈下一次到點的單調讀數；出隊前用來等同一時刻的迴圈都派完
	stopped bool

	loopMu sync.Mutex
	loops  map[string]*itemLoop
}

// active 是一份生效中的快照與其基準世代
type active struct {
	snap  *config.Snapshot
	gen   uint64
	items map[string]config.Item
}

// itemLoop 是一個項目的排程迴圈；cancel 後 done 關閉
type itemLoop struct {
	period time.Duration
	cancel context.CancelFunc
	done   chan struct{}
}

// New 建立排程器；maxConcurrency 取快照的 exec.max_concurrency，只在啟動時決定。
func New(clock Clock, st DefinitionStore, reg Reconciler, exec Executor, maxConcurrency int) *Scheduler {
	ctx, cancel := context.WithCancel(context.Background())
	return &Scheduler{
		clock: clock, store: st, reg: reg, exec: exec, sem: make(chan struct{}, maxConcurrency),
		ctx: ctx, cancel: cancel,
		holds: map[string]int{}, running: map[string]bool{}, loops: map[string]*itemLoop{},
		queued: map[string]*queuedRound{}, due: map[string]time.Duration{},
	}
}

// Apply 調和項目迴圈與 snap：刪除的項目停止迴圈，新增或週期改變的項目重新定錨，其餘沿用原迴圈。
// 執行中的輪次不受影響；項目內容在每次派工時取自當下生效快照，不必在此替換。
func (s *Scheduler) Apply(snap *config.Snapshot) {
	s.loopMu.Lock()
	defer s.loopMu.Unlock()
	if s.ctx.Err() != nil {
		return
	}
	want := map[string]time.Duration{}
	for _, it := range snap.Items {
		want[it.ID] = periodOf(it)
	}
	for id, l := range s.loops {
		if p, ok := want[id]; !ok || p != l.period {
			l.stop()
			delete(s.loops, id)
		}
	}
	for id, p := range want {
		if _, ok := s.loops[id]; !ok {
			s.loops[id] = s.startLoop(id, p)
		}
	}
}

// Stop 停止派工：取消執行 ctx 並等全部迴圈結束，排隊中的輪次直接丟棄不寫入；不等執行中的輪次，之後不再呼叫 SetActive。
func (s *Scheduler) Stop() {
	s.mu.Lock()
	s.stopped = true
	s.mu.Unlock()
	s.cancel()
	s.loopMu.Lock()
	for id, l := range s.loops {
		l.stop()
		delete(s.loops, id)
	}
	s.loopMu.Unlock()
	s.dropQueue()
}

// Occupancy 是健康快照用的排程器現況，只讀記憶體。
//   - Limit、Used：並行上限與占用中的名額數（含逾時未返回的模組呼叫）。
//   - Running、Queued：占著執行資格、有輪次在排隊的項目。
//   - QueueLen、OldestWait：排隊中的輪次數與隊首已等待時間（單調時鐘）；無排隊時 OldestWait 為 nil。
type Occupancy struct {
	Limit, Used, QueueLen int
	Running, Queued       map[string]bool
	OldestWait            *time.Duration
}

// Occupancy 回傳排程器現況，供健康快照用。
func (s *Scheduler) Occupancy() Occupancy {
	s.mu.Lock()
	defer s.mu.Unlock()
	o := Occupancy{Limit: cap(s.sem), Used: len(s.sem), QueueLen: len(s.queue),
		Running: make(map[string]bool, len(s.running)), Queued: make(map[string]bool, len(s.queued))}
	for id, r := range s.running {
		if r {
			o.Running[id] = true
		}
	}
	for id := range s.queued {
		o.Queued[id] = true
	}
	if len(s.queue) > 0 {
		w := s.clock.Mono() - s.queue[0].enqueued
		o.OldestWait = &w
	}
	return o
}

func (l *itemLoop) stop() {
	l.cancel()
	<-l.done
}

func periodOf(it config.Item) time.Duration { return time.Duration(it.IntervalMinutes) * time.Minute }

// firstSlot 回傳嚴格晚於 now 的最小格點：週期毫秒的整數倍（Unix 毫秒，UTC）。
func firstSlot(period time.Duration, now time.Time) time.Time {
	p := period.Milliseconds()
	return time.UnixMilli((now.UnixMilli()/p + 1) * p).UTC()
}

// startLoop 啟動 id 的排程迴圈；啟動與新增時不立即執行，從下一個格點開始
func (s *Scheduler) startLoop(id string, period time.Duration) *itemLoop {
	ctx, cancel := context.WithCancel(s.ctx)
	l := &itemLoop{period: period, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(l.done)
		s.run(ctx, id, period)
	}()
	return l
}

// run 是單一項目的迴圈：定錨時讀一次牆鐘，之後以單調時鐘睡到格點；運行中牆鐘跳動不影響排程。
// 睡前登記下一次到點（s.due），結束時撤銷並補一次出隊，避免同時刻的出隊等一個不再到點的迴圈。
func (s *Scheduler) run(ctx context.Context, id string, period time.Duration) {
	defer func() {
		s.mu.Lock()
		delete(s.due, id)
		s.mu.Unlock()
		s.drain()
	}()
	wall0, mono0 := s.clock.Now(), s.clock.Mono()
	slotWall := firstSlot(period, wall0)
	slotMono := mono0 + slotWall.Sub(wall0)
	for {
		s.mu.Lock()
		s.due[id] = slotMono
		s.mu.Unlock()
		if !s.clock.SleepUntil(ctx, slotMono) {
			return
		}
		// 程序停頓超過一個週期：跳到嚴格晚於現在的下一格，停頓期間的格點不補跑、不記錄
		if late := s.clock.Mono() - slotMono; late >= period {
			n := late/period + 1
			slotMono += n * period
			slotWall = slotWall.Add(n * period)
			continue
		}
		s.dispatch(id, period, slotWall, slotMono)
		slotMono += period
		slotWall = slotWall.Add(period)
	}
}
