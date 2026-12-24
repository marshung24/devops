package config

// 設定載入與驗證（D01-IF04、D01-FL12）：唯一載入入口。串起信任檢查、解析、能力目錄核對、secret 解析、
// 模組參數驗證與有效定義投影，一次收集全部錯誤；全部通過才回不可變快照，否則只回錯誤清單。

import (
	"bytes"
	"crypto/x509"
	"maps"
	"net/netip"
	"slices"
	"sort"

	"monitor-agent/internal/plugin"
)

// 錯誤代碼：載入驗證流程才會產出者（schema 與檔案信任的代碼見 config.go、trust.go）
const (
	CodeUnknownModule     = "unknown_module"
	CodeUnknownCapability = "unknown_capability"
	CodeInvalidParams     = "invalid_params"
	CodeSemanticMismatch  = "semantic_mismatch"
	CodeRestartRequired   = "restart_required"
)

// tokenMinBytes 是 API token 去尾端換行後的最少位元組數（D01-IF03 api.token_file）
const tokenMinBytes = 32

// Mode 是載入模式
type Mode string

const (
	ModeStartup Mode = "startup"
	ModeReload  Mode = "reload"
)

// paramValidator 是模組參數驗證（D01-IF06 Validate）；只用純函式驗證，不建立模組
var paramValidator = plugin.NewRegistry(plugin.Builtins())

// Snapshot 是通過完整驗證的設定快照；建立後不可修改，呼叫端換上即生效。
// Items 依設定檔順序，語意欄已定值（不適用或未宣告為空字串），Params／Env 中的 secret 引用已換成 Secret。
type Snapshot struct {
	Collector  Collector
	Items      []Item
	DefVersion string
	Effective  Effective
}

// Collector 是收集器層級設定（只在啟動時生效，D01-ADR07）；路徑為絕對路徑，憑證、私鑰與 token 已讀入
type Collector struct {
	AgentID               string
	StateDir              string
	Listen                string
	AllowCIDRs            []netip.Prefix
	TLSCertFile           string
	TLSKeyFile            string
	TokenFile             string
	TLSCert               []byte
	TLSKey                Secret
	Token                 Secret
	MaxBytes              int64 // store.max_mb × 1,048,576
	MaxAgeSeconds         int64 // store.max_age_hours × 3,600
	MaxConcurrency        int
	DefaultTimeoutSeconds int
	Relay                 Relay  // 轉送（D04-IF01）；啟用時 Targets 的 CA 已讀入
	RelayToken            Secret // 轉送 token；轉送關閉時為空
}

// Load 載入並完整驗證設定檔 path：任何一步出錯都繼續收集，回快照或依檔案、行、項目、鍵排序的全部錯誤。
// t 決定收集器帳號；reload 時 running 為執行中快照，收集器層級設定與其不同即 restart_required。無副作用。
func Load(t *Trust, path string, mode Mode, running *Snapshot) (*Snapshot, []Error) {
	data, e := t.ReadTrusted(path)
	if e != nil {
		return nil, []Error{*e}
	}
	cfg, errs := Parse(path, data)
	if cfg == nil {
		return nil, errs
	}
	l := &loader{t: t, cfg: cfg, file: path, errs: errs}

	// 項目：逐項核對來源並解析 secret；語意欄定值後的原始項目供投影，解析後的項目進快照
	raw := make([]Item, 0, len(cfg.Items))
	resolved := make([]Item, 0, len(cfg.Items))
	for _, it := range cfg.Items {
		var r Item
		if it.Module != "" {
			it, r = l.moduleItem(it)
		} else {
			r = l.scriptItem(it)
		}
		raw, resolved = append(raw, it), append(resolved, r)
	}

	coll := l.collector()
	// 收集器層級本身有錯時不比對，避免讀不到的檔案再多報一筆 restart_required
	if mode == ModeReload && running != nil && !l.collectorFailed() {
		l.compareCollector(coll, running.Collector)
	}

	if len(l.errs) > 0 {
		return nil, sortErrors(l.errs)
	}
	eff, err := Project(&Config{Dir: cfg.Dir, Items: raw})
	if err != nil {
		return nil, []Error{{Code: CodeInvalidParams, File: path, Message: err.Error()}}
	}
	return &Snapshot{Collector: coll, Items: resolved, DefVersion: eff.DefVersion, Effective: eff}, nil
}

// loader 是單次載入的錯誤累積器
type loader struct {
	t    *Trust
	cfg  *Config
	file string
	errs []Error
}

