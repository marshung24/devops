package store

import (
	"context"
	"testing"
	"time"
)

func defCount(t *testing.T, d *DB, version string) int64 {
	t.Helper()
	var n int64
	if err := d.db.QueryRow(`SELECT count(*) FROM definitions WHERE def_version = ?`, version).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// 同版本重存略過、body 不同整批拒絕且不寫入任何一項；saved_at 取注入時鐘。
func TestSaveDefinitions(t *testing.T) {
	now := time.Date(2026, 12, 16, 3, 0, 0, 0, time.UTC)
	d, _ := openNew(t, now)
	ctx := context.Background()
	v1 := []DefinitionItem{{ItemID: "a", Body: []byte("A")}, {ItemID: "b", Body: []byte("B")}}

	if err := d.SaveDefinitions(ctx, "v1", v1); err != nil {
		t.Fatal(err)
	}
	if err := d.SaveDefinitions(ctx, "v1", v1); err != nil {
		t.Fatalf("same version again: %v", err)
	}
	if n := defCount(t, d, "v1"); n != 2 {
		t.Errorf("v1 defs = %d, want 2", n)
	}
	if n := queryInt(t, d, `SELECT saved_at FROM definitions WHERE item_id = 'a'`); n != now.UnixMilli() {
		t.Errorf("saved_at = %d", n)
	}

	conflict := []DefinitionItem{{ItemID: "c", Body: []byte("C")}, {ItemID: "a", Body: []byte("A2")}}
	if err := d.SaveDefinitions(ctx, "v1", conflict); codeOf(err) != CodeDefinitionConflict {
		t.Fatalf("conflict = %v, want %s", err, CodeDefinitionConflict)
	}
	if n := defCount(t, d, "v1"); n != 2 {
		t.Errorf("after conflict v1 defs = %d, want 2 (c rolled back)", n)
	}
	// 同版本已生效時衝突不得把它移出集合
	if _, ok := d.active.m["v1"]; !ok {
		t.Error("v1 removed from active set by rejected batch")
	}

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := d.SaveDefinitions(canceled, "v2", v1); codeOf(err) != CodeCanceled {
		t.Errorf("canceled = %v, want %s", err, CodeCanceled)
	}
	if n := defCount(t, d, "v2"); n != 0 {
		t.Errorf("canceled wrote %d defs", n)
	}
	if _, ok := d.active.m["v2"]; ok {
		t.Error("canceled version left in active set")
	}
}

// SetActive 只釋放非生效且無結果引用的定義；SaveDefinitions 加入的版本受保護直到被 SetActive 移出。
func TestSetActiveReleases(t *testing.T) {
	d, _ := openNew(t, t0)
	ctx := context.Background()
	for _, v := range []string{"v1", "v2", "v3"} {
		items := []DefinitionItem{{ItemID: "a", Body: []byte(v)}, {ItemID: "b", Body: []byte(v)}}
		if err := d.SaveDefinitions(ctx, v, items); err != nil {
			t.Fatal(err)
		}
	}
	r := okResult() // 引用 (v1, a)
	if _, err := d.Append(ctx, r); err != nil {
		t.Fatal(err)
	}

	// 三版都在 SaveDefinitions 加入的集合內：SetActive 前不釋放
	if err := d.SetActive(ctx, []string{"v1", "v2", "v3"}); err != nil {
		t.Fatal(err)
	}
	if n := queryInt(t, d, `SELECT count(*) FROM definitions`); n != 6 {
		t.Errorf("defs = %d, want 6", n)
	}

	if err := d.SetActive(ctx, []string{"v3"}); err != nil {
		t.Fatal(err)
	}
	for v, want := range map[string]int64{"v1": 1, "v2": 0, "v3": 2} {
		if n := defCount(t, d, v); n != want {
			t.Errorf("%s defs = %d, want %d", v, n, want)
		}
	}

	// 空集合：只留被結果引用者
	if err := d.SetActive(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if n := queryInt(t, d, `SELECT count(*) FROM definitions`); n != 1 {
		t.Errorf("defs = %d, want 1 (referenced v1/a)", n)
	}

	// 取消時集合與定義都不變
	if err := d.SaveDefinitions(ctx, "v4", []DefinitionItem{{ItemID: "a", Body: []byte("4")}}); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := d.SetActive(canceled, nil); codeOf(err) != CodeCanceled {
		t.Errorf("canceled = %v, want %s", err, CodeCanceled)
	}
	if _, ok := d.active.m["v4"]; !ok || defCount(t, d, "v4") != 1 {
		t.Error("canceled SetActive changed state")
	}
}
