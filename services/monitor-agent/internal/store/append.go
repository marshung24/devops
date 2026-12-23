package store

import (
	"context"
	"database/sql"
	"errors"
)

// Append 驗證結果後，在一個交易內確認所引定義已保存、配發序號並寫入，回傳資料身分。
// 提交前做上限丟舊，剛寫入的這筆也可能被丟；任何一步失敗整筆回捲、序號不前進，結果反映到用量計數。
// 時間欄位以 UTC 毫秒（截去毫秒以下）保存，values 原樣存 JSON 原文、不解析。
func (d *DB) Append(ctx context.Context, r Result) (_ Identity, err error) {
	if err := r.validate(); err != nil {
		return Identity{}, err
	}
	var c counters
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		err = txError(ctx, err)
		d.usage.record(err, c)
		return Identity{}, err
	}
	defer tx.Rollback()
	d.active.mu.Lock()
	defer d.active.mu.Unlock()
	// 計數與寫入狀態在持鎖時發布，並行時才依操作順序（LIFO：先於解鎖執行）
	defer func() { d.usage.record(err, c) }()

	// 所引定義：先查以回明確代碼，外鍵只是最後防線
	var one int
	err = tx.QueryRowContext(ctx, `SELECT 1 FROM definitions WHERE def_version = ? AND item_id = ?`,
		r.DefVersion, r.ItemID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return Identity{}, &Error{Code: CodeDefinitionMissing}
	}
	if err != nil {
		return Identity{}, txError(ctx, err)
	}

	// 身分配發：序號取自 stream.next_seq 並在同一交易前移，回捲時一起退回、不留空洞
	id := Identity{AgentID: d.cfg.AgentID}
	err = tx.QueryRowContext(ctx, `SELECT stream_epoch, next_seq FROM stream WHERE id = 1`).Scan(&id.StreamEpoch, &id.Seq)
	if errors.Is(err, sql.ErrNoRows) {
		return Identity{}, &Error{Code: CodeCorrupt, Err: errors.New("stream row missing")}
	}
	if err != nil {
		return Identity{}, txError(ctx, err)
	}
	var skip any
	if r.SkipReason != "" {
		skip = r.SkipReason
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO results (seq, agent_id, item_id, def_version, slot_at, observed_at,
		status, skip_reason, duration_ms, "values", error_summary) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id.Seq, id.AgentID, r.ItemID, r.DefVersion, r.SlotAt.UnixMilli(), r.ObservedAt.UnixMilli(),
		r.Status, skip, r.DurationMS, r.Values, r.ErrorSummary)
	if err != nil {
		return Identity{}, txError(ctx, err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE stream SET next_seq = next_seq + 1 WHERE id = 1`); err != nil {
		return Identity{}, txError(ctx, err)
	}

	// 上限丟舊與提交後計數都在本交易內算好，提交成功才發布
	if d.hook != nil {
		if err := d.hook(); err != nil {
			return Identity{}, txError(ctx, err)
		}
	}
	if err := d.enforceLimits(ctx, tx, d.active.m); err != nil {
		return Identity{}, txError(ctx, err)
	}
	if c, err = d.count(ctx, tx); err != nil {
		return Identity{}, txError(ctx, err)
	}
	if err := tx.Commit(); err != nil {
		return Identity{}, txError(ctx, err)
	}
	return id, nil
}

// txError 把交易內的錯誤歸類：ctx 已取消或到期為 canceled，已是 *Error 者原樣回，其餘交給 sqlError。
func txError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return &Error{Code: CodeCanceled, Err: ctx.Err()}
	}
	var se *Error
	if errors.As(err, &se) {
		return err
	}
	return sqlError(err)
}
