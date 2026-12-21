//go:build storetest_v2

// 測試用 v2：以 -tags storetest_v2 建出新版執行檔驗證升級遷移，不進正式建置。
package store

import "database/sql"

// CurrentSchema 是本程式支援的最新 schema 版本，記在 PRAGMA user_version。
const CurrentSchema = 2

// failV2 非 nil 時 v2 步驟在改動後回傳它，供測試驗證回捲。
var failV2 error

var migrations = []migration{
	{to: 2, apply: func(tx *sql.Tx) error {
		if _, err := tx.Exec(`ALTER TABLE results ADD COLUMN v2_note TEXT`); err != nil {
			return err
		}
		return failV2
	}},
}
