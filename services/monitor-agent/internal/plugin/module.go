// Package plugin 承載內建模組：模組介面與註冊表（D01-IF06）、能力目錄、首批模組與平台取樣。
// 本層不消費其他層契約，不碰暫存、不跨次彙總；執行狀態由 Daemon 層依 Outcome 判定。
package plugin

import (
	"context"
	"unicode/utf8"
)

// Kind 是模組呼叫的結果種類，Daemon 層據以映射執行狀態代碼。
type Kind string

const (
	KindValue        Kind = "value"         // 取得值 → success
	KindUnsupported  Kind = "unsupported"   // 本平台不提供或目錄條件不成立 → unsupported
	KindNoBaseline   Kind = "no_baseline"   // 需前次樣本但尚無可用基準 → no_baseline
	KindTypeMismatch Kind = "type_mismatch" // item 型別能力的實際值不符宣告 → type_mismatch
	KindError        Kind = "error"         // 取值失敗或 panic → module_error；ctx 已結束者由 Daemon 層判 timeout
)

// 註冊表層 reason；模組自有 reason 定義在所屬模組。
const (
	ReasonModulePanic       = "module_panic"
	ReasonCanceled          = "canceled"
	ReasonUnknownCapability = "unknown_capability"
	ReasonInvalidParams     = "invalid_params"
)

// summaryMax 是 summary 的位元組上限
const summaryMax = 1024

// Outcome 是一次 Collect 的結果；只有 KindValue 帶 Value，其餘種類必帶 Summary。
//   - Value：字串字面，Daemon 層原樣寫入；bool 為 true/false，number 為十進位字面，text、json 為原文。
//   - Summary：`<reason>: <人讀訊息>`，≤ 1,024 bytes，不得含參數值中的機密。
type Outcome struct {
	Kind    Kind
	Value   string
	Summary string
}

// Value 建立取得值的結果。
func Value(v string) Outcome { return Outcome{Kind: KindValue, Value: v} }

// Fail 建立非值結果，summary 組成 `<reason>: <msg>` 並在 UTF-8 邊界截到上限內。
func Fail(kind Kind, reason, msg string) Outcome {
	s := reason + ": " + msg
	if len(s) > summaryMax {
		cut := summaryMax
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut]
	}
	return Outcome{Kind: kind, Summary: s}
}

// Declared 是項目宣告的語意欄，只在能力目錄該欄為 item 時由 Daemon 層帶入。
type Declared struct {
	ValueType, Kind, Unit, Window string
}

// Request 是一次模組呼叫的輸入。
//   - ItemID：前次樣本的歸屬鍵。
//   - Generation：派工所依快照的世代，同一快照恆同值、換版遞增。
//   - Params：已由 Config 層驗證、secret 引用已解成內容；可含巢狀結構。
type Request struct {
	ItemID     string
	Generation uint64
	Module     string
	Capability string
	Params     map[string]any
	Declared   *Declared
}

// ParamError 是 Validate 的逐項錯誤；Reason 只說違反哪條限制，不回顯參數值。
type ParamError struct {
	Param  string
	Reason string
}

// Module 是單一內建模組的實例，由註冊表按需建立並常駐。
//   - Collect：可被多個項目並行呼叫；ctx 結束後盡速以 Fail(KindError, ReasonCanceled, …) 返回。
//   - Close：釋放模組資源；註冊表保證呼叫時已無進行中的 Collect。
type Module interface {
	Collect(ctx context.Context, req Request) Outcome
	Close()
}

// Registration 是一個模組的註冊項，供註冊表建立實例與做無實例的參數驗證。
//   - New：建立實例；需前次樣本的能力經傳入的 Baselines 存取基準。
//   - Validate：純函式，不建立模組、不做 I/O；查無能力時回 ReasonUnknownCapability。
type Registration struct {
	New      func(b *Baselines) Module
	Validate func(capability string, params map[string]any) []ParamError
}
