// Package store 是收集器的本機暫存：以單檔 SQLite 保存結果與有效定義，配發資料身分，交出與確認批次。
//
// 消費者（Daemon 層、API 層）只依賴 Store 介面，測試以替身實作取代；*DB 是唯一正式實作，由 Open 取得。
package store

import (
	"context"
	"time"
)

// Store 是暫存操作契約。各操作可並行呼叫，在套件內排隊；寫入類操作各是一個交易，回傳成功時已落盤。
// 阻塞操作接受 ctx：BEGIN 前或交易中取消即回捲並回 CodeCanceled，COMMIT 開始後不再中斷。
type Store interface {
	// SaveDefinitions 以一個交易保存同一 defVersion 的逐項定義，並把該版本加入生效集合。
	SaveDefinitions(ctx context.Context, defVersion string, items []DefinitionItem) error
	// SetActive 以 versions 取代生效集合，再釋放非生效且無結果引用的定義。
	SetActive(ctx context.Context, versions []string) error
	// Append 寫入一筆結果並回傳配發的資料身分。
	Append(ctx context.Context, r Result) (Identity, error)
	// FetchBatch 從最小 seq 起取至多 limit 筆；只讀、不刪資料。
	FetchBatch(ctx context.Context, limit int) (Batch, error)
	// Ack 累積確認 epoch 世代內 seq ≤ upto 的結果並刪除。
	Ack(ctx context.Context, epoch string, upto int64) (AckResult, error)
	// Usage 只回記憶體計數，不碰資料庫、不等暫存鎖。
	Usage() UsageStats
	// Close 先 checkpoint 再關閉檔案。
	Close() error
}

// Identity 是一筆結果的資料身分，中央依它去重與 ACK。
type Identity struct {
	AgentID     string
	StreamEpoch string // 32 字元小寫 hex
	Seq         int64  // 世代內自 1 起，不重用
}

// Result 是寫入時的一筆結果（身分欄除外）；可為 null 的欄位以零值（代碼）或 nil 表示 null。
type Result struct {
	ItemID       string
	DefVersion   string
	SlotAt       time.Time // 排程格點，UTC 毫秒
	ObservedAt   time.Time // 觀測時刻，UTC 毫秒
	Status       string    // 執行狀態代碼
	SkipReason   string    // 僅 skipped 有值，其餘為空字串
	DurationMS   *int64    // 實際執行者必填；skipped 為 nil
	Values       *string   // 僅 success、partial 有值；逐欄值的 JSON 物件原文，暫存不解析
	ErrorSummary *string
}

// Record 是取批交出的一筆完整紀錄。
type Record struct {
	Identity
	Result
}

// DefinitionItem 是 SaveDefinitions 的單項輸入；Body 為有效定義投影的原樣位元組，暫存不解析。
type DefinitionItem struct {
	ItemID string
	Body   []byte
}

// Definition 是以 def_version＋item_id 為鍵保存的一筆定義。
type Definition struct {
	DefVersion string
	DefinitionItem
}

// Gap 描述已確認邊界之後、目前最小 seq 之前，因上限被丟棄的連續序號區間。
type Gap struct {
	FromSeq int64
	ToSeq   int64
	Count   int64
}

// Batch 是 FetchBatch 的結果；Definitions 為 Records 所引定義（去重）。
type Batch struct {
	StreamEpoch  string
	Records      []Record // seq 遞增
	Definitions  []Definition
	PendingGap   *Gap // nil 表示無缺口
	DroppedTotal int64
	More         bool // 這批之後是否還有資料
}

// AckResult 是 Ack 的結果：本次刪除筆數與確認後的已確認邊界。
type AckResult struct {
	Deleted   int64
	AckedUpto int64
}

// UsageStats 是 Usage 回傳的記憶體計數快照。
type UsageStats struct {
	Records          int64
	UsedBytes        int64
	MaxBytes         int64
	MaxAgeSeconds    int64
	OldestObservedAt *time.Time // 表空時為 nil
	PendingGapCount  int64
	DroppedTotal     int64
	WriteFailures    int64 // 自程序啟動起累計，不入檔
	LastWriteOK      bool
	LastError        string // 寫入錯誤分類代碼，無錯誤時為空字串
	StreamEpoch      string
}