func (l *loader) fail(code, itemID, key, msg string) {
	l.errs = append(l.errs, Error{Code: code, File: l.file, ItemID: itemID, Key: key, Message: msg})
}

// moduleItem 核對 module 項目：查能力目錄、語意欄定值、解析 params 的 secret、交模組驗證參數。
// 回傳語意欄已定值的原始項目與 params 已解析的項目；查無能力時兩者皆原樣。
func (l *loader) moduleItem(it Item) (Item, Item) {
	if it.Capability == "" {
		return it, it // capability 缺漏或型別錯已由 schema 檢查回報
	}
	c, ok := plugin.CatalogLookup(it.Module, it.Capability)
	if !ok {
		if moduleKnown(it.Module) {
			l.fail(CodeUnknownCapability, it.ID, "item.capability", "capability is not in the module catalog")
		} else {
			l.fail(CodeUnknownModule, it.ID, "item.module", "module is not a built-in module")
		}
		return it, it
	}
	l.semantics(&it, c)

	// params：目錄標 Secret 的參數只收 secret 引用；解析失敗時不再驗證，避免以空值誤報參數錯誤
	secret := map[string]bool{}
	for _, p := range c.Params {
		if p.Secret {
			secret[p.Name] = true
		}
		// 目錄標 Path 的字串參數轉為絕對路徑，執行與有效定義同用此值
		if s, ok := it.Params[p.Name].(string); ok && p.Path {
			it.Params = maps.Clone(it.Params)
			it.Params[p.Name] = l.cfg.Abs(s)
		}
	}
	at := Error{File: l.file, ItemID: it.ID, Key: "item.params"}
	tree, errs := l.t.ResolveRefs(l.cfg, it.Params, at, func(p string) bool { return secret[p] })
	l.errs = append(l.errs, errs...)
	r := it
	r.Params, _ = tree.(map[string]any)
	if len(errs) > 0 {
		return it, r
	}
	// 展開欄位的參數（如 json_fields）定義欄位語意、要原樣進有效定義，不接受 secret 引用
	for _, f := range c.Fields {
		if f.Expand != "" && hasSecret(r.Params[f.Expand]) {
			l.fail(CodeInvalidParams, it.ID, "item.params."+f.Expand, "secret references are not accepted here: field semantics go into the effective definition")
			return it, r
		}
	}
	for _, pe := range paramValidator.Validate(it.Module, it.Capability, r.PluginParams()) {
		key := "item.params"
		if pe.Param != "" {
			key += "." + pe.Param
		}
		l.fail(CodeInvalidParams, it.ID, key, pe.Reason)
	}
	return it, r
}

// semantics 依能力目錄為 module 項目的語意欄定值：只有單欄 value 的能力適用項目層語意欄，
// value_type 先定，非 number 時其餘三欄一律為空；多欄能力的語意逐欄取目錄，項目層填了即不適用
func (l *loader) semantics(it *Item, c plugin.CatalogEntry) {
	type field struct {
		key     string
		val     *string
		catalog string
	}
	if len(c.Fields) != 1 || c.Fields[0].Name != plugin.SingleField {
		for key, val := range map[string]*string{"value_type": &it.ValueType, "kind": &it.Kind, "unit": &it.Unit, "window": &it.Window} {
			if *val != "" {
				l.fail(CodeFieldNotApplicable, it.ID, "item."+key, "not applicable to a multi-field capability")
			}
			*val = ""
		}
		return
	}
	f0 := c.Fields[0]
	fields := []field{
		{"value_type", &it.ValueType, f0.ValueType},
		{"kind", &it.Kind, f0.Kind},
		{"unit", &it.Unit, f0.Unit},
		{"window", &it.Window, f0.Window},
	}
	for i, f := range fields {
		key := "item." + f.key
		if i > 0 && it.ValueType != "number" {
			// value_type 未能定值時已另報錯，不再推論其餘欄位的適用性
			if *f.val != "" && it.ValueType != "" {
				l.fail(CodeFieldNotApplicable, it.ID, key, "not applicable unless value_type is number")
			}
			*f.val = ""
			continue
		}
		switch f.catalog {
		case plugin.ItemDeclared:
			if *f.val == "" {
				l.fail(CodeMissingField, it.ID, key, "required by this capability")
			}
		case "":
			if *f.val != "" {
				l.fail(CodeFieldNotApplicable, it.ID, key, "not applicable to this capability")
			}
		default:
			if *f.val != "" && *f.val != f.catalog {
				l.fail(CodeSemanticMismatch, it.ID, key, "must equal the catalog value "+f.catalog)
			}
			*f.val = f.catalog // 目錄為準，後續欄位依目錄的 value_type 判斷
		}
	}
}

