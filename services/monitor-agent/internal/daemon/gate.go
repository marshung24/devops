package daemon

// 派工閘門（D03-FL03）：到點先清逾期，再查執行資格；可派的輪次進隊列，有名額就依序出隊交執行器。
// 隊列以（格點, item_id）排序：不同格點依到點先後，同一格點依 item_id；等待上限為該輪的下一個格點，入列時固定。
// 每個輪次綁定派工當下的生效快照，並持有版本保留（active.go），讓舊版定義在結果寫入或丟棄前不被刪。

import (
	"context"
	"sync"
	"time"

	"monitor-agent/internal/config"
	"monitor-agent/internal/store"
)

// Round 是一個排程輪次，綁定派工當下的生效快照。
//   - Item：取自該快照的項目內容（secret 已解析）。
//   - DefVersion、Generation：該快照的 def_version 與基準世代；Generation 放進 plugin.Request。
//   - SlotAt：本輪格點，寫入結果的 slot_at。
type Round struct {
	Item       config.Item
	DefVersion string
	Generation uint64
	SlotAt     time.Time

	release func()
	once    sync.Once
}

// ReleaseSlot 收回本輪的並行名額、執行資格與呼叫保留；執行器在模組呼叫或 script 群組真正結束時呼叫一次。
// 重複呼叫無作用；略過的輪次沒有名額，呼叫也無作用。
func (r *Round) ReleaseSlot() {
	if r.release != nil {
		r.once.Do(r.release)
	}
}

// Executor 是閘門之後的執行與寫入（D01-FL06～FL08、DAT02），由執行器與結果判定實作。
//   - Execute：在獨立 goroutine 呼叫；執行並寫入一筆結果，寫入完成或確定丟棄才返回。
//     底層呼叫真正結束時（可早於或晚於返回，如模組逾時仍未返回）須呼叫 r.ReleaseSlot()。
//   - Skip：同步呼叫；寫入一筆 skipped 結果，skip_reason 為 store.Skip* 之一，observed_at 取 at。
//
// ctx 在停機時取消：執行中的模組呼叫與 script 須隨之結束，寫入回 canceled 視同被打斷。
type Executor interface {
	Execute(ctx context.Context, r *Round)
	Skip(ctx context.Context, r *Round, reason string, at time.Time)
}

// queuedRound 是排隊中的輪次：deadline、enqueued 為單調時鐘讀數；cancel 停掉它的逾期計時
type queuedRound struct {
	r        *Round
	deadline time.Duration
	enqueued time.Duration
	cancel   context.CancelFunc
}

// dispatch 是一個格點的派工；項目已不在生效快照或週期已換時不派工，由隨後的 Apply 停止或重排該迴圈。
// slotMono 是該格點的單調時鐘讀數，期限為 slotMono＋週期。
func (s *Scheduler) dispatch(id string, period time.Duration, slot time.Time, slotMono time.Duration) {
	ctx := s.ctx
	if ctx.Err() != nil {
		return
	}
	s.expire()

	// 讀生效快照、加結果保留、查執行資格與入列在同一段鎖內，換版不會插在讀快照與加保留之間
	s.mu.Lock()
	s.due[id] = slotMono + period // 本迴圈已到點：同一段鎖內入列，出隊不必再等它
	a := s.cur
	if a == nil || s.stopped {
		s.mu.Unlock()
		return
	}
	it, ok := a.items[id]
	if !ok || periodOf(it) != period {
		s.mu.Unlock()
		s.drain() // 本迴圈已不再擋出隊：同格點先入列者可能正等它
		return
	}
	ver := a.snap.DefVersion
	r := &Round{Item: it, DefVersion: ver, Generation: a.gen, SlotAt: slot}
	s.holds[ver]++ // 結果保留：寫入完成或確定丟棄才釋放

	// 上一輪執行中或仍在排隊（未到期）就略過
	if s.running[id] || s.queued[id] != nil {
		s.mu.Unlock()
		s.exec.Skip(ctx, r, store.SkipPreviousRunning, s.clock.Now())
		s.unhold(ver)
		s.drain() // 同上：略過者可能是同格點最後到點的迴圈
		return
	}
	s.enqueueLocked(r, slotMono+period)
	s.mu.Unlock()
	s.drain()
}

