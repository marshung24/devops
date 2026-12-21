package store

import "errors"

// 執行狀態代碼的唯一清單（Result.Status）；由 Daemon 層判定後映射，暫存只驗合法值。
const (
	StatusSuccess        = "success"          // script exit 0 且符合宣告型別；內建模組取得值
	StatusSkipped        = "skipped"          // 本輪未執行，SkipReason 必填
	StatusTimeout        = "timeout"          // 超過項目逾時
	StatusNonzeroExit    = "nonzero_exit"     // script exit 非 0，或被信號終止
	StatusStartFailed    = "start_failed"     // script 無法啟動
	StatusTypeMismatch   = "type_mismatch"    // 輸出不符宣告型別
	StatusOutputTooLarge = "output_too_large" // 輸出超過上限
	StatusModuleError    = "module_error"     // 內建模組回報錯誤或發生 panic
	StatusUnsupported    = "unsupported"      // 模組回報平台不支援
	StatusNoBaseline     = "no_baseline"      // 模組回報缺前次樣本
)

// 略過原因代碼的唯一清單（Result.SkipReason）。
const (
	SkipPreviousRunning = "previous_running" // 上一輪未結束
	SkipConcurrencyFull = "concurrency_full" // 並行已額滿
)

var validStatus = map[string]bool{
	StatusSuccess: true, StatusSkipped: true, StatusTimeout: true, StatusNonzeroExit: true,
	StatusStartFailed: true, StatusTypeMismatch: true, StatusOutputTooLarge: true,
	StatusModuleError: true, StatusUnsupported: true, StatusNoBaseline: true,
}

// validate 檢查必填欄、代碼合法值與條件式規則；不合回 invalid_result，不進交易。
// 條件式規則與 schema v1 的 CHECK 相同，在此先擋以回明確代碼。
func (r *Result) validate() error {
	var reason string
	skipped := r.Status == StatusSkipped
	switch {
	case r.ItemID == "" || r.DefVersion == "":
		reason = "item_id and def_version are required"
	case r.SlotAt.IsZero() || r.ObservedAt.IsZero():
		reason = "slot_at and observed_at are required"
	case !validStatus[r.Status]:
		reason = "unknown status"
	case skipped != (r.SkipReason != ""):
		reason = "skip_reason is required only for skipped"
	case skipped && r.SkipReason != SkipPreviousRunning && r.SkipReason != SkipConcurrencyFull:
		reason = "unknown skip_reason"
	case skipped != (r.DurationMS == nil):
		reason = "duration_ms is required unless skipped"
	case r.DurationMS != nil && *r.DurationMS < 0:
		reason = "duration_ms must be >= 0"
	case (r.Status == StatusSuccess) != (r.Value != nil):
		reason = "value is required only for success"
	case r.ErrorSummary != nil && (skipped || r.Status == StatusSuccess):
		reason = "error_summary is not allowed for success or skipped"
	default:
		return nil
	}
	return &Error{Code: CodeInvalidResult, Err: errors.New(reason)}
}
