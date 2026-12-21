package config

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

// 合法的最小收集器區段，供各案例接上 [[item]]
const baseConf = `
[agent]
id = "agent-01"
state_dir = "/var/lib/monitor-agent"
[api]
tls_cert_file = "tls/agent.crt"
tls_key_file = "secrets/agent.key"
token_file = "/etc/monitor-agent/token"
`

// 合法的 script 項目
const scriptItem = `
[[item]]
id = "s1"
interval_minutes = 1
script = "scripts/s1.sh"
value_type = "text"
`

// codes 取錯誤的 code@key 清單，方便比對
func codes(errs []Error) []string {
	out := make([]string, 0, len(errs))
	for _, e := range errs {
		out = append(out, e.Code+"@"+e.Key)
	}
	return out
}

func mustParse(t *testing.T, src string) *Config {
	t.Helper()
	cfg, errs := Parse("/etc/monitor-agent/agent.toml", []byte(src))
	if len(errs) > 0 {
		t.Fatalf("unexpected errors: %v", errs)
	}
	return cfg
}

func TestExampleConfigPasses(t *testing.T) {
	data, err := os.ReadFile("../../config-example/agent.toml")
	if err != nil {
		t.Fatal(err)
	}
	cfg, errs := Parse("/etc/monitor-agent/agent.toml", data)
	if len(errs) > 0 {
		t.Fatalf("example config errors: %v", errs)
	}
	if cfg.API.TLSCertFile != "/etc/monitor-agent/tls/agent.crt" || len(cfg.Items) != 1 || cfg.Items[0].TimeoutSeconds != 20 {
		t.Fatalf("unexpected config: %+v", cfg)
	}
}

func TestDefaultsAndAbsolutePaths(t *testing.T) {
	cfg := mustParse(t, baseConf+scriptItem)
	if cfg.API.Listen != ":9851" || len(cfg.API.AllowCIDRs) != 0 {
		t.Errorf("api defaults: %+v", cfg.API)
	}
	if cfg.Store != (Store{MaxMB: 256, MaxAgeHours: 72}) || cfg.Exec != (Exec{MaxConcurrency: 8, DefaultTimeoutSeconds: 30}) {
		t.Errorf("store/exec defaults: %+v %+v", cfg.Store, cfg.Exec)
	}
	it := cfg.Items[0]
	if it.TimeoutSeconds != 30 || it.Target != "self" || it.Description != nil || len(it.Args) != 0 || len(it.Env) != 0 || len(it.Tags) != 0 {
		t.Errorf("item defaults: %+v", it)
	}
	if it.Script != "/etc/monitor-agent/scripts/s1.sh" || cfg.API.TokenFile != "/etc/monitor-agent/token" {
		t.Errorf("paths: %q %q", it.Script, cfg.API.TokenFile)
	}
}

func TestItemTimeoutDefaultsToExecDefault(t *testing.T) {
	cfg := mustParse(t, baseConf+"[exec]\ndefault_timeout_seconds = 90\n"+scriptItem)
	if cfg.Items[0].TimeoutSeconds != 90 {
		t.Errorf("timeout = %d", cfg.Items[0].TimeoutSeconds)
	}
}

// 泛型樹須保留整數與小數之分：整數欄位填小數為 invalid_type
func TestIntegerFieldRejectsFloat(t *testing.T) {
	for _, v := range []string{"0.5", "1.5", "1e1"} {
		src := baseConf + strings.Replace(scriptItem, "interval_minutes = 1", "interval_minutes = "+v, 1)
		_, errs := Parse("a.toml", []byte(src))
		if got := codes(errs); !reflect.DeepEqual(got, []string{"invalid_type@item.interval_minutes"}) {
			t.Errorf("%s: got %v", v, got)
		}
	}
}

func TestSyntaxErrorHasLine(t *testing.T) {
	cfg, errs := Parse("a.toml", []byte("[agent]\nid = \n"))
	if cfg != nil || len(errs) != 1 || errs[0].Code != CodeSyntaxError || errs[0].Line != 2 {
		t.Fatalf("got %v %+v", cfg, errs)
	}
}

