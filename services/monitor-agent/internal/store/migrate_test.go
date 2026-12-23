package store

import (
	"crypto/sha256"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// rawOpen 在暫存未開啟時以獨立連線開 store.db，用來造出或檢視特定狀態的檔案。
func rawOpen(t *testing.T, dir string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	return db
}

// rawExec 以 rawOpen 的連線依序執行 SQL。
func rawExec(t *testing.T, dir string, stmts ...string) {
	t.Helper()
	db := rawOpen(t, dir)
	defer db.Close()
	for _, q := range stmts {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
}

// closedStore 建一個新暫存後關閉，回傳 state_dir。
func closedStore(t *testing.T) string {
	t.Helper()
	d, dir := openNew(t, time.Now())
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	return dir
}

func fileSum(t *testing.T, path string) [32]byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(b)
}

// 版本高於程式支援時回 schema_too_new，且資料檔內容不變（T01-TC59 步驟 3）。
func TestOpenSchemaTooNew(t *testing.T) {
	dir := closedStore(t)
	rawExec(t, dir, `PRAGMA user_version = 99`)
	path := filepath.Join(dir, FileName)
	before := fileSum(t, path)

	_, err := Open(Config{StateDir: dir})
	if code := codeOf(err); code != CodeSchemaTooNew {
		t.Fatalf("Open = %v, want %s", err, CodeSchemaTooNew)
	}
	if fileSum(t, path) != before {
		t.Error("file modified")
	}
}

// 第二期版本產生的 v1 暫存檔（testdata/v1-store.db）回 schema_too_old、訊息說明處置，且資料檔內容不變。
func TestOpenSchemaTooOld(t *testing.T) {
	src, err := os.ReadFile("testdata/v1-store.db")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, src, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Open(Config{StateDir: dir})
	if code := codeOf(err); code != CodeSchemaTooOld {
		t.Fatalf("Open = %v, want %s", err, CodeSchemaTooOld)
	}
	if !strings.Contains(err.Error(), "刪除狀態目錄後重啟") {
		t.Errorf("error lacks remedy: %v", err)
	}
	if b, _ := os.ReadFile(path); sha256.Sum256(b) != sha256.Sum256(src) {
		t.Error("file modified")
	}
}

// 既有檔缺 stream 列或 stream 表（含建檔中斷留下的 0 bytes 檔）時回 store_corrupt，不重建。
func TestOpenStreamMissing(t *testing.T) {
	rowless := closedStore(t)
	rawExec(t, rowless, `DELETE FROM stream`)
	empty := t.TempDir()
	if err := os.WriteFile(filepath.Join(empty, FileName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, dir := range map[string]string{"row deleted": rowless, "empty file": empty} {
		_, err := Open(Config{StateDir: dir})
		if code := codeOf(err); code != CodeCorrupt {
			t.Errorf("%s: Open = %v, want %s", name, err, CodeCorrupt)
		}
	}
	db := rawOpen(t, empty)
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT count(*) FROM sqlite_master`).Scan(&n); err != nil || n != 0 {
		t.Errorf("empty file rebuilt: %d objects, %v", n, err)
	}
}

// PRAGMA user_version 隨交易回捲（D01-FL26 未驗證前提）。
func TestUserVersionRollsBack(t *testing.T) {
	d, _ := openNew(t, time.Now())
	tx, err := d.db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(`PRAGMA user_version = 7`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if v := queryInt(t, d, `PRAGMA user_version`); v != CurrentSchema {
		t.Errorf("user_version = %d after rollback, want %d", v, CurrentSchema)
	}
}
