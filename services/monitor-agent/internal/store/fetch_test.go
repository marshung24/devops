package store

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// appendN 以 okResult 寫入 n 筆（引用 v1），slot_at 逐筆加一秒。
func appendN(t *testing.T, d *DB, n int) {
	t.Helper()
	for i := range n {
		r := okResult()
		r.SlotAt = t0.Add(time.Duration(i) * time.Second)
		if _, err := d.Append(context.Background(), r); err != nil {
			t.Fatalf("Append %d: %v", i, err)
		}
	}
}

func seqs(b Batch) []int64 {
	s := make([]int64, len(b.Records))
	for i, r := range b.Records {
		s[i] = r.Seq
	}
	return s
}

// T01-TC55 步驟 1、2：缺口、more 與已交出邊界依序號計算，同狀態重複取批結果相同、不刪資料。
// 丟舊由 WI25 實作，此處以 SQL 造出丟掉 1～3 後的檔案狀態。
func TestFetchBatchGapAndMore(t *testing.T) {
	d, _ := openNew(t, t0)
	saveV1(t, d)
	appendN(t, d, 10)
	if _, err := d.db.Exec(`DELETE FROM results WHERE seq <= 3; UPDATE stream SET dropped_total = 3`); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	b1, err := d.FetchBatch(ctx, 5)
	if err != nil {
		t.Fatal(err)
	}
	b2, err := d.FetchBatch(ctx, 5)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(b1, b2) {
		t.Errorf("repeated fetch differs:\n%+v\n%+v", b1, b2)
	}
	if got := seqs(b1); !reflect.DeepEqual(got, []int64{4, 5, 6, 7, 8}) {
		t.Errorf("seqs = %v", got)
	}
	if b1.PendingGap == nil || *b1.PendingGap != (Gap{FromSeq: 1, ToSeq: 3, Count: 3}) || !b1.More || b1.DroppedTotal != 3 {
		t.Errorf("gap %+v, more %v, dropped %d", b1.PendingGap, b1.More, b1.DroppedTotal)
	}
	if got := d.delivered.Load(); got != 8 {
		t.Errorf("delivered = %d, want 8", got)
	}

	b3, err := d.FetchBatch(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	if got := seqs(b3); !reflect.DeepEqual(got, []int64{4, 5, 6, 7, 8, 9, 10}) || b3.More {
		t.Errorf("seqs = %v, more %v", got, b3.More)
	}
	if got := d.delivered.Load(); got != 10 {
		t.Errorf("delivered = %d, want 10", got)
	}
	if n := queryInt(t, d, `SELECT count(*) FROM results`); n != 7 {
		t.Errorf("results = %d, want 7 (fetch must not delete)", n)
	}
}

// 取批交出完整紀錄與所引兩版定義（去重）；重開後取得同一批、身分相同，已交出邊界回到 acked_upto。
func TestFetchBatchRecordsAndReopen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	cfg := Config{StateDir: dir, AgentID: "a1", MaxBytes: 16 << 20, MaxAgeSeconds: 3600,
		Now: func() time.Time { return t0 }}
	d, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	saveV1(t, d)
	if err := d.SaveDefinitions(ctx, "v2", []DefinitionItem{{ItemID: "a", Body: []byte(`{"a":2}`)}}); err != nil {
		t.Fatal(err)
	}
	appendN(t, d, 2)
	skip := Result{ItemID: "a", DefVersion: "v2", SlotAt: t0, ObservedAt: t0, Status: StatusSkipped, SkipReason: SkipPreviousRunning}
	if _, err := d.Append(ctx, skip); err != nil {
		t.Fatal(err)
	}
	fail := Result{ItemID: "a", DefVersion: "v2", SlotAt: t0, ObservedAt: t0, Status: StatusTimeout,
		DurationMS: ptr(int64(5000)), ErrorSummary: ptr("deadline")}
	if _, err := d.Append(ctx, fail); err != nil {
		t.Fatal(err)
	}

	b, err := d.FetchBatch(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	epoch := streamEpoch(t, d)
	want := []Record{
		{Identity{"a1", epoch, 1}, Result{ItemID: "a", DefVersion: "v1", SlotAt: t0, ObservedAt: t0.Add(time.Millisecond),
			Status: StatusSuccess, DurationMS: ptr(int64(3)), Values: ptr(okValues)}},
		{Identity{"a1", epoch, 2}, Result{ItemID: "a", DefVersion: "v1", SlotAt: t0.Add(time.Second), ObservedAt: t0.Add(time.Millisecond),
			Status: StatusSuccess, DurationMS: ptr(int64(3)), Values: ptr(okValues)}},
		{Identity{"a1", epoch, 3}, skip},
		{Identity{"a1", epoch, 4}, fail},
	}
	if !reflect.DeepEqual(b.Records, want) {
		t.Errorf("records:\n got %+v\nwant %+v", b.Records, want)
	}
	wantDefs := []Definition{
		{"v1", DefinitionItem{ItemID: "a", Body: []byte(`{"a":1}`)}},
		{"v2", DefinitionItem{ItemID: "a", Body: []byte(`{"a":2}`)}},
	}
	if b.StreamEpoch != epoch || b.PendingGap != nil || b.More || !reflect.DeepEqual(b.Definitions, wantDefs) {
		t.Errorf("batch = %+v", b)
	}
	// limit 只涵蓋 v1 紀錄時，只附 v1 定義
	b2, err := d.FetchBatch(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(b2.Definitions, wantDefs[:1]) || !b2.More {
		t.Errorf("limit 2: defs %+v, more %v", b2.Definitions, b2.More)
	}

	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if got := d.delivered.Load(); got != 0 {
		t.Errorf("delivered after reopen = %d, want acked_upto 0", got)
	}
	again, err := d.FetchBatch(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(again, b) {
		t.Errorf("after reopen:\n got %+v\nwant %+v", again, b)
	}
}

// 表空時以 next_seq 為頭：全部被丟時只交出缺口，已交出邊界推進到缺口終點；無資料無缺口時為空批。
func TestFetchBatchEmpty(t *testing.T) {
	d, _ := openNew(t, time.Now())
	ctx := context.Background()
	b, err := d.FetchBatch(ctx, 300)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Records) != 0 || len(b.Definitions) != 0 || b.PendingGap != nil || b.More || d.delivered.Load() != 0 {
		t.Errorf("empty store: %+v, delivered %d", b, d.delivered.Load())
	}

	saveV1(t, d)
	appendN(t, d, 3)
	if _, err := d.db.Exec(`DELETE FROM results; UPDATE stream SET dropped_total = 3`); err != nil {
		t.Fatal(err)
	}
	b, err = d.FetchBatch(ctx, 300)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Records) != 0 || b.PendingGap == nil || *b.PendingGap != (Gap{1, 3, 3}) || b.More || d.delivered.Load() != 3 {
		t.Errorf("all dropped: %+v gap %+v, delivered %d", b, b.PendingGap, d.delivered.Load())
	}
}

// limit < 1 回 invalid_limit；已取消的 ctx 回 canceled；兩者都不推進已交出邊界。
func TestFetchBatchErrors(t *testing.T) {
	d, _ := openNew(t, time.Now())
	saveV1(t, d)
	appendN(t, d, 2)
	if _, err := d.FetchBatch(context.Background(), 0); codeOf(err) != CodeInvalidLimit {
		t.Errorf("limit 0 = %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := d.FetchBatch(ctx, 5); codeOf(err) != CodeCanceled {
		t.Errorf("canceled = %v", err)
	}
	if got := d.delivered.Load(); got != 0 {
		t.Errorf("delivered = %d, want 0", got)
	}
}
