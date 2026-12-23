package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const tokenBody = "T-SECRET-0123456789abcdef0123456789" // 35 bytes

// validConfig 是合法設定：一個 http 項目（headers 帶 secret 引用）與一個 script 項目（env 帶 secret 引用）
const validConfig = `
[agent]
id        = "agent-01"
state_dir = "/var/lib/monitor-agent"

[api]
tls_cert_file = "tls/agent.crt"
tls_key_file  = "secrets/agent.key"
token_file    = "secrets/api-token"

[store]
max_mb        = 16
max_age_hours = 1

[[item]]
id = "web.health"
interval_minutes = 5
module = "http"
capability = "response"
params = { url = "https://wan.example.com/health", headers = { Authorization = { secret_file = "secrets/s" } } }

[[item]]
id = "custom.temp"
interval_minutes = 10
script = "scripts/t.sh"
env = { API_KEY = { secret_file = "secrets/s" } }
value_type = "number"
kind = "gauge"
unit = "Cel"
`

// loadDir 建立載入所需的支援檔（憑證、私鑰、token、secret、script，權限合格），回傳目錄
func loadDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, d := range []string{"tls", "secrets", "scripts"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, dir, "tls/agent.crt", "CERT", 0o644)
	writeFile(t, dir, "secrets/agent.key", "K-SECRET\n", 0o600)
	writeFile(t, dir, "secrets/api-token", tokenBody+"\n", 0o600)
	writeFile(t, dir, "secrets/s", secretBody+"\n", 0o600)
	writeFile(t, dir, "scripts/t.sh", "#!/bin/sh\necho 1\n", 0o755)
	return dir
}

// writeConfig 寫入設定檔（0644）並回傳路徑
func writeConfig(t *testing.T, dir, body string) string {
	t.Helper()
	return writeFile(t, dir, "agent.toml", body, 0o644)
}

func mustLoad(t *testing.T, path string, mode Mode, running *Snapshot) *Snapshot {
	t.Helper()
	snap, errs := Load(fakeOwners{}.trust(), path, mode, running)
	if len(errs) > 0 {
		t.Fatalf("load: %v", errs)
	}
	return snap
}

// TC44：一次回報全部錯誤並排序；參數值不回顯；reload 換 token 回 restart_required；暫存上限換算
func TestTC44LoadAllErrorsAndRestart(t *testing.T) {
	dir := loadDir(t)
	data, err := os.ReadFile("testdata/multi-defect/agent.toml")
	if err != nil {
		t.Fatal(err)
	}

	// 1. multi-defect：七種錯誤各一筆，依項目 id 排序即預期順序
	snap, errs := Load(fakeOwners{}.trust(), writeConfig(t, dir, string(data)), ModeStartup, nil)
	if snap != nil {
		t.Fatal("snapshot returned with errors")
	}
	want := []string{
		CodeInvalidType + "@item.interval_minutes", CodeMissingField + "@item.value_type", CodeSemanticMismatch + "@item.unit",
		CodeFieldNotApplicable + "@item.kind", CodeSecretRequired + "@item.params.password",
		CodeInvalidValue + "@item.env.MONITOR_AGENT_X", CodeInvalidParams + "@item.params.path",
	}
	if got := codes(errs); !reflect.DeepEqual(got, want) {
		t.Fatalf("codes = %v, want %v\n%v", got, want, errs)
	}
	for i, e := range errs {
		if e.ItemID == "" || e.File == "" {
			t.Errorf("errs[%d] = %+v, want file and item id", i, e)
		}
	}

	// 2. 錯誤不回顯參數值與 secret 內容
	all := fmt.Sprint(errs)
	for _, s := range []string{"P-SECRET", secretBody, tokenBody} {
		if strings.Contains(all, s) {
			t.Errorf("errors contain %q: %s", s, all)
		}
	}

	// 3. reload：合法設定但 token 內容與執行中不同 → restart_required、無快照
	path := writeConfig(t, dir, validConfig)
	running := mustLoad(t, path, ModeStartup, nil)
	writeFile(t, dir, "secrets/api-token", tokenBody+"-rotated\n", 0o600)
	snap, errs = Load(fakeOwners{}.trust(), path, ModeReload, running)
	if snap != nil || len(errs) != 1 || errs[0].Code != CodeRestartRequired || errs[0].Key != "api.token_file" {
		t.Fatalf("reload with new token = %v, %v", snap, errs)
	}

	// 4. 上限換算：max_age_hours=1、max_mb=16
	if c := running.Collector; c.MaxAgeSeconds != 3600 || c.MaxBytes != 16777216 {
		t.Errorf("limits = %d s, %d bytes", c.MaxAgeSeconds, c.MaxBytes)
	}
}

