// Package config 定義收集器設定檔（TOML）的格式，解析成泛型樹後逐鍵做 schema 檢查，產出帶預設值的型別化設定。
// 檔案信任、secret 解析、能力目錄核對與快照組裝不在此檔，由載入驗證流程接續。
package config

import (
	"fmt"
	"net/netip"
	"path/filepath"
)

// 錯誤代碼：清單定義於設計文件〈設定契約〉的載入驗證契約；此處只列 schema 檢查會產出者
const (
	CodeSyntaxError        = "syntax_error"
	CodeUnknownKey         = "unknown_key"
	CodeMissingField       = "missing_field"
	CodeInvalidType        = "invalid_type"
	CodeInvalidValue       = "invalid_value"
	CodeFieldNotApplicable = "field_not_applicable"
	CodeFieldConflict      = "field_conflict"
	CodeDuplicateID        = "duplicate_id"
)

// Error 是一筆設定錯誤；Line 只有語法錯誤才有，Key 為點號路徑（如 item.params.headers），Message 不含設定值
type Error struct {
	Code    string
	File    string
	Line    int
	ItemID  string
	Key     string
	Message string
}

func (e Error) Error() string {
	loc := e.File
	if e.Line > 0 {
		loc = fmt.Sprintf("%s:%d", loc, e.Line)
	}
	if e.ItemID != "" {
		loc += " item " + e.ItemID
	}
	if e.Key != "" {
		loc += " " + e.Key
	}
	return fmt.Sprintf("%s: %s: %s", loc, e.Code, e.Message)
}

// Config 是通過 schema 檢查後的設定；預設值已套用，路徑欄位已轉為絕對路徑
type Config struct {
	Dir   string // 設定檔所在目錄（絕對路徑），相對路徑的基準
	Agent Agent
	API   API
	Store Store
	Exec  Exec
	Relay Relay
	Items []Item
}

// Agent 是 [agent] 區段
type Agent struct {
	ID       string
	StateDir string
}

// API 是 [api] 區段；AllowCIDRs 為空表示不限來源
type API struct {
	Listen      string
	AllowCIDRs  []netip.Prefix
	TLSCertFile string
	TLSKeyFile  string
	TokenFile   string
}

// Store 是 [store] 區段；換算成 bytes 與秒由快照組裝負責
type Store struct {
	MaxMB       int
	MaxAgeHours int
}

// Exec 是 [exec] 區段
type Exec struct {
	MaxConcurrency        int
	DefaultTimeoutSeconds int
}

// Relay 是 [relay] 區段（D04-IF01）；Enabled 為 false 時其餘欄位只做過格式檢查、不生效
type Relay struct {
	Enabled    bool
	AllowCIDRs []netip.Prefix
	TokenFile  string
	Targets    []RelayTarget
}

// RelayTarget 是一個 [[relay.target]]：標籤 → 上游 base URL；CA 由載入驗證讀入，CAFile 為空表示用系統 CA
type RelayTarget struct {
	Tag    string
	URL    string
	CAFile string
	CA     []byte
}

// Item 是一個 [[item]]；Module 與 Script 恰有一個非空。
// 語意欄位（ValueType、Kind、Unit、Window）空字串表示未填，module 項目的最終值待能力目錄核對後才定。
type Item struct {
	ID              string
	IntervalMinutes int
	TimeoutSeconds  int
	Module          string
	Capability      string
	Params          map[string]any // 泛型樹原樣保留，secret 引用由 secret 解析處理
	Script          string
	Args            []string
	Env             map[string]any // 值應為 secret 引用，由 secret 解析檢查
	ValueType       string
	Kind            string
	Unit            string
	Window          string
	Target          string
	Tags            map[string]string
	Description     *string // nil 表示省略
}

// Abs 把設定中的路徑轉為絕對路徑：相對路徑以設定檔所在目錄為基準
func (c *Config) Abs(p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(c.Dir, p)
}