func TestCollectorErrors(t *testing.T) {
	src := `
foo = 1
[agent]
id = "Agent_01"
bar = 2
[api]
listen = "127.0.0.1:0"
allow_cidrs = ["198.51.100.0/24", "not-a-cidr"]
token_file = ""
[store]
max_mb = 15
max_age_hours = 8761
[exec]
max_concurrency = 65
default_timeout_seconds = "30"
`
	_, errs := Parse("a.toml", []byte(src))
	want := []string{
		"unknown_key@foo",
		"unknown_key@agent.bar",
		"invalid_value@agent.id",
		"missing_field@agent.state_dir",
		"invalid_value@api.listen",
		"invalid_value@api.allow_cidrs",
		"missing_field@api.tls_cert_file",
		"missing_field@api.tls_key_file",
		"invalid_value@api.token_file",
		"invalid_value@store.max_mb",
		"invalid_value@store.max_age_hours",
		"invalid_value@exec.max_concurrency",
		"invalid_type@exec.default_timeout_seconds",
	}
	if got := codes(errs); !reflect.DeepEqual(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
}

func TestCollectorBoundariesAccepted(t *testing.T) {
	src := baseConf + `listen = "[::1]:65535"
allow_cidrs = ["198.51.100.0/24", "2001:db8::/32"]
[store]
max_mb = 16
max_age_hours = 8760
[exec]
max_concurrency = 64
default_timeout_seconds = 3600
`
	cfg := mustParse(t, src)
	if len(cfg.API.AllowCIDRs) != 2 || cfg.Store.MaxMB != 16 || cfg.Exec.MaxConcurrency != 64 {
		t.Errorf("got %+v", cfg)
	}
}

func TestItemErrors(t *testing.T) {
	cases := []struct {
		name, item string
		want       []string
	}{
		{"source missing", `id = "a"
interval_minutes = 1`, []string{"missing_field@item.module"}},
		{"source conflict", `id = "a"
interval_minutes = 1
module = "os"
capability = "cpu_usage"
script = "x.sh"`, []string{"field_conflict@item.script"}},
		{"module needs capability, script-only keys rejected", `id = "a"
interval_minutes = 1
module = "os"
args = ["x"]
env = { A = "b" }`, []string{"missing_field@item.capability", "field_not_applicable@item.args", "field_not_applicable@item.env"}},
		{"script-only: capability/params rejected", `id = "a"
interval_minutes = 1
script = "x.sh"
value_type = "bool"
capability = "x"
params = {}`, []string{"field_not_applicable@item.capability", "field_not_applicable@item.params"}},
		{"script needs value_type", `id = "a"
interval_minutes = 1
script = "x.sh"`, []string{"missing_field@item.value_type"}},
		{"script number needs kind and unit", `id = "a"
interval_minutes = 1
script = "x.sh"
value_type = "number"`, []string{"missing_field@item.kind", "missing_field@item.unit"}},
		{"script non-number rejects number fields", `id = "a"
interval_minutes = 1
script = "x.sh"
value_type = "text"
kind = "gauge"
unit = "1"
window = "instant"`, []string{"field_not_applicable@item.kind", "field_not_applicable@item.unit", "field_not_applicable@item.window"}},
		{"field formats", `id = "A"
interval_minutes = 0
timeout_seconds = 3601
module = "os"
capability = "cpu_usage"
value_type = "float"
kind = "rate"
unit = ""
window = "moving_average:0"
target = ""
description = "` + strings.Repeat("x", 257) + `"
zzz = 1`, []string{"unknown_key@item.zzz", "invalid_value@item.id", "invalid_value@item.interval_minutes",
			"invalid_value@item.timeout_seconds", "invalid_value@item.value_type", "invalid_value@item.kind",
			"invalid_value@item.unit", "invalid_value@item.window", "invalid_value@item.target", "invalid_value@item.description"}},
		{"interval required", `id = "a"
module = "os"
capability = "cpu_usage"`, []string{"missing_field@item.interval_minutes"}},
		{"args limit and type", `id = "a"
interval_minutes = 1
script = "x.sh"
value_type = "text"
args = [` + strings.Repeat(`"x",`, 65) + `]`, []string{"invalid_value@item.args"}},
		{"env names", `id = "a"
interval_minutes = 1
script = "x.sh"
value_type = "text"
env = { lower = { secret_file = "s" }, MONITOR_AGENT_X = { secret_file = "s" }, DB_PASS = { secret_file = "s" } }`,
			[]string{"invalid_value@item.env.MONITOR_AGENT_X", "invalid_value@item.env.lower"}},
		{"tags", `id = "a"
interval_minutes = 1
module = "os"
capability = "cpu_usage"
tags = { Bad = "x", empty = "", num = 1, ok = "v" }`,
			[]string{"invalid_value@item.tags.Bad", "invalid_value@item.tags.empty", "invalid_type@item.tags.num"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, errs := Parse("a.toml", []byte(baseConf+"[[item]]\n"+tc.item+"\n"))
			if got := codes(errs); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %v\nwant %v", got, tc.want)
			}
		})
	}
}

