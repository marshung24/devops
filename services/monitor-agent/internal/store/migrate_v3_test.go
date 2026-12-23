//go:build storetest_v3

package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"
)

// v2Store 以 v2 schema 造一份含 5 筆結果、acked_upto＝2 的已關閉暫存，回傳 state_dir。
// v3 建置下 Open 會直接升到 v3，因此先開後把檔案改回 v2 樣貌（去掉 v3 欄、user_version＝2）。
func v2Store(t *testing.T) string {
	t.Helper()
	dir := closedStore(t)
	stmts := []string{
		`ALTER TABLE results DROP COLUMN v3_note`,
		`PRAGMA user_version = 2`,
		`INSERT INTO definitions VALUES ('dv1', 'cpu', x'7b7d', 0)`,
		`UPDATE stream SET next_seq = 8, acked_upto = 2, dropped_total = 1`,
	}
	for seq := 3; seq <= 7; seq++ {
		stmts = append(stmts, fmt.Sprintf(`INSERT INTO results (seq, agent_id, item_id, def_version,
			slot_at, observed_at, status, duration_ms, "values") VALUES (%d, 'a1', 'cpu', 'dv1', %d, %d, 'success', 3, '{"value":{"status":"success","value":"%d.5"}}')`,
			seq, seq*1000, seq*1000+7, seq))
	}
	rawExec(t, dir, stmts...)
	return dir
}

// snapshot 讀出 stream 四欄與 results 的 v2 欄位，供遷移前後比對；呼叫時暫存須未開啟。
func snapshot(t *testing.T, dir string) (version int64, stream [4]any, rows [][]any) {
	t.Helper()
	d := rawOpen(t, dir)
	defer d.Close()
	if err := d.QueryRow(`PRAGMA user_version`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if err := d.QueryRow(`SELECT stream_epoch, next_seq, acked_upto, dropped_total FROM stream`).
		Scan(&stream[0], &stream[1], &stream[2], &stream[3]); err != nil {
		t.Fatal(err)
	}
	rs, err := d.Query(`SELECT seq, agent_id, item_id, def_version, slot_at, observed_at, status,
		skip_reason, duration_ms, "values", error_summary FROM results ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	for rs.Next() {
		r := make([]any, 11)
		ptrs := make([]any, len(r))
		for i := range r {
			ptrs[i] = &r[i]
		}
		if err := rs.Scan(ptrs...); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, r)
	}
	return version, stream, rows
}

// 逐版遷移保留身分與 stream 欄位；遷移失敗停在原版本（T01-TC59 步驟 1、2）。
func TestMigrateV2ToV3(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		dir := v2Store(t)
		v, stream, rows := snapshot(t, dir)
		if v != 2 || len(rows) != 5 {
			t.Fatalf("fixture: version %d, rows %d", v, len(rows))
		}
		// 時鐘與上限設成不觸發開啟時的丟舊，只觀察遷移
		d, err := Open(Config{StateDir: dir, MaxBytes: 16 << 20, MaxAgeSeconds: 3600,
			Now: func() time.Time { return time.UnixMilli(8000) }})
		if err != nil {
			t.Fatalf("Open: %v", err)
		}
		b, err := d.FetchBatch(context.Background(), 100)
		if err != nil {
			t.Fatalf("FetchBatch: %v", err)
		}
		if err := d.Close(); err != nil {
			t.Fatal(err)
		}
		// 遷移前的列依 v2 欄位順序轉成紀錄，與遷移後取批交出的身分與內容比對
		want := make([]Record, len(rows))
		for i, r := range rows {
			want[i] = Record{
				Identity: Identity{AgentID: r[1].(string), StreamEpoch: stream[0].(string), Seq: r[0].(int64)},
				Result: Result{ItemID: r[2].(string), DefVersion: r[3].(string),
					SlotAt: time.UnixMilli(r[4].(int64)).UTC(), ObservedAt: time.UnixMilli(r[5].(int64)).UTC(),
					Status: r[6].(string), DurationMS: ptr(r[8].(int64)), Values: ptr(r[9].(string))},
			}
		}
		if !reflect.DeepEqual(b.Records, want) || b.StreamEpoch != stream[0] || b.DroppedTotal != stream[3] {
			t.Errorf("batch changed:\n got %+v\nwant %+v (stream %v)", b, want, stream)
		}
		v2, stream2, _ := snapshot(t, dir)
		if v2 != 3 {
			t.Errorf("user_version = %d, want 3", v2)
		}
		if stream2 != stream {
			t.Errorf("stream changed: %v -> %v", stream, stream2)
		}
	})

	t.Run("step fails", func(t *testing.T) {
		dir := v2Store(t)
		v, stream, rows := snapshot(t, dir)
		failV3 = errors.New("injected")
		defer func() { failV3 = nil }()
		_, err := Open(Config{StateDir: dir})
		if code := codeOf(err); code != CodeMigrationFailed {
			t.Fatalf("Open = %v, want %s", err, CodeMigrationFailed)
		}
		v2, stream2, rows2 := snapshot(t, dir)
		if v2 != v || stream2 != stream || !reflect.DeepEqual(rows2, rows) {
			t.Errorf("file not left at v2: version %d, stream %v, rows %v", v2, stream2, rows2)
		}
		d := rawOpen(t, dir)
		defer d.Close()
		var n int
		if err := d.QueryRow(`SELECT count(*) FROM pragma_table_info('results') WHERE name = 'v3_note'`).Scan(&n); err != nil || n != 0 {
			t.Errorf("v3 column left behind: %d %v", n, err)
		}
	})
}
