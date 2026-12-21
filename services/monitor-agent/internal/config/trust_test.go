package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	collectorUID = 1000
	otherUID     = 2000
	secretBody   = "P-SECRET-CONTENT"
)

// fakeOwners 以替身 Stat 模擬擁有者：跟隨 symlink 取真實權限，擁有者依最終目標查表（未列者視為收集器帳號）
type fakeOwners map[string]uint32

func (o fakeOwners) trust() *Trust {
	return &Trust{UID: collectorUID, Stat: func(p string) (FileStat, error) {
		fi, err := os.Stat(p)
		if err != nil {
			return FileStat{}, err
		}
		real, err := filepath.EvalSymlinks(p)
		if err != nil {
			return FileStat{}, err
		}
		uid, ok := o[real]
		if !ok {
			uid = collectorUID
		}
		return FileStat{UID: uid, Mode: fi.Mode()}, nil
	}}
}

// writeFile 在 dir 建檔並設定權限（chmod 不受 umask 影響），回傳解析過 symlink 的絕對路徑
func writeFile(t *testing.T, dir, name, body string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil {
		t.Fatal(err)
	}
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return real
}

func code(e *Error) string {
	if e == nil {
		return ""
	}
	return e.Code
}

// TC43：受信任檔案依擁有者與寫入權判定，symlink 看最終目標；secret 檔依 0600 與擁有者判定；訊息不含內容
func TestTC43TrustAndSecret(t *testing.T) {
	dir := t.TempDir()
	owners := fakeOwners{}

	// 受信任檔案
	other444 := writeFile(t, dir, "other444", secretBody, 0o444)
	own664 := writeFile(t, dir, "own664", secretBody, 0o664)
	root644 := writeFile(t, dir, "root644", secretBody, 0o644)
	otherTarget := writeFile(t, dir, "other-target", secretBody, 0o644)
	link := filepath.Join(dir, "link")
	if err := os.Symlink(otherTarget, link); err != nil {
		t.Fatal(err)
	}
	owners[other444], owners[root644], owners[otherTarget] = otherUID, 0, otherUID

	// secret 檔
	good := writeFile(t, dir, "good", "abc\n\n", 0o600)
	own640 := writeFile(t, dir, "own640", secretBody, 0o640)
	root600 := writeFile(t, dir, "root600", secretBody, 0o600)
	empty := writeFile(t, dir, "empty", "", 0o600)
	big := writeFile(t, dir, "big", strings.Repeat("x", secretMaxBytes+1), 0o600)
	owners[root600] = 0

	tr := owners.trust()
	var msgs []string

	trusted := []struct {
		path, want string
	}{
		{other444, CodeFileOwnerInvalid},
		{own664, CodeFileWritableByOthers},
		{root644, ""},
		{link, CodeFileOwnerInvalid},
	}
	for _, c := range trusted {
		e := tr.CheckTrusted(c.path, false)
		if code(e) != c.want {
			t.Errorf("CheckTrusted(%s) = %q, want %q", filepath.Base(c.path), code(e), c.want)
		}
		if e != nil {
			msgs = append(msgs, e.Error())
		}
	}

	if data, e := tr.ReadSecret(good); e != nil || string(data) != "abc\n" {
		t.Errorf("ReadSecret(good) = %q, %v; want \"abc\\n\"", data, e)
	}
	secrets := []struct {
		path, want string
	}{
		{own640, CodeSecretPermissionInvalid},
		{root600, CodeSecretPermissionInvalid},
		{empty, CodeSecretInvalidContent},
		{big, CodeSecretInvalidContent},
	}
	for _, c := range secrets {
		data, e := tr.ReadSecret(c.path)
		if code(e) != c.want || data != nil {
			t.Errorf("ReadSecret(%s) = %q, %q; want error %q", filepath.Base(c.path), data, code(e), c.want)
		}
		if e != nil {
			msgs = append(msgs, e.Error())
		}
	}

	for _, m := range msgs {
		if strings.Contains(m, secretBody) || strings.Contains(m, "xxxx") {
			t.Errorf("error message leaks file content: %s", m)
		}
	}
}