// enqueueLocked 依（格點, item_id）插入隊列並啟動逾期計時；呼叫端須持有 mu
func (s *Scheduler) enqueueLocked(r *Round, deadline time.Duration) {
	tctx, cancel := context.WithCancel(s.ctx)
	q := &queuedRound{r: r, deadline: deadline, enqueued: s.clock.Mono(), cancel: cancel}
	i := len(s.queue)
	for i > 0 && queueAfter(s.queue[i-1].r, r) {
		i--
	}
	s.queue = append(s.queue, nil)
	copy(s.queue[i+1:], s.queue[i:])
	s.queue[i] = q
	s.queued[r.Item.ID] = q
	// 期限一到就清逾期：名額被長期占住、或項目已刪除不再到點時，仍在期限那一刻逾期
	go func() {
		if s.clock.SleepUntil(tctx, deadline) {
			s.expire()
			s.drain()
		}
	}()
}

// queueAfter 回報 a 是否排在 b 之後：格點較晚，或同一格點 item_id 較大
func queueAfter(a, b *Round) bool {
	if !a.SlotAt.Equal(b.SlotAt) {
		return a.SlotAt.After(b.SlotAt)
	}
	return a.Item.ID > b.Item.ID
}

// expire 移除已到期限的排隊輪次並各寫一筆 queue_expired，observed_at 為判定時刻
func (s *Scheduler) expire() {
	ctx := s.ctx
	now := s.clock.Mono()
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	var due []*queuedRound
	keep := s.queue[:0]
	for _, q := range s.queue {
		if now >= q.deadline {
			due = append(due, q)
			delete(s.queued, q.r.Item.ID)
			q.cancel()
			continue
		}
		keep = append(keep, q)
	}
	clear(s.queue[len(keep):])
	s.queue = keep
	s.mu.Unlock()
	for _, q := range due {
		s.exec.Skip(ctx, q.r, store.SkipQueueExpired, s.clock.Now())
		s.unhold(q.r.DefVersion)
	}
}

// drain 在有名額時從隊首依序出隊執行；同一時刻到點的迴圈尚未全部派工時先不出隊，讓同格點依 item_id 排序
func (s *Scheduler) drain() {
	ctx := s.ctx
	if ctx.Err() != nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped || s.arrivalsPendingLocked() {
		return
	}
	for len(s.queue) > 0 {
		select {
		case s.sem <- struct{}{}:
		default:
			return
		}
		q := s.queue[0]
		s.queue[0] = nil
		s.queue = s.queue[1:]
		delete(s.queued, q.r.Item.ID)
		q.cancel()
		s.startLocked(ctx, q.r)
	}
}

// arrivalsPendingLocked 回報是否有迴圈的格點已到、尚未派工；呼叫端須持有 mu
func (s *Scheduler) arrivalsPendingLocked() bool {
	now := s.clock.Mono()
	for _, at := range s.due {
		if at <= now {
			return true
		}
	}
	return false
}

// startLocked 讓已拿到名額的輪次占上執行資格並交執行器；呼叫端須持有 mu。
// 版本保留沿用入列時的結果保留（執行器返回才釋放），另加一份呼叫保留（底層呼叫真正結束才釋放）。
func (s *Scheduler) startLocked(ctx context.Context, r *Round) {
	id, ver := r.Item.ID, r.DefVersion
	s.running[id] = true
	s.holds[ver]++
	r.release = func() {
		<-s.sem
		s.mu.Lock()
		s.running[id] = false
		s.mu.Unlock()
		s.unhold(ver)
		s.expire()
		s.drain()
	}
	go func() {
		s.exec.Execute(ctx, r)
		s.unhold(ver)
	}()
}

// dropQueue 在停機時丟棄全部排隊輪次：不寫入，只釋放版本保留
func (s *Scheduler) dropQueue() {
	s.mu.Lock()
	q := s.queue
	s.queue, s.queued = nil, map[string]*queuedRound{}
	s.mu.Unlock()
	for _, x := range q {
		x.cancel()
		s.unhold(x.r.DefVersion)
	}
}
