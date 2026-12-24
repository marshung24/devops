package daemon

// log 規則（D01-FL10）：slog TextHandler 寫到 stderr，屬性只留白名單鍵，其餘一律丟棄，
// 所以項目參數、環境變數、script 參數與輸出即使被誤傳也不會輸出。

import (
	"errors"
	"io"
	"log/slog"

	"monitor-agent/internal/store"
)

// logAttrs 是允許輸出的屬性鍵（D01-FL10）；message 承載其他層錯誤的訊息，其不含機密由各自契約保證；
// ip、method、path 是 API 被拒與 5xx 請求的紀錄欄位（D01-FL27）；tag 是轉送標籤（D04-FL01）
var logAttrs = map[string]bool{
	"item_id": true, "module": true, "status": true, "code": true, "message": true, "version": true,
	"duration_ms": true, "pid": true, "config_path": true, "script_path": true,
	"ip": true, "method": true, "path": true, "tag": true,
}

// NewLogger 建立寫到 w（正式為 os.Stderr）的 logger；level 由 --log-level 決定，預設 info。
// 群組內的屬性與白名單外的鍵都被丟棄，時間、等級、訊息照常輸出。
func NewLogger(w io.Writer, level slog.Leveler) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{
		Level: level,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 {
				switch a.Key {
				case slog.TimeKey:
					a.Value = slog.TimeValue(a.Value.Time().UTC())
					return a
				case slog.LevelKey, slog.MessageKey:
					return a
				}
				if logAttrs[a.Key] {
					return a
				}
			}
			return slog.Attr{}
		},
	}))
}

// storeCode 取暫存錯誤的代碼；非暫存錯誤以 store_unavailable 記，log 與健康快照只輸出代碼與訊息
func storeCode(err error) store.Code {
	var se *store.Error
	if errors.As(err, &se) {
		return se.Code
	}
	return store.CodeUnavailable
}
