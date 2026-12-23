package plugin

import (
	"bytes"
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// newHTTPTestServer 提供 T01-TC52 的端點與輔助端點；hdr 記錄最後一次收到的 X-Token
func newHTTPTestServer(t *testing.T, hdr *atomic.Value) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/r", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/ok", http.StatusFound)
	})
	mux.HandleFunc("/ok", func(w http.ResponseWriter, r *http.Request) {
		hdr.Store(r.Header.Get("X-Token"))
		w.Write([]byte("hello OK"))
	})
	mux.HandleFunc("/big", func(w http.ResponseWriter, r *http.Request) {
		w.Write(append(bytes.Repeat([]byte("a"), httpBodyLimit+10-3), "KEY"...))
	})
	mux.HandleFunc("/head", func(w http.ResponseWriter, r *http.Request) {
		w.Write(append([]byte("KEY"), bytes.Repeat([]byte("a"), 2*httpBodyLimit-3)...))
	})
	mux.HandleFunc("/exact", func(w http.ResponseWriter, r *http.Request) {
		w.Write(bytes.Repeat([]byte("a"), httpBodyLimit))
	})
	mux.HandleFunc("/j", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"n":12345678901234567890,"s":"x"}`))
	})
	mux.HandleFunc("/types", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(` {"b":true,"t":"中文","o":{"a/b":[1, {"m~n":null}]},"f":-1.5e3} `))
	})
	mux.HandleFunc("/cut", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100") // 宣告長度大於實際本文，送完即斷線
		w.WriteHeader(http.StatusOK)
		w.Write([]byte(`{"a":`))
	})
	mux.HandleFunc("/notjson", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"a":`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// collectHTTP 經正式註冊項建立的實例呼叫一次 response
func collectHTTP(t *testing.T, params map[string]any) Outcome {
	t.Helper()
	mod := Builtins()["http"].New(nil)
	defer mod.Close()
	return mod.Collect(context.Background(), Request{ItemID: "i", Module: "http", Capability: "response", Params: params})
}

// wantField 比對一欄：kind 為 value 時 want 為值，否則 want 為 reason
func wantField(t *testing.T, label string, got Outcome, name string, kind Kind, want string) {
	t.Helper()
	f, ok := got.Fields[name]
	switch {
	case !ok:
		t.Errorf("%s：缺欄 %s，得 %+v", label, name, got)
	case f.Kind != kind:
		t.Errorf("%s.%s = %+v，預期 %s", label, name, f, kind)
	case kind == KindValue && f.Value != want, kind != KindValue && (f.Value != "" || !strings.HasPrefix(f.Summary, want+": ")):
		t.Errorf("%s.%s = %+v，預期 %s", label, name, f, want)
	}
}

func wantFail(t *testing.T, got Outcome, kind Kind, reason string) {
	t.Helper()
	if got.Kind != kind || got.Fields != nil || !strings.HasPrefix(got.Summary, reason+":") {
		t.Errorf("得 %+v，預期 %s %s", got, kind, reason)
	}
}

// TestHTTPCollect 對應 T01-TC52 與 http.response 欄位規則：不跟隨重導向、status_code 取得回應即有值、
// 本文超過 1 MiB 時 body_contains 與 JSON 欄為 body_too_large、JSON 保留數字原字面、各欄失敗互不影響
func TestHTTPCollect(t *testing.T) {
	var hdr atomic.Value
	srv := newHTTPTestServer(t, &hdr)
	req := func(path, kw string, fields map[string]any) map[string]any {
		p := map[string]any{"url": srv.URL + path}
		if kw != "" {
			p["keyword"] = kw
		}
		if fields != nil {
			p["json_fields"] = fields
		}
		return p
	}
	jf := func(ptr, vt string) map[string]any { return map[string]any{"pointer": ptr, "value_type": vt} }

	// 302 不跟隨；未給 keyword、json_fields 時只有 status_code
	got := collectHTTP(t, req("/r", "", nil))
	wantField(t, "/r", got, "status_code", KindValue, "302")
	if len(got.Fields) != 1 {
		t.Errorf("/r 欄位 = %+v，預期只有 status_code", got.Fields)
	}

	// 本文超過 1 MiB：關鍵字不論位置都記 body_too_large，JSON 欄同；status_code 照常
	for _, path := range []string{"/big", "/head"} {
		got := collectHTTP(t, req(path, "KEY", map[string]any{"n": jf("", "json")}))
		wantField(t, path, got, "status_code", KindValue, "200")
		wantField(t, path, got, "body_contains", KindError, ReasonBodyTooLarge)
		wantField(t, path, got, "n", KindError, ReasonBodyTooLarge)
	}
	// 送完 header 後提前斷線：status_code 保留，依賴本文的欄記 body_read_failed
	got = collectHTTP(t, req("/cut", "a", map[string]any{"n": jf("", "json")}))
	wantField(t, "/cut", got, "status_code", KindValue, "200")
	wantField(t, "/cut", got, "body_contains", KindError, ReasonBodyReadFailed)
	wantField(t, "/cut", got, "n", KindError, ReasonBodyReadFailed)

	// 恰好 1 MiB 且無關鍵字 → 假；大小寫有別
	wantField(t, "/exact", collectHTTP(t, req("/exact", "KEY", nil)), "body_contains", KindValue, "false")
	wantField(t, "/ok", collectHTTP(t, req("/ok", "ok", nil)), "body_contains", KindValue, "false")
	wantField(t, "/ok", collectHTTP(t, req("/ok", "OK", nil)), "body_contains", KindValue, "true")

	// 數字原字面、型別不符、pointer 不存在，各欄互不影響
	got = collectHTTP(t, req("/j", "x", map[string]any{
		"n": map[string]any{"pointer": "/n", "value_type": "number", "kind": "gauge", "unit": "1"},
		"s": jf("/s", "number"), "none": jf("/none", "text"),
	}))
	wantField(t, "/j", got, "n", KindValue, "12345678901234567890")
	wantField(t, "/j", got, "s", KindTypeMismatch, ReasonTypeMismatch)
	wantField(t, "/j", got, "none", KindError, ReasonJSONPointerNotFound)
	wantField(t, "/j", got, "body_contains", KindValue, "true")
	wantField(t, "/j", got, "status_code", KindValue, "200")

	// 本文不是 JSON：全部 JSON 欄 json_invalid，其餘欄照常
	got = collectHTTP(t, req("/notjson", "a", map[string]any{"a": jf("/a", "json"), "b": jf("", "json")}))
	wantField(t, "/notjson", got, "a", KindError, ReasonJSONInvalid)
	wantField(t, "/notjson", got, "b", KindError, ReasonJSONInvalid)
	wantField(t, "/notjson", got, "body_contains", KindValue, "true")

	// 各宣告型別的字面與 RFC 6901 跳脫
	types := map[string]any{}
	want := map[string]string{}
	for i, c := range []struct{ ptr, vt, want string }{
		{"/b", "bool", "true"},
		{"/t", "text", "中文"},
		{"/f", "number", "-1.5e3"},
		{"/o/a~1b/1", "json", `{"m~n":null}`},
		{"/o/a~1b/1/m~0n", "json", "null"},
		{"/o/a~1b/0", "number", "1"},
	} {
		name := "f" + strconv.Itoa(i)
		types[name], want[name] = jf(c.ptr, c.vt), c.want
	}
	got = collectHTTP(t, req("/types", "", types))
	for name, w := range want {
		wantField(t, "/types", got, name, KindValue, w)
	}
	missing := map[string]any{}
	for i, ptr := range []string{"/o/a~1b/2", "/o/a~1b/01", "/o/a~1b/-", "/o/a~1b/+1", "/o/a~1b/-0", "/b/x"} {
		missing["m"+strconv.Itoa(i)] = jf(ptr, "json")
	}
	got = collectHTTP(t, req("/types", "", missing))
	for name := range missing {
		wantField(t, "/types", got, name, KindError, ReasonJSONPointerNotFound)
	}
	got = collectHTTP(t, req("/types", "", map[string]any{"a": jf("/t", "bool"), "b": jf("/b", "text"), "c": jf("/o/a~1b/1/m~0n", "number")}))
	for _, name := range []string{"a", "b", "c"} {
		wantField(t, "/types", got, name, KindTypeMismatch, ReasonTypeMismatch)
	}

	// headers 送出，Config 層產出的 map[string]any
	p := req("/ok", "", nil)
	p["headers"] = map[string]any{"X-Token": "S"}
	wantField(t, "headers", collectHTTP(t, p), "status_code", KindValue, "200")
	if hdr.Load() != "S" {
		t.Errorf("header 未送出：%v", hdr.Load())
	}

	// 連線失敗 → 整次 http_request_failed，訊息不含 URL 查詢參數
	srvDown := httptest.NewServer(http.NotFoundHandler())
	down := srvDown.URL + "/x?token=P-SECRET"
	srvDown.Close()
	got = collectHTTP(t, map[string]any{"url": down, "keyword": "x"})
	wantFail(t, got, KindError, ReasonHTTPRequestFailed)
	if strings.Contains(got.Summary, "P-SECRET") {
		t.Errorf("summary 洩漏 URL：%s", got.Summary)
	}
}

// TestHTTPCanceled ctx 已結束時回 canceled
func TestHTTPCanceled(t *testing.T) {
	var hdr atomic.Value
	srv := newHTTPTestServer(t, &hdr)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got := httpModule{}.Collect(ctx, Request{Capability: "response", Params: map[string]any{"url": srv.URL + "/ok"}})
	wantFail(t, got, KindError, ReasonCanceled)
}

// TestHTTPTLS：預設驗證失敗、ca_file 信任自簽憑證、tls_skip_verify 略過驗證
func TestHTTPTLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(t.TempDir(), "bad.pem")
	os.WriteFile(bad, []byte("not pem"), 0o600)

	wantFail(t, collectHTTP(t, map[string]any{"url": srv.URL}), KindError, ReasonHTTPRequestFailed)
	wantField(t, "ca_file", collectHTTP(t, map[string]any{"url": srv.URL, "ca_file": ca}), "status_code", KindValue, "200")
	wantField(t, "skip", collectHTTP(t, map[string]any{"url": srv.URL, "tls_skip_verify": true}), "status_code", KindValue, "200")
	wantFail(t, collectHTTP(t, map[string]any{"url": srv.URL, "ca_file": bad}), KindError, ReasonHTTPRequestFailed)
	wantFail(t, collectHTTP(t, map[string]any{"url": srv.URL, "ca_file": filepath.Join(t.TempDir(), "none")}), KindError, ReasonHTTPRequestFailed)
}

