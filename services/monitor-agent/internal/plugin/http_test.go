package plugin

import (
	"bytes"
	"context"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	mux.HandleFunc("/notjson", func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"a":`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

// collectHTTP 經正式註冊項建立的實例呼叫一次
func collectHTTP(t *testing.T, capability string, params map[string]any, declared *Declared) Outcome {
	t.Helper()
	mod := Builtins()["http"].New(nil)
	defer mod.Close()
	return mod.Collect(context.Background(), Request{ItemID: "i", Module: "http", Capability: capability, Params: params, Declared: declared})
}

func wantValue(t *testing.T, got Outcome, v string) {
	t.Helper()
	if got.Kind != KindValue || got.Value != v {
		t.Errorf("得 %+v，預期 value %q", got, v)
	}
}

func wantFail(t *testing.T, got Outcome, kind Kind, reason string) {
	t.Helper()
	if got.Kind != kind || !strings.HasPrefix(got.Summary, reason+":") {
		t.Errorf("得 %+v，預期 %s %s", got, kind, reason)
	}
}

// TestHTTPCollect 對應 T01-TC52：不跟隨重導向、本文 1 MiB 上限依關鍵字位置判定、JSON 保留數字原字面
func TestHTTPCollect(t *testing.T) {
	var hdr atomic.Value
	srv := newHTTPTestServer(t, &hdr)
	u := func(path string) map[string]any { return map[string]any{"url": srv.URL + path} }
	with := func(path, k string, v any) map[string]any { p := u(path); p[k] = v; return p }
	num := &Declared{ValueType: "number", Kind: "gauge", Unit: "1", Window: "instant"}

	// TC52 OPS1：302 不跟隨
	wantValue(t, collectHTTP(t, "status_code", u("/r"), nil), "302")
	// TC52 OPS2：關鍵字在 1 MiB 之後 → body_too_large；在開頭 → 真
	wantFail(t, collectHTTP(t, "body_contains", with("/big", "keyword", "KEY"), nil), KindError, ReasonBodyTooLarge)
	wantValue(t, collectHTTP(t, "body_contains", with("/head", "keyword", "KEY"), nil), "true")
	// TC52 OPS3：數字原字面、型別不符、路徑不存在
	wantValue(t, collectHTTP(t, "json_value", with("/j", "json_pointer", "/n"), num), "12345678901234567890")
	wantFail(t, collectHTTP(t, "json_value", with("/j", "json_pointer", "/s"), num), KindTypeMismatch, ReasonTypeMismatch)
	wantFail(t, collectHTTP(t, "json_value", with("/j", "json_pointer", "/none"), &Declared{ValueType: "text"}), KindError, ReasonJSONPointerNotFound)

	// 邊界：恰好 1 MiB 且無關鍵字 → 假；大小寫有別
	wantValue(t, collectHTTP(t, "body_contains", with("/exact", "keyword", "KEY"), nil), "false")
	wantValue(t, collectHTTP(t, "body_contains", with("/ok", "keyword", "ok"), nil), "false")
	// json_value 本文超過上限
	wantFail(t, collectHTTP(t, "json_value", with("/head", "json_pointer", ""), num), KindError, ReasonBodyTooLarge)
	wantFail(t, collectHTTP(t, "json_value", with("/notjson", "json_pointer", "/a"), num), KindError, ReasonJSONParseFailed)

	// 各宣告型別的字面與 RFC 6901 跳脫
	cases := []struct{ ptr, vt, want string }{
		{"/b", "bool", "true"},
		{"/t", "text", "中文"},
		{"/f", "number", "-1.5e3"},
		{"/o/a~1b/1", "json", `{"m~n":null}`},
		{"/o/a~1b/1/m~0n", "json", "null"},
		{"/o/a~1b/0", "number", "1"},
	}
	for _, c := range cases {
		wantValue(t, collectHTTP(t, "json_value", with("/types", "json_pointer", c.ptr), &Declared{ValueType: c.vt}), c.want)
	}
	for _, ptr := range []string{"/o/a~1b/2", "/o/a~1b/01", "/o/a~1b/-", "/o/a~1b/+1", "/o/a~1b/-0", "/b/x"} {
		wantFail(t, collectHTTP(t, "json_value", with("/types", "json_pointer", ptr), &Declared{ValueType: "json"}), KindError, ReasonJSONPointerNotFound)
	}
	for _, c := range []struct{ ptr, vt string }{{"/t", "bool"}, {"/b", "text"}, {"/o/a~1b/1/m~0n", "number"}} {
		wantFail(t, collectHTTP(t, "json_value", with("/types", "json_pointer", c.ptr), &Declared{ValueType: c.vt}), KindTypeMismatch, ReasonTypeMismatch)
	}

	// headers 送出，Config 層產出的 map[string]any
	wantValue(t, collectHTTP(t, "status_code", with("/ok", "headers", map[string]any{"X-Token": "S"}), nil), "200")
	if hdr.Load() != "S" {
		t.Errorf("header 未送出：%v", hdr.Load())
	}

	// 連線失敗 → http_request_failed，訊息不含 URL 查詢參數
	srvDown := httptest.NewServer(http.NotFoundHandler())
	down := srvDown.URL + "/x?token=P-SECRET"
	srvDown.Close()
	got := collectHTTP(t, "status_code", map[string]any{"url": down}, nil)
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
	got := httpModule{}.Collect(ctx, Request{Capability: "status_code", Params: map[string]any{"url": srv.URL + "/ok"}})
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

	wantFail(t, collectHTTP(t, "status_code", map[string]any{"url": srv.URL}, nil), KindError, ReasonHTTPRequestFailed)
	wantValue(t, collectHTTP(t, "status_code", map[string]any{"url": srv.URL, "ca_file": ca}, nil), "200")
	wantValue(t, collectHTTP(t, "status_code", map[string]any{"url": srv.URL, "tls_skip_verify": true}, nil), "200")
	wantFail(t, collectHTTP(t, "status_code", map[string]any{"url": srv.URL, "ca_file": bad}, nil), KindError, ReasonHTTPRequestFailed)
	wantFail(t, collectHTTP(t, "status_code", map[string]any{"url": srv.URL, "ca_file": filepath.Join(t.TempDir(), "none")}, nil), KindError, ReasonHTTPRequestFailed)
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

// TestValidateHTTP 參數驗證：必填、型別、未定義參數、url、keyword、json_pointer；reason 不回顯參數值
func TestValidateHTTP(t *testing.T) {
	v := Builtins()["http"].Validate
	ok := map[string]any{"url": "https://wan.example.com/health", "headers": map[string]any{"Authorization": "P-SECRET"},
		"ca_file": "/etc/ca.pem", "tls_skip_verify": false}
	if errs := v("status_code", ok); len(errs) != 0 {
		t.Errorf("合格參數被拒：%v", errs)
	}
	cases := []struct {
		capability string
		params     map[string]any
		param      string
	}{
		{"status_code", map[string]any{}, "url"},
		{"status_code", map[string]any{"url": 1}, "url"},
		{"status_code", map[string]any{"url": "ftp://wan.example.com/"}, "url"},
		{"status_code", map[string]any{"url": "/relative"}, "url"},
		{"status_code", map[string]any{"url": "https://u:P-SECRET@wan.example.com/"}, "url"},
		{"status_code", map[string]any{"url": "https://wan.example.com/", "headers": map[string]any{"A": 1}}, "headers"},
		{"status_code", map[string]any{"url": "https://wan.example.com/", "tls_skip_verify": "true"}, "tls_skip_verify"},
		{"status_code", map[string]any{"url": "https://wan.example.com/", "keyword": "x"}, "keyword"},
		{"body_contains", map[string]any{"url": "https://wan.example.com/"}, "keyword"},
		{"body_contains", map[string]any{"url": "https://wan.example.com/", "keyword": ""}, "keyword"},
		{"json_value", map[string]any{"url": "https://wan.example.com/", "json_pointer": "a"}, "json_pointer"},
		{"json_value", map[string]any{"url": "https://wan.example.com/", "json_pointer": "/a~2"}, "json_pointer"},
	}
	for _, c := range cases {
		errs := v(c.capability, c.params)
		if len(errs) != 1 || errs[0].Param != c.param {
			t.Errorf("%s %v：得 %v，預期參數 %s 一筆錯誤", c.capability, c.params, errs, c.param)
		}
		for _, e := range errs {
			if strings.Contains(e.Reason, "P-SECRET") {
				t.Errorf("reason 回顯參數值：%s", e.Reason)
			}
		}
	}
	if errs := v("json_value", map[string]any{"url": "https://wan.example.com/", "json_pointer": ""}); len(errs) != 0 {
		t.Errorf("空 json_pointer 應合格：%v", errs)
	}
	if errs := v("no_such", ok); len(errs) != 1 || errs[0].Reason != ReasonUnknownCapability {
		t.Errorf("未知能力：%v", errs)
	}
}
