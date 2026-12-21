package daemon

// 結果判定與寫入（D01-FL08、D01-DAT02、D01-ERR02）：把模組或 script 的原始結果判成 D01-IF09 執行狀態，
// 經暫存 Append 寫入一筆；執行狀態只在本檔判定。寫入失敗不重試，log 只記失敗與恢復的轉換。

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"monitor-agent/internal/plugin"
	"monitor-agent/internal/store"
)

// 逾時與無法啟動時 error_summary 另加的固定說明行（D01-DAT02）
const (
	noteScriptTimeout = "timeout: script process group killed after exceeding item timeout"
	noteModuleTimeout = "timeout: module call did not return within item timeout"
	noteStartFailed   = "start_failed: script could not be started"
)

// ResultStore 是結果寫入用到的暫存操作（D01-IF10 Append）；store.Store 滿足此介面。
type ResultStore interface {
	Append(ctx context.Context, r store.Result) (store.Identity, error)
}

// RunExecutor 是正式的 Executor：項目有 script 路徑時經 RunScript 執行，否則經 CallModule 呼叫內建模組，
// 判定後寫入暫存。用法：NewExecutor 後交給 daemon.New；可並行使用。
type RunExecutor struct {
	clock Clock
	reg   Collector
	store ResultStore
	log   *slog.Logger

	mu      sync.Mutex
	failing bool // 最近一次寫入是否為寫入失敗；只在轉換時記 log
}

// NewExecutor 建立執行器；log 為 nil 時用 slog.Default()。
func NewExecutor(clk Clock, reg Collector, st ResultStore, log *slog.Logger) *RunExecutor {
	if log == nil {
		log = slog.Default()
	}
	return &RunExecutor{clock: clk, reg: reg, store: st, log: log}
}

// Execute 執行一輪並寫入一筆結果；停機取消的輪次視同被打斷，不判定、不寫入。
func (e *RunExecutor) Execute(ctx context.Context, r *Round) {
	var res store.Result
	if r.Item.Script != "" {
		res = judgeScript(r.Item.ValueType, RunScript(ctx, e.clock, r))
	} else {
		res = judgeModule(CallModule(ctx, e.clock, e.reg, r))
	}
	if ctx.Err() != nil {
		return
	}
	e.write(ctx, r, res)
}

// Skip 寫入一筆略過紀錄：observed_at 取判定略過的時刻 at，duration_ms 為空。
func (e *RunExecutor) Skip(ctx context.Context, r *Round, reason string, at time.Time) {
	e.write(ctx, r, store.Result{ObservedAt: at, Status: store.StatusSkipped, SkipReason: reason})
}

// write 補上輪次欄位、記每輪 debug log 後寫入；失敗不重試（D01-ERR02），canceled 視同被打斷，失敗次數由暫存 Usage 累計
func (e *RunExecutor) write(ctx context.Context, r *Round, res store.Result) {
	res.ItemID, res.DefVersion, res.SlotAt = r.Item.ID, r.DefVersion, r.SlotAt
	if e.log.Enabled(ctx, slog.LevelDebug) {
		attrs := []any{"item_id", res.ItemID, "status", res.Status}
		if res.DurationMS != nil {
			attrs = append(attrs, "duration_ms", *res.DurationMS)
		}
		e.log.Debug("daemon: round", attrs...)
	}
	_, err := e.store.Append(ctx, res)

	var se *store.Error
	code := store.Code("")
	if errors.As(err, &se) {
		code = se.Code
	}
	switch {
	case err == nil:
		e.transition(false, "")
	case code == store.CodeCanceled:
	case code == store.CodeUnavailable || code == store.CodeCorrupt:
		e.transition(true, code)
	default:
		// 其餘代碼（如 invalid_result、definition_missing）不屬寫入失敗，表示上游有缺陷，逐筆記
		e.log.Warn("daemon: result rejected by store", "item_id", res.ItemID, "code", string(code))
	}
}

// transition 在寫入狀態轉為失敗或恢復成功時各記一次 log
func (e *RunExecutor) transition(failing bool, code store.Code) {
	e.mu.Lock()
	changed := e.failing != failing
	e.failing = failing
	e.mu.Unlock()
	switch {
	case changed && failing:
		e.log.Warn("daemon: store write failed", "code", string(code))
	case changed:
		e.log.Warn("daemon: store write recovered")
	}
}

// judgeScript 依 D01-FL08 script 列（D01-IF07 解讀表）由上往下取第一個成立者；error_summary 為說明行加 stderr 摘要
func judgeScript(valueType string, sr ScriptResult) store.Result {
	res := store.Result{ObservedAt: sr.ObservedAt, DurationMS: durationMS(sr.Duration)}
	var note string
	switch {
	case sr.StartErr != nil:
		res.Status, note = store.StatusStartFailed, noteStartFailed+"\n"+sr.StartErr.Error()
	case sr.TimedOut:
		res.Status, note = store.StatusTimeout, noteScriptTimeout
	case sr.Overflow:
		res.Status = store.StatusOutputTooLarge
	case sr.Signal != "":
		res.Status, note = store.StatusNonzeroExit, "signal: terminated by "+sr.Signal
	case sr.ExitCode != 0:
		res.Status = store.StatusNonzeroExit
	default:
		if v, ok := scriptLiteral(valueType, sr.Stdout); ok {
			res.Status, res.Value = store.StatusSuccess, &v
			return res
		}
		res.Status = store.StatusTypeMismatch
	}
	res.ErrorSummary = joinSummary(note, sr.Stderr)
	return res
}

// judgeModule 依 D01-FL08 模組列：期限到為 timeout，否則依 Outcome kind 映射；error_summary 取 Outcome 的 summary
func judgeModule(mr ModuleResult) store.Result {
	res := store.Result{ObservedAt: mr.ObservedAt, DurationMS: durationMS(mr.Elapsed)}
	if mr.TimedOut {
		res.Status, res.ErrorSummary = store.StatusTimeout, joinSummary(noteModuleTimeout, "")
		return res
	}
	o := mr.Outcome
	switch o.Kind {
	case plugin.KindValue:
		v := o.Value
		res.Status, res.Value = store.StatusSuccess, &v
		return res
	case plugin.KindUnsupported:
		res.Status = store.StatusUnsupported
	case plugin.KindNoBaseline:
		res.Status = store.StatusNoBaseline
	case plugin.KindTypeMismatch:
		res.Status = store.StatusTypeMismatch
	default: // KindError；未知種類同樣視為模組錯誤
		res.Status = store.StatusModuleError
	}
	res.ErrorSummary = joinSummary("", o.Summary)
	return res
}

// durationMS 把單調時鐘耗時無條件捨去到毫秒（D01-IF09）
func durationMS(d time.Duration) *int64 {
	ms := d.Milliseconds()
	return &ms
}

// joinSummary 以換行接起非空的說明行與摘要；非 success、skipped 一律有 error_summary，可為空字串
func joinSummary(note, summary string) *string {
	s := note
	switch {
	case s == "":
		s = summary
	case summary != "":
		s += "\n" + summary
	}
	return &s
}
