package store

import (
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"
)

// openNew 在 t.TempDir() 下的新 state_dir 開一個新暫存，測試結束時關閉。
func openNew(t *testing.T, now time.Time) (*DB, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "state")
	d, err := Open(Config{StateDir: dir, AgentID: "a1", MaxBytes: 16 << 20, MaxAgeSeconds: 3600,
		Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { d.Close() })
	return d, dir
}

// queryInt 以暫存自己的連線查單一整數，避免同程序另開檔案描述子釋放 POSIX 鎖。
func queryInt(t *testing.T, d *DB, q string) int64 {
	t.Helper()
	var v int64
	if err := d.db.QueryRow(q).Scan(&v); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return v
}

func streamEpoch(t *testing.T, d *DB) string {
	t.Helper()
	var e string
	if err := d.db.QueryRow(`SELECT stream_epoch FROM stream WHERE id = 1`).Scan(&e); err != nil {
		t.Fatalf("stream: %v", err)
	}
	return e
}

// 新建檔：目錄與檔案權限、schema 版本、stream 初值與連線 PRAGMA 都符合規格。
func TestOpenCreatesNewStore(t *testing.T) {
	now := time.Date(2026, 12, 16, 1, 2, 3, 456789000, time.UTC)
	d, dir := openNew(t, now)

	for path, want := range map[string]os.FileMode{dir: 0o700, filepath.Join(dir, FileName): 0o600} {
		fi, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != want {
			t.Errorf("%s perm = %o, want %o", path, got, want)
		}
	}
	if v := queryInt(t, d, `PRAGMA user_version`); v != CurrentSchema {
		t.Errorf("user_version = %d, want %d", v, CurrentSchema)
	}
	if e := streamEpoch(t, d); !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(e) {
		t.Errorf("stream_epoch = %q, want 32 lowercase hex", e)
	}
	checks := map[string]int64{
		`SELECT next_seq FROM stream`:      1,
		`SELECT acked_upto FROM stream`:    0,
		`SELECT dropped_total FROM stream`: 0,
		`SELECT created_at FROM stream`:    now.UnixMilli(),
		`SELECT count(*) FROM stream`:      1,
		`PRAGMA synchronous`:               2, // FULL
		`PRAGMA foreign_keys`:              1,
		`PRAGMA auto_vacuum`:               0, // NONE
		`PRAGMA busy_timeout`:              5000,
		`PRAGMA journal_size_limit`:        8388608,
		`SELECT count(*) FROM definitions`: 0,
		`SELECT count(*) FROM results`:     0,
	}
	for q, want := range checks {
		if got := queryInt(t, d, q); got != want {
			t.Errorf("%s = %d, want %d", q, got, want)
		}
	}
	var mode string
	if err := d.db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Errorf("journal_mode = %q (%v), want wal", mode, err)
	}
}

// 世代只在建新檔時產生：重開沿用原世代，另建新檔得到不同世代。
func TestEpochOnlyOnCreate(t *testing.T) {
	d, dir := openNew(t, time.Now())
	e1 := streamEpoch(t, d)
	if err := d.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(dir, FileName+"-wal")); err == nil && fi.Size() != 0 {
		t.Errorf("WAL not truncated after Close: %d bytes", fi.Size())
	}

	d2, err := Open(Config{StateDir: dir, AgentID: "a1", MaxBytes: 16 << 20, MaxAgeSeconds: 3600})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer d2.Close()
	if e := streamEpoch(t, d2); e != e1 {
		t.Errorf("reopen epoch = %s, want %s", e, e1)
	}
	if n := queryInt(t, d2, `SELECT count(*) FROM stream`); n != 1 {
		t.Errorf("stream rows = %d, want 1", n)
	}

	d3, _ := openNew(t, time.Now())
	if e := streamEpoch(t, d3); e == e1 {
		t.Errorf("new store reused epoch %s", e)
	}
}

// schema 的 CHECK 與外鍵擋下違反條件式規則或缺定義的結果。
func TestSchemaRejectsInvalidResults(t *testing.T) {
	d, _ := openNew(t, time.Now())
	if _, err := d.db.Exec(`INSERT INTO definitions VALUES ('v1', 'a', x'7b7d', 0)`); err != nil {
		t.Fatal(err)
	}
	const ins = `INSERT INTO results (seq, agent_id, item_id, def_version, slot_at, observed_at,
		status, skip_reason, duration_ms, "values", error_summary) VALUES (?, 'a1', ?, 'v1', 0, 0, ?, ?, ?, ?, ?)`
	valid := []struct {
		name                           string
		item, status                   string
		skip, dur, value, errorSummary any
	}{
		{"success", "a", "success", nil, 5, "{}", nil},
		{"partial", "a", "partial", nil, 5, "{}", nil},
		{"skipped", "a", "skipped", "previous_running", nil, nil, nil},
		{"timeout with summary", "a", "timeout", nil, 100, nil, "killed"},
	}
	for i, c := range valid {
		if _, err := d.db.Exec(ins, i+1, c.item, c.status, c.skip, c.dur, c.value, c.errorSummary); err != nil {
			t.Errorf("%s rejected: %v", c.name, err)
		}
	}
	invalid := []struct {
		name                           string
		item, status                   string
		skip, dur, value, errorSummary any
	}{
		{"skipped without reason", "a", "skipped", nil, nil, nil, nil},
		{"skipped with duration", "a", "skipped", "queue_expired", 3, nil, nil},
		{"executed without duration", "a", "timeout", nil, nil, nil, nil},
		{"reason on non-skipped", "a", "timeout", "previous_running", 3, nil, nil},
		{"success without values", "a", "success", nil, 3, nil, nil},
		{"partial without values", "a", "partial", nil, 3, nil, nil},
		{"values on failure", "a", "module_error", nil, 3, "{}", nil},
		{"summary on success", "a", "success", nil, 3, "{}", "x"},
		{"summary on partial", "a", "partial", nil, 3, "{}", "x"},
		{"negative duration", "a", "timeout", nil, -1, nil, nil},
		{"missing definition", "b", "timeout", nil, 3, nil, nil},
	}
	for i, c := range invalid {
		if _, err := d.db.Exec(ins, 100+i, c.item, c.status, c.skip, c.dur, c.value, c.errorSummary); err == nil {
			t.Errorf("%s accepted", c.name)
		}
	}
	if _, err := d.db.Exec(ins, 0, "a", "timeout", nil, 3, nil, nil); err == nil {
		t.Error("seq 0 accepted")
	}
}

// 既有檔不是 SQLite 資料庫時回 store_corrupt，且不改動該檔。
func TestOpenNotADatabase(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	junk := []byte("this is definitely not an sqlite database file, just some plain text padding.....")
	if err := os.WriteFile(path, junk, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Open(Config{StateDir: dir})
	if code := codeOf(err); code != CodeCorrupt {
		t.Fatalf("Open = %v, want %s", err, CodeCorrupt)
	}
	if got, _ := os.ReadFile(path); string(got) != string(junk) {
		t.Error("file modified")
	}
}

// state_dir 無法建立時回 store_unavailable。
func TestOpenUnavailable(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(parent, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Open(Config{StateDir: filepath.Join(parent, "state")})
	if code := codeOf(err); code != CodeUnavailable {
		t.Fatalf("Open = %v, want %s", err, CodeUnavailable)
	}
}

func codeOf(err error) Code {
	var se *Error
	if errors.As(err, &se) {
		return se.Code
	}
	return ""
}
