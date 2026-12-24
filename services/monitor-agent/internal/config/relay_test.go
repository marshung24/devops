package config

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"reflect"
	"strings"
	"testing"
	"time"
)

const relayTokenBody = "R-SECRET-0123456789abcdef0123456789" // 35 bytes

// relayOn 是合法的啟用設定：一個 https 上游帶 ca_file、一個 http 上游
const relayOn = `
[relay]
enabled     = true
allow_cidrs = ["192.0.2.0/24"]
token_file  = "secrets/relay-token"

[[relay.target]]
tag     = "a"
url     = "https://up-a.test:8443/base"
ca_file = "tls/ca.pem"

[[relay.target]]
tag = "b"
url = "http://up-b.test:8080"
`

// caPEM 產生一張自簽 CA 憑證的 PEM
func caPEM(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "relay-test-ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// relayDir 在 loadDir 之上補轉送 token 與上游 CA
func relayDir(t *testing.T) string {
	t.Helper()
	dir := loadDir(t)
	writeFile(t, dir, "secrets/relay-token", relayTokenBody+"\n", 0o600)
	writeFile(t, dir, "tls/ca.pem", caPEM(t), 0o644)
	return dir
}

// keyCodes 把錯誤整理成 鍵 → 代碼
func keyCodes(errs []Error) map[string]string {
	m := map[string]string{}
	for _, e := range errs {
		m[e.Key] = e.Code
	}
	return m
}

// T04-TC06：[relay] 預設關閉、關閉時只查格式不讀檔、啟用時必填與格式、http／https 皆可載入
func TestTC06RelayLoad(t *testing.T) {
	dir := relayDir(t)
	tr := fakeOwners{}.trust()
	load := func(body string) (*Snapshot, map[string]string) {
		t.Helper()
		snap, errs := Load(tr, writeConfig(t, dir, validConfig+body), ModeStartup, nil)
		return snap, keyCodes(errs)
	}

	// 1. 省略區段 → 關閉
	if s := mustLoad(t, writeConfig(t, dir, validConfig), ModeStartup, nil); s.Collector.Relay.Enabled || len(s.Collector.RelayToken.Bytes()) != 0 {
		t.Errorf("omitted relay = %+v", s.Collector.Relay)
	}

	// 2. 關閉但格式錯：只報格式，不讀不存在的 token 與 CA 檔
	_, got := load(`
[relay]
allow_cidrs = ["nope"]
token_file  = "secrets/missing"
[[relay.target]]
tag     = "a"
url     = "ftp://up-a.test"
ca_file = "tls/missing.pem"
`)
	want := map[string]string{"relay.allow_cidrs": CodeInvalidValue, "relay.target.url": CodeInvalidValue}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("disabled with bad format = %v", got)
	}

	// 3. 啟用缺必填
	_, got = load("[relay]\nenabled = true\n")
	want = map[string]string{"relay.allow_cidrs": CodeMissingField, "relay.token_file": CodeMissingField, "relay.target": CodeMissingField}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("enabled missing = %v", got)
	}

	// 4. 空陣列
	_, got = load("[relay]\nenabled = true\nallow_cidrs = []\ntoken_file = \"secrets/relay-token\"\ntarget = []\n")
	want = map[string]string{"relay.allow_cidrs": CodeInvalidValue, "relay.target": CodeInvalidValue}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("empty arrays = %v", got)
	}

	// 5. 上游 URL：非 http/https、userinfo、query、fragment、無主機皆拒；http 帶 ca_file 拒
	for _, u := range []string{"ftp://up-a.test", "https://u:p@up-a.test", "https://up-a.test/x?q=1", "https://up-a.test/x?",
		"https://up-a.test/#f", "https:///x", "up-a.test:8443"} {
		_, got = load(strings.Replace(relayOn, "https://up-a.test:8443/base", u, 1))
		if !reflect.DeepEqual(got, map[string]string{"relay.target.url": CodeInvalidValue}) {
			t.Errorf("url %q = %v", u, got)
		}
	}
	_, got = load(strings.Replace(relayOn, `url = "http://up-b.test:8080"`, "url = \"http://up-b.test:8080\"\nca_file = \"tls/ca.pem\"", 1))
	if !reflect.DeepEqual(got, map[string]string{"relay.target.ca_file": CodeInvalidValue}) {
		t.Errorf("http with ca_file = %v", got)
	}

	// 6. 標籤格式與重複、token 同 API token、CA 非 PEM
	_, got = load(strings.Replace(relayOn, `tag = "b"`, `tag = "a"`, 1))
	if !reflect.DeepEqual(got, map[string]string{"relay.target.tag": CodeDuplicateID}) {
		t.Errorf("duplicate tag = %v", got)
	}
	_, got = load(strings.Replace(relayOn, `tag = "b"`, `tag = "B"`, 1))
	if !reflect.DeepEqual(got, map[string]string{"relay.target.tag": CodeInvalidValue}) {
		t.Errorf("bad tag = %v", got)
	}
	_, got = load(strings.Replace(relayOn, "secrets/relay-token", "secrets/api-token", 1))
	if !reflect.DeepEqual(got, map[string]string{"relay.token_file": CodeFieldConflict}) {
		t.Errorf("same token = %v", got)
	}
	writeFile(t, dir, "tls/bad.pem", "not a pem", 0o644)
	_, got = load(strings.Replace(relayOn, "tls/ca.pem", "tls/bad.pem", 1))
	if !reflect.DeepEqual(got, map[string]string{"relay.target.ca_file": CodeInvalidValue}) {
		t.Errorf("bad CA = %v", got)
	}

	// 7. http 與 https 上游皆可載入；token 與 CA 已讀入、字串化不露 token
	snap, got := load(relayOn)
	if snap == nil {
		t.Fatalf("valid relay = %v", got)
	}
	r := snap.Collector.Relay
	if !r.Enabled || len(r.AllowCIDRs) != 1 || len(r.Targets) != 2 || r.Targets[0].URL != "https://up-a.test:8443/base" ||
		len(r.Targets[0].CA) == 0 || r.Targets[1].CA != nil || string(snap.Collector.RelayToken.Bytes()) != relayTokenBody {
		t.Errorf("relay snapshot = %+v", r)
	}
}

