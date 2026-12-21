package store

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// T01-TC58：暫存交易進行中 Usage 仍立即返回，寫入失敗時計數轉為失敗，計數符合關聯不變量。
func TestUsage(t *testing.T) {
	now := t0
	d := openLimited(t, filepath.Join(t.TempDir(), "state"), 16<<20, 3600, &now)
	defer d.Close()
	saveV1(t, d)
	ctx := context.Background()

	// 步驟 1：Append 停在交易內屏障時 Usage 仍返回
	entered, release := make(chan struct{}), make(chan struct{})
	d.hook = func() error { close(entered); <-release; return nil }
	done := make(chan error)
	go func() { _, err := d.Append(ctx, okResult()); done <- err }()
	<-entered
	got := make(chan UsageStats)
	go func() { got <- d.Usage() }()
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("Usage blocked by open transaction")
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// 步驟 2：IO 錯誤與磁碟滿計入失敗，成功寫入後轉回可寫
	d.hook = func() error { return errors.New("injected io") }
	if _, err := d.Append(ctx, okResult()); codeOf(err) != CodeUnavailable {
		t.Fatalf("Append = %v, want %s", err, CodeUnavailable)
	}
	d.hook = nil
	if u := d.Usage(); u.LastWriteOK || u.WriteFailures != 1 || u.LastError != WriteErrIO {
		t.Errorf("after io error: ok=%v failures=%d error=%q", u.LastWriteOK, u.WriteFailures, u.LastError)
	}
	if _, err := d.db.Exec(`PRAGMA max_page_count = ` + strconv.FormatInt(queryInt(t, d, `PRAGMA page_count`), 10)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Append(ctx, observedAt(now, strings.Repeat("x", 64<<10))); codeOf(err) != CodeUnavailable {
		t.Fatalf("Append on full = %v, want %s", err, CodeUnavailable)
	}
	if u := d.Usage(); u.WriteFailures != 2 || u.LastError != WriteErrDiskFull {
		t.Errorf("after full: failures=%d error=%q", u.WriteFailures, u.LastError)
	}
	if _, err := d.db.Exec(`PRAGMA max_page_count = 1073741823`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Append(ctx, okResult()); err != nil {
		t.Fatal(err)
	}
	if u := d.Usage(); !u.LastWriteOK || u.LastError != "" || u.WriteFailures != 2 {
		t.Errorf("after success: ok=%v failures=%d error=%q", u.LastWriteOK, u.WriteFailures, u.LastError)
	}

	// 步驟 3：混合寫入、換版與保留丟舊後，計數與檔內一致
	if err := d.SaveDefinitions(ctx, "v2", []DefinitionItem{{ItemID: "a", Body: []byte("A2")}}); err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		r := observedAt(now.Add(time.Duration(i)*time.Minute), "1")
		r.DefVersion = "v2"
		if _, err := d.Append(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.SetActive(ctx, []string{"v2"}); err != nil {
		t.Fatal(err)
	}
	now = t0.Add(62 * time.Minute) // v1 結果與前兩筆 v2 結果過期
	if _, err := d.Append(ctx, observedAt(now, "1").withDef("v2")); err != nil {
		t.Fatal(err)
	}
	checkInvariants(t, d, map[string]bool{"v2": true})
	if got := queryInt(t, d, `SELECT count(*) FROM definitions WHERE def_version = 'v1'`); got != 0 {
		t.Errorf("v1 definitions = %d, want released", got)
	}
}

func (r Result) withDef(v string) Result { r.DefVersion = v; return r }

// checkInvariants 以 SQL 查檔對帳 Usage 與 D01-FL25 的關聯不變量。
func checkInvariants(t *testing.T, d *DB, active map[string]bool) {
	t.Helper()
	u := d.Usage()
	count := queryInt(t, d, `SELECT count(*) FROM results`)
	head := queryInt(t, d, `SELECT COALESCE((SELECT min(seq) FROM results), next_seq) FROM stream`)
	acked := queryInt(t, d, `SELECT acked_upto FROM stream`)
	dropped := queryInt(t, d, `SELECT dropped_total FROM stream`)
	if u.Records != count {
		t.Errorf("records = %d, COUNT(*) = %d", u.Records, count)
	}
	if u.PendingGapCount < 0 || u.PendingGapCount != head-acked-1 {
		t.Errorf("pending_gap_count = %d, head %d acked %d", u.PendingGapCount, head, acked)
	}
	if acked >= head {
		t.Errorf("acked_upto %d >= head %d", acked, head)
	}
	if u.DroppedTotal != dropped || dropped < u.PendingGapCount {
		t.Errorf("dropped_total = %d (file %d), pending_gap_count %d", u.DroppedTotal, dropped, u.PendingGapCount)
	}
	if u.UsedBytes != usedNow(t, d) {
		t.Errorf("used_bytes = %d, file %d", u.UsedBytes, usedNow(t, d))
	}
	if u.Records > 0 {
		oldest := queryInt(t, d, `SELECT observed_at FROM results WHERE seq = (SELECT min(seq) FROM results)`)
		if u.OldestObservedAt == nil || u.OldestObservedAt.UnixMilli() != oldest {
			t.Errorf("oldest_observed_at = %v, file %d", u.OldestObservedAt, oldest)
		}
	}
	rows, err := d.db.Query(`SELECT def_version, EXISTS (SELECT 1 FROM results r
		WHERE r.def_version = d.def_version AND r.item_id = d.item_id) FROM definitions d`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var v string
		var used bool
		if err := rows.Scan(&v, &used); err != nil {
			t.Fatal(err)
		}
		if !active[v] && !used {
			t.Errorf("definition %s neither active nor referenced", v)
		}
	}
}
