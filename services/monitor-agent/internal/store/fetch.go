package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// FetchBatch 在一個交易內從最小 seq 起讀至多 limit 筆結果、其所引定義與 stream 列，組成 Batch；不改資料檔。
// pending_gap 與 more 只由 stream 列與本批頭尾序號推得；成功後把已交出邊界推進到本批末筆與缺口終點。
// 錯誤為 *Error：limit < 1 為 invalid_limit，ctx 取消為 canceled，stream 列不存在為 store_corrupt。
func (d *DB) FetchBatch(ctx context.Context, limit int) (Batch, error) {
	if limit < 1 {
		return Batch{}, &Error{Code: CodeInvalidLimit}
	}
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return Batch{}, txError(ctx, err)
	}
	defer tx.Rollback()

	// 三個查詢在同一交易，看同一份快照
	b := Batch{Records: []Record{}, Definitions: []Definition{}}
	var nextSeq, ackedUpto int64
	err = tx.QueryRowContext(ctx, `SELECT stream_epoch, next_seq, acked_upto, dropped_total FROM stream WHERE id = 1`).
		Scan(&b.StreamEpoch, &nextSeq, &ackedUpto, &b.DroppedTotal)
	if errors.Is(err, sql.ErrNoRows) {
		return Batch{}, &Error{Code: CodeCorrupt, Err: errors.New("stream row missing")}
	}
	if err != nil {
		return Batch{}, txError(ctx, err)
	}
	if b.Records, err = readRecords(ctx, tx, limit, b.StreamEpoch); err != nil {
		return Batch{}, txError(ctx, err)
	}
	if b.Definitions, err = readBatchDefinitions(ctx, tx, limit); err != nil {
		return Batch{}, txError(ctx, err)
	}
	if err := tx.Commit(); err != nil {
		return Batch{}, txError(ctx, err)
	}

	// 缺口：已確認之後、目前最舊之前的序號，即未經 ACK 就被丟的資料；表空時以 next_seq 為頭
	head, last := nextSeq, int64(0)
	if n := len(b.Records); n > 0 {
		head, last = b.Records[0].Seq, b.Records[n-1].Seq
		b.More = last < nextSeq-1
	}
	if head > ackedUpto+1 {
		b.PendingGap = &Gap{FromSeq: ackedUpto + 1, ToSeq: head - 1, Count: head - ackedUpto - 1}
		last = max(last, head-1)
	}
	d.advanceDelivered(last)
	return b, nil
}

// readRecords 依 seq 遞增讀前 limit 筆結果；世代取自 stream 列，NULL 欄位轉回 Result 的零值或 nil，時間還原為 UTC。
func readRecords(ctx context.Context, tx *sql.Tx, limit int, epoch string) ([]Record, error) {
	rs, err := tx.QueryContext(ctx, `SELECT seq, agent_id, item_id, def_version, slot_at, observed_at,
		status, skip_reason, duration_ms, "values", error_summary FROM results ORDER BY seq LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	recs := []Record{}
	for rs.Next() {
		r := Record{Identity: Identity{StreamEpoch: epoch}}
		var slot, observed int64
		var skip sql.NullString
		if err := rs.Scan(&r.Seq, &r.AgentID, &r.ItemID, &r.DefVersion, &slot, &observed,
			&r.Status, &skip, &r.DurationMS, &r.Values, &r.ErrorSummary); err != nil {
			return nil, err
		}
		r.SlotAt = time.UnixMilli(slot).UTC()
		r.ObservedAt = time.UnixMilli(observed).UTC()
		r.SkipReason = skip.String
		recs = append(recs, r)
	}
	return recs, rs.Err()
}

// readBatchDefinitions 讀前 limit 筆結果所引的定義，依鍵去重並排序，同一狀態下結果穩定。
func readBatchDefinitions(ctx context.Context, tx *sql.Tx, limit int) ([]Definition, error) {
	rs, err := tx.QueryContext(ctx, `SELECT d.def_version, d.item_id, d.body FROM definitions d
		WHERE (d.def_version, d.item_id) IN (SELECT def_version, item_id FROM results ORDER BY seq LIMIT ?)
		ORDER BY d.def_version, d.item_id`, limit)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	defs := []Definition{}
	for rs.Next() {
		var df Definition
		if err := rs.Scan(&df.DefVersion, &df.ItemID, &df.Body); err != nil {
			return nil, err
		}
		defs = append(defs, df)
	}
	return defs, rs.Err()
}

// loadDelivered 於 Open 時以檔內 acked_upto 初始化已交出邊界。
func (d *DB) loadDelivered() error {
	var acked int64
	if err := d.db.QueryRow(`SELECT acked_upto FROM stream WHERE id = 1`).Scan(&acked); err != nil {
		return sqlError(err)
	}
	d.delivered.Store(acked)
	return nil
}

// advanceDelivered 把已交出邊界推進到 seq；邊界只增不減，並行取批時取較大者。
func (d *DB) advanceDelivered(seq int64) {
	for {
		cur := d.delivered.Load()
		if seq <= cur || d.delivered.CompareAndSwap(cur, seq) {
			return
		}
	}
}
