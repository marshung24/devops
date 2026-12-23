package daemon

// 結果判定與寫入（D03-FL01、D01-DAT02、D01-ERR02）：把模組或 script 的原始結果判成執行狀態與逐欄值，
// 經暫存 Append 寫入一筆；執行狀態只在本檔判定。寫入失敗不重試，log 只記失敗與恢復的轉換。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"monitor-agent/internal/config"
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
		res = judgeModule(CallModule(ctx, e.clock, e.reg, r), fieldNames(r.Item))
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
			res.Status, res.Values = store.StatusSuccess, encodeValues(map[string]fieldValue{"value": successField(v)})
			return res
		}
		res.Status = store.StatusTypeMismatch
	}
	res.ErrorSummary = joinSummary(note, sr.Stderr)
	return res
}

// 模組結果判定的固定摘要（D03-FL01）
const (
	summaryFieldsMismatch = "module_error: outcome fields mismatch"
	summaryValuesTooLarge = "module_error: values_too_large"
)

// valuesMax 是 module 項目 values 序列化後的位元組上限
const valuesMax = 64 << 10

// fieldStatus 是 Outcome 欄位種類對應的欄位狀態；不在表中的種類違反不變量
var fieldStatus = map[plugin.Kind]string{
	plugin.KindValue: store.StatusSuccess, plugin.KindUnsupported: store.StatusUnsupported,
	plugin.KindNoBaseline: store.StatusNoBaseline, plugin.KindTypeMismatch: store.StatusTypeMismatch, plugin.KindError: "error",
}

// fieldNames 回傳模組項目依有效定義應有的欄位名；欄位集合與投影共用同一份目錄規則。
// Config 層已保證能力在目錄內；查無時（自訂註冊的模組）視為單欄 value
func fieldNames(it config.Item) map[string]bool {
	fs, ok := plugin.ItemFields(it.Module, it.Capability, it.PluginParams())
	if !ok {
		return map[string]bool{plugin.SingleField: true}
	}
	names := make(map[string]bool, len(fs))
	for n := range fs {
		names[n] = true
	}
	return names
}

// judgeModule 依 D03-FL01：期限到為 timeout；整次失敗依 kind 映射，error_summary 取 Outcome 的 summary；
// 逐欄結果須恰好涵蓋 fields 且符合不變量，否則記 module_error，再依成功欄數定 success、partial 或全欄未成功規則
func judgeModule(mr ModuleResult, fields map[string]bool) store.Result {
	res := store.Result{ObservedAt: mr.ObservedAt, DurationMS: durationMS(mr.Elapsed)}
	if mr.TimedOut {
		res.Status, res.ErrorSummary = store.StatusTimeout, joinSummary(noteModuleTimeout, "")
		return res
	}
	o := mr.Outcome
	if o.Fields == nil {
		switch o.Kind {
		case plugin.KindUnsupported:
			res.Status = store.StatusUnsupported
		case plugin.KindNoBaseline:
			res.Status = store.StatusNoBaseline
		default: // KindError；type_mismatch 只屬逐欄結果，整次出現與未知種類同樣視為模組錯誤
			res.Status = store.StatusModuleError
		}
		res.ErrorSummary = joinSummary("", o.Summary)
		return res
	}

	// 逐欄：缺欄、多欄、未知種類、非值欄帶值皆違反不變量
	values := make(map[string]fieldValue, len(o.Fields))
	ok := len(o.Fields) == len(fields)
	for name, f := range o.Fields {
		st, known := fieldStatus[f.Kind]
		if !fields[name] || !known || f.Kind != plugin.KindValue && f.Value != "" {
			ok = false
			break
		}
		if f.Kind == plugin.KindValue {
			values[name] = successField(f.Value)
		} else {
			values[name] = fieldValue{Status: st, Summary: &f.Summary}
		}
	}
	if !ok {
		res.Status, res.ErrorSummary = store.StatusModuleError, joinSummary("", summaryFieldsMismatch)
		return res
	}
	allFailed(values, &res)
	if res.Status != "" {
		return res
	}
	enc := encodeValues(values)
	if len(*enc) > valuesMax {
		res.Status, res.ErrorSummary = store.StatusModuleError, joinSummary("", summaryValuesTooLarge)
		return res
	}
	res.Status, res.Values = store.StatusPartial, enc
	if len(values) == countSuccess(values) {
		res.Status = store.StatusSuccess
	}
	return res
}

// countSuccess 回傳成功欄數
func countSuccess(values map[string]fieldValue) int {
	n := 0
	for _, v := range values {
		if v.Status == store.StatusSuccess {
			n++
		}
	}
	return n
}

// allFailed 套用全欄未成功規則（D03-IF02）：無一欄成功時，種類相同取該種類（error 為 module_error）、不同為 module_error，
// error_summary 依欄位名順序以換行串接各欄 summary 並截到上限；有成功欄時不動 res
func allFailed(values map[string]fieldValue, res *store.Result) {
	if countSuccess(values) > 0 {
		return
	}
	names := slices.Sorted(maps.Keys(values))
	status := ""
	parts := make([]string, 0, len(names))
	for _, n := range names {
		v := values[n]
		switch {
		case status == "":
			status = v.Status
		case status != v.Status:
			status = store.StatusModuleError
		}
		parts = append(parts, *v.Summary)
	}
	if status == "error" || status == "" {
		status = store.StatusModuleError
	}
	res.Status = status
	res.ErrorSummary = joinSummary("", plugin.ClipSummary(strings.Join(parts, "\n")))
}

// fieldValue 是紀錄 values 中一欄（D03-IF02）：只有 success 帶 value，其餘帶 summary
type fieldValue struct {
	Status  string  `json:"status"`
	Value   *string `json:"value,omitempty"`
	Summary *string `json:"summary,omitempty"`
}

func successField(v string) fieldValue { return fieldValue{Status: store.StatusSuccess, Value: &v} }

// encodeValues 把逐欄值序列化成 JSON 物件原文：鍵排序、不轉義 HTML、無換行
func encodeValues(m map[string]fieldValue) *string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(m) // 只含字串欄位，不會失敗
	s := string(bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}))
	return &s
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
