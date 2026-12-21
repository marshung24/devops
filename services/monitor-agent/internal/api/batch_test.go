package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"monitor-agent/internal/store"
)

var batchT0 = time.Date(2026, 12, 16, 1, 2, 0, 0, time.UTC)

// batchServer 以真 store（固定時鐘，開啟時不丟舊）組出掛真取批端點的 TLS 測試伺服器
func batchServer(t *testing.T) (*store.DB, func() []byte) {
	t.Helper()
	st, err := store.Open(store.Config{StateDir: filepath.Join(t.TempDir(), "state"), AgentID: "agent-01",
		MaxBytes: 16 << 20, MaxAgeSeconds: 3600, Now: func() time.Time { return batchT0 }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cert, key := selfSigned(t)
	s, err := New(collector(t, "127.0.0.1:9851", `[]`, cert, key), st, func() Health { return Health{} },
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewUnstartedServer(s)
	ts.StartTLS()
	t.Cleanup(ts.Close)

	get := func() []byte {
		t.Helper()
		req, _ := http.NewRequest("GET", ts.URL+"/v1/batch?limit=1", nil) // 參數應被忽略
		req.Header.Set("Authorization", "Bearer "+testToken)
		resp, err := ts.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("status %d, Cache-Control %q, body %s", resp.StatusCode, resp.Header.Get("Cache-Control"), body)
		}
		return body
	}
	return st, get
}

// T01-TC31：取批 JSON 保留 null 鍵、uint64 字面與定義原始位元組
func TestTC31BatchWire(t *testing.T) {
	st, get := batchServer(t)
	ctx := context.Background()
	// 定義含 HTML 字元與非 ASCII，重新序列化或轉義都會改動位元組
	defs := map[string][]byte{
		"ok":     []byte(`{"module":"http","params":{"url":"https://h/x?a=1&b=<2>"},"unit":"°C"}`),
		"skip":   []byte(`{"module":"script","command":["/bin/true"]}`),
		"unused": []byte(`{"module":"os"}`),
	}
	items := []store.DefinitionItem{}
	for id, b := range defs {
		items = append(items, store.DefinitionItem{ItemID: id, Body: b})
	}
	if err := st.SaveDefinitions(ctx, "v1", items); err != nil {
		t.Fatal(err)
	}
	big, dur := "18446744073709551615", int64(5)
	for _, r := range []store.Result{
		{ItemID: "ok", DefVersion: "v1", SlotAt: batchT0, ObservedAt: batchT0.Add(1500 * time.Microsecond),
			Status: store.StatusSuccess, DurationMS: &dur, Value: &big},
		{ItemID: "skip", DefVersion: "v1", SlotAt: batchT0, ObservedAt: batchT0,
			Status: store.StatusSkipped, SkipReason: store.SkipPreviousRunning},
	} {
		if _, err := st.Append(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	body := get()

	// 1. 頂層鍵都存在，pending_gap 為 null
	var top map[string]json.RawMessage
	if err := json.Unmarshal(body, &top); err != nil {
		t.Fatalf("body %s: %v", body, err)
	}
	for _, k := range []string{"agent_id", "stream_epoch", "records", "definitions", "pending_gap", "dropped_total", "more"} {
		if _, ok := top[k]; !ok {
			t.Errorf("missing key %q", k)
		}
	}
	if string(top["pending_gap"]) != "null" || string(top["agent_id"]) != `"agent-01"` || string(top["more"]) != "false" {
		t.Errorf("pending_gap %s, agent_id %s, more %s", top["pending_gap"], top["agent_id"], top["more"])
	}

	var recs []map[string]json.RawMessage
	if err := json.Unmarshal(top["records"], &recs); err != nil || len(recs) != 2 {
		t.Fatalf("records %s: %v", top["records"], err)
	}
	// 2. 成功紀錄的 value 是 JSON 字串字面；時間為 UTC 毫秒、Z 結尾
	ok, skip := recs[0], recs[1]
	if got := string(ok["value"]); got != `"18446744073709551615"` {
		t.Errorf("value = %s", got)
	}
	if got := string(ok["observed_at"]); got != `"2026-12-16T01:02:00.001Z"` {
		t.Errorf("observed_at = %s", got)
	}
	if string(ok["seq"]) != "1" || string(ok["skip_reason"]) != "null" || string(ok["duration_ms"]) != "5" {
		t.Errorf("success record %v", ok)
	}
	// 3. 略過紀錄的可為 null 欄位鍵存在且為 null
	for _, k := range []string{"value", "duration_ms", "error_summary"} {
		if v, exists := skip[k]; !exists || string(v) != "null" {
			t.Errorf("skipped %s = %q (exists %v)", k, v, exists)
		}
	}
	if string(skip["skip_reason"]) != `"previous_running"` {
		t.Errorf("skip_reason = %s", skip["skip_reason"])
	}

	// 4. definition 原始位元組等於保存的 body；每筆紀錄恰對到一筆，未被引用者不出現
	var b Batch
	if err := json.Unmarshal(body, &b); err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, d := range b.Definitions {
		seen[d.DefVersion+"/"+d.ItemID]++
		if !bytes.Equal(d.Definition, defs[d.ItemID]) {
			t.Errorf("definition %s = %s, want %s", d.ItemID, d.Definition, defs[d.ItemID])
		}
	}
	for _, r := range b.Records {
		if seen[r.DefVersion+"/"+r.ItemID] != 1 {
			t.Errorf("record seq %d matches %d definitions", r.Seq, seen[r.DefVersion+"/"+r.ItemID])
		}
	}
	if len(b.Definitions) != 2 {
		t.Errorf("definitions = %d, want 2 (unused excluded)", len(b.Definitions))
	}

	// 冪等：未 ACK 時重取得到相同內容，讀取不刪資料
	if again := get(); !bytes.Equal(again, body) {
		t.Errorf("refetch differs:\n%s\n%s", body, again)
	}
}

// IF11：空暫存回空陣列而非 null，agent_id 仍取自設定
func TestBatchEmpty(t *testing.T) {
	_, get := batchServer(t)
	var top map[string]json.RawMessage
	if err := json.Unmarshal(get(), &top); err != nil {
		t.Fatal(err)
	}
	if string(top["records"]) != "[]" || string(top["definitions"]) != "[]" ||
		string(top["pending_gap"]) != "null" || string(top["agent_id"]) != `"agent-01"` {
		t.Errorf("empty batch %v", top)
	}
}

// IF11：pending_gap 逐欄映射暫存缺口；時間點解碼回同一時刻
func TestWireBatchMapping(t *testing.T) {
	sb := store.Batch{StreamEpoch: "e", DroppedTotal: 3, More: true,
		PendingGap: &store.Gap{FromSeq: 1, ToSeq: 3, Count: 3}}
	b := wireBatch("a", sb)
	if b.PendingGap == nil || *b.PendingGap != (Gap{1, 3, 3}) || b.DroppedTotal != 3 || !b.More {
		t.Errorf("mapped %+v", b)
	}
	at := Time(batchT0.Add(7 * time.Millisecond).In(time.FixedZone("x", 8*3600)))
	raw, _ := json.Marshal(at)
	if string(raw) != `"2026-12-16T01:02:00.007Z"` {
		t.Errorf("time = %s", raw)
	}
	var back Time
	if err := json.Unmarshal(raw, &back); err != nil || !time.Time(back).Equal(time.Time(at)) {
		t.Errorf("round trip %v: %v", time.Time(back), err)
	}
}
