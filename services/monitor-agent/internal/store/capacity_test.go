package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// openLimited 以可推進的時鐘與指定上限開暫存；回傳的 now 指標可在測試中改寫。
func openLimited(t *testing.T, dir string, maxBytes, maxAge int64, now *time.Time) *DB {
	t.Helper()
	d, err := Open(Config{StateDir: dir, AgentID: "a1", MaxBytes: maxBytes, MaxAgeSeconds: maxAge,
		Now: func() time.Time { return *now }})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return d
}

// usedNow 以暫存自己的連線量提交後的已用頁位元組。
func usedNow(t *testing.T, d *DB) int64 {
	t.Helper()
	return (queryInt(t, d, `PRAGMA page_count`) - queryInt(t, d, `PRAGMA freelist_count`)) * queryInt(t, d, `PRAGMA page_size`)
}

// observedAt 是引用 (v1, a) 且觀測時刻為 at 的 success 結果；values 原文取 value
func observedAt(at time.Time, value string) Result {
	r := okResult()
	r.ObservedAt = at
	r.Values = &value
	return r
}

// T01-TC57：保留上限只刪連續過期的前綴，容量超限時從最舊丟起，容不下定義時整個交易回捲。
func TestEnforceLimits(t *testing.T) {
	const maxBytes = 1 << 20
	dir := filepath.Join(t.TempDir(), "state")
	now := t0
	d := openLimited(t, dir, maxBytes, 3600, &now)
	defer func() { d.Close() }()
	saveV1(t, d)
	ctx := context.Background()

	// 步驟 1：第 4 筆雖過期但不在前綴，只刪前兩筆
	for _, at := range []time.Time{t0.Add(-50 * time.Minute), t0.Add(-50 * time.Minute), t0, t0.Add(-50 * time.Minute)} {
		if _, err := d.Append(ctx, observedAt(at, "1")); err != nil {
			t.Fatal(err)
		}
	}
	now = t0.Add(20 * time.Minute)
	if _, err := d.Append(ctx, observedAt(now, "1")); err != nil {
		t.Fatal(err)
	}
	if got := queryInt(t, d, `SELECT min(seq) FROM results`); got != 3 {
		t.Errorf("head = %d, want 3", got)
	}
	if got := queryInt(t, d, `SELECT dropped_total FROM stream`); got != 2 {
		t.Errorf("dropped_total = %d, want 2", got)
	}

	// 步驟 2：持續寫 4 KiB 結果直到發生容量丟舊；每次提交後不超限、序號連續
	big := strings.Repeat("x", 4<<10)
	for i := 0; queryInt(t, d, `SELECT dropped_total FROM stream`) < 20; i++ {
		if i > 2000 {
			t.Fatal("capacity limit never dropped records")
		}
		if _, err := d.Append(ctx, observedAt(now, big)); err != nil {
			t.Fatal(err)
		}
		if used := usedNow(t, d); used > maxBytes {
			t.Fatalf("append %d: used %d > %d", i, used, maxBytes)
		}
		span := queryInt(t, d, `SELECT max(seq) - min(seq) + 1 FROM results`)
		if n := queryInt(t, d, `SELECT count(*) FROM results`); n != span {
			t.Fatalf("append %d: %d records over span %d", i, n, span)
		}
	}

	// 步驟 3：定義總量超過 max_bytes，回 capacity_exceeded 且已丟的結果一併還原
	records := queryInt(t, d, `SELECT count(*) FROM results`)
	dropped := queryInt(t, d, `SELECT dropped_total FROM stream`)
	defs := queryInt(t, d, `SELECT count(*) FROM definitions`)
	huge := []DefinitionItem{
		{ItemID: "h1", Body: []byte(strings.Repeat("d", 600<<10))},
		{ItemID: "h2", Body: []byte(strings.Repeat("e", 600<<10))},
	}
	if err := d.SaveDefinitions(ctx, "v2", huge); codeOf(err) != CodeCapacityExceeded {
		t.Fatalf("SaveDefinitions = %v, want %s", err, CodeCapacityExceeded)
	}
	if got := queryInt(t, d, `SELECT count(*) FROM results`); got != records {
		t.Errorf("records = %d, want %d", got, records)
	}
	if got := queryInt(t, d, `SELECT dropped_total FROM stream`); got != dropped {
		t.Errorf("dropped_total = %d, want %d", got, dropped)
	}
	if got := queryInt(t, d, `SELECT count(*) FROM definitions`); got != defs {
		t.Errorf("definitions = %d, want %d", got, defs)
	}
	if _, ok := d.active.m["v2"]; ok {
		t.Error("v2 left in active set")
	}

	// 步驟 4：調低上限重開即收回
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	d = openLimited(t, dir, 512<<10, 3600, &now)
	if used := usedNow(t, d); used > 512<<10 {
		t.Errorf("reopen used %d > %d", used, 512<<10)
	}
	if u := d.Usage(); u.UsedBytes != usedNow(t, d) || u.MaxBytes != 512<<10 {
		t.Errorf("Usage used %d max %d, want %d, %d", u.UsedBytes, u.MaxBytes, usedNow(t, d), 512<<10)
	}
}

// schema 本身就超過 max_bytes 時開啟回 capacity_exceeded。
func TestOpenCapacityExceeded(t *testing.T) {
	now := t0
	_, err := Open(Config{StateDir: filepath.Join(t.TempDir(), "state"), MaxBytes: 1, MaxAgeSeconds: 3600,
		Now: func() time.Time { return now }})
	if codeOf(err) != CodeCapacityExceeded {
		t.Fatalf("Open = %v, want %s", err, CodeCapacityExceeded)
	}
}