// T04-TC06：reload 改任一 relay.*、token 或 CA 內容 → 對應鍵 restart_required
func TestTC06RelayReload(t *testing.T) {
	dir := relayDir(t)
	path := writeConfig(t, dir, validConfig+relayOn)
	running := mustLoad(t, path, ModeStartup, nil)
	reload := func() []string {
		t.Helper()
		_, errs := Load(fakeOwners{}.trust(), path, ModeReload, running)
		var keys []string
		for _, e := range errs {
			if e.Code != CodeRestartRequired {
				t.Errorf("unexpected %v", e)
			}
			keys = append(keys, e.Key)
		}
		return keys
	}
	mustLoad(t, path, ModeReload, running)

	cases := []struct {
		from, to, key string
	}{
		{"enabled     = true", "enabled     = false", "relay.enabled"},
		{"192.0.2.0/24", "192.0.2.0/25", "relay.allow_cidrs"},
		{"https://up-a.test:8443/base", "https://up-a.test:8443/other", "relay.target"},
	}
	for _, c := range cases {
		writeConfig(t, dir, validConfig+strings.Replace(relayOn, c.from, c.to, 1))
		if got := reload(); !reflect.DeepEqual(got, []string{c.key}) {
			t.Errorf("%s: keys = %v", c.key, got)
		}
	}
	writeConfig(t, dir, validConfig+relayOn)
	writeFile(t, dir, "secrets/relay-token", relayTokenBody+"-rotated\n", 0o600)
	if got := reload(); !reflect.DeepEqual(got, []string{"relay.token_file"}) {
		t.Errorf("token rotated: keys = %v", got)
	}
	writeFile(t, dir, "secrets/relay-token", relayTokenBody+"\n", 0o600)
	writeFile(t, dir, "tls/ca.pem", caPEM(t), 0o644)
	if got := reload(); !reflect.DeepEqual(got, []string{"relay.target.ca_file"}) {
		t.Errorf("CA replaced: keys = %v", got)
	}
}
