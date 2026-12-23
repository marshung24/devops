package store

import (
	"errors"

	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// Code 是暫存錯誤代碼（snake_case，發布後不改名）；API 層依代碼映射 HTTP 回應。
type Code string

// 暫存錯誤代碼的唯一清單。
const (
	CodeUnavailable        Code = "store_unavailable"    // 無法開啟或建立檔案；磁碟滿、唯讀、IO 錯誤
	CodeCorrupt            Code = "store_corrupt"        // SQLite 回報損毀，或 stream 列不存在；不自動重建
	CodeSchemaTooNew       Code = "schema_too_new"       // 檔案版本高於程式支援；拒開且不動檔
	CodeSchemaTooOld       Code = "schema_too_old"       // 檔案版本早於起始版、不提供遷移；拒開且不動檔
	CodeMigrationFailed    Code = "migration_failed"     // 遷移步驟失敗；檔案停在原版本
	CodeCanceled           Code = "canceled"             // ctx 在 COMMIT 前取消或到期
	CodeDefinitionConflict Code = "definition_conflict"  // 同版本同項目已存不同內容
	CodeCapacityExceeded   Code = "capacity_exceeded"    // 丟光可丟的結果後，生效定義仍超過 max_bytes
	CodeDefinitionMissing  Code = "definition_missing"   // 結果所引定義未保存
	CodeInvalidResult      Code = "invalid_result"       // 違反結果條件式規則或代碼不合法
	CodeInvalidLimit       Code = "invalid_limit"        // limit < 1
	CodeInvalidAck         Code = "invalid_ack"          // upto_seq < 1
	CodeEpochMismatch      Code = "epoch_mismatch"       // ACK 的世代不是目前世代
	CodeAckBeyondDelivered Code = "ack_beyond_delivered" // upto_seq 大於已交出邊界
)

// Error 是暫存操作回傳的錯誤；呼叫端以 errors.As 取 Code。
type Error struct {
	Code Code
	Err  error // 底層原因，可為 nil
}

func (e *Error) Error() string {
	if e.Err == nil {
		return "store: " + string(e.Code)
	}
	return "store: " + string(e.Code) + ": " + e.Err.Error()
}

func (e *Error) Unwrap() error { return e.Err }

// sqlError 把驅動錯誤歸成暫存代碼：損毀與非資料庫檔為 store_corrupt，其餘為 store_unavailable。
func sqlError(err error) error {
	var se *sqlite.Error
	if errors.As(err, &se) {
		switch se.Code() & 0xff { // 取主結果碼，去掉延伸碼
		case sqlite3.SQLITE_CORRUPT, sqlite3.SQLITE_NOTADB:
			return &Error{Code: CodeCorrupt, Err: err}
		}
	}
	return &Error{Code: CodeUnavailable, Err: err}
}
