package api

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"monitor-agent/internal/store"
)

// ackT0 是固定牆鐘；紀錄觀測時間同此，重開時不會被保留時間丟舊
var ackT0 = time.Date(2026, 12, 16, 1, 2, 0, 0, time.UTC)

// openAckStore 以固定時鐘開啟 dir 下的真暫存
func openAckStore(t *testing.T, dir string) *store.DB {
	t.Helper()
	d, err := store.Open(store.Config{StateDir: dir, AgentID: "agent-01", MaxBytes: 16 << 20, MaxAgeSeconds: 3600,
		Now: func() time.Time { return ackT0 }})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// fillStore 保存一份定義並寫入 n 筆 success 結果
func fillStore(t *testing.T, d *store.DB, n int) {
	t.Helper()
	ctx := context.Background()
	if err := d.SaveDefinitions(ctx, "v1", []store.DefinitionItem{{ItemID: "a", Body: []byte(`{"a":1}`)}}); err != nil {
		t.Fatal(err)
	}
	dur, val := int64(3), `{"value":{"status":"success","value":"42"}}`
	for i := range n {
		at := ackT0.Add(time.Duration(i) * time.Second)
		r := store.Result{ItemID: "a", DefVersion: "v1", SlotAt: at, ObservedAt: at,
			Status: store.StatusSuccess, DurationMS: &dur, Values: &val}
		if _, err := d.Append(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
}

// startAckServer 以正式端點表組出並啟動 TLS 伺服器，回傳基底 URL；測試結束時關閉
func startAckServer(t *testing.T, st Store) (*Server, string) {
	t.Helper()
	addr := "127.0.0.1:" + freePort(t)
	cert, key := selfSigned(t)
	s, err := New(collector(t, addr, `[]`, cert, key), st, nil, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Shutdown(context.Background()) })
	return s, "https://" + addr
}

// postAck 以合法 token 送出 ACK body
func postAck(t *testing.T, base, body string) *http.Response {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	req, _ := http.NewRequest("POST", base+"/v1/ack", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// expectAck 核對 200 回應的三個欄位
func expectAck(t *testing.T, resp *http.Response, want AckResponse) {
	t.Helper()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var got AckResponse
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("ack = %+v, want %+v", got, want)
	}
}

func ackBody(epoch string, upto int64) string {
	b, _ := json.Marshal(AckRequest{StreamEpoch: epoch, UptoSeq: upto})
	return string(b)
}

// T01-TC32：世代不符、超出已交出、非法 body 被拒且不刪；E 加 10 刪 10 筆；重開後重送回 200 且 deleted 為 0
func TestTC32AckMappingAndIdempotence(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	d := openAckStore(t, dir)
	fillStore(t, d, 10)
	// 取批端點屬取批工項；此處直接以暫存交出 10 筆，效果同 GET /v1/batch（記世代與已交出邊界）
	b, err := d.FetchBatch(context.Background(), 300)
	if err != nil || len(b.Records) != 10 {
		t.Fatalf("FetchBatch: %d records, %v", len(b.Records), err)
	}
	epoch := b.StreamEpoch
	srv, base := startAckServer(t, d)

	// 被拒的三種請求各回對應代碼，暫存仍有 10 筆
	rejects := []struct {
		body   string
		status int
		code   string
	}{
		{ackBody(strings.Repeat("0", 32), 5), http.StatusConflict, CodeEpochMismatch},
		{ackBody(epoch, 11), http.StatusConflict, CodeAckBeyondDelivered},
		{`{"stream_epoch":"` + epoch + `","upto_seq":10,"extra":1}`, http.StatusBadRequest, CodeInvalidRequest},
	}
	for _, c := range rejects {
		expectError(t, postAck(t, base, c.body), c.status, c.code)
		if n := d.Usage().Records; n != 10 {
			t.Errorf("after %s: records = %d, want 10", c.code, n)
		}
	}
	expectAck(t, postAck(t, base, ackBody(epoch, 10)), AckResponse{StreamEpoch: epoch, AckedUpto: 10, Deleted: 10})

	// 關閉伺服器與暫存後重開，重送與較小的 upto 都冪等
	if err := srv.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d = openAckStore(t, dir)
	defer d.Close()
	_, base = startAckServer(t, d)
	expectAck(t, postAck(t, base, ackBody(epoch, 10)), AckResponse{StreamEpoch: epoch, AckedUpto: 10, Deleted: 0})
	expectAck(t, postAck(t, base, ackBody(epoch, 5)), AckResponse{StreamEpoch: epoch, AckedUpto: 10, Deleted: 0})
}

// T01-TC33（ACK 部分）：暫存讀寫失敗時合法 ACK 回 503 store_unavailable，body 不含 token
func TestTC33AckStoreUnavailable(t *testing.T) {
	st := &recordingStore{err: &store.Error{Code: store.CodeUnavailable}}
	_, base := startAckServer(t, st)
	resp := postAck(t, base, ackBody("e", 1))
	body, _ := io.ReadAll(resp.Body)
	if strings.Contains(string(body), testToken) {
		t.Errorf("body contains token: %s", body)
	}
	resp.Body = io.NopCloser(strings.NewReader(string(body)))
	expectError(t, resp, http.StatusServiceUnavailable, CodeStoreUnavailable)
}

// IF12：不合結構或超過 4 KiB 的 body 回 400 且不呼叫暫存；upto_seq 缺漏或 < 1 經暫存 invalid_ack 回 400
func TestAckRejectsMalformedBody(t *testing.T) {
	bad := []string{
		``,
		`not json`,
		`{"upto_seq":3}`,
		`{"stream_epoch":"e","upto_seq":"3"}`,
		`{"stream_epoch":"e","upto_seq":1.5}`,
		`{"stream_epoch":"e","upto_seq":1}{}`,
		`[{"stream_epoch":"e","upto_seq":1}]`,
		`{"stream_epoch":"` + strings.Repeat("e", maxAckBody) + `","upto_seq":1}`,
	}
	st := &recordingStore{}
	s := &Server{store: st, log: slog.New(slog.DiscardHandler)}
	for _, body := range bad {
		rec := httptest.NewRecorder()
		s.handleAck(rec, httptest.NewRequest("POST", "/v1/ack", strings.NewReader(body)))
		expectError(t, rec.Result(), http.StatusBadRequest, CodeInvalidRequest)
	}
	if n := st.calls.Load(); n != 0 {
		t.Errorf("store called %d times for malformed bodies", n)
	}

	// upto_seq 的下限由暫存判定（真暫存回 invalid_ack）
	d := openAckStore(t, filepath.Join(t.TempDir(), "state"))
	defer d.Close()
	s.store = d
	for _, body := range []string{`{"stream_epoch":"e"}`, `{"stream_epoch":"e","upto_seq":0}`} {
		rec := httptest.NewRecorder()
		s.handleAck(rec, httptest.NewRequest("POST", "/v1/ack", strings.NewReader(body)))
		expectError(t, rec.Result(), http.StatusBadRequest, CodeInvalidRequest)
	}
}
