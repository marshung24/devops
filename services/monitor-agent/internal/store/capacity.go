package store

import (
	"context"
	"database/sql"
	"errors"
)

// retentionScanBatch 是保留上限每次讀出判斷是否過期的筆數。
const retentionScanBatch = 256

// enforceLimits 在呼叫端的寫入交易內依保留時間、再依容量從最舊序號往後丟，並把丟棄筆數累計到 dropped_total。
// 只刪最舊前綴，所以剩下的序號連續；結果丟光仍超過 max_bytes 時回 capacity_exceeded，由呼叫端整個交易回捲。
// active 為生效集合（呼叫端持有集合鎖），被丟結果所引的非生效定義一併釋放。
func (d *DB) enforceLimits(ctx context.Context, tx *sql.Tx, active map[string]struct{}) error {
	var dropped int64

	// 保留上限：只刪從最舊起連續過期的那一段，遇到第一筆未過期就停
	cutoff := d.cfg.Now().UnixMilli() - d.cfg.MaxAgeSeconds*1000
	for {
		k, more, err := expiredPrefix(ctx, tx, cutoff)
		if err != nil {
			return err
		}
		if k == 0 {
			break
		}
		n, err := deleteThrough(ctx, tx, k)
		if err != nil {
			return err
		}
		dropped += n
		if !more {
			break
		}
	}
	if err := releaseDefinitions(ctx, tx, active); err != nil {
		return err
	}

	// 容量上限：已用位元組含定義，仍超過就從最舊前綴分批刪；批量依超出比例估算，至少 1 筆
	for {
		used, err := usedBytes(ctx, tx)
		if err != nil {
			return err
		}
		if used <= d.cfg.MaxBytes {
			break
		}
		head, next, err := seqBounds(ctx, tx)
		if err != nil {
			return err
		}
		n := next - head // 序號連續，所以等於殘存筆數
		if n == 0 {
			return &Error{Code: CodeCapacityExceeded, Err: errors.New("active definitions exceed max_bytes")}
		}
		batch := max((used-d.cfg.MaxBytes)*n/used, 1)
		deleted, err := deleteThrough(ctx, tx, head+batch-1)
		if err != nil {
			return err
		}
		dropped += deleted
		if err := releaseDefinitions(ctx, tx, active); err != nil {
			return err
		}
	}

	if dropped > 0 {
		if _, err := tx.ExecContext(ctx, `UPDATE stream SET dropped_total = dropped_total + ? WHERE id = 1`, dropped); err != nil {
			return err
		}
	}
	return nil
}

// expiredPrefix 讀最舊的 retentionScanBatch 筆，回傳從頭起連續 observed_at < cutoff 的最後一個 seq（無則 0）；
// more 表示整批都過期，後面可能還有。
func expiredPrefix(ctx context.Context, tx *sql.Tx, cutoff int64) (k int64, more bool, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT seq, observed_at FROM results ORDER BY seq LIMIT ?`, retentionScanBatch)
	if err != nil {
		return 0, false, err
	}
	defer rows.Close()
	scanned := 0
	for rows.Next() {
		var seq, observed int64
		if err := rows.Scan(&seq, &observed); err != nil {
			return 0, false, err
		}
		if observed >= cutoff {
			return k, false, nil
		}
		k = seq
		scanned++
	}
	return k, scanned == retentionScanBatch, rows.Err()
}

// deleteThrough 刪除 seq ≤ k 的結果並回傳筆數。
func deleteThrough(ctx context.Context, tx *sql.Tx, k int64) (int64, error) {
	res, err := tx.ExecContext(ctx, `DELETE FROM results WHERE seq <= ?`, k)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// seqBounds 回傳 head（最小 seq，表空時為 next_seq）與 next_seq。
func seqBounds(ctx context.Context, tx *sql.Tx) (head, next int64, err error) {
	err = tx.QueryRowContext(ctx, `SELECT COALESCE((SELECT min(seq) FROM results), next_seq), next_seq
		FROM stream WHERE id = 1`).Scan(&head, &next)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, &Error{Code: CodeCorrupt, Err: errors.New("stream row missing")}
	}
	return head, next, err
}

// usedBytes 是本交易視角下的已用頁位元組：(page_count − freelist_count) × page_size，含結果、定義與索引，不含 -wal、-shm。
func usedBytes(ctx context.Context, tx *sql.Tx) (int64, error) {
	var pages, free, size int64
	for q, v := range map[string]*int64{`PRAGMA page_count`: &pages, `PRAGMA freelist_count`: &free, `PRAGMA page_size`: &size} {
		if err := tx.QueryRowContext(ctx, q).Scan(v); err != nil {
			return 0, err
		}
	}
	return (pages - free) * size, nil
}