// moduleKnown 判定模組名是否在能力目錄中
func moduleKnown(module string) bool {
	for _, c := range plugin.Catalog() {
		if c.Module == module {
			return true
		}
	}
	return false
}

// scriptItem 核對 script 項目：script 須為受信任且可執行的檔案，env 每個值都只收 secret 引用
func (l *loader) scriptItem(it Item) Item {
	if it.Script != "" {
		if e := l.t.CheckTrusted(it.Script, true); e != nil {
			e.ItemID, e.Key = it.ID, "item.script"
			l.errs = append(l.errs, *e)
		}
	}
	at := Error{File: l.file, ItemID: it.ID, Key: "item.env"}
	tree, errs := l.t.ResolveRefs(l.cfg, it.Env, at, AllSecret)
	l.errs = append(l.errs, errs...)
	it.Env, _ = tree.(map[string]any)
	return it
}

// collector 組出收集器層級設定並讀入憑證、私鑰與 token；路徑缺漏已由 schema 檢查回報，不再讀取
func (l *loader) collector() Collector {
	a := l.cfg.API
	c := Collector{
		AgentID: l.cfg.Agent.ID, StateDir: l.cfg.Agent.StateDir,
		Listen: a.Listen, AllowCIDRs: a.AllowCIDRs,
		TLSCertFile: a.TLSCertFile, TLSKeyFile: a.TLSKeyFile, TokenFile: a.TokenFile,
		MaxBytes:              int64(l.cfg.Store.MaxMB) << 20,
		MaxAgeSeconds:         int64(l.cfg.Store.MaxAgeHours) * 3600,
		MaxConcurrency:        l.cfg.Exec.MaxConcurrency,
		DefaultTimeoutSeconds: l.cfg.Exec.DefaultTimeoutSeconds,
	}
	keep := func(key string, e *Error) {
		e.Key = key
		l.errs = append(l.errs, *e)
	}
	if a.TLSCertFile != "" {
		data, e := l.t.ReadTrusted(a.TLSCertFile)
		if e != nil {
			keep("api.tls_cert_file", e)
		}
		c.TLSCert = data
	}
	if a.TLSKeyFile != "" {
		data, e := l.t.ReadSecret(a.TLSKeyFile)
		if e != nil {
			keep("api.tls_key_file", e)
		}
		c.TLSKey = Secret{Ref: a.TLSKeyFile, value: data}
	}
	if a.TokenFile != "" {
		data, e := l.t.ReadSecret(a.TokenFile)
		if e == nil && len(data) < tokenMinBytes {
			e = &Error{Code: CodeSecretInvalidContent, File: a.TokenFile, Message: "API token must be at least 32 bytes"}
		}
		if e != nil {
			keep("api.token_file", e)
		}
		c.Token = Secret{Ref: a.TokenFile, value: data}
	}
	c.Relay, c.RelayToken = l.relay(c.Token.value)
	return c
}

// relay 組出轉送設定；只有啟用時才讀轉送 token 與上游 CA（D04-IF01），token 與 API token 相同即 field_conflict
func (l *loader) relay(apiToken []byte) (Relay, Secret) {
	r := l.cfg.Relay
	r.Targets = slices.Clone(r.Targets)
	if !r.Enabled {
		return r, Secret{}
	}
	var tok Secret
	if r.TokenFile != "" {
		data, e := l.t.ReadSecret(r.TokenFile)
		if e == nil && len(data) < tokenMinBytes {
			e = &Error{Code: CodeSecretInvalidContent, File: r.TokenFile, Message: "relay token must be at least 32 bytes"}
		}
		if e == nil && len(apiToken) > 0 && bytes.Equal(data, apiToken) {
			e = &Error{Code: CodeFieldConflict, File: l.file, Message: "relay token must differ from the API token"}
		}
		if e != nil {
			e.Key = "relay.token_file"
			l.errs = append(l.errs, *e)
		}
		tok = Secret{Ref: r.TokenFile, value: data}
	}
	for i, t := range r.Targets {
		if t.CAFile == "" {
			continue
		}
		data, e := l.t.ReadTrusted(t.CAFile)
		if e == nil && !x509.NewCertPool().AppendCertsFromPEM(data) {
			e = &Error{Code: CodeInvalidValue, File: t.CAFile, Message: "ca_file contains no PEM certificate"}
		}
		if e != nil {
			e.Key = "relay.target.ca_file"
			l.errs = append(l.errs, *e)
		}
		r.Targets[i].CA = data
	}
	return r, tok
}

