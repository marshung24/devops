package store

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
)

// activeSet 是生效集合：目前生效的 def_version 加上仍有執行中輪次的舊版本；只在記憶體，重啟為空。
// 交易取得連線後才上鎖並持有到收尾，所以集合與檔內定義的變更順序一致。
type activeSet struct {
	mu sync.Mutex
	m  map[string]struct{}
}

// SaveDefinitions 以一個交易保存 defVersion 的逐項定義，並把該版本加入生效集合。
// 鍵不存在寫入、body 位元組相同略過、不同則整批回 definition_conflict；提交前做上限丟舊，
// 容不下生效集合的定義回 capacity_exceeded。交易失敗時該版本移出集合（原已生效者保留）。
func (d *DB) SaveDefinitions(ctx context.Context, defVersion string, items []DefinitionItem) (err error) {
	var c counters
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		err = txError(ctx, err)
		d.usage.record(err, c)
		return err
	}
	defer tx.Rollback()
	d.active.mu.Lock()
	defer d.active.mu.Unlock()
	// 計數與寫入狀態在持鎖時發布，並行時才依操作順序（LIFO：先於解鎖執行）
	defer func() { d.usage.record(err, c) }()

	// 逐項比對：同版本同項目的投影位元組固定，所以只比 body
	now := d.cfg.Now().UnixMilli()
	for _, it := range items {
		var body []byte
		err := tx.QueryRowContext(ctx, `SELECT body FROM definitions WHERE def_version = ? AND item_id = ?`,
			defVersion, it.ItemID).Scan(&body)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			_, err = tx.ExecContext(ctx, `INSERT INTO definitions (def_version, item_id, body, saved_at) VALUES (?, ?, ?, ?)`,
				defVersion, it.ItemID, it.Body, now)
			if err != nil {
				return txError(ctx, err)
			}
		case err != nil:
			return txError(ctx, err)
		case !bytes.Equal(body, it.Body):
			return &Error{Code: CodeDefinitionConflict, Err: errors.New("item " + it.ItemID)}
		}
	}

	// 版本先入集合再做上限檢查，容量計算才含本版定義；提交失敗即移出
	if d.active.m == nil {
		d.active.m = map[string]struct{}{}
	}
	_, wasActive := d.active.m[defVersion]
	d.active.m[defVersion] = struct{}{}
	defer func() {
		if err != nil && !wasActive {
			delete(d.active.m, defVersion)
		}
	}()
	if err := d.enforceLimits(ctx, tx, d.active.m); err != nil {
		return txError(ctx, err)
	}
	if c, err = d.count(ctx, tx); err != nil {
		return txError(ctx, err)
	}
	if err := tx.Commit(); err != nil {
		return txError(ctx, err)
	}
	return nil
}

// SetActive 以 versions 取代生效集合，並在同一交易釋放非生效且無結果引用的定義；失敗時集合不變。
func (d *DB) SetActive(ctx context.Context, versions []string) (err error) {
	var c counters
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		err = txError(ctx, err)
		d.usage.record(err, c)
		return err
	}
	defer tx.Rollback()
	d.active.mu.Lock()
	defer d.active.mu.Unlock()
	// 計數與寫入狀態在持鎖時發布，並行時才依操作順序（LIFO：先於解鎖執行）
	defer func() { d.usage.record(err, c) }()

	next := make(map[string]struct{}, len(versions))
	for _, v := range versions {
		next[v] = struct{}{}
	}
	if err := releaseDefinitions(ctx, tx, next); err != nil {
		return txError(ctx, err)
	}
	if c, err = d.count(ctx, tx); err != nil {
		return txError(ctx, err)
	}
	if err := tx.Commit(); err != nil {
		return txError(ctx, err)
	}
	d.active.m = next
	return nil
}

// releaseDefinitions 刪除不屬 active、且沒有任何殘存結果引用的定義；在呼叫端交易內執行並持有集合鎖。
func releaseDefinitions(ctx context.Context, tx *sql.Tx, active map[string]struct{}) error {
	q := `DELETE FROM definitions AS d WHERE NOT EXISTS
		(SELECT 1 FROM results r WHERE r.def_version = d.def_version AND r.item_id = d.item_id)`
	args := make([]any, 0, len(active))
	for v := range active {
		args = append(args, v)
	}
	if len(args) > 0 {
		q += ` AND d.def_version NOT IN (?` + strings.Repeat(`, ?`, len(args)-1) + `)`
	}
	_, err := tx.ExecContext(ctx, q, args...)
	return err
}
