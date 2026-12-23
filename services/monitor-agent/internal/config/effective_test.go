package config

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// loadProj 把 testdata/proj 複製到暫存目錄後解析，回傳設定與目錄（secret 檔可在副本上改寫）
func loadProj(t *testing.T) (*Config, string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("testdata/proj")); err != nil {
		t.Fatal(err)
	}
	return parseProj(t, dir), dir
}

func parseProj(t *testing.T, dir string) *Config {
	t.Helper()
	path := filepath.Join(dir, "agent.toml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg, errs := Parse(path, data)
	if len(errs) > 0 {
		t.Fatalf("parse: %v", errs)
	}
	return cfg
}

func mustProject(t *testing.T, cfg *Config) Effective {
	t.Helper()
	eff, err := Project(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return eff
}

func bodies(eff Effective) map[string]string {
	m := map[string]string{}
	for _, it := range eff.Items {
		m[it.ItemID] = string(it.Body)
	}
	return m
}

// T01-TC45：同內容得同版本與同位元組，只換 secret 內容版本不變，語意欄改變版本就變
func TestProjectVersion(t *testing.T) {
	cfg, dir := loadProj(t)
	first := mustProject(t, cfg)
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(first.DefVersion) {
		t.Fatalf("def_version %q is not 16 lowercase hex", first.DefVersion)
	}

	// 1. 打亂項目順序：版本與每項位元組相同
	for i, j := 0, len(cfg.Items)-1; i < j; i, j = i+1, j-1 {
		cfg.Items[i], cfg.Items[j] = cfg.Items[j], cfg.Items[i]
	}
	shuffled := mustProject(t, cfg)
	if shuffled.DefVersion != first.DefVersion {
		t.Fatalf("version changed after reorder: %s -> %s", first.DefVersion, shuffled.DefVersion)
	}
	for id, b := range bodies(first) {
		if bodies(shuffled)[id] != b {
			t.Fatalf("body of %s changed after reorder", id)
		}
	}

	// 2. 改寫 secret 檔內容：版本不變，body 只含 secret_file 絕對路徑
	secret := filepath.Join(dir, "secrets", "web-auth")
	if err := os.WriteFile(secret, []byte("P-SECRET-CHANGED\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	afterSecret := mustProject(t, parseProj(t, dir))
	if afterSecret.DefVersion != first.DefVersion {
		t.Fatal("version changed after rewriting secret content")
	}
	for id, b := range bodies(afterSecret) {
		if strings.Contains(b, "P-SECRET") {
			t.Fatalf("body of %s contains secret content", id)
		}
	}
	for _, id := range []string{"web.health", "custom.temp"} {
		if want := `{"secret_file":"` + secret + `"}`; !strings.Contains(bodies(afterSecret)[id], want) {
			t.Fatalf("body of %s lacks %s: %s", id, want, bodies(afterSecret)[id])
		}
	}

	// 3. 改一個項目的 unit：版本改變
	for i := range cfg.Items {
		if cfg.Items[i].ID == "custom.temp" {
			cfg.Items[i].Unit = "K"
		}
	}
	if mustProject(t, cfg).DefVersion == first.DefVersion {
		t.Fatal("version unchanged after changing unit")
	}
}

// 欄位一律出現、固定順序；fields 為目錄欄位（http.response 依 keyword、json_fields 展開）或 script 的單欄 value，非 number 三欄為 null
func TestProjectBody(t *testing.T) {
	cfg, dir := loadProj(t)
	got := bodies(mustProject(t, cfg))
	abs := func(p string) string { return filepath.Join(dir, p) }
	want := map[string]string{
		"web.health": `{"def_schema":2,"id":"web.health","interval_minutes":5,"timeout_seconds":20,` +
			`"source":{"type":"module","module":"http","capability":"response","params":{"headers":{"Authorization":` +
			`{"secret_file":"` + abs("secrets/web-auth") + `"}},"url":"https://wan.example.com/health?a=1&b=<x>"}},` +
			`"fields":{"status_code":{"value_type":"number","kind":"gauge","unit":"1","window":"instant"}},"target":"web-frontend",` +
			`"tags":{"category":"app"},"description":null}`,
		"app.queue": `{"def_schema":2,"id":"app.queue","interval_minutes":1,"timeout_seconds":30,` +
			`"source":{"type":"module","module":"http","capability":"response","params":{"json_fields":{` +
			`"depth":{"kind":"gauge","pointer":"/queue/depth","unit":"1","value_type":"number","window":"instant"},` +
			`"raw":{"pointer":"/queue","value_type":"json"}},"keyword":"ok","url":"https://wan.example.com/stats"}},` +
			`"fields":{"body_contains":{"value_type":"bool","kind":null,"unit":null,"window":null},` +
			`"depth":{"value_type":"number","kind":"gauge","unit":"1","window":"instant"},` +
			`"raw":{"value_type":"json","kind":null,"unit":null,"window":null},` +
			`"status_code":{"value_type":"number","kind":"gauge","unit":"1","window":"instant"}},` +
			`"target":"self","tags":{},"description":null}`,
		"host.load": `{"def_schema":2,"id":"host.load","interval_minutes":1,"timeout_seconds":30,` +
			`"source":{"type":"module","module":"os","capability":"load","params":{}},` +
			`"fields":{"load_15m":{"value_type":"number","kind":"gauge","unit":"1","window":"moving_average:900"},` +
			`"load_1m":{"value_type":"number","kind":"gauge","unit":"1","window":"moving_average:60"},` +
			`"load_5m":{"value_type":"number","kind":"gauge","unit":"1","window":"moving_average:300"}},` +
			`"target":"self","tags":{},"description":null}`,
		"nifi.alive": `{"def_schema":2,"id":"nifi.alive","interval_minutes":1,"timeout_seconds":30,` +
			`"source":{"type":"module","module":"process","capability":"alive","params":{"name":"java"}},` +
			`"fields":{"value":{"value_type":"bool","kind":null,"unit":null,"window":null}},"target":"self","tags":{},"description":null}`,
		"custom.temp": `{"def_schema":2,"id":"custom.temp","interval_minutes":10,"timeout_seconds":30,` +
			`"source":{"type":"script","path":"` + abs("scripts/temp.sh") + `","args":["--zone","1"],` +
			`"env":{"API_KEY":{"secret_file":"` + abs("secrets/web-auth") + `"}}},` +
			`"fields":{"value":{"value_type":"number","kind":"gauge","unit":"Cel","window":null}},"target":"self","tags":{},"description":"機房溫度"}`,
	}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("%s body\n got: %s\nwant: %s", id, got[id], w)
		}
	}
}

// 非 JSON 可表示的參數值（TOML 日期時間）與查無能力：回錯誤而非部分結果
func TestProjectRejectsUnrepresentable(t *testing.T) {
	cfg := mustParse(t, baseConf+`
[[item]]
id = "m1"
interval_minutes = 1
module = "http"
capability = "response"
params = { url = "https://wan.example.com/", since = 2026-01-02T03:04:05Z }
`)
	if _, err := Project(cfg); err == nil {
		t.Fatal("want error for datetime param")
	}
	cfg.Items[0].Params = map[string]any{}
	cfg.Items[0].Capability = "nope"
	if _, err := Project(cfg); err == nil {
		t.Fatal("want error for unknown capability")
	}
}

// 空設定也有確定版本
func TestProjectEmpty(t *testing.T) {
	eff := mustProject(t, &Config{})
	if len(eff.Items) != 0 || eff.DefVersion != "e3b0c44298fc1c14" { // sha256("") 前 16 字元
		t.Fatalf("got %+v", eff)
	}
}