// collectorFailed 判定是否已有不屬於任何項目的錯誤（頂層與收集器層級區段）
func (l *loader) collectorFailed() bool {
	for _, e := range l.errs {
		if e.ItemID == "" {
			return true
		}
	}
	return false
}

// compareCollector 逐鍵比對新舊收集器層級設定（含憑證、私鑰、token 內容），不同者各記一筆 restart_required
func (l *loader) compareCollector(n, o Collector) {
	bothOn := n.Relay.Enabled && o.Relay.Enabled // 轉送關閉時不讀 token 與 CA，內容只在兩邊都啟用時可比
	diffs := []struct {
		key  string
		same bool
	}{
		{"agent.id", n.AgentID == o.AgentID},
		{"agent.state_dir", n.StateDir == o.StateDir},
		{"api.listen", n.Listen == o.Listen},
		{"api.allow_cidrs", slices.Equal(n.AllowCIDRs, o.AllowCIDRs)},
		{"api.tls_cert_file", n.TLSCertFile == o.TLSCertFile && bytes.Equal(n.TLSCert, o.TLSCert)},
		{"api.tls_key_file", n.TLSKeyFile == o.TLSKeyFile && bytes.Equal(n.TLSKey.value, o.TLSKey.value)},
		{"api.token_file", n.TokenFile == o.TokenFile && bytes.Equal(n.Token.value, o.Token.value)},
		{"store.max_mb", n.MaxBytes == o.MaxBytes},
		{"store.max_age_hours", n.MaxAgeSeconds == o.MaxAgeSeconds},
		{"exec.max_concurrency", n.MaxConcurrency == o.MaxConcurrency},
		{"exec.default_timeout_seconds", n.DefaultTimeoutSeconds == o.DefaultTimeoutSeconds},
		{"relay.enabled", n.Relay.Enabled == o.Relay.Enabled},
		{"relay.allow_cidrs", slices.Equal(n.Relay.AllowCIDRs, o.Relay.AllowCIDRs)},
		{"relay.token_file", n.Relay.TokenFile == o.Relay.TokenFile && (!bothOn || bytes.Equal(n.RelayToken.value, o.RelayToken.value))},
		{"relay.target", slices.EqualFunc(n.Relay.Targets, o.Relay.Targets, func(a, b RelayTarget) bool {
			return a.Tag == b.Tag && a.URL == b.URL && a.CAFile == b.CAFile
		})},
		// 上游清單本身不同時已由 relay.target 回報，這裡只比同位置的 CA 內容
		{"relay.target.ca_file", !bothOn || len(n.Relay.Targets) != len(o.Relay.Targets) || slices.EqualFunc(n.Relay.Targets, o.Relay.Targets, func(a, b RelayTarget) bool {
			return bytes.Equal(a.CA, b.CA)
		})},
	}
	for _, d := range diffs {
		if !d.same {
			l.fail(CodeRestartRequired, "", d.key, "collector-level setting or file content differs from the running one; restart to apply")
		}
	}
}

// sortErrors 依檔案、行、項目、鍵穩定排序
func sortErrors(errs []Error) []Error {
	sort.SliceStable(errs, func(i, j int) bool {
		a, b := errs[i], errs[j]
		switch {
		case a.File != b.File:
			return a.File < b.File
		case a.Line != b.Line:
			return a.Line < b.Line
		case a.ItemID != b.ItemID:
			return a.ItemID < b.ItemID
		}
		return a.Key < b.Key
	})
	return errs
}

// PluginParams 回傳交給模組（D01-IF06 Validate、Request.Params）的 params：Secret 換成字串內容，其餘原樣。
// 結果含機密，只供模組呼叫，不得寫入 log 或錯誤。
func (it Item) PluginParams() map[string]any {
	out, _ := pluginValue(it.Params).(map[string]any)
	return out
}

func pluginValue(node any) any {
	switch v := node.(type) {
	case Secret:
		return string(v.value)
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, c := range v {
			out[k] = pluginValue(c)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, c := range v {
			out[i] = pluginValue(c)
		}
		return out
	}
	return node
}

// hasSecret 判定已解析的參數樹中是否含 secret 引用
func hasSecret(node any) bool {
	switch v := node.(type) {
	case Secret:
		return true
	case map[string]any:
		for _, x := range v {
			if hasSecret(x) {
				return true
			}
		}
	case []any:
		for _, x := range v {
			if hasSecret(x) {
				return true
			}
		}
	}
	return false
}