// 邊界：不存在、非一般檔、尾端換行只去一個、script 可執行判定
func TestTrustEdges(t *testing.T) {
	dir := t.TempDir()
	tr := fakeOwners{}.trust()

	if e := tr.CheckTrusted(filepath.Join(dir, "missing"), false); code(e) != CodeFileUnreadable {
		t.Errorf("missing trusted file: %q", code(e))
	}
	if _, e := tr.ReadSecret(filepath.Join(dir, "missing")); code(e) != CodeSecretUnreadable {
		t.Errorf("missing secret: %q", code(e))
	}
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, e := tr.ReadSecret(sub); code(e) != CodeSecretUnreadable {
		t.Errorf("directory as secret: %q", code(e))
	}

	for body, want := range map[string]string{"a\r\n": "a", "a\n": "a", "a\r\n\r\n": "a\r\n", "a": "a"} {
		p := writeFile(t, dir, "nl", body, 0o600)
		if data, e := tr.ReadSecret(p); e != nil || string(data) != want {
			t.Errorf("ReadSecret(%q) = %q, %v; want %q", body, data, e, want)
		}
	}
	exact := writeFile(t, dir, "exact", strings.Repeat("x", secretMaxBytes), 0o600)
	if _, e := tr.ReadSecret(exact); e != nil {
		t.Errorf("64 KiB secret rejected: %v", e)
	}

	exe := writeFile(t, dir, "exe.sh", "#!/bin/sh\n", 0o755)
	noexe := writeFile(t, dir, "noexe.sh", "#!/bin/sh\n", 0o644)
	if e := tr.CheckTrusted(exe, true); e != nil {
		t.Errorf("executable script rejected: %v", e)
	}
	if e := tr.CheckTrusted(noexe, true); code(e) != CodeScriptNotExecutable {
		t.Errorf("non-executable script: %q", code(e))
	}
	if e := tr.CheckTrusted(sub, true); code(e) != CodeScriptNotExecutable {
		t.Errorf("directory as script: %q", code(e))
	}

	if data, e := tr.ReadTrusted(exe); e != nil || string(data) != "#!/bin/sh\n" {
		t.Errorf("ReadTrusted = %q, %v", data, e)
	}
}

// 預設 Stat 取真實擁有者：測試程序自己建的 0600 檔可通過
func TestNewTrustRealStat(t *testing.T) {
	p := writeFile(t, t.TempDir(), "s", "tok\n", 0o600)
	if data, e := NewTrust().ReadSecret(p); e != nil || string(data) != "tok" {
		t.Errorf("ReadSecret = %q, %v", data, e)
	}
}

// secret 引用：任何深度換成 Secret，secret-only 位置拒收字面值，env 每個值都須為引用；字串化不露內容
func TestResolveRefs(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "auth", secretBody+"\n", 0o600)
	writeFile(t, dir, "loose", secretBody, 0o644)
	tr := fakeOwners{}.trust()
	cfg := &Config{Dir: dir}
	at := Error{File: "agent.toml", ItemID: "web", Key: "item.params"}

	params := map[string]any{
		"url":      "https://wan.example.com/health",
		"headers":  map[string]any{"Authorization": map[string]any{"secret_file": "auth"}},
		"list":     []any{"a", map[string]any{"secret_file": "auth"}},
		"password": "literal",
		"token":    map[string]any{"secret_file": "loose"},
	}
	secretOnly := func(p string) bool { return p == "password" || p == "token" }
	out, errs := tr.ResolveRefs(cfg, params, at, secretOnly)

	m := out.(map[string]any)
	s, ok := m["headers"].(map[string]any)["Authorization"].(Secret)
	if !ok || string(s.Bytes()) != secretBody || s.Ref != filepath.Join(dir, "auth") {
		t.Errorf("nested ref not resolved: %#v", m["headers"])
	}
	if _, ok := m["list"].([]any)[1].(Secret); !ok || m["list"].([]any)[0] != "a" {
		t.Errorf("array not resolved: %#v", m["list"])
	}
	if m["url"] != params["url"] {
		t.Errorf("literal changed: %v", m["url"])
	}
	if _, isRef := params["headers"].(map[string]any)["Authorization"].(map[string]any); !isRef {
		t.Error("input tree was modified")
	}

	got := map[string]string{}
	for _, e := range errs {
		got[e.Key] = e.Code
		if e.File != "agent.toml" || e.ItemID != "web" {
			t.Errorf("error location not kept: %+v", e)
		}
	}
	want := map[string]string{"item.params.password": CodeSecretRequired, "item.params.token": CodeSecretPermissionInvalid}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("errors = %v, want %v", got, want)
	}

	env := map[string]any{"OK": map[string]any{"secret_file": "auth"}, "BAD": "plain",
		"NOTREF": map[string]any{"secret_file": "auth", "x": "y"}}
	_, errs = tr.ResolveRefs(cfg, env, Error{Key: "item.env"}, AllSecret)
	if len(errs) != 2 || errs[0].Key != "item.env.BAD" || errs[1].Key != "item.env.NOTREF" ||
		errs[0].Code != CodeSecretRequired || errs[1].Code != CodeSecretRequired {
		t.Errorf("env errors = %+v", errs)
	}

	// 字串化與 JSON 都不得帶出內容
	js, _ := json.Marshal(s)
	for _, txt := range []string{fmt.Sprint(s), fmt.Sprintf("%v %+v %#v", s, s, s), fmt.Sprint(out), string(js)} {
		if strings.Contains(txt, secretBody) {
			t.Errorf("secret content leaked: %s", txt)
		}
	}
	for _, e := range errs {
		if strings.Contains(e.Error(), secretBody) || strings.Contains(e.Error(), "plain") {
			t.Errorf("error leaks value: %s", e.Error())
		}
	}
	if b := s.Bytes(); len(b) > 0 {
		b[0] = 'Z'
		if bytes.HasPrefix(s.Bytes(), []byte("Z")) {
			t.Error("Bytes exposes internal buffer")
		}
	}
}
