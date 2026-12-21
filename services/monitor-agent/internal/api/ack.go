package api

// ACK 端點（D01-IF12）：把中央的累積式 ACK 原樣轉給暫存的 Ack；邊界、冪等與刪除全由暫存判定，本檔只做線上轉換與錯誤映射。

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
)

// maxAckBody 是 ACK 請求 body 的上限
const maxAckBody = 4 << 10

// AckRequest 是 POST /v1/ack 的 body；測試取值工具送出時引用同一型別
type AckRequest struct {
	StreamEpoch string `json:"stream_epoch"` // 取自取批回應的世代
	UptoSeq     int64  `json:"upto_seq"`     // 確認該世代 seq ≤ 此值者已持久化；< 1 由暫存回 invalid_ack
}

// AckResponse 是 ACK 成功的 body，取自暫存 Ack 的回傳；重送已確認的 ACK 時 Deleted 為 0
type AckResponse struct {
	StreamEpoch string `json:"stream_epoch"`
	AckedUpto   int64  `json:"acked_upto"`
	Deleted     int64  `json:"deleted"`
}

// handleAck 解析 body 後以請求 context 呼叫 Ack；body 不合結構或超過上限回 400，暫存錯誤依 ERR05 映射
func (s *Server) handleAck(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeAck(w, r)
	if !ok {
		s.fail(w, r, CodeInvalidRequest)
		return
	}
	ctx, cancel := storeContext(r)
	defer cancel()
	res, err := s.store.Ack(ctx, req.StreamEpoch, req.UptoSeq)
	if err != nil {
		s.storeFailure(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, AckResponse{StreamEpoch: req.StreamEpoch, AckedUpto: res.AckedUpto, Deleted: res.Deleted})
}

// decodeAck 嚴格解碼單一 JSON 物件：拒絕超過上限、未知欄位、型別不符、尾隨內容與缺 stream_epoch。
// upto_seq 缺漏視為 0，交暫存判為 invalid_ack，同樣回 400。
func decodeAck(w http.ResponseWriter, r *http.Request) (AckRequest, bool) {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAckBody))
	dec.DisallowUnknownFields()
	var req AckRequest
	if err := dec.Decode(&req); err != nil || req.StreamEpoch == "" {
		return AckRequest{}, false
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return AckRequest{}, false
	}
	return req, true
}
