package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"monitor-agent/internal/store"
)

// healthRequest 經閘門送一次 GET /v1/health（127.0.0.1 對端、正確 token），回傳紀錄器
func healthRequest(t *testing.T, s *Server, method, auth string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, "/v1/health", nil)
	req.RemoteAddr = "127.0.0.1:5555"
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	return rec
}

// IF13：完整快照依 IF02 欄位名與 DAT04（UTC 毫秒 Z、null 不省略）序列化；暫存故障仍回 200 且不呼叫暫存
func TestHealthSerializesSnapshot(t *testing.T) {
	st := &recordingStore{err: &store.Error{Code: store.CodeUnavailable}}
	s, _ := newTestServer(t, "127.0.0.1:9851", `[]`, st)
	taipei := time.FixedZone("UTC+8", 8*3600)
	at := func(sec int) Time { return Time(time.Date(2026, 1, 2, 11, 4, sec, 7_000_000, taipei)) }
	ptr := func(t Time) *Time { return &t }
	str := func(v string) *string { return &v }
	ptrInt := func(v int64) *int64 { return &v }
	no := false
	oldest := time.Date(2026, 1, 2, 3, 0, 0, 0, time.UTC)
	s.health = func() Health {
		return Health{
			AgentID: "agent-01", StartedAt: at(0), GeneratedAt: at(5),
			Build:     BuildInfo{"1.0.0", "abc123", "go1.24", "linux/amd64"},
			Config:    ConfigHealth{"v-1", at(1), &ReloadInfo{at(2), "failed", []ReloadError{{"secret_unreadable", "m", nil}, {"x", "y", str("a")}}}},
			Scheduler: SchedulerHealth{4, 1, 2, ptrInt(1500)},
			Items: []ItemHealth{
				{ItemID: "a", Module: "script", LastRunAt: ptr(at(3)), LastStatus: str("timeout"), Freshness: "stale", Running: true, Queued: true},
				{ItemID: "b", Module: "os", Freshness: "pending"},
			},
			Modules: []ModuleHealth{{"script", 3, 2, 1, 900, 300}},
			Storage: StorageHealth{
				Usage:    Usage(store.UsageStats{Records: 2, UsedBytes: 10, MaxBytes: 100, MaxAgeSeconds: 60, OldestObservedAt: &oldest, LastError: "disk_full", StreamEpoch: "e"}),
				Writable: &no, ProbedAt: ptr(at(4)),
			},
		}
	}

	rec := healthRequest(t, s, "GET", "Bearer "+testToken)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	if ct, cc := rec.Header().Get("Content-Type"), rec.Header().Get("Cache-Control"); ct != "application/json" || cc != "no-store" {
		t.Errorf("headers: Content-Type %q, Cache-Control %q", ct, cc)
	}
	want := `{"agent_id":"agent-01","started_at":"2026-01-02T03:04:00.007Z","generated_at":"2026-01-02T03:04:05.007Z",` +
		`"build":{"version":"1.0.0","commit":"abc123","go_version":"go1.24","platform":"linux/amd64"},` +
		`"config":{"active_version":"v-1","active_since":"2026-01-02T03:04:01.007Z","last_reload":{"at":"2026-01-02T03:04:02.007Z","result":"failed",` +
		`"errors":[{"code":"secret_unreadable","message":"m","item_id":null},{"code":"x","message":"y","item_id":"a"}]}},` +
		`"scheduler":{"max_concurrency":4,"running":1,"queued":2,"oldest_queued_ms":1500},` +
		`"items":[{"item_id":"a","module":"script","last_run_at":"2026-01-02T03:04:03.007Z","last_status":"timeout","last_success_at":null,"freshness":"stale","running":true,"queued":true},` +
		`{"item_id":"b","module":"os","last_run_at":null,"last_status":null,"last_success_at":null,"freshness":"pending","running":false,"queued":false}],` +
		`"modules":[{"module":"script","runs_total":3,"errors_total":2,"timeouts_total":1,"duration_ms_sum":900,"duration_ms_last":300}],` +
		`"storage":{"usage":{"records":2,"used_bytes":10,"max_bytes":100,"max_age_seconds":60,"oldest_observed_at":"2026-01-02T03:00:00.000Z",` +
		`"pending_gap_count":0,"dropped_total":0,"write_failures":0,"last_write_ok":false,"last_error":"disk_full","stream_epoch":"e"},` +
		`"writable":false,"probed_at":"2026-01-02T03:04:04.007Z"}}` + "\n"
	if got := rec.Body.String(); got != want {
		t.Errorf("body\n got %s\nwant %s", got, want)
	}
	if n := st.calls.Load(); n != 0 {
		t.Errorf("store calls = %d, want 0", n)
	}
}

// IF13：初始快照（未 reload、未探測、無項目）的陣列輸出 [] 而非 null，可為 null 的欄位輸出 null
func TestHealthEmptySnapshot(t *testing.T) {
	s, _ := newTestServer(t, "127.0.0.1:9851", `[]`, &recordingStore{})
	rec := healthRequest(t, s, "GET", "Bearer "+testToken)
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"items", "modules"} {
		if v, ok := got[k].([]any); !ok || len(v) != 0 {
			t.Errorf("%s = %#v, want []", k, got[k])
		}
	}
	storage := got["storage"].(map[string]any)
	usage := storage["usage"].(map[string]any)
	for name, v := range map[string]any{
		"config.last_reload": got["config"].(map[string]any)["last_reload"], "storage.writable": storage["writable"],
		"storage.probed_at": storage["probed_at"], "usage.oldest_observed_at": usage["oldest_observed_at"], "usage.last_error": usage["last_error"],
	} {
		if v != nil {
			t.Errorf("%s = %#v, want null", name, v)
		}
	}

	// reload 成功無錯誤：errors 輸出 []
	s.health = func() Health { return Health{Config: ConfigHealth{LastReload: &ReloadInfo{Result: "ok"}}} }
	rec = healthRequest(t, s, "GET", "Bearer "+testToken)
	var lr struct {
		Config struct {
			LastReload struct {
				Errors []any `json:"errors"`
			} `json:"last_reload"`
		} `json:"config"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &lr); err != nil || lr.Config.LastReload.Errors == nil {
		t.Errorf("last_reload.errors not []: %s", rec.Body)
	}
}

// IF13：健康端點同樣受閘門保護，未授權不呼叫快照來源；只接受 GET
func TestHealthGateAndMethod(t *testing.T) {
	s, _ := newTestServer(t, "127.0.0.1:9851", `[]`, &recordingStore{})
	called := 0
	s.health = func() Health { called++; return Health{} }

	expectError(t, healthRequest(t, s, "GET", "").Result(), http.StatusUnauthorized, CodeUnauthorized)
	rec := healthRequest(t, s, "POST", "Bearer "+testToken)
	expectError(t, rec.Result(), http.StatusMethodNotAllowed, CodeMethodNotAllowed)
	if got := rec.Header().Get("Allow"); got != "GET" {
		t.Errorf("Allow = %q", got)
	}
	if called != 0 {
		t.Errorf("health called %d times on rejected requests", called)
	}
}
