package store

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// 寫入錯誤分類代碼的唯一清單（UsageStats.LastError）。
const (
	WriteErrDiskFull = "disk_full" // 磁碟已滿
	WriteErrReadOnly = "read_only" // 檔案或檔案系統唯讀
	WriteErrIO       = "io_error"  // 其他 IO 或開啟錯誤
	WriteErrCorrupt  = "corrupt"   // 檔案損毀
)

// usage 是記憶體用量計數；有自己的短鎖，Usage 不等暫存交易。
// 快照在交易內取號、提交後發布，號碼依提交順序遞增，所以較晚發布的舊快照不會蓋掉新的。
type usage struct {
	gen atomic.Int64
	mu  sync.Mutex
	pub int64 // 已發布快照的號碼
	s   UsageStats
}

// counters 是一次寫入交易提交後的檔內計數，在交易內、提交前算出。
type counters struct {
	gen                                          int64
	records, usedBytes, pendingGap, droppedTotal int64
	oldest                                       *time.Time
	epoch                                        string
}

// Usage 回傳記憶體計數的複本；不碰資料庫、不做檔案系統探測。
func (d *DB) Usage() UsageStats {
	d.usage.mu.Lock()
	defer d.usage.mu.Unlock()
	s := d.usage.s
	if s.OldestObservedAt != nil {
		t := *s.OldestObservedAt
		s.OldestObservedAt = &t
	}
	return s
}

// count 在寫入交易內算出提交後的計數：records＝next_seq − head、pending_gap_count＝head − acked_upto − 1。
func (d *DB) count(ctx context.Context, tx *sql.Tx) (counters, error) {
	c := counters{gen: d.usage.gen.Add(1)}
	var next, acked int64
	err := tx.QueryRowContext(ctx, `SELECT stream_epoch, next_seq, acked_upto, dropped_total FROM stream WHERE id = 1`).
		Scan(&c.epoch, &next, &acked, &c.droppedTotal)
	if errors.Is(err, sql.ErrNoRows) {
		return c, &Error{Code: CodeCorrupt, Err: errors.New("stream row missing")}
	}
	if err != nil {
		return c, err
	}
	head, _, err := seqBounds(ctx, tx)
	if err != nil {
		return c, err
	}
	c.records = next - head
	c.pendingGap = head - acked - 1
	if c.records > 0 {
		var ms int64
		if err := tx.QueryRowContext(ctx, `SELECT observed_at FROM results WHERE seq = ?`, head).Scan(&ms); err != nil {
			return c, err
		}
		t := time.UnixMilli(ms).UTC()
		c.oldest = &t
	}
	c.usedBytes, err = usedBytes(ctx, tx)
	return c, err
}

// record 依寫入操作的結果更新計數：成功時發布 c 並轉為可寫；store_unavailable、store_corrupt 計入寫入失敗；
// 其餘代碼（取消、衝突、容量、輸入錯誤）不是寫入失敗，不動計數。
func (u *usage) record(err error, c counters) {
	u.mu.Lock()
	defer u.mu.Unlock()
	if err == nil {
		if c.gen > u.pub {
			u.pub = c.gen
			u.s.Records, u.s.UsedBytes, u.s.PendingGapCount = c.records, c.usedBytes, c.pendingGap
			u.s.DroppedTotal, u.s.OldestObservedAt, u.s.StreamEpoch = c.droppedTotal, c.oldest, c.epoch
		}
		u.s.LastWriteOK, u.s.LastError = true, ""
		return
	}
	var se *Error
	if errors.As(err, &se) && (se.Code == CodeUnavailable || se.Code == CodeCorrupt) {
		u.s.LastWriteOK, u.s.LastError = false, classify(err)
		u.s.WriteFailures++
	}
}

// classify 把寫入錯誤歸成 disk_full、read_only、corrupt、io_error 四類。
func classify(err error) string {
	var le *sqlite.Error
	if errors.As(err, &le) {
		switch le.Code() & 0xff {
		case sqlite3.SQLITE_FULL:
			return WriteErrDiskFull
		case sqlite3.SQLITE_READONLY:
			return WriteErrReadOnly
		case sqlite3.SQLITE_CORRUPT, sqlite3.SQLITE_NOTADB:
			return WriteErrCorrupt
		}
	}
	var se *Error
	if errors.As(err, &se) && se.Code == CodeCorrupt {
		return WriteErrCorrupt
	}
	return WriteErrIO
}
