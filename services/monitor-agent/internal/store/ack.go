package store

import (
	"context"
	"database/sql"
	"errors"
)

var _ Store = (*DB)(nil)

// Ack 累積確認 epoch 世代內 seq ≤ upto 的結果：在一個交易內刪前綴、前移 acked_upto、釋放無用定義。
// 判斷順序固定：upto < 1 為 invalid_ack → 世代不符為 epoch_mismatch → upto ≤ acked_upto 視為重送、回 (0, acked_upto)
// → upto 超過已交出邊界為 ack_beyond_delivered；被拒與重送都不動資料。acked_upto 已持久化，重開後重送照樣成功。
// 其餘錯誤：ctx 取消為 canceled，stream 列不存在為 store_corrupt，讀寫失敗為 store_unavailable（計入寫入失敗）。
func (d *DB) Ack(ctx context.Context, epoch string, upto int64) (_ AckResult, err error) {
	if upto < 1 {
		return AckResult{}, &Error{Code: CodeInvalidAck}
	}
	var c counters
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		err = txError(ctx, err)
		d.usage.record(err, c)
		return AckResult{}, err
	}
	defer tx.Rollback()
	d.active.mu.Lock()
	defer d.active.mu.Unlock()
	// 用量計數在解鎖前發布，並行時不被較舊的結果蓋掉；只有實際寫入或讀寫失敗才更新，重送不算寫入
	wrote := false
	defer func() {
		if wrote || err != nil {
			d.usage.record(err, c)
		}
	}()

	// 世代與已確認邊界在寫鎖內讀，與並行的 Ack 依序判斷
	var curEpoch string
	var acked int64
	err = tx.QueryRowContext(ctx, `SELECT stream_epoch, acked_upto FROM stream WHERE id = 1`).Scan(&curEpoch, &acked)
	if errors.Is(err, sql.ErrNoRows) {
		return AckResult{}, &Error{Code: CodeCorrupt, Err: errors.New("stream row missing")}
	}
	if err != nil {
		return AckResult{}, txError(ctx, err)
	}
	switch {
	case epoch != curEpoch:
		return AckResult{}, &Error{Code: CodeEpochMismatch}
	case upto <= acked:
		return AckResult{AckedUpto: acked}, nil
	case upto > d.delivered.Load():
		return AckResult{}, &Error{Code: CodeAckBeyondDelivered}
	}

	// 刪前綴後留下的序號仍連續；被刪結果所引的非生效定義同交易釋放
	wrote = true
	n, err := deleteThrough(ctx, tx, upto)
	if err != nil {
		return AckResult{}, txError(ctx, err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE stream SET acked_upto = ? WHERE id = 1`, upto); err != nil {
		return AckResult{}, txError(ctx, err)
	}
	if err := releaseDefinitions(ctx, tx, d.active.m); err != nil {
		return AckResult{}, txError(ctx, err)
	}
	if c, err = d.count(ctx, tx); err != nil {
		return AckResult{}, txError(ctx, err)
	}
	if err := tx.Commit(); err != nil {
		return AckResult{}, txError(ctx, err)
	}
	return AckResult{Deleted: n, AckedUpto: upto}, nil
}
