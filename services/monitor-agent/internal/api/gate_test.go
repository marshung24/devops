package api

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
)

// T01-TC60：閘門依序擋來源與 token，被拒請求不觸及暫存
func TestTC60Gate(t *testing.T) {
	st := &recordingStore{}
	s, _ := newTestServer(t, "127.0.0.1:9851", `["198.51.100.0/24"]`, st)
	ts := httptest.NewUnstartedServer(s)
	ts.StartTLS()
	defer ts.Close()
	client := ts.Client()

	send := func(method, path, auth string) *http.Response {
		t.Helper()
		req, _ := http.NewRequest(method, ts.URL+path, nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp
	}

	// 1. 127.0.0.1 不在白名單：403
	resp := send("GET", "/v1/batch", "Bearer "+testToken)
	expectError(t, resp, http.StatusForbidden, CodeForbiddenSource)

	// 2. 清空白名單後依序：缺標頭、小寫 scheme、長度不同的錯誤 token、不存在路徑、方法不符
	s.allow = nil
	resp = send("GET", "/v1/batch", "")
	expectError(t, resp, http.StatusUnauthorized, CodeUnauthorized)
	if got := resp.Header.Get("WWW-Authenticate"); got != "Bearer" {
		t.Errorf("WWW-Authenticate = %q", got)
	}
	if resp = send("GET", "/v1/batch", "bearer "+testToken); resp.StatusCode != http.StatusOK {
		t.Errorf("lowercase scheme: status %d", resp.StatusCode)
	}
	expectError(t, send("GET", "/v1/batch", "Bearer short"), http.StatusUnauthorized, CodeUnauthorized)
	expectError(t, send("GET", "/v1/nope", "Bearer "+testToken), http.StatusNotFound, CodeNotFound)
	resp = send("GET", "/v1/ack", "Bearer "+testToken)
	expectError(t, resp, http.StatusMethodNotAllowed, CodeMethodNotAllowed)
	if got := resp.Header.Get("Allow"); got != "POST" {
		t.Errorf("Allow = %q", got)
	}

	// 3. 白名單恢復：IPv4 映射的 IPv6 對端還原成 IPv4 後通過
	s.allow = []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")}
	req := httptest.NewRequest("GET", "/v1/batch", nil)
	req.RemoteAddr = "[::ffff:198.51.100.7]:5555"
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("mapped IPv4 peer: status %d", rec.Code)
	}

	// 4. 只有通過閘門的兩次取批呼叫到暫存
	if n := st.calls.Load(); n != 2 {
		t.Errorf("store calls = %d, want 2", n)
	}
}

// FL27：不採信 X-Forwarded-For；token 錯誤類（非 Bearer scheme、空 token）一律 401
func TestGateIgnoresForwardedAndMalformedAuth(t *testing.T) {
	st := &recordingStore{}
	s, _ := newTestServer(t, "127.0.0.1:9851", `["198.51.100.0/24"]`, st)
	req := httptest.NewRequest("GET", "/v1/batch", nil)
	req.RemoteAddr = "192.0.2.1:1234"
	req.Header.Set("X-Forwarded-For", "198.51.100.7")
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("X-Forwarded-For trusted: status %d", rec.Code)
	}

	s.allow = nil
	for _, auth := range []string{"Basic " + testToken, "Bearer", "Bearer ", testToken, "Bearer " + testToken + "x"} {
		req := httptest.NewRequest("GET", "/v1/batch", nil)
		req.Header.Set("Authorization", auth)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("Authorization %q: status %d", auth, rec.Code)
		}
	}
	if n := st.calls.Load(); n != 0 {
		t.Errorf("store calls = %d, want 0", n)
	}
}

// ERR05 與 FL27 log：被拒請求記 log 但不含 token；成功請求不記；回應不含 token
func TestRejectLogWithoutToken(t *testing.T) {
	s, logs := newTestServer(t, "127.0.0.1:9851", `[]`, &recordingStore{})
	wrong := "Bearer wrong-" + testToken
	for _, auth := range []string{wrong, "Bearer " + testToken} {
		req := httptest.NewRequest("GET", "/v1/batch", nil)
		req.Header.Set("Authorization", auth)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		if strings.Contains(rec.Body.String(), testToken) {
			t.Errorf("response contains token: %s", rec.Body.String())
		}
	}
	out := logs.String()
	if strings.Count(out, "api: request rejected") != 1 || !strings.Contains(out, "code=unauthorized") ||
		!strings.Contains(out, "path=/v1/batch") || !strings.Contains(out, "ip=192.0.2.1") {
		t.Errorf("log = %q", out)
	}
	if strings.Contains(out, testToken) || strings.Contains(out, "Authorization") {
		t.Errorf("log contains token or headers: %q", out)
	}
}

// expectError 核對錯誤封套、狀態、Content-Type 與 Cache-Control
func expectError(t *testing.T, resp *http.Response, status int, code string) {
	t.Helper()
	if resp.StatusCode != status {
		t.Errorf("status = %d, want %d", resp.StatusCode, status)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q", ct)
	}
	if cc := resp.Header.Get("Cache-Control"); cc != "no-store" {
		t.Errorf("Cache-Control = %q", cc)
	}
	body, _ := io.ReadAll(resp.Body)
	var env ErrorEnvelope
	if err := json.Unmarshal(body, &env); err != nil || env.Error.Code != code || env.Error.Message == "" {
		t.Errorf("body = %s, want code %s", body, code)
	}
}
