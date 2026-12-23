package api

// 取批端點（D01-IF11）與線上表示規則（D01-DAT04）：暫存 Batch 逐欄映射成線上型別，不另算缺口或 more。

import (
	"encoding/json"
	"net/http"
	"time"

	"monitor-agent/internal/store"
)

// batchLimit 是單批筆數上界；未採可設定，因驗收以 300 為準且單一消費者無調整需求
const batchLimit = 300

// timeLayout 是線上時間點格式：RFC 3339、UTC、固定三位毫秒、以 Z 結尾
const timeLayout = "2006-01-02T15:04:05.000Z"

// Time 是線上時間點；序列化前一律轉 UTC，解碼接受任何 RFC 3339
type Time time.Time

func (t Time) MarshalJSON() ([]byte, error) {
	return []byte(`"` + time.Time(t).UTC().Format(timeLayout) + `"`), nil
}

func (t *Time) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return err
	}
	*t = Time(v.UTC())
	return nil
}

// Batch 是 GET /v1/batch 的 200 body；測試取值工具解碼時引用同一型別
type Batch struct {
	AgentID      string       `json:"agent_id"`
	StreamEpoch  string       `json:"stream_epoch"`
	Records      []Record     `json:"records"`     // seq 升冪，0～300 筆；空批為 []
	Definitions  []Definition `json:"definitions"` // 只含 Records 所引定義，空批為 []
	PendingGap   *Gap         `json:"pending_gap"` // 無未確認缺口時為 null
	DroppedTotal int64        `json:"dropped_total"`
	More         bool         `json:"more"`
}

// Record 是一筆結果紀錄（D01-IF09 全欄）；可為 null 的欄位以指標表示，nil 輸出 null、不省略鍵
type Record struct {
	AgentID      string          `json:"agent_id"`
	StreamEpoch  string          `json:"stream_epoch"`
	Seq          int64           `json:"seq"`
	ItemID       string          `json:"item_id"`
	DefVersion   string          `json:"def_version"`
	SlotAt       Time            `json:"slot_at"`
	ObservedAt   Time            `json:"observed_at"`
	Status       string          `json:"status"`
	SkipReason   *string         `json:"skip_reason"`
	DurationMS   *int64          `json:"duration_ms"`
	Values       json.RawMessage `json:"values"` // 保存的 JSON 物件原文原樣嵌入；值為字串字面，不依型別轉 number；nil 輸出 null
	ErrorSummary *string         `json:"error_summary"`
}

// Definition 是一筆被引用的有效定義；Definition 是 D01-IF05 逐項投影的原始位元組，不重新序列化
type Definition struct {
	DefVersion string          `json:"def_version"`
	ItemID     string          `json:"item_id"`
	Definition json.RawMessage `json:"definition"`
}

// Gap 是未確認的丟棄缺口
type Gap struct {
	FromSeq int64 `json:"from_seq"`
	ToSeq   int64 `json:"to_seq"`
	Count   int64 `json:"count"`
}

// handleBatch 以請求 context 取至多 300 筆並映射回應；請求的 body 與參數一律忽略，讀取不刪資料
func (s *Server) handleBatch(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := storeContext(r)
	defer cancel()
	b, err := s.store.FetchBatch(ctx, batchLimit)
	if err != nil {
		s.storeFailure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, wireBatch(s.agentID, b))
}

// wireBatch 把暫存 Batch 逐欄映射成線上型別；agent_id 取自設定，讓空批次也能歸屬採集者
func wireBatch(agentID string, b store.Batch) Batch {
	out := Batch{
		AgentID:      agentID,
		StreamEpoch:  b.StreamEpoch,
		Records:      make([]Record, len(b.Records)),
		Definitions:  make([]Definition, len(b.Definitions)),
		DroppedTotal: b.DroppedTotal,
		More:         b.More,
	}
	for i, rec := range b.Records {
		out.Records[i] = Record{
			AgentID:      rec.AgentID,
			StreamEpoch:  rec.StreamEpoch,
			Seq:          rec.Seq,
			ItemID:       rec.ItemID,
			DefVersion:   rec.DefVersion,
			SlotAt:       Time(rec.SlotAt),
			ObservedAt:   Time(rec.ObservedAt),
			Status:       rec.Status,
			DurationMS:   rec.DurationMS,
			ErrorSummary: rec.ErrorSummary,
		}
		if rec.Values != nil {
			out.Records[i].Values = json.RawMessage(*rec.Values)
		}
		// 暫存以空字串表示無略過原因，線上改為 null
		if rec.SkipReason != "" {
			out.Records[i].SkipReason = &rec.SkipReason
		}
	}
	for i, d := range b.Definitions {
		out.Definitions[i] = Definition{DefVersion: d.DefVersion, ItemID: d.ItemID, Definition: d.Body}
	}
	if g := b.PendingGap; g != nil {
		out.PendingGap = &Gap{FromSeq: g.FromSeq, ToSeq: g.ToSeq, Count: g.Count}
	}
	return out
}
