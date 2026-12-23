package store

import (
	"context"
	"sync"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 16, 1, 2, 0, 0, time.UTC)

func ptr[T any](v T) *T { return &v }

// okValues 是單欄成功的 values 原文
const okValues = `{"value":{"status":"success","value":"42"}}`

// okResult 是引用 (v1, a) 的合法 success 結果。
func okResult() Result {
	return Result{ItemID: "a", DefVersion: "v1", SlotAt: t0, ObservedAt: t0.Add(1500 * time.Microsecond),
		Status: StatusSuccess, DurationMS: ptr(int64(3)), Values: ptr(okValues)}
}

func saveV1(t *testing.T, d *DB) {
	t.Helper()
	if err := d.SaveDefinitions(context.Background(), "v1", []DefinitionItem{{ItemID: "a", Body: []byte(`{"a":1}`)}}); err != nil {
		t.Fatalf("SaveDefinitions: %v", err)
	}
}

// T01-TC54：取消、缺定義與違反條件式的寫入都不耗用序號。
func TestAppendFailuresKeepSeq(t *testing.T) {
	d, _ := openNew(t, t0)
	saveV1(t, d)
	ctx := context.Background()

	id1, err := d.Append(ctx, okResult())
	if err != nil {
		t.Fatalf("Append #1: %v", err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := d.Append(canceled, okResult()); codeOf(err) != CodeCanceled {
		t.Errorf("canceled ctx = %v, want %s", err, CodeCanceled)
	}
	missing := okResult()
	missing.DefVersion = "v9"
	if _, err := d.Append(ctx, missing); codeOf(err) != CodeDefinitionMissing {
		t.Errorf("missing def = %v, want %s", err, CodeDefinitionMissing)
	}
	bad := Result{ItemID: "a", DefVersion: "v1", SlotAt: t0, ObservedAt: t0,
		Status: StatusSkipped, SkipReason: SkipPreviousRunning, DurationMS: ptr(int64(1))}
	if _, err := d.Append(ctx, bad); codeOf(err) != CodeInvalidResult {
		t.Errorf("skipped with duration = %v, want %s", err, CodeInvalidResult)
	}
	id2, err := d.Append(ctx, okResult())
	if err != nil {
		t.Fatalf("Append #2: %v", err)
	}

	if id1.Seq != 1 || id2.Seq != 2 {
		t.Errorf("seq = %d, %d, want 1, 2", id1.Seq, id2.Seq)
	}
	if n := queryInt(t, d, `SELECT count(*) FROM results`); n != 2 {
		t.Errorf("results = %d, want 2", n)
	}
	if n := queryInt(t, d, `SELECT next_seq FROM stream`); n != 3 {
		t.Errorf("next_seq = %d, want 3", n)
	}
}

// 身分取自設定與 stream 列；時間截到毫秒、values 原樣、可空欄以 NULL 保存。
func TestAppendStoresRecord(t *testing.T) {
	d, _ := openNew(t, t0)
	saveV1(t, d)
	ctx := context.Background()

	id, err := d.Append(ctx, okResult())
	if err != nil {
		t.Fatal(err)
	}
	if id.AgentID != "a1" || id.StreamEpoch != streamEpoch(t, d) || id.Seq != 1 {
		t.Errorf("identity = %+v", id)
	}
	var agent, value string
	var slot, observed int64
	err = d.db.QueryRow(`SELECT agent_id, slot_at, observed_at, "values" FROM results WHERE seq = 1`).Scan(&agent, &slot, &observed, &value)
	if err != nil {
		t.Fatal(err)
	}
	if agent != "a1" || slot != t0.UnixMilli() || observed != t0.UnixMilli()+1 || value != okValues {
		t.Errorf("row = %s %d %d %s", agent, slot, observed, value)
	}

	skip := Result{ItemID: "a", DefVersion: "v1", SlotAt: t0, ObservedAt: t0,
		Status: StatusSkipped, SkipReason: SkipQueueExpired}
	if _, err := d.Append(ctx, skip); err != nil {
		t.Fatalf("skipped: %v", err)
	}
	if n := queryInt(t, d, `SELECT count(*) FROM results WHERE seq = 2 AND duration_ms IS NULL
		AND "values" IS NULL AND error_summary IS NULL AND skip_reason = 'queue_expired'`); n != 1 {
		t.Error("skipped row not stored with NULLs")
	}
}

// 代碼不合法、必填欄缺漏與各條件式規則都在進交易前回 invalid_result。
func TestAppendValidation(t *testing.T) {
	d, _ := openNew(t, t0)
	saveV1(t, d)
	cases := map[string]func(r *Result){
		"unknown status":         func(r *Result) { r.Status = "ok" },
		"unknown skip_reason":    func(r *Result) { r.Status, r.SkipReason, r.DurationMS, r.Values = StatusSkipped, "busy", nil, nil },
		"reason on non-skipped":  func(r *Result) { r.SkipReason = SkipPreviousRunning },
		"executed w/o duration":  func(r *Result) { r.DurationMS = nil },
		"negative duration":      func(r *Result) { r.DurationMS = ptr(int64(-1)) },
		"success without values": func(r *Result) { r.Values = nil },
		"partial without values": func(r *Result) { r.Status, r.Values = StatusPartial, nil },
		"values on failure":      func(r *Result) { r.Status = StatusUnsupported },
		"summary on success":     func(r *Result) { r.ErrorSummary = ptr("x") },
		"summary on partial":     func(r *Result) { r.Status, r.ErrorSummary = StatusPartial, ptr("x") },
		"missing item_id":        func(r *Result) { r.ItemID = "" },
		"missing def_version":    func(r *Result) { r.DefVersion = "" },
		"missing slot_at":        func(r *Result) { r.SlotAt = time.Time{} },
		"missing observed_at":    func(r *Result) { r.ObservedAt = time.Time{} },
		"skipped without reason": func(r *Result) { r.Status, r.DurationMS, r.Values = StatusSkipped, nil, nil },
	}
	for name, mut := range cases {
		r := okResult()
		mut(&r)
		if _, err := d.Append(context.Background(), r); codeOf(err) != CodeInvalidResult {
			t.Errorf("%s = %v, want %s", name, err, CodeInvalidResult)
		}
	}
	// 失敗類狀態可帶錯誤摘要（含 unsupported、no_baseline）
	for _, s := range []string{StatusTimeout, StatusNonzeroExit, StatusStartFailed, StatusTypeMismatch,
		StatusOutputTooLarge, StatusModuleError, StatusUnsupported, StatusNoBaseline} {
		r := okResult()
		r.Status, r.Values, r.ErrorSummary = s, nil, ptr("why")
		if _, err := d.Append(context.Background(), r); err != nil {
			t.Errorf("%s rejected: %v", s, err)
		}
	}
	// partial 帶 values、不帶 error_summary
	r := okResult()
	r.Status = StatusPartial
	if _, err := d.Append(context.Background(), r); err != nil {
		t.Errorf("partial rejected: %v", err)
	}
	if n := queryInt(t, d, `SELECT next_seq FROM stream`); n != 10 {
		t.Errorf("next_seq = %d, want 10", n)
	}
}

// 並行寫入在套件內排隊：序號 1..n 各配一次、無空洞。
func TestAppendConcurrent(t *testing.T) {
	d, _ := openNew(t, t0)
	saveV1(t, d)
	const n = 50
	seqs := make(chan int64, n)
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			id, err := d.Append(context.Background(), okResult())
			if err != nil {
				t.Error(err)
				return
			}
			seqs <- id.Seq
		})
	}
	wg.Wait()
	close(seqs)
	seen := map[int64]bool{}
	for s := range seqs {
		seen[s] = true
	}
	for s := int64(1); s <= n; s++ {
		if !seen[s] {
			t.Errorf("seq %d not assigned", s)
		}
	}
}
