package config

import (
	"errors"
	"net"
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/BurntSushi/toml"
)

// 欄位格式；長度上限已含在樣式內
var (
	agentIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,62}$`)
	itemIDPattern  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)
	envKeyPattern  = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
	tagKeyPattern  = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	windowPattern  = regexp.MustCompile(`^(instant|since_previous_sample|since_counter_reset|moving_average:[1-9][0-9]*)$`)
)

// 各區段允許的鍵
var (
	topKeys   = []string{"agent", "api", "store", "exec", "relay", "item"}
	agentKeys = []string{"id", "state_dir"}
	apiKeys   = []string{"listen", "allow_cidrs", "tls_cert_file", "tls_key_file", "token_file"}
	storeKeys = []string{"max_mb", "max_age_hours"}
	execKeys  = []string{"max_concurrency", "default_timeout_seconds"}
	itemKeys  = []string{"id", "interval_minutes", "timeout_seconds", "module", "capability", "params", "script",
		"args", "env", "value_type", "kind", "unit", "window", "target", "tags", "description"}
)

// [relay] 的鍵與標籤格式（D04-IF01）
var (
	relayKeys       = []string{"enabled", "allow_cidrs", "token_file", "target"}
	relayTargetKeys = []string{"tag", "url", "ca_file"}
	relayTagPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)
)

const envReservedPrefix = "MONITOR_AGENT_"

// Parse 解析設定檔內容並做 schema 檢查。
// path 用於錯誤定位與相對路徑基準；回傳全部錯誤而非第一個。
// 語法錯誤時回 nil 設定；其餘錯誤仍回盡力填好的設定，供後續檢查繼續收集錯誤。
func Parse(path string, data []byte) (*Config, []Error) {
	c := &checker{file: path}
	var raw map[string]any
	if _, err := toml.Decode(string(data), &raw); err != nil {
		e := Error{Code: CodeSyntaxError, File: path, Message: err.Error()}
		var pe toml.ParseError
		if errors.As(err, &pe) {
			e.Line, e.Message = pe.Position.Line, pe.Message
		}
		return nil, []Error{e}
	}

	dir, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		dir = filepath.Dir(path)
	}
	cfg := &Config{Dir: dir}
	top := c.root(raw)
	top.unknownKeys(topKeys)

	// 收集器層級區段：缺區段等同空區段，必填鍵各自回報缺漏
	agent := top.section("agent", agentKeys)
	cfg.Agent.ID = agent.pattern("id", true, agentIDPattern)
	cfg.Agent.StateDir = c.absOrEmpty(cfg, agent.path("state_dir", true))

	api := top.section("api", apiKeys)
	cfg.API.Listen = api.listen("listen", ":9851")
	cfg.API.AllowCIDRs = api.cidrs("allow_cidrs")
	cfg.API.TLSCertFile = c.absOrEmpty(cfg, api.path("tls_cert_file", true))
	cfg.API.TLSKeyFile = c.absOrEmpty(cfg, api.path("tls_key_file", true))
	cfg.API.TokenFile = c.absOrEmpty(cfg, api.path("token_file", true))

	store := top.section("store", storeKeys)
	cfg.Store.MaxMB = store.intRange("max_mb", 256, 16, 102400)
	cfg.Store.MaxAgeHours = store.intRange("max_age_hours", 72, 1, 8760)

	exec := top.section("exec", execKeys)
	cfg.Exec.MaxConcurrency = exec.intRange("max_concurrency", 8, 1, 64)
	cfg.Exec.DefaultTimeoutSeconds = exec.intRange("default_timeout_seconds", 30, 1, 3600)

	cfg.Relay = c.relay(cfg, top.section("relay", relayKeys))

	// 項目：逐項檢查後再比對 id 重複
	seen := map[string]bool{}
	for _, t := range top.tables("item") {
		it := c.item(cfg, t)
		if it.ID != "" {
			if seen[it.ID] {
				t.fail(CodeDuplicateID, "id", "item id is not unique in the config file")
			}
			seen[it.ID] = true
		}
		cfg.Items = append(cfg.Items, it)
	}
	return cfg, c.errs
}

// relay 檢查 [relay]（D04-IF01）：關閉時其餘鍵可省、有填仍檢查格式；啟用時白名單、token 與至少一個上游必填
func (c *checker) relay(cfg *Config, t *table) Relay {
	r := Relay{
		Enabled:    t.boolean("enabled"),
		AllowCIDRs: t.cidrs("allow_cidrs"),
		TokenFile:  c.absOrEmpty(cfg, t.path("token_file", false)),
	}
	_, hasCIDRs := t.m["allow_cidrs"]
	switch {
	case r.Enabled && !hasCIDRs:
		t.fail(CodeMissingField, "allow_cidrs", "required when relay is enabled")
	case r.Enabled && isEmptyArray(t.m["allow_cidrs"]):
		t.fail(CodeInvalidValue, "allow_cidrs", "must not be empty when relay is enabled")
	}
	if _, ok := t.m["token_file"]; r.Enabled && !ok {
		t.fail(CodeMissingField, "token_file", "required when relay is enabled")
	}
	targets, hasTargets := t.m["target"]
	switch {
	case r.Enabled && !hasTargets:
		t.fail(CodeMissingField, "target", "at least one target is required when relay is enabled")
	case hasTargets && isEmptyArray(targets):
		t.fail(CodeInvalidValue, "target", "must have at least one target")
	}
	seen := map[string]bool{}
	for _, tt := range t.tables("target") {
		tt.unknownKeys(relayTargetKeys)
		rt := RelayTarget{
			Tag:    tt.pattern("tag", true, relayTagPattern),
			URL:    tt.upstreamURL("url"),
			CAFile: c.absOrEmpty(cfg, tt.path("ca_file", false)),
		}
		if rt.Tag != "" {
			if seen[rt.Tag] {
				tt.fail(CodeDuplicateID, "tag", "relay target tag is not unique")
			}
			seen[rt.Tag] = true
		}
		if rt.CAFile != "" && strings.HasPrefix(rt.URL, "http://") {
			tt.fail(CodeInvalidValue, "ca_file", "applies only to an https upstream")
		}
		r.Targets = append(r.Targets, rt)
	}
	return r
}

// upstreamURL 檢查轉送上游：http 或 https、有主機，不帶 userinfo、query 與 fragment；不符記 invalid_value 並回空字串
func (t *table) upstreamURL(k string) string {
	s := t.str(k, true, "")
	if !t.isString(k) {
		return ""
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.Hostname() == "" ||
		u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || strings.Contains(s, "#") {
		t.fail(CodeInvalidValue, k, "must be http:// or https://host[:port][/path] without userinfo, query or fragment")
		return ""
	}
	return s
}

// item 檢查一個 [[item]]：來源二擇一、條件式必填、只限某來源的欄位與語意欄位
func (c *checker) item(cfg *Config, t *table) Item {
	t.unknownKeys(itemKeys)
	it := Item{
		ID:              t.pattern("id", true, itemIDPattern),
		IntervalMinutes: t.intRange("interval_minutes", 0, 1, -1),
		TimeoutSeconds:  t.intRange("timeout_seconds", cfg.Exec.DefaultTimeoutSeconds, 1, 3600),
		Module:          t.str("module", false, ""),
		Script:          c.absOrEmpty(cfg, t.path("script", false)),
		ValueType:       t.enum("value_type", "bool", "number", "text", "json"),
		Kind:            t.enum("kind", "gauge", "counter"),
		Unit:            t.printable("unit", 1, 32),
		Window:          t.pattern("window", false, windowPattern),
		Target:          t.printable("target", 1, 128),
		Tags:            t.tags("tags"),
	}
	if it.Target == "" {
		it.Target = "self"
	}
	if d, ok := t.string("description"); ok {
		if utf8.RuneCountInString(d) > 256 {
			t.fail(CodeInvalidValue, "description", "must be at most 256 characters")
		}
		it.Description = &d
	}

	// 來源：module 與 script 恰填一個，另一來源專屬的欄位不得出現
	_, hasModule := t.m["module"]
	_, hasScript := t.m["script"]
	switch {
	case hasModule && hasScript:
		t.fail(CodeFieldConflict, "script", "module and script are mutually exclusive")
	case !hasModule && !hasScript:
		t.fail(CodeMissingField, "module", "exactly one of module or script is required")
	case hasModule:
		it.Capability = t.str("capability", true, "")
		it.Params = t.genericTable("params")
		t.notApplicable("module item", "args", "env")
	case hasScript:
		it.Args = t.strings("args", 64)
		it.Env = t.env("env")
		t.notApplicable("script item", "capability", "params")
		scriptSemantics(t, it)
	}
	return it
}

// scriptSemantics 套用 script 項目的語意欄位規則：value_type 必填；number 另須 kind 與 unit；非 number 不得填三欄。
// module 項目依能力目錄核對，不在此處。
func scriptSemantics(t *table, it Item) {
	if _, ok := t.m["value_type"]; !ok {
		t.fail(CodeMissingField, "value_type", "value_type is required for script items")
		return
	}
	switch it.ValueType {
	case "":
		return // 型別或值已報錯，無從判斷適用性
	case "number":
		for _, k := range []string{"kind", "unit"} {
			if _, ok := t.m[k]; !ok {
				t.fail(CodeMissingField, k, k+" is required when value_type is number")
			}
		}
	default:
		t.notApplicable("value_type "+it.ValueType, "kind", "unit", "window")
	}
}

// absOrEmpty 把非空路徑轉為絕對路徑，空值原樣回傳
func (c *checker) absOrEmpty(cfg *Config, p string) string {
	if p == "" {
		return ""
	}
	return cfg.Abs(p)
}

// checker 累積錯誤；所有檢查都繼續往下收集，不提早返回
type checker struct {
	file string
	errs []Error
}

// table 是泛型樹中的一層 table，prefix 為點號路徑前綴，itemID 標出所屬項目
type table struct {
	c      *checker
	m      map[string]any
	prefix string
	itemID string
}

func (c *checker) root(m map[string]any) *table { return &table{c: c, m: m} }

func (t *table) key(k string) string {
	if t.prefix == "" {
		return k
	}
	return t.prefix + "." + k
}

func (t *table) fail(code, k, msg string) {
	t.c.errs = append(t.c.errs, Error{Code: code, File: t.c.file, ItemID: t.itemID, Key: t.key(k), Message: msg})
}

// unknownKeys 依鍵名排序回報未定義的鍵
func (t *table) unknownKeys(allowed []string) {
	ok := map[string]bool{}
	for _, k := range allowed {
		ok[k] = true
	}
	for _, k := range sortedKeys(t.m) {
		if !ok[k] {
			t.fail(CodeUnknownKey, k, "unknown key")
		}
	}
}

// notApplicable 回報不適用於此項目的鍵
func (t *table) notApplicable(why string, keys ...string) {
	for _, k := range keys {
		if _, ok := t.m[k]; ok {
			t.fail(CodeFieldNotApplicable, k, "not applicable to "+why)
		}
	}
}

// section 取出頂層區段並檢查未定義的鍵；缺區段回空 table
func (t *table) section(k string, allowed []string) *table {
	s := &table{c: t.c, m: map[string]any{}, prefix: t.key(k)}
	if v, ok := t.m[k]; ok {
		if m, isMap := v.(map[string]any); isMap {
			s.m = m
		} else {
			t.fail(CodeInvalidType, k, "must be a table")
		}
	}
	s.unknownKeys(allowed)
	return s
}

// tables 取出 table 陣列（[[k]]）；項目的 itemID 取自其 id（若為字串）
func (t *table) tables(k string) []*table {
	v, ok := t.m[k]
	if !ok {
		return nil
	}
	var ms []map[string]any
	switch a := v.(type) {
	case []map[string]any:
		ms = a
	case []any:
		for _, e := range a {
			m, isMap := e.(map[string]any)
			if !isMap {
				t.fail(CodeInvalidType, k, "must be an array of tables")
				return nil
			}
			ms = append(ms, m)
		}
	default:
		t.fail(CodeInvalidType, k, "must be an array of tables")
		return nil
	}
	out := make([]*table, 0, len(ms))
	for _, m := range ms {
		id, _ := m["id"].(string)
		out = append(out, &table{c: t.c, m: m, prefix: t.key(k), itemID: id})
	}
	return out
}

// string 取字串鍵；不存在回 ok=false，型別不符記 invalid_type
func (t *table) string(k string) (string, bool) {
	v, ok := t.m[k]
	if !ok {
		return "", false
	}
	s, isStr := v.(string)
	if !isStr {
		t.fail(CodeInvalidType, k, "must be a string")
		return "", false
	}
	return s, true
}

// str 取字串鍵；required 時缺漏記 missing_field，省略時回 def
func (t *table) str(k string, required bool, def string) string {
	if _, ok := t.m[k]; !ok {
		if required {
			t.fail(CodeMissingField, k, "required")
		}
		return def
	}
	s, _ := t.string(k)
	return s
}

// pattern 取字串鍵並比對樣式，不符記 invalid_value 並回空字串
func (t *table) pattern(k string, required bool, re *regexp.Regexp) string {
	s := t.str(k, required, "")
	if t.isString(k) && !re.MatchString(s) {
		t.fail(CodeInvalidValue, k, "must match "+re.String())
		return ""
	}
	return s
}

func (t *table) isString(k string) bool { _, ok := t.m[k].(string); return ok }

// path 取非空字串路徑；轉絕對路徑由呼叫端處理
func (t *table) path(k string, required bool) string {
	s := t.str(k, required, "")
	if t.isString(k) && s == "" {
		t.fail(CodeInvalidValue, k, "must not be empty")
	}
	return s
}

// enum 取列舉字串，不在清單內記 invalid_value 並回空字串
func (t *table) enum(k string, allowed ...string) string {
	s, ok := t.string(k)
	if !ok {
		return ""
	}
	for _, a := range allowed {
		if s == a {
			return s
		}
	}
	t.fail(CodeInvalidValue, k, "must be one of "+strings.Join(allowed, ", "))
	return ""
}

// printable 取 min～max 個可列印字元的字串，不符記 invalid_value 並回空字串
func (t *table) printable(k string, min, max int) string {
	s, ok := t.string(k)
	if !ok {
		return ""
	}
	if !isPrintable(s, min, max) {
		t.fail(CodeInvalidValue, k, "must be "+strconv.Itoa(min)+" to "+strconv.Itoa(max)+" printable characters")
		return ""
	}
	return s
}

// intRange 取整數鍵（小數視為型別錯誤）並檢查範圍；max < 0 表示無上限，def == 0 表示必填
func (t *table) intRange(k string, def, min, max int) int {
	v, ok := t.m[k]
	if !ok {
		if def == 0 {
			t.fail(CodeMissingField, k, "required")
		}
		return def
	}
	n, isInt := v.(int64)
	if !isInt {
		t.fail(CodeInvalidType, k, "must be an integer")
		return def
	}
	if n < int64(min) || max >= 0 && n > int64(max) {
		msg := "must be >= " + strconv.Itoa(min)
		if max >= 0 {
			msg = "must be between " + strconv.Itoa(min) + " and " + strconv.Itoa(max)
		}
		t.fail(CodeInvalidValue, k, msg)
		return def
	}
	return int(n)
}

// boolean 取布林鍵，省略或型別不符為 false
func (t *table) boolean(k string) bool {
	v, ok := t.m[k]
	if !ok {
		return false
	}
	b, isBool := v.(bool)
	if !isBool {
		t.fail(CodeInvalidType, k, "must be a boolean")
	}
	return b
}

// isEmptyArray 判定值為空陣列（table 陣列或一般陣列）
func isEmptyArray(v any) bool {
	switch a := v.(type) {
	case []any:
		return len(a) == 0
	case []map[string]any:
		return len(a) == 0
	}
	return false
}

// strings 取字串陣列，至多 max 個（max < 0 不限）
func (t *table) strings(k string, max int) []string {
	v, ok := t.m[k]
	if !ok {
		return []string{}
	}
	a, isArr := v.([]any)
	if !isArr {
		t.fail(CodeInvalidType, k, "must be an array of strings")
		return []string{}
	}
	out := make([]string, 0, len(a))
	for _, e := range a {
		s, isStr := e.(string)
		if !isStr {
			t.fail(CodeInvalidType, k, "must be an array of strings")
			return []string{}
		}
		out = append(out, s)
	}
	if max >= 0 && len(out) > max {
		t.fail(CodeInvalidValue, k, "must have at most "+strconv.Itoa(max)+" elements")
	}
	return out
}

// genericTable 取 table 原樣回傳，省略時為空 table
func (t *table) genericTable(k string) map[string]any {
	v, ok := t.m[k]
	if !ok {
		return map[string]any{}
	}
	m, isMap := v.(map[string]any)
	if !isMap {
		t.fail(CodeInvalidType, k, "must be a table")
		return map[string]any{}
	}
	return m
}

// env 檢查環境變數名稱：大寫樣式且不得用保留前綴；值原樣保留
func (t *table) env(k string) map[string]any {
	m := t.genericTable(k)
	for _, name := range sortedKeys(m) {
		if !envKeyPattern.MatchString(name) {
			t.fail(CodeInvalidValue, k+"."+name, "env name must match "+envKeyPattern.String())
		} else if strings.HasPrefix(name, envReservedPrefix) {
			t.fail(CodeInvalidValue, k+"."+name, "env name must not start with "+envReservedPrefix)
		}
	}
	return m
}

// tags 檢查標籤：至多 16 組，鍵符合樣式，值為 1～128 個可列印字元
func (t *table) tags(k string) map[string]string {
	m := t.genericTable(k)
	out := map[string]string{}
	if len(m) > 16 {
		t.fail(CodeInvalidValue, k, "must have at most 16 tags")
	}
	for _, name := range sortedKeys(m) {
		key := k + "." + name
		if !tagKeyPattern.MatchString(name) {
			t.fail(CodeInvalidValue, key, "tag key must match "+tagKeyPattern.String())
			continue
		}
		s, isStr := m[name].(string)
		switch {
		case !isStr:
			t.fail(CodeInvalidType, key, "must be a string")
		case !isPrintable(s, 1, 128):
			t.fail(CodeInvalidValue, key, "must be 1 to 128 printable characters")
		default:
			out[name] = s
		}
	}
	return out
}

// listen 檢查 host:port；host 可空白表示所有位址，port 為 1～65535
func (t *table) listen(k, def string) string {
	s, ok := t.string(k)
	if !ok {
		if _, present := t.m[k]; present {
			return ""
		}
		return def
	}
	_, port, err := net.SplitHostPort(s)
	if n, perr := strconv.ParseUint(port, 10, 16); err != nil || perr != nil || n == 0 {
		t.fail(CodeInvalidValue, k, "must be host:port with port 1-65535")
		return ""
	}
	return s
}

// cidrs 檢查來源白名單：每項為 IPv4 或 IPv6 CIDR
func (t *table) cidrs(k string) []netip.Prefix {
	out := []netip.Prefix{}
	for _, s := range t.strings(k, -1) {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			t.fail(CodeInvalidValue, k, "each entry must be an IPv4 or IPv6 CIDR")
			continue
		}
		out = append(out, p)
	}
	return out
}

// isPrintable 判斷字元數在 min～max 且全為可列印字元
func isPrintable(s string, min, max int) bool {
	n := utf8.RuneCountInString(s)
	if n < min || n > max || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}

func sortedKeys(m map[string]any) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}
