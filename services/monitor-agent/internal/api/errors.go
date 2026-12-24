package api

// API 錯誤封套與代碼（D01-ERR05）：非 200 回應一律以封套交出代碼與固定人讀訊息，訊息不含 token、請求內容或機密。

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"

	"monitor-agent/internal/store"
)

// API 錯誤代碼的唯一清單（snake_case，發布後不改名）
const (
	CodeForbiddenSource    = "forbidden_source"
	CodeUnauthorized       = "unauthorized"
	CodeNotFound           = "not_found"
	CodeMethodNotAllowed   = "method_not_allowed"
	CodeInvalidRequest     = "invalid_request"
	CodeEpochMismatch      = "epoch_mismatch"
	CodeAckBeyondDelivered = "ack_beyond_delivered"
	CodeStoreUnavailable   = "store_unavailable"
	CodeInternalError      = "internal_error"
	// 轉送（D04-IF02）
	CodeRelayUnauthorized   = "relay_unauthorized"
	CodeUnknownRelayTarget  = "unknown_relay_target"
	CodeRelayBusy           = "relay_busy"
	CodeRequestTooLarge     = "request_too_large"
	CodeUpstreamUnreachable = "upstream_unreachable"
	CodeUpstreamTimeout     = "upstream_timeout"
)

// codeInfo 是每個代碼對應的 HTTP 狀態與固定訊息
var codeInfo = map[string]struct {
	status  int
	message string
}{
	CodeForbiddenSource:    {http.StatusForbidden, "source address is not allowed"},
	CodeUnauthorized:       {http.StatusUnauthorized, "missing or invalid bearer token"},
	CodeNotFound:           {http.StatusNotFound, "no such endpoint"},
	CodeMethodNotAllowed:   {http.StatusMethodNotAllowed, "method not allowed for this endpoint"},
	CodeInvalidRequest:     {http.StatusBadRequest, "request is malformed or too large"},
	CodeEpochMismatch:      {http.StatusConflict, "stream_epoch is not the current epoch; fetch a new batch"},
	CodeAckBeyondDelivered: {http.StatusConflict, "upto_seq is beyond the delivered range; fetch a new batch"},
	CodeStoreUnavailable:   {http.StatusServiceUnavailable, "local store is unavailable"},
	CodeInternalError:      {http.StatusInternalServerError, "internal error"},
	// 轉送（D04-IF02）
	CodeRelayUnauthorized:   {http.StatusUnauthorized, "missing or invalid relay token in Proxy-Authorization"},
	CodeUnknownRelayTarget:  {http.StatusNotFound, "no such relay target"},
	CodeRelayBusy:           {http.StatusServiceUnavailable, "too many relays in progress"},
	CodeRequestTooLarge:     {http.StatusRequestEntityTooLarge, "request body is too large"},
	CodeUpstreamUnreachable: {http.StatusBadGateway, "upstream is unreachable or failed TLS verification"},
	CodeUpstreamTimeout:     {http.StatusGatewayTimeout, "upstream did not respond in time"},
}

// ErrorEnvelope 是非 200 回應的 body：{"error":{"code":…,"message":…}}；測試取值工具解碼時引用同一型別
type ErrorEnvelope struct {
	Error ErrorDetail `json:"error"`
}

// ErrorDetail 是封套內的代碼與人讀訊息
type ErrorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// writeJSON 寫出 JSON 回應；所有 JSON 回應都帶 Cache-Control: no-store。
// 不轉義 HTML 字元，嵌入的定義原始位元組（D01-DAT04）才不被改寫。
func writeJSON(w http.ResponseWriter, status int, v any) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		status = http.StatusInternalServerError
		buf.Reset()
		_ = enc.Encode(ErrorEnvelope{ErrorDetail{CodeInternalError, codeInfo[CodeInternalError].message}})
	}
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// fail 以代碼回錯誤封套；被拒（401、403）與 5xx 記一筆 log，只含來源、方法、路徑與代碼
func (s *Server) fail(w http.ResponseWriter, r *http.Request, code string) {
	info, ok := codeInfo[code]
	if !ok {
		code, info = CodeInternalError, codeInfo[CodeInternalError]
	}
	if code == CodeUnauthorized {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	if info.status == http.StatusUnauthorized || info.status == http.StatusForbidden || info.status >= 500 {
		ip := ""
		if a, ok := peerAddr(r); ok {
			ip = a.String()
		}
		s.log.Warn("api: request rejected", "ip", ip, "method", clip(r.Method), "path", clip(r.URL.Path),
			"status", info.status, "code", code)
	}
	writeError(w, code)
}

// writeError 只寫出代碼對應的錯誤封套，不記 log；未知代碼以 internal_error 回應
func writeError(w http.ResponseWriter, code string) {
	info, ok := codeInfo[code]
	if !ok {
		code, info = CodeInternalError, codeInfo[CodeInternalError]
	}
	writeJSON(w, info.status, ErrorEnvelope{ErrorDetail{code, info.message}})
}

// clip 把未認證來源可控的字串截到 logFieldMax bytes，限住單筆 log 長度
func clip(s string) string {
	if len(s) > logFieldMax {
		return s[:logFieldMax]
	}
	return s
}

// storeFailure 把暫存錯誤映射成 API 代碼後回應：ACK 拒絕類照映，讀寫失敗、損毀與逾期為 503，其餘為 500
func (s *Server) storeFailure(w http.ResponseWriter, r *http.Request, err error) {
	s.fail(w, r, storeCode(err))
}

// storeCode 是 D01-ERR05 對暫存錯誤代碼的映射
func storeCode(err error) string {
	var se *store.Error
	if !errors.As(err, &se) {
		return CodeInternalError
	}
	switch se.Code {
	case store.CodeInvalidAck:
		return CodeInvalidRequest
	case store.CodeEpochMismatch:
		return CodeEpochMismatch
	case store.CodeAckBeyondDelivered:
		return CodeAckBeyondDelivered
	case store.CodeUnavailable, store.CodeCorrupt, store.CodeCanceled:
		return CodeStoreUnavailable
	}
	return CodeInternalError
}