// 成功載入：快照帶已讀入的憑證、私鑰、token，secret 已解析；有效定義與 Project 一致且不含 secret 內容
func TestLoadSnapshot(t *testing.T) {
	dir := loadDir(t)
	snap := mustLoad(t, writeConfig(t, dir, validConfig), ModeStartup, nil)

	c := snap.Collector
	if string(c.TLSCert) != "CERT" || string(c.TLSKey.Bytes()) != "K-SECRET" || string(c.Token.Bytes()) != tokenBody {
		t.Errorf("collector contents not loaded")
	}
	if c.AgentID != "agent-01" || c.Listen != ":9851" || c.MaxConcurrency != 8 || c.DefaultTimeoutSeconds != 30 {
		t.Errorf("collector = %+v", c)
	}

	// 項目：多欄能力的項目層語意欄為空；交模組的 params 中 secret 為字串內容，快照本身的字串化不含內容
	web, temp := snap.Items[0], snap.Items[1]
	if web.ValueType+web.Kind+web.Unit+web.Window != "" {
		t.Errorf("web semantics = %+v", web)
	}
	h := web.PluginParams()["headers"].(map[string]any)
	if h["Authorization"] != secretBody {
		t.Errorf("plugin params headers = %v", h)
	}
	if s, ok := temp.Env["API_KEY"].(Secret); !ok || string(s.Bytes()) != secretBody {
		t.Errorf("script env = %v", temp.Env)
	}
	printed := fmt.Sprintf("%v %+v", snap.Items, snap.Collector)
	for _, s := range []string{secretBody, tokenBody, "K-SECRET"} {
		if strings.Contains(printed, s) {
			t.Errorf("snapshot formatting contains %q", s)
		}
	}

	// 有效定義：版本與直接投影相同、不含 secret 內容
	cfg := parseProj(t, dir)
	eff := mustProject(t, cfg)
	if snap.DefVersion != eff.DefVersion || !reflect.DeepEqual(bodies(snap.Effective), bodies(eff)) {
		t.Errorf("effective differs from Project: %s vs %s", snap.DefVersion, eff.DefVersion)
	}
	for _, b := range bodies(snap.Effective) {
		if strings.Contains(b, secretBody) {
			t.Errorf("effective contains secret: %s", b)
		}
	}
}

// reload：同內容同版本；只換 secret 內容版本不變但快照帶新內容；改項目得新版本；改收集器層級回 restart_required
func TestLoadReload(t *testing.T) {
	dir := loadDir(t)
	path := writeConfig(t, dir, validConfig)
	v1 := mustLoad(t, path, ModeStartup, nil)

	same := mustLoad(t, path, ModeReload, v1)
	if same.DefVersion != v1.DefVersion {
		t.Errorf("same content: version %s != %s", same.DefVersion, v1.DefVersion)
	}

	writeFile(t, dir, "secrets/s", "NEW-CONTENT\n", 0o600)
	rotated := mustLoad(t, path, ModeReload, v1)
	if rotated.DefVersion != v1.DefVersion || rotated.Items[0].PluginParams()["headers"].(map[string]any)["Authorization"] != "NEW-CONTENT" {
		t.Errorf("secret rotation: version %s, params not refreshed", rotated.DefVersion)
	}

	writeConfig(t, dir, strings.Replace(validConfig, "interval_minutes = 5", "interval_minutes = 6", 1))
	v2 := mustLoad(t, path, ModeReload, v1)
	if v2.DefVersion == v1.DefVersion {
		t.Error("changed item kept the version")
	}

	writeConfig(t, dir, strings.Replace(validConfig, "max_mb        = 16", "max_mb        = 32", 1))
	snap, errs := Load(fakeOwners{}.trust(), path, ModeReload, v1)
	if snap != nil || len(errs) != 1 || errs[0].Code != CodeRestartRequired || errs[0].Key != "store.max_mb" {
		t.Errorf("collector change = %v", errs)
	}
	// startup 不比對
	mustLoad(t, path, ModeStartup, v1)
}

