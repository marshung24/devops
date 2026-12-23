package plugin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const (
	testPGID  = "0123abcd-0000-1000-8000-00000000beef"
	testUser  = "U-NIFI-USER"
	testPass  = "P-SECRET"
	testToken = "T-TOKEN"
)

// fakeNiFi 是可編排的假 NiFi：記錄登入次數，PG 與 system-diagnostics 回應可由測試替換
type fakeNiFi struct {
	mu         sync.Mutex
	logins     int
	loginCode  int    // 登入回應碼，0 表示 201
	pgUnauth   int    // 接下來幾次 PG 請求回 401；-1 表示一律 401
	pgBody     string // PG 回應本文
	diagBody   string // system-diagnostics 回應本文
	lastAuth   string // 最後一次 GET 收到的 Authorization
	badLoginRq bool   // 登入表單帳密不符
}

func newFakeNiFi(t *testing.T) (*fakeNiFi, *httptest.Server) {
	f := &fakeNiFi{
		pgBody: `{"runningCount":3,"stoppedCount":2,"invalidCount":0,"disabledCount":1,` +
			`"status":{"aggregateSnapshot":{"flowFilesQueued":7,"bytesQueued":12345678901234567890}}}`,
		diagBody: `{"systemDiagnostics":{"aggregateSnapshot":{` +
			`"flowFileRepositoryStorageUsage":{"usedSpaceBytes":10,"freeSpaceBytes":20,"totalSpaceBytes":30},` +
			`"contentRepositoryStorageUsage":[{"identifier":"c1","usedSpaceBytes":11,"freeSpaceBytes":21,"totalSpaceBytes":32},` +
			`{"identifier":"c2","usedSpaceBytes":12,"freeSpaceBytes":22,"totalSpaceBytes":34}],` +
			`"provenanceRepositoryStorageUsage":[{"identifier":"p1","usedSpaceBytes":13,"freeSpaceBytes":23,"totalSpaceBytes":36}]}}}`,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /nifi-api/access/token", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.logins++
		if r.FormValue("username") != testUser || r.FormValue("password") != testPass {
			f.badLoginRq = true
		}
		if f.loginCode != 0 {
			w.WriteHeader(f.loginCode)
			return
		}
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(testToken))
	})
	mux.HandleFunc("GET /nifi-api/process-groups/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.lastAuth = r.Header.Get("Authorization")
		if r.PathValue("id") != testPGID {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if f.pgUnauth != 0 {
			if f.pgUnauth > 0 {
				f.pgUnauth--
			}
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Write([]byte(f.pgBody))
	})
	mux.HandleFunc("GET /nifi-api/system-diagnostics", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		w.Write([]byte(f.diagBody))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakeNiFi) set(fn func(f *fakeNiFi)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeNiFi) loginCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.logins
}

// seen 回最後一次 GET 的 Authorization 與登入表單是否曾不符
func (f *fakeNiFi) seen() (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.lastAuth, f.badLoginRq
}

// nifiParams 組出參數；extra 覆蓋或追加
func nifiParams(base string, extra map[string]any) map[string]any {
	p := map[string]any{"base_url": base + "/"}
	for k, v := range extra {
		p[k] = v
	}
	return p
}

func collectNiFi(mod Module, capability string, params map[string]any) Outcome {
	return mod.Collect(context.Background(), Request{ItemID: "i", Module: "nifi", Capability: capability, Params: params})
}

// wantRunning 比對 pg_status 的 running_count 欄
func wantRunning(t *testing.T, got Outcome, want string) {
	t.Helper()
	if vals(got)["running_count"] != want {
		t.Errorf("running_count：得 %+v，預期 %s", got, want)
	}
}

