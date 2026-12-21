package daemon

// reload 與真暫存的整合（D01-FL05、D01-IF10 definition_missing）：舊版輪次跨越 reload 與 ACK 清理時，
// 其定義由版本保留留在暫存，寫入完成且結果被確認後才釋放。

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"math/rand/v2"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"monitor-agent/internal/plugin"
	"monitor-agent/internal/store"
)

// countingStore 包住真暫存的 Append，計數成功與 definition_missing
type countingStore struct {
	*store.DB
	mu      sync.Mutex
	ok      int
	missing int
}

func (s *countingStore) Append(ctx context.Context, r store.Result) (store.Identity, error) {
	id, err := s.DB.Append(ctx, r)
	var se *store.Error
	s.mu.Lock()
	switch {
	case err == nil:
		s.ok++
	case errors.As(err, &se) && se.Code == store.CodeDefinitionMissing:
		s.missing++
	}
	s.mu.Unlock()
	return id, err
}

func (s *countingStore) counts() (ok, missing int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ok, s.missing
}

// T01-TC28：v1 輪次卡在模組時 reload 到 v2 並 ACK 清掉既有紀錄，v1 定義仍在；放行後以 v1 寫入，確認後 v1 定義才被釋放
func TestTC28OldRoundAcrossReloadAndAck(t *testing.T) {
	for i := range 200 {
		tc28Round(t, i)
	}
}

func tc28Round(t *testing.T, i int) {
	t.Helper()
	ctx := context.Background()
	clk := NewFakeClock(time.Date(2026, 12, 16, 0, 0, 30, 0, time.UTC))
	dir := t.TempDir()
	db, err := store.Open(store.Config{StateDir: dir, AgentID: "a1", MaxBytes: 16 << 20, MaxAgeSeconds: 3600, Now: clk.Now})
	if err != nil {
		t.Fatalf("round %d Open: %v", i, err)
	}
	defer db.Close()
	// 查 definitions 表用的另一條連線；同一 SQLite 程式庫內共用 inode 鎖狀態，關閉不釋放暫存的鎖
	defs, err := sql.Open("sqlite", filepath.Join(dir, store.FileName))
	if err != nil {
		t.Fatal(err)
	}
	defer defs.Close()
	rowsOf := func(ver string) int {
		var n int
		if err := defs.QueryRow(`SELECT COUNT(*) FROM definitions WHERE def_version = ?`, ver).Scan(&n); err != nil {
			t.Fatalf("round %d definitions: %v", i, err)
		}
		return n
	}
	ackAll := func() []store.Record {
		b, err := db.FetchBatch(ctx, 100)
		if err != nil {
			t.Fatalf("round %d FetchBatch: %v", i, err)
		}
		if n := len(b.Records); n > 0 {
			if _, err := db.Ack(ctx, b.StreamEpoch, b.Records[n-1].Seq); err != nil {
				t.Fatalf("round %d Ack: %v", i, err)
			}
		}
		return b.Records
	}

	mod := newBlockingModule()
	out := &countingStore{DB: db}
	s := New(clk, db, &fakeReg{}, NewExecutor(clk, mod, out, slog.New(slog.DiscardHandler)), 4)
	defer s.Stop()
	// v1、v2 的項目 a 定義內容不同（snapOf 以版本區分），逾時 1 小時，推進格點不會觸發逾時
	v1, v2 := snapOf("v1", "a", 1), snapOf("v2", "a", 1)
	v1.Items[0].TimeoutSeconds, v2.Items[0].TimeoutSeconds = 3600, 3600
	if err := s.SwitchTo(ctx, v1); err != nil {
		t.Fatalf("round %d SwitchTo v1: %v", i, err)
	}
	s.Apply(v1)

	// 前置：v1 先完成一輪，留下引用 v1 的紀錄供步驟 2 的 ACK 清理
	waitFor(t, "loop armed", func() bool { return clk.Waiters() == 1 })
	clk.Advance(time.Minute)
	<-mod.entered
	mod.release <- plugin.Value("1")
	waitFor(t, "first write", func() bool { ok, _ := out.counts(); return ok == 1 })

	// 1. 下一格點的 v1 輪次卡在模組；只剩排程迴圈在等時鐘才推進
	waitFor(t, "loop re-armed", func() bool { return clk.Waiters() == 1 })
	clk.Advance(time.Minute)
	<-mod.entered
	time.Sleep(time.Duration(rand.IntN(51)) * time.Millisecond)

	// 2. reload 到 v2，再 ACK 清掉既有紀錄：v1 只剩版本保留撐著
	if err := s.SwitchTo(ctx, v2); err != nil {
		t.Fatalf("round %d SwitchTo v2: %v", i, err)
	}
	s.Apply(v2)
	if recs := ackAll(); len(recs) != 1 {
		t.Fatalf("round %d step2 records = %d, want 1", i, len(recs))
	}
	if n := rowsOf("v1"); n != 1 {
		t.Fatalf("round %d step2 v1 definitions = %d, want 1", i, n)
	}

	// 3. 放行後以 v1 寫入成功
	mod.release <- plugin.Value("2")
	waitFor(t, "stale write", func() bool { ok, missing := out.counts(); return ok+missing == 2 })

	// 4. 確認全部後 v1 定義被釋放；保留計數的歸零在執行器返回後非同步發生，以最終一致判定
	recs := ackAll()
	if len(recs) != 1 || recs[0].DefVersion != "v1" || recs[0].Status != store.StatusSuccess {
		t.Fatalf("round %d step4 records = %+v, want one v1 success", i, recs)
	}
	waitFor(t, "v1 released", func() bool { return rowsOf("v1") == 0 })
	if _, missing := out.counts(); missing != 0 {
		t.Fatalf("round %d definition_missing = %d, want 0", i, missing)
	}
}