func TestTooManyTags(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 17; i++ {
		b.WriteString("t" + string(rune('a'+i)) + ` = "v",`)
	}
	src := baseConf + "[[item]]\nid = \"a\"\ninterval_minutes = 1\nmodule = \"os\"\ncapability = \"cpu_usage\"\ntags = {" + strings.TrimSuffix(b.String(), ",") + "}\n"
	_, errs := Parse("a.toml", []byte(src))
	if got := codes(errs); !reflect.DeepEqual(got, []string{"invalid_value@item.tags"}) {
		t.Errorf("got %v", got)
	}
}

func TestDuplicateIDAndItemIDInError(t *testing.T) {
	_, errs := Parse("a.toml", []byte(baseConf+scriptItem+scriptItem))
	if len(errs) != 1 || errs[0].Code != CodeDuplicateID || errs[0].ItemID != "s1" || errs[0].File != "a.toml" {
		t.Fatalf("got %+v", errs)
	}
}

func TestItemMustBeArrayOfTables(t *testing.T) {
	_, errs := Parse("a.toml", []byte(baseConf+"[item]\nid = \"a\"\n"))
	if got := codes(errs); !reflect.DeepEqual(got, []string{"invalid_type@item"}) {
		t.Errorf("got %v", got)
	}
}

// module 項目的語意欄位只檢查格式，是否必填或適用待能力目錄核對；params 原樣保留
func TestModuleItemKeepsParamsAndSemantics(t *testing.T) {
	src := baseConf + `[[item]]
id = "j"
interval_minutes = 1
module = "http"
capability = "json_value"
params = { url = "https://wan.example.com/json", pointer = "/a/b", headers = { Authorization = { secret_file = "secrets/h" } } }
value_type = "number"
kind = "gauge"
unit = "1"
window = "moving_average:300"
description = "說明"
`
	it := mustParse(t, src).Items[0]
	h := it.Params["headers"].(map[string]any)["Authorization"].(map[string]any)
	if h["secret_file"] != "secrets/h" || it.Window != "moving_average:300" || it.Kind != "gauge" || *it.Description != "說明" {
		t.Errorf("got %+v", it)
	}
}

// 錯誤訊息不回顯設定值
func TestErrorMessageOmitsValues(t *testing.T) {
	src := baseConf + `[[item]]
id = "a"
interval_minutes = 1
script = "x.sh"
value_type = "P-SECRET"
target = "P-SECRET\u0001"
`
	_, errs := Parse("a.toml", []byte(src))
	if len(errs) == 0 {
		t.Fatal("expected errors")
	}
	for _, e := range errs {
		if strings.Contains(e.Error(), "P-SECRET") {
			t.Errorf("value leaked: %v", e)
		}
	}
}