// TestNiFiToken 對應 T01-TC53：token 常駐重用，401 只重登一次，repository 不唯一或登入失敗時回錯誤且不洩漏帳密
func TestNiFiToken(t *testing.T) {
	f, srv := newFakeNiFi(t)
	auth := map[string]any{"username": testUser, "password": testPass, "pg_id": testPGID}
	mod := Builtins()["nifi"].New(nil)
	defer mod.Close()

	// 1. 連續三次：登入 1 次
	for i := 0; i < 3; i++ {
		wantRunning(t, collectNiFi(mod, "pg_status", nifiParams(srv.URL, auth)), "3")
	}
	if n := f.loginCount(); n != 1 {
		t.Errorf("步驟 1 登入 %d 次，預期 1", n)
	}
	if a, bad := f.seen(); a != "Bearer "+testToken || bad {
		t.Errorf("token 或登入表單不符：auth=%q badLogin=%v", a, bad)
	}

	// 2. 下一次 PG 請求回 401 一次：重登後取得值
	f.set(func(f *fakeNiFi) { f.pgUnauth = 1 })
	wantRunning(t, collectNiFi(mod, "pg_status", nifiParams(srv.URL, auth)), "3")
	if n := f.loginCount(); n != 2 {
		t.Errorf("步驟 2 登入累計 %d 次，預期 2", n)
	}

	// 3. PG 一律 401：只再重登一次
	f.set(func(f *fakeNiFi) { f.pgUnauth = -1 })
	got := collectNiFi(mod, "pg_status", nifiParams(srv.URL, auth))
	if got.Kind != KindError || got.Summary != "nifi_http_status: 401" {
		t.Errorf("步驟 3 得 %+v，預期 error nifi_http_status: 401", got)
	}
	if n := f.loginCount(); n != 3 {
		t.Errorf("步驟 3 登入累計 %d 次，預期 3", n)
	}

	// 4. 兩筆 content repository 且未給 identifier
	wantFail(t, collectNiFi(mod, "repo_usage", nifiParams(srv.URL, map[string]any{
		"username": testUser, "password": testPass, "repository": "content"})), KindError, ReasonRepositoryAmbiguous)

	// 5. 重建模組，登入回 403
	f.set(func(f *fakeNiFi) { f.loginCode = http.StatusForbidden })
	mod2 := Builtins()["nifi"].New(nil)
	defer mod2.Close()
	got = collectNiFi(mod2, "pg_status", nifiParams(srv.URL, auth))
	wantFail(t, got, KindError, ReasonNiFiAuthFailed)
	if strings.Contains(got.Summary, testUser) || strings.Contains(got.Summary, testPass) {
		t.Errorf("summary 含帳密：%s", got.Summary)
	}
}

// TestNiFiCollect 檢查各能力的取值、數字原字面、無帳號不登入與錯誤 reason
func TestNiFiCollect(t *testing.T) {
	f, srv := newFakeNiFi(t)
	mod := Builtins()["nifi"].New(nil)
	defer mod.Close()
	pg := nifiParams(srv.URL, map[string]any{"pg_id": testPGID})

	wantFields(t, "pg_status", collectNiFi(mod, "pg_status", pg), map[string]string{
		"running_count": "3", "stopped_count": "2", "invalid_count": "0", "disabled_count": "1",
		"queued_count": "7", "queued_bytes": "12345678901234567890",
	}, nil)
	if a, _ := f.seen(); f.loginCount() != 0 || a != "" {
		t.Errorf("無 username 不應登入或帶 token：logins=%d auth=%q", f.loginCount(), a)
	}

	repo := func(r string, extra map[string]any) map[string]any {
		p := nifiParams(srv.URL, map[string]any{"repository": r})
		for k, v := range extra {
			p[k] = v
		}
		return p
	}
	if got := vals(collectNiFi(mod, "repo_usage", repo("flowfile", nil))); got["used_bytes"] != "10" || got["free_bytes"] != "20" {
		t.Errorf("flowfile = %v", got)
	}
	if got := vals(collectNiFi(mod, "repo_usage", repo("flowfile", map[string]any{"identifier": "ignored"}))); got["free_bytes"] != "20" {
		t.Errorf("flowfile identifier 應忽略：%v", got)
	}
	if got := vals(collectNiFi(mod, "repo_usage", repo("content", map[string]any{"identifier": "c2"}))); got["total_bytes"] != "34" {
		t.Errorf("content c2 = %v", got)
	}
	if got := vals(collectNiFi(mod, "repo_usage", repo("provenance", nil))); got["free_bytes"] != "23" {
		t.Errorf("provenance = %v", got)
	}
	wantFail(t, collectNiFi(mod, "repo_usage", repo("content", map[string]any{"identifier": "c9"})), KindError, ReasonRepositoryNotFound)

	// 無帳號遇 401 不登入，直接回狀態碼；非 2xx 一律 nifi_http_status
	f.set(func(f *fakeNiFi) { f.pgUnauth = 1 })
	wantFail(t, collectNiFi(mod, "pg_status", pg), KindError, ReasonNiFiHTTPStatus)
	got := collectNiFi(mod, "pg_status", nifiParams(srv.URL, map[string]any{"pg_id": "ffffffff-0000-1000-8000-000000000000"}))
	if got.Summary != "nifi_http_status: 404" {
		t.Errorf("得 %+v，預期 nifi_http_status: 404", got)
	}

	// 欄位缺漏：PG 回應無 status 時只有佇列兩欄 field_missing，其餘欄照常
	f.set(func(f *fakeNiFi) { f.pgBody = `{"runningCount":3,"stoppedCount":0,"invalidCount":0,"disabledCount":0}` })
	wantFields(t, "缺 status", collectNiFi(mod, "pg_status", pg),
		map[string]string{"running_count": "3", "stopped_count": "0", "invalid_count": "0", "disabled_count": "0"},
		map[string]string{"queued_count": "error " + ReasonFieldMissing, "queued_bytes": "error " + ReasonFieldMissing})
	f.set(func(f *fakeNiFi) { f.pgBody = `{"runningCount":` })
	wantFail(t, collectNiFi(mod, "pg_status", pg), KindError, ReasonJSONParseFailed)

	// 連線失敗與取消
	srv.Close()
	wantFail(t, collectNiFi(mod, "pg_status", pg), KindError, ReasonHTTPRequestFailed)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	got = mod.Collect(ctx, Request{ItemID: "i", Module: "nifi", Capability: "pg_status", Params: pg})
	wantFail(t, got, KindError, ReasonCanceled)
}

