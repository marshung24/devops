package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
)

// migration 是一個 v → v＋1 的遷移步驟；apply 在呼叫端開好的交易內執行，不得自行提交。
// 撰寫規則見 docs/monitor-agent/README.md〈儲存〉：不改 stream 列、不刪 results 列。
type migration struct {
	to    int
	apply func(tx *sql.Tx) error
}

// migrate 檢查檔案版本並逐版遷移到 CurrentSchema，最後確認 stream 列存在。
// 版本過新回 schema_too_new、早於起始版回 schema_too_old，兩者都不寫檔；某步失敗回 migration_failed，該步回捲、檔案停在上一版。
func (d *DB) migrate() error {
	var v int
	if err := d.db.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		return sqlError(err)
	}
	if v > CurrentSchema {
		return &Error{Code: CodeSchemaTooNew, Err: fmt.Errorf("file schema %d > supported %d", v, CurrentSchema)}
	}
	// 早於起始版的檔不遷移，處置是刪除狀態目錄；user_version 為 0 的檔（未建完的空檔）交給下方 stream 檢查
	if v >= 1 && v < baseSchema {
		return &Error{Code: CodeSchemaTooOld, Err: fmt.Errorf("file schema %d < supported %d; 刪除狀態目錄後重啟", v, baseSchema)}
	}
	if v >= baseSchema {
		for _, m := range migrations {
			if m.to <= v {
				continue
			}
			if err := d.step(m); err != nil {
				return &Error{Code: CodeMigrationFailed, Err: fmt.Errorf("migrate to %d: %w", m.to, err)}
			}
		}
	}
	return d.checkStream()
}

// step 以一個 BEGIN IMMEDIATE 交易套用單一步驟並設 user_version；任何錯誤即回捲。
func (d *DB) step(m migration) error {
	tx, err := d.db.BeginTx(context.Background(), nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := m.apply(tx); err != nil {
		return err
	}
	if _, err := tx.Exec(`PRAGMA user_version = ` + strconv.Itoa(m.to)); err != nil {
		return err
	}
	return tx.Commit()
}

// checkStream 確認 stream 表與其單列存在；缺任一即為 store_corrupt，不自動重建。
func (d *DB) checkStream() error {
	var n int
	err := d.db.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'stream'`).Scan(&n)
	if err != nil {
		return sqlError(err)
	}
	if n == 0 {
		return &Error{Code: CodeCorrupt, Err: errors.New("stream table missing")}
	}
	err = d.db.QueryRow(`SELECT 1 FROM stream WHERE id = 1`).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return &Error{Code: CodeCorrupt, Err: errors.New("stream row missing")}
	}
	if err != nil {
		return sqlError(err)
	}
	return nil
}
