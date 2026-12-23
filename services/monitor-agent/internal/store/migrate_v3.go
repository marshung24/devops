//go:build storetest_v3

// 測試用 v3：以 -tags storetest_v3 建出新版執行檔驗證升級遷移，不進正式建置。
package store

import "database/sql"

// CurrentSchema 是本程式支援的最新 schema 版本，記在 PRAGMA user_version。
const CurrentSchema = 3

// failV3 非 nil 時 v3 步驟在改動後回傳它，供測試驗證回捲。
var failV3 error

var migrations = []migration{
	{to: 3, apply: func(tx *sql.Tx) error {
		if _, err := tx.Exec(`ALTER TABLE results ADD COLUMN v3_note TEXT`); err != nil {
			return err
		}
		return failV3
	}},
}