// 個別錯誤：設定檔讀不到、語法錯誤、token 過短、查無模組或能力、script 不可執行
func TestLoadErrors(t *testing.T) {
	dir := loadDir(t)
	tr := fakeOwners{}.trust()

	if _, errs := Load(tr, filepath.Join(dir, "missing.toml"), ModeStartup, nil); len(errs) != 1 || errs[0].Code != CodeFileUnreadable {
		t.Errorf("missing file = %v", errs)
	}
	if _, errs := Load(tr, writeConfig(t, dir, "[agent\n"), ModeStartup, nil); len(errs) != 1 || errs[0].Code != CodeSyntaxError || errs[0].Line == 0 {
		t.Errorf("syntax = %v", errs)
	}

	writeFile(t, dir, "secrets/api-token", strings.Repeat("x", 31)+"\n", 0o600)
	writeFile(t, dir, "scripts/t.sh", "#!/bin/sh\n", 0o644)
	body := validConfig + `
[[item]]
id = "x.mod"
interval_minutes = 1
module = "nosuch"
capability = "alive"

[[item]]
id = "y.cap"
interval_minutes = 1
module = "os"
capability = "nosuch"
`
	_, errs := Load(tr, writeConfig(t, dir, body), ModeStartup, nil)
	got := map[string]string{}
	for _, e := range errs {
		got[e.Key] = e.Code
	}
	want := map[string]string{
		"api.token_file":  CodeSecretInvalidContent,
		"item.script":     CodeScriptNotExecutable,
		"item.module":     CodeUnknownModule,
		"item.capability": CodeUnknownCapability,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("errors = %v", errs)
	}
}

// json_fields 定義欄位語意、原樣進有效定義：任何位置填 secret 引用都記 invalid_params，即使內容合法
func TestLoadJSONFieldsRejectSecret(t *testing.T) {
	dir := loadDir(t)
	writeFile(t, dir, "secrets/vt", "number", 0o600)
	body := strings.Replace(validConfig, `params = { url = "https://wan.example.com/health",`,
		`params = { json_fields = { n = { pointer = "/n", value_type = { secret_file = "secrets/vt" }, kind = "gauge", unit = "1" } }, url = "https://wan.example.com/health",`, 1)
	_, errs := Load(fakeOwners{}.trust(), writeConfig(t, dir, body), ModeStartup, nil)
	if len(errs) != 1 || errs[0].Code != CodeInvalidParams || errs[0].Key != "item.params.json_fields" {
		t.Errorf("errors = %v", errs)
	}
}

// 目錄標 Path 的參數（ca_file）相對路徑以設定檔目錄為基準：交模組與有效定義都是同一個絕對路徑
func TestLoadPathParamAbsolute(t *testing.T) {
	dir := loadDir(t)
	body := strings.Replace(validConfig, `params = { url = "https://wan.example.com/health",`,
		`params = { ca_file = "tls/ca.pem", url = "https://wan.example.com/health",`, 1)
	snap := mustLoad(t, writeConfig(t, dir, body), ModeStartup, nil)
	want := filepath.Join(dir, "tls/ca.pem")
	if got := snap.Items[0].PluginParams()["ca_file"]; got != want {
		t.Errorf("plugin ca_file = %v, want %s", got, want)
	}
	if b := bodies(snap.Effective)["web.health"]; !strings.Contains(b, `"ca_file":"`+want+`"`) {
		t.Errorf("effective body lacks absolute ca_file: %s", b)
	}
}