// TestNewHTTPClient 用戶端不讀 proxy 環境變數、不保留連線、不跟隨重導向
func TestNewHTTPClient(t *testing.T) {
	c, err := newHTTPClient("", false)
	if err != nil {
		t.Fatal(err)
	}
	tr := c.Transport.(*http.Transport)
	if tr.Proxy != nil || !tr.DisableKeepAlives || c.CheckRedirect == nil {
		t.Errorf("用戶端設定不符：proxy=%v keepalive=%v", tr.Proxy != nil, !tr.DisableKeepAlives)
	}
}

// TestValidateHTTP 參數驗證：必填、型別、未定義參數、url、keyword、json_fields；reason 不回顯參數值
func TestValidateHTTP(t *testing.T) {
	v := Builtins()["http"].Validate
	ok := map[string]any{"url": "https://wan.example.com/health", "headers": map[string]any{"Authorization": "P-SECRET"},
		"ca_file": "/etc/ca.pem", "tls_skip_verify": false, "keyword": "ok",
		"json_fields": map[string]any{
			"ready": map[string]any{"pointer": "/ready", "value_type": "bool"},
			"conns": map[string]any{"pointer": "/a~1b/0", "value_type": "number", "kind": "counter", "unit": "1", "window": "since_counter_reset"},
			"root":  map[string]any{"pointer": "", "value_type": "json"},
		}}
	if errs := v("response", ok); len(errs) != 0 {
		t.Errorf("合格參數被拒：%v", errs)
	}
	u := "https://wan.example.com/"
	jf := func(name string, spec map[string]any) map[string]any {
		return map[string]any{"url": u, "json_fields": map[string]any{name: spec}}
	}
	cases := []struct {
		params map[string]any
		param  string
	}{
		{map[string]any{}, "url"},
		{map[string]any{"url": 1}, "url"},
		{map[string]any{"url": "ftp://wan.example.com/"}, "url"},
		{map[string]any{"url": "/relative"}, "url"},
		{map[string]any{"url": "https://u:P-SECRET@wan.example.com/"}, "url"},
		{map[string]any{"url": u, "headers": map[string]any{"A": 1}}, "headers"},
		{map[string]any{"url": u, "tls_skip_verify": "true"}, "tls_skip_verify"},
		{map[string]any{"url": u, "json_pointer": "/a"}, "json_pointer"},
		{map[string]any{"url": u, "keyword": ""}, "keyword"},
		{map[string]any{"url": u, "json_fields": map[string]any{"a": "x"}}, "json_fields"},
		{jf("Bad", map[string]any{"pointer": "/a", "value_type": "json"}), "json_fields.Bad"},
		{jf("status_code", map[string]any{"pointer": "/a", "value_type": "json"}), "json_fields.status_code"},
		{jf("body_contains", map[string]any{"pointer": "/a", "value_type": "json"}), "json_fields.body_contains"},
		{jf("a", map[string]any{"value_type": "json"}), "json_fields.a"},
		{jf("a", map[string]any{"pointer": "a", "value_type": "json"}), "json_fields.a"},
		{jf("a", map[string]any{"pointer": "/a~2", "value_type": "json"}), "json_fields.a"},
		{jf("a", map[string]any{"pointer": "/a"}), "json_fields.a"},
		{jf("a", map[string]any{"pointer": "/a", "value_type": "number", "unit": "1"}), "json_fields.a"},
		{jf("a", map[string]any{"pointer": "/a", "value_type": "number", "kind": "gauge"}), "json_fields.a"},
		{jf("a", map[string]any{"pointer": "/a", "value_type": "number", "kind": "gauge", "unit": "1", "window": "1m"}), "json_fields.a"},
		{jf("a", map[string]any{"pointer": "/a", "value_type": "text", "unit": "1"}), "json_fields.a"},
		{jf("a", map[string]any{"pointer": "/a", "value_type": "json", "extra": "P-SECRET"}), "json_fields.a"},
	}
	for _, c := range cases {
		errs := v("response", c.params)
		if len(errs) != 1 || errs[0].Param != c.param {
			t.Errorf("%v：得 %v，預期參數 %s 一筆錯誤", c.params, errs, c.param)
		}
		for _, e := range errs {
			if strings.Contains(e.Reason, "P-SECRET") {
				t.Errorf("reason 回顯參數值：%s", e.Reason)
			}
		}
	}
	if errs := v("status_code", ok); len(errs) != 1 || errs[0].Reason != ReasonUnknownCapability {
		t.Errorf("舊能力名應為未知能力：%v", errs)
	}
}
