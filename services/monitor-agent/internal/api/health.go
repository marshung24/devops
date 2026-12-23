package api

// 健康端點（D01-IF13）與健康快照的線上型別（D01-IF02）：Daemon 層填值、本套件只序列化，路徑上不讀暫存。

import (
	"encoding/json"
	"net/http"

	"monitor-agent/internal/store"
)

// Health 是健康快照；欄位語意以 D01-IF02 為準，計數自 StartedAt 起算。指標欄位為 nil 時輸出 null
type Health struct {
	AgentID     string          `json:"agent_id"`
	StartedAt   Time            `json:"started_at"`
	GeneratedAt Time            `json:"generated_at"`
	Build       BuildInfo       `json:"build"`
	Config      ConfigHealth    `json:"config"`
	Scheduler   SchedulerHealth `json:"scheduler"`
	Items       []ItemHealth    `json:"items"`
	Modules     []ModuleHealth  `json:"modules"`
	Storage     StorageHealth   `json:"storage"`
}

// BuildInfo 是建置寫入的版本資訊；Platform 為 <os>/<arch>
type BuildInfo struct {
	Version   string `json:"version"`
	Commit    string `json:"commit"`
	GoVersion string `json:"go_version"`
	Platform  string `json:"platform"`
}

// ConfigHealth 是生效設定與最近一次 reload；未 reload 過 LastReload 為 nil
type ConfigHealth struct {
	ActiveVersion string      `json:"active_version"`
	ActiveSince   Time        `json:"active_since"`
	LastReload    *ReloadInfo `json:"last_reload"`
}

// ReloadInfo 是最近一次 reload 的結果；Result 為 ok 或 failed
type ReloadInfo struct {
	At     Time          `json:"at"`
	Result string        `json:"result"`
	Errors []ReloadError `json:"errors"`
}

// ReloadError 是 reload 失敗的一項原因；代碼取自設定驗證或暫存的錯誤清單，ItemID 可為 nil
type ReloadError struct {
	Code    string  `json:"code"`
	Message string  `json:"message"`
	ItemID  *string `json:"item_id"`
}

// SchedulerHealth 是並行上限、占用中的名額數（含逾時未返回的模組呼叫）與排隊現況；
// OldestQueuedMS 為隊首已等待的毫秒數（單調時鐘），無排隊時為 nil
type SchedulerHealth struct {
	MaxConcurrency int    `json:"max_concurrency"`
	Running        int    `json:"running"`
	Queued         int    `json:"queued"`
	OldestQueuedMS *int64 `json:"oldest_queued_ms"`
}

// ItemHealth 是生效設定中一個項目的執行狀態；Freshness 為 fresh、stale 或 pending
type ItemHealth struct {
	ItemID        string  `json:"item_id"`
	Module        string  `json:"module"` // 自訂 script 一律為 script
	LastRunAt     *Time   `json:"last_run_at"`
	LastStatus    *string `json:"last_status"`
	LastSuccessAt *Time   `json:"last_success_at"`
	Freshness     string  `json:"freshness"`
	Running       bool    `json:"running"`
	Queued        bool    `json:"queued"` // 是否有輪次在排隊
}

// ModuleHealth 是一個模組（自訂 script 合為 script）的累計執行統計；平均耗時由讀方相除
type ModuleHealth struct {
	Module         string `json:"module"`
	RunsTotal      int64  `json:"runs_total"`
	ErrorsTotal    int64  `json:"errors_total"`
	TimeoutsTotal  int64  `json:"timeouts_total"`
	DurationMsSum  int64  `json:"duration_ms_sum"`
	DurationMsLast int64  `json:"duration_ms_last"`
}

// StorageHealth 是暫存用量與背景可寫探測結果；未探測過 Writable、ProbedAt 為 nil
type StorageHealth struct {
	Usage    Usage `json:"usage"`
	Writable *bool `json:"writable"`
	ProbedAt *Time `json:"probed_at"`
}

// Usage 是暫存 Usage 的線上表示，欄位名依 D01-IF10 的 UsageStats
type Usage store.UsageStats

// MarshalJSON 以 snake_case 輸出；表空的最舊時刻與無錯誤的 last_error 輸出 null
func (u Usage) MarshalJSON() ([]byte, error) {
	var oldest *Time
	if u.OldestObservedAt != nil {
		t := Time(*u.OldestObservedAt)
		oldest = &t
	}
	var lastErr *string
	if u.LastError != "" {
		lastErr = &u.LastError
	}
	return json.Marshal(struct {
		Records          int64   `json:"records"`
		UsedBytes        int64   `json:"used_bytes"`
		MaxBytes         int64   `json:"max_bytes"`
		MaxAgeSeconds    int64   `json:"max_age_seconds"`
		OldestObservedAt *Time   `json:"oldest_observed_at"`
		PendingGapCount  int64   `json:"pending_gap_count"`
		DroppedTotal     int64   `json:"dropped_total"`
		WriteFailures    int64   `json:"write_failures"`
		LastWriteOK      bool    `json:"last_write_ok"`
		LastError        *string `json:"last_error"`
		StreamEpoch      string  `json:"stream_epoch"`
	}{u.Records, u.UsedBytes, u.MaxBytes, u.MaxAgeSeconds, oldest, u.PendingGapCount, u.DroppedTotal,
		u.WriteFailures, u.LastWriteOK, lastErr, u.StreamEpoch})
}

// handleHealth 回 200 與快照；暫存不可寫也照回 200，由快照欄位表示
func (s *Server) handleHealth(w http.ResponseWriter, _ *http.Request) {
	h := s.health()
	// 陣列欄位不可為 null：nil 切片換成空陣列，不增減欄位
	if h.Items == nil {
		h.Items = []ItemHealth{}
	}
	if h.Modules == nil {
		h.Modules = []ModuleHealth{}
	}
	if h.Config.LastReload != nil && h.Config.LastReload.Errors == nil {
		lr := *h.Config.LastReload
		lr.Errors = []ReloadError{}
		h.Config.LastReload = &lr
	}
	writeJSON(w, http.StatusOK, h)
}
