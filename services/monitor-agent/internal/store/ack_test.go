package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// ackOK 呼叫 Ack 並比對刪除筆數與 acked_upto。
func ackOK(t *testing.T, d *DB, epoch string, upto, deleted, acked int64) {
	t.Helper()
	got, err := d.Ack(context.Background(), epoch, upto)
	if err != nil {
		t.Fatalf("Ack(%d): %v", upto, err)
	}
	if got != (AckResult{Deleted: deleted, AckedUpto: acked}) {
		t.Errorf("Ack(%d) = %+v, want deleted %d acked %d", upto, got, deleted, acked)
	}
}

// T01-TC56：ACK 依世代、已確認、已交出的順序判斷，重開後重送冪等，定義只在非生效且無引用時刪除。
func TestAckOrderAndRelease(t *testing.T) {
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
	appendN(t, d, 4)
	for range 2 {
		if _, err := d.Append(ctx, okResult().withDef("v2")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.FetchBatch(ctx, 6); err != nil {
		t.Fatal(err)
	}
	epoch := streamEpoch(t, d)

	// 步驟 1：錯世代先擋，即使 upto 也超出已交出邊界
	if _, err := d.Ack(ctx, "00000000000000000000000000000000", 99); codeOf(err) != CodeEpochMismatch {
		t.Errorf("wrong epoch = %v, want %s", err, CodeEpochMismatch)
	}
	if n := queryInt(t, d, `SELECT count(*) FROM results`); n != 6 {
		t.Errorf("results = %d, want 6", n)
	}

	// 步驟 2：v1 已非生效，但仍被結果引用而保留
	if err := d.SetActive(ctx, []string{"v2"}); err != nil {
		t.Fatal(err)
	}
	if n := defCount(t, d, "v1"); n != 1 {
		t.Errorf("v1 defs = %d, want 1", n)
	}

	// 步驟 3：確認 v1 的四筆後，v1 定義同交易釋放
	ackOK(t, d, epoch, 4, 4, 4)
	if v1, v2 := defCount(t, d, "v1"), defCount(t, d, "v2"); v1 != 0 || v2 != 1 {
		t.Errorf("defs v1 %d v2 %d, want 0 1", v1, v2)
	}
	if u := d.Usage(); u.Records != 2 || u.PendingGapCount != 0 {
		t.Errorf("usage records %d gap %d", u.Records, u.PendingGapCount)
	}

	// 步驟 4：重開後已交出邊界回到 acked_upto；重送冪等，超出者被擋
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if d, err = Open(cfg); err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	ackOK(t, d, epoch, 4, 0, 4)
	if _, err := d.Ack(ctx, epoch, 5); codeOf(err) != CodeAckBeyondDelivered {
		t.Errorf("Ack(5) after reopen = %v, want %s", err, CodeAckBeyondDelivered)
	}
	if n := queryInt(t, d, `SELECT count(*) FROM results`); n != 2 {
		t.Errorf("results = %d, want 2", n)
	}
}

// T01-TC55 步驟 3：以保留上限丟掉 1～3 並取批到 10 後，超出已交出邊界被擋，確認到 10 刪除殘存 7 筆。
func TestAckAfterGap(t *testing.T) {
	d, _ := openNew(t, t0)
	saveV1(t, d)
	ctx := context.Background()
	for range 3 {
		if _, err := d.Append(ctx, observedAt(t0.Add(-2*time.Hour), "old")); err != nil {
			t.Fatal(err)
		}
	}
	appendN(t, d, 7)
	if u := d.Usage(); u.DroppedTotal != 3 || u.PendingGapCount != 3 {
		t.Fatalf("setup: dropped %d gap %d", u.DroppedTotal, u.PendingGapCount)
	}
	if _, err := d.FetchBatch(ctx, 100); err != nil {
		t.Fatal(err)
	}
	epoch := streamEpoch(t, d)

	if _, err := d.Ack(ctx, epoch, 11); codeOf(err) != CodeAckBeyondDelivered {
		t.Errorf("Ack(11) = %v, want %s", err, CodeAckBeyondDelivered)
	}
	ackOK(t, d, epoch, 10, 7, 10)
	if u := d.Usage(); u.Records != 0 || u.PendingGapCount != 0 || u.DroppedTotal != 3 {
		t.Errorf("usage after ack: %+v", u)
	}
}

// upto < 1 回 invalid_ack，已取消的 ctx 回 canceled；都不刪資料、不前移 acked_upto、不計寫入失敗。
func TestAckRejects(t *testing.T) {
	d, _ := openNew(t, t0)
	saveV1(t, d)
	appendN(t, d, 2)
	ctx := context.Background()
	if _, err := d.FetchBatch(ctx, 10); err != nil {
		t.Fatal(err)
	}
	epoch := streamEpoch(t, d)
	if _, err := d.Ack(ctx, epoch, 0); codeOf(err) != CodeInvalidAck {
		t.Errorf("Ack(0) = %v, want %s", err, CodeInvalidAck)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := d.Ack(canceled, epoch, 2); codeOf(err) != CodeCanceled {
		t.Errorf("canceled = %v, want %s", err, CodeCanceled)
	}
	if n, a := queryInt(t, d, `SELECT count(*) FROM results`), queryInt(t, d, `SELECT acked_upto FROM stream`); n != 2 || a != 0 {
		t.Errorf("results %d acked_upto %d, want 2 0", n, a)
	}
	if u := d.Usage(); !u.LastWriteOK || u.WriteFailures != 0 {
		t.Errorf("usage ok=%v failures=%d", u.LastWriteOK, u.WriteFailures)
	}
}

// T01-TC58 步驟 3（取批／ACK 混合）：寫入、取批、部分確認、換版與保留丟舊交錯後，計數與檔內一致。
func TestUsageWithFetchAndAck(t *testing.T) {
	now := t0
	d := openLimited(t, filepath.Join(t.TempDir(), "state"), 16<<20, 3600, &now)
	defer d.Close()
	saveV1(t, d)
	ctx := context.Background()
	if err := d.SaveDefinitions(ctx, "v2", []DefinitionItem{{ItemID: "a", Body: []byte("A2")}}); err != nil {
		t.Fatal(err)
	}
	for i := range 6 {
		if _, err := d.Append(ctx, observedAt(now.Add(time.Duration(i)*time.Minute), "1")); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.FetchBatch(ctx, 4); err != nil {
		t.Fatal(err)
	}
	ackOK(t, d, streamEpoch(t, d), 2, 2, 2)
	checkInvariants(t, d, map[string]bool{"v1": true, "v2": true})

	if err := d.SetActive(ctx, []string{"v2"}); err != nil {
		t.Fatal(err)
	}
	now = t0.Add(65 * time.Minute) // seq 3～5 過期，未經 ACK 被丟成缺口
	if _, err := d.Append(ctx, observedAt(now, "1").withDef("v2")); err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, d, map[string]bool{"v2": true})
	if u := d.Usage(); u.PendingGapCount != 3 || u.Records != 2 {
		t.Errorf("gap %d records %d, want 3 2", u.PendingGapCount, u.Records)
	}

	b, err := d.FetchBatch(ctx, 1)
	if err != nil {
		t.Fatal(err)
	}
	ackOK(t, d, b.StreamEpoch, 6, 1, 6)
	checkInvariants(t, d, map[string]bool{"v2": true})
	if n := defCount(t, d, "v1"); n != 0 {
		t.Errorf("v1 defs = %d, want released", n)
	}
}
