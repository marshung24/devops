package daemon

// 派工閘門（D01-FL04）：到點先查執行資格、再拿並行名額，兩道都過才交執行器；擋下者交執行器寫一筆略過紀錄。
// 每個輪次綁定派工當下的生效快照，並持有版本保留（active.go），讓舊版定義在結果寫入前不被刪。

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

// dispatch 是一個格點的派工；項目已不在生效快照或週期已換時不派工，由隨後的 Apply 停止或重排該迴圈
func (s *Scheduler) dispatch(id string, period time.Duration, slot time.Time) {
	ctx := s.ctx
	if ctx.Err() != nil {
		return
	}

	// 讀生效快照、加結果保留、查執行資格與名額在同一段鎖內，換版不會插在讀快照與加保留之間
	s.mu.Lock()
	a := s.cur
	if a == nil {
		s.mu.Unlock()
		return
	}
	it, ok := a.items[id]
	if !ok || periodOf(it) != period {
		s.mu.Unlock()
		return
	}
	ver := a.snap.DefVersion
	r := &Round{Item: it, DefVersion: ver, Generation: a.gen, SlotAt: slot}
	s.holds[ver]++ // 結果保留：寫入完成或確定丟棄才釋放

	// 兩個原因同時成立時記 previous_running；名額不排隊，額滿就略過
	reason := ""
	if s.running[id] {
		reason = store.SkipPreviousRunning
	} else {
		select {
		case s.sem <- struct{}{}:
		default:
			reason = store.SkipConcurrencyFull
		}
	}
	if reason != "" {
		s.mu.Unlock()
		s.exec.Skip(ctx, r, reason, s.clock.Now())
		s.unhold(ver)
		return
	}
	s.running[id] = true
	s.holds[ver]++ // 呼叫保留：執行器真正返回才釋放
	s.mu.Unlock()

	r.release = func() {
		<-s.sem
		s.mu.Lock()
		s.running[id] = false
		s.mu.Unlock()
		s.unhold(ver)
	}
	go func() {
		s.exec.Execute(ctx, r)
		s.unhold(ver)
	}()
}