func TestValidateNiFi(t *testing.T) {
	v := Builtins()["nifi"].Validate
	base := "https://wan.example.com"
	ok := []struct {
		capability string
		params     map[string]any
	}{
		{"pg_status", map[string]any{"base_url": base, "pg_id": testPGID}},
		{"pg_status", map[string]any{"base_url": base, "pg_id": strings.ToUpper(testPGID),
			"username": testUser, "password": testPass, "ca_file": "/etc/ca.pem", "tls_skip_verify": true}},
		{"repo_usage", map[string]any{"base_url": base, "repository": "content", "identifier": "c1"}},
	}
	for _, c := range ok {
		if errs := v(c.capability, c.params); len(errs) != 0 {
			t.Errorf("%s 合格參數被拒：%v", c.capability, errs)
		}
	}
	cases := []struct {
		capability string
		params     map[string]any
		param      string
	}{
		{"pg_status", map[string]any{"pg_id": testPGID}, "base_url"},
		{"pg_status", map[string]any{"base_url": base}, "pg_id"},
		{"pg_status", map[string]any{"base_url": base, "pg_id": "P-SECRET"}, "pg_id"},
		{"pg_status", map[string]any{"base_url": base, "pg_id": testPGID, "username": testUser}, "password"},
		{"pg_status", map[string]any{"base_url": base, "pg_id": testPGID, "username": testUser, "password": 1}, "password"},
		{"pg_status", map[string]any{"base_url": base, "pg_id": testPGID, "repository": "content"}, "repository"},
		{"repo_usage", map[string]any{"base_url": base}, "repository"},
		{"repo_usage", map[string]any{"base_url": base, "repository": "P-SECRET"}, "repository"},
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
	if errs := v("no_such", ok[0].params); len(errs) != 1 || errs[0].Reason != ReasonUnknownCapability {
		t.Errorf("未知能力：%v", errs)
	}
}

// TestNiFiReadCapped：剛好上限可讀，超過上限回 body_too_large
func TestNiFiReadCapped(t *testing.T) {
	if b, err := readCapped(strings.NewReader("abcd"), 4); err != nil || string(b) != "abcd" {
		t.Fatalf("at limit: %q %v", b, err)
	}
	_, err := readCapped(strings.NewReader("abcde"), 4)
	if ne, ok := err.(*nifiError); !ok || ne.reason != ReasonBodyTooLarge {
		t.Fatalf("over limit: %v", err)
	}
}
