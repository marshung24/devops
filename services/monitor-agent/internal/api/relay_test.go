package api

import (
	"bytes"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

const relayToken = "relay-0123456789abcdef0123456789abcdef" // 38 bytes

// upstream 是記錄請求的 TLS 上游；/hang 在 release 關閉前不回應，/drop 讀完請求即斷線，/half 送出標頭後斷線，
// /stream 每 50 ms 送一段直到用戶端離開
type upstream struct {
	*httptest.Server
	mu      sync.Mutex
	reqs    []*http.Request
	bodies  [][]byte
	release chan struct{}
}

func newUpstream(t *testing.T) *upstream {
	t.Helper()
	u := &upstream{release: make(chan struct{})}
	u.Server = httptest.NewUnstartedServer(http.HandlerFunc(u.serve))
	u.Config.ErrorLog = log.New(io.Discard, "", 0)
	u.StartTLS()
	t.Cleanup(func() {
		u.free()
		u.Close()
	})
	return u
}

func (u *upstream) free() {
	u.mu.Lock()
	defer u.mu.Unlock()
	select {
	case <-u.release:
	default:
		close(u.release)
	}
}

func (u *upstream) serve(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	u.mu.Lock()
	u.reqs, u.bodies = append(u.reqs, r), append(u.bodies, body)
	u.mu.Unlock()
	switch strings.TrimPrefix(r.URL.Path, "/base") {
	case "/hang":
		<-u.release
	case "/drop":
		if c, _, err := http.NewResponseController(w).Hijack(); err == nil {
			c.Close()
		}
		return
	case "/half":
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("partial"))
		_ = http.NewResponseController(w).Flush()
		if c, _, err := http.NewResponseController(w).Hijack(); err == nil {
			c.Close()
		}
		return
	case "/stream":
		for {
			if _, err := w.Write(bytes.Repeat([]byte("x"), 1024)); err != nil {
				return
			}
			_ = http.NewResponseController(w).Flush()
			select {
			case <-r.Context().Done():
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	case "/created":
		w.Header().Set("X-Up", "yes")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte("made"))
		return
	case "/moved":
		w.Header().Set("Location", "https://elsewhere.example.com/x")
		w.WriteHeader(http.StatusFound)
		return
	}
	_, _ = w.Write([]byte("ok"))
}

func (u *upstream) count() int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.reqs)
}

func (u *upstream) last() (*http.Request, []byte) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.reqs[len(u.reqs)-1], u.bodies[len(u.bodies)-1]
}

// caOf 取上游自簽憑證的 PEM
func caOf(u *upstream) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: u.Certificate().Raw})
}

var testRelayLimits = relayLimits{
	concurrency: 2,
	maxBody:     1024,
	dial:        time.Second,
	handshake:   300 * time.Millisecond,
	header:      300 * time.Millisecond,
	total:       time.Second,
}

// relayFixture 是啟用轉送的 API 伺服器（白名單 127.0.0.1/32、小上限）與它的 TLS 前端
type relayFixture struct {
	s      *Server
	logs   *syncBuffer
	front  *httptest.Server
	client *http.Client
}

// newRelayFixture 依 targets（[[relay.target]] 的 TOML）與 files 組出伺服器；中央端用戶端不跟隨轉址、不加 Accept-Encoding
func newRelayFixture(t *testing.T, targets string, files map[string][]byte, lim relayLimits) *relayFixture {
	t.Helper()
	cert, key := selfSigned(t)
	if files == nil {
		files = map[string][]byte{}
	}
	files["relay-token"] = []byte(relayToken + "\n")
	extra := "\n[relay]\nenabled = true\nallow_cidrs = [\"127.0.0.1/32\"]\ntoken_file = \"relay-token\"\n" + targets
	cfg := collectorWith(t, "127.0.0.1:9851", "[]", cert, key, extra, files)
	logs := &syncBuffer{}
	s, err := New(cfg, &recordingStore{}, func() Health { return Health{} }, slog.New(slog.NewTextHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if s.relay, err = newRelay(cfg, lim, s.log); err != nil {
		t.Fatal(err)
	}
	front := httptest.NewUnstartedServer(s)
	front.StartTLS()
	t.Cleanup(front.Close)
	client := front.Client()
	client.Transport.(*http.Transport).DisableCompression = true
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	client.Timeout = 10 * time.Second
	return &relayFixture{s: s, logs: logs, front: front, client: client}
}

// do 經前端送出請求；proxyAuth 為空不帶 Proxy-Authorization；body 為 nil 不帶 body
func (f *relayFixture) do(t *testing.T, method, path, proxyAuth string, body io.Reader, hdr map[string]string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(method, f.front.URL+path, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header["User-Agent"] = []string{""} // 中央端不帶 User-Agent
	if proxyAuth != "" {
		req.Header.Set("Proxy-Authorization", proxyAuth)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := f.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { resp.Body.Close() })
	return resp
}

// direct 不經網路直接呼叫閘門，可指定對端位址
func (f *relayFixture) direct(method, path, remote string, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.RemoteAddr = remote
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.s.ServeHTTP(rec, req)
	return rec
}

func expectRecError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	expectError(t, rec.Result(), status, code)
}

// twoUpstreams 起兩個上游，標籤 a → https://127.0.0.1:<a>/base、b → https://127.0.0.1:<b>，兩者都給 ca_file
func twoUpstreams(t *testing.T, lim relayLimits) (*relayFixture, *upstream, *upstream) {
	t.Helper()
	a, b := newUpstream(t), newUpstream(t)
	targets := fmt.Sprintf(`
[[relay.target]]
tag = "a"
url = "%s/base"
ca_file = "ca-a.pem"

[[relay.target]]
tag = "b"
url = "%s"
ca_file = "ca-b.pem"
`, a.URL, b.URL)
	f := newRelayFixture(t, targets, map[string][]byte{"ca-a.pem": caOf(a), "ca-b.pem": caOf(b)}, lim)
	return f, a, b
}

var bearerRelay = "Bearer " + relayToken

// T04-TC07：轉送前就拒絕的列（403、401、405、400、404、413、503）不觸及上游
func TestTC07RelayGateRejects(t *testing.T) {
	f, a, b := twoUpstreams(t, testRelayLimits)
	local := "127.0.0.1:5555"

	// 來源：白名單外即使 token 正確、帶 X-Forwarded-For 也 403
	expectRecError(t, f.direct("GET", "/v1/relay/a/x", "192.0.2.1:5555",
		map[string]string{"Proxy-Authorization": bearerRelay, "X-Forwarded-For": "127.0.0.1"}), http.StatusForbidden, CodeForbiddenSource)

	// token：缺少、錯誤、API token、轉送 token 放 Authorization 皆 401；scheme 不分大小寫
	for _, h := range []map[string]string{
		{},
		{"Proxy-Authorization": "Bearer wrong"},
		{"Proxy-Authorization": "Basic " + relayToken},
		{"Proxy-Authorization": "Bearer " + testToken},
		{"Authorization": bearerRelay},
	} {
		expectRecError(t, f.direct("GET", "/v1/relay/a/x", local, h), http.StatusUnauthorized, CodeRelayUnauthorized)
	}
	if rec := f.direct("GET", "/v1/relay/a/x", local, map[string]string{"Proxy-Authorization": "bearer " + relayToken}); rec.Code != http.StatusOK {
		t.Errorf("lowercase scheme: %d", rec.Code)
	}

	// 轉送 token 拿去取批、健康、ACK 一律 401 unauthorized
	for _, p := range [][2]string{{"GET", "/v1/batch"}, {"GET", "/v1/health"}, {"POST", "/v1/ack"}} {
		expectRecError(t, f.direct(p[0], p[1], local, map[string]string{"Authorization": bearerRelay}), http.StatusUnauthorized, CodeUnauthorized)
	}

	auth := map[string]string{"Proxy-Authorization": bearerRelay}
	// 方法與 Upgrade
	for _, m := range []string{"CONNECT", "TRACE"} {
		rec := f.direct(m, "/v1/relay/a/x", local, auth)
		expectRecError(t, rec, http.StatusMethodNotAllowed, CodeMethodNotAllowed)
		if rec.Header().Get("Allow") != relayAllow {
			t.Errorf("%s Allow = %q", m, rec.Header().Get("Allow"))
		}
	}
	expectRecError(t, f.direct("GET", "/v1/relay/a/x", local, map[string]string{"Proxy-Authorization": bearerRelay, "Upgrade": "websocket"}),
		http.StatusBadRequest, CodeInvalidRequest)

	// 標籤與點段（含編碼形式）
	expectRecError(t, f.direct("GET", "/v1/relay/zz/x", local, auth), http.StatusNotFound, CodeUnknownRelayTarget)
	expectRecError(t, f.direct("GET", "/v1/relay/", local, auth), http.StatusNotFound, CodeUnknownRelayTarget)
	for _, p := range []string{"/v1/relay/a/..", "/v1/relay/a/x/../y", "/v1/relay/a/./y", "/v1/relay/a/x/%2e%2e/y", "/v1/relay/a/%2E/y",
		"/v1/relay/a/x%2f..%2fy"} {
		expectRecError(t, f.direct("GET", p, local, auth), http.StatusBadRequest, CodeInvalidRequest)
	}

	// 宣告的 body 過大：先於名額檢查
	req := httptest.NewRequest("POST", "/v1/relay/a/x", strings.NewReader(strings.Repeat("x", 1025)))
	req.RemoteAddr = local
	req.Header.Set("Proxy-Authorization", bearerRelay)
	rec := httptest.NewRecorder()
	f.s.ServeHTTP(rec, req)
	expectRecError(t, rec, http.StatusRequestEntityTooLarge, CodeRequestTooLarge)

	if n := a.count() + b.count(); n != 1 { // 只有小寫 scheme 那一筆
		t.Errorf("upstream requests = %d, want 1", n)
	}
}

// T04-TC07：body 恰為上限成功、多 1 byte 即 413（Content-Length 與 chunked）；名額恰滿成功、多一個 503，API 照常
func TestTC07RelayLimits(t *testing.T) {
	lim := testRelayLimits
	lim.header, lim.total = 10*time.Second, 10*time.Second // 卡住的轉送要撐到名額測完
	f, a, _ := twoUpstreams(t, lim)

	resp := f.do(t, "POST", "/v1/relay/a/x", bearerRelay, bytes.NewReader(bytes.Repeat([]byte("x"), 1024)), nil)
	if resp.StatusCode != http.StatusOK || a.count() != 1 {
		t.Errorf("body at limit: %d, upstream %d", resp.StatusCode, a.count())
	}
	expectError(t, f.do(t, "POST", "/v1/relay/a/x", bearerRelay, bytes.NewReader(bytes.Repeat([]byte("x"), 1025)), nil),
		http.StatusRequestEntityTooLarge, CodeRequestTooLarge)
	chunked := io.MultiReader(strings.NewReader(strings.Repeat("x", 1025))) // 無長度 → chunked
	expectError(t, f.do(t, "POST", "/v1/relay/a/x", bearerRelay, chunked, nil), http.StatusRequestEntityTooLarge, CodeRequestTooLarge)
	if a.count() != 1 {
		t.Errorf("oversized bodies reached upstream: %d", a.count())
	}

	// 名額：2 個卡在上游，第 3 個立即 503；取批與健康照常
	done := make(chan int, 2)
	for range 2 {
		go func() {
			req, _ := http.NewRequest("GET", f.front.URL+"/v1/relay/a/hang", nil)
			req.Header.Set("Proxy-Authorization", bearerRelay)
			r, err := f.client.Do(req)
			if err != nil {
				done <- 0
				return
			}
			r.Body.Close()
			done <- r.StatusCode
		}()
	}
	waitFor(t, func() bool { return a.count() == 3 })
	start := time.Now()
	expectError(t, f.do(t, "GET", "/v1/relay/a/x", bearerRelay, nil, nil), http.StatusServiceUnavailable, CodeRelayBusy)
	expectError(t, f.do(t, "POST", "/v1/relay/a/x", bearerRelay, bytes.NewReader(bytes.Repeat([]byte("x"), 2048)), nil),
		http.StatusRequestEntityTooLarge, CodeRequestTooLarge)
	for _, p := range []string{"/v1/health", "/v1/batch"} {
		if r := f.do(t, "GET", p, "", nil, map[string]string{"Authorization": "Bearer " + testToken}); r.StatusCode != http.StatusOK {
			t.Errorf("%s while relay full: %d", p, r.StatusCode)
		}
	}
	if d := time.Since(start); d > time.Second {
		t.Errorf("rejections took %v", d)
	}
	a.free()
	for range 2 {
		if c := <-done; c != http.StatusOK {
			t.Errorf("relay at concurrency limit: %d", c)
		}
	}
	if a.count() != 3 {
		t.Errorf("upstream requests = %d, want 3", a.count())
	}
	// 名額釋放後新轉送不回 503
	if r := f.do(t, "GET", "/v1/relay/a/x", bearerRelay, nil, nil); r.StatusCode != http.StatusOK {
		t.Errorf("after release: %d", r.StatusCode)
	}
}

// T04-TC07：轉送後失敗依階段：拒連、TLS 不受信任、主機名不符 502 上游 0 請求；握手逾時 504 上游 0；
// 等標頭逾時 504、標頭前斷線 502 各 1 請求；標頭後斷線與總期限都中斷連線
func TestTC07RelayUpstreamFailures(t *testing.T) {
	up := newUpstream(t)
	port := up.Listener.Addr().(*net.TCPAddr).Port
	refused := "127.0.0.1:" + freePort(t)
	stall, err := net.Listen("tcp", "127.0.0.1:0") // 接受 TCP 但不做 TLS 握手
	if err != nil {
		t.Fatal(err)
	}
	defer stall.Close()
	go func() {
		for {
			c, err := stall.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	targets := fmt.Sprintf(`
[[relay.target]]
tag = "ok"
url = "%s"
ca_file = "ca.pem"

[[relay.target]]
tag = "refused"
url = "https://%s"

[[relay.target]]
tag = "untrusted"
url = "%s"

[[relay.target]]
tag = "wrongname"
url = "https://localhost:%d"
ca_file = "ca.pem"

[[relay.target]]
tag = "stall"
url = "https://%s"
ca_file = "ca.pem"
`, up.URL, refused, up.URL, port, stall.Addr())
	f := newRelayFixture(t, targets, map[string][]byte{"ca.pem": caOf(up)}, testRelayLimits)

	for _, c := range []struct {
		path   string
		status int
		code   string
		reqs   int
	}{
		{"/v1/relay/refused/x", http.StatusBadGateway, CodeUpstreamUnreachable, 0},
		{"/v1/relay/untrusted/x", http.StatusBadGateway, CodeUpstreamUnreachable, 0},
		{"/v1/relay/wrongname/x", http.StatusBadGateway, CodeUpstreamUnreachable, 0},
		{"/v1/relay/stall/x", http.StatusGatewayTimeout, CodeUpstreamTimeout, 0},
		{"/v1/relay/ok/hang", http.StatusGatewayTimeout, CodeUpstreamTimeout, 1},
		{"/v1/relay/ok/drop", http.StatusBadGateway, CodeUpstreamUnreachable, 1},
	} {
		before := up.count()
		expectError(t, f.do(t, "GET", c.path, bearerRelay, nil, nil), c.status, c.code)
		if n := up.count() - before; n != c.reqs {
			t.Errorf("%s: upstream requests %d, want %d", c.path, n, c.reqs)
		}
	}

	// 上游送出標頭後斷線、無止盡的串流超過總期限：中央端連線被中斷（收不到完整回應）
	interrupted := func(path string) bool {
		req, _ := http.NewRequest("GET", f.front.URL+path, nil)
		req.Header.Set("Proxy-Authorization", bearerRelay)
		resp, err := f.client.Do(req)
		if err != nil {
			return true
		}
		defer resp.Body.Close()
		_, err = io.ReadAll(resp.Body)
		return err != nil
	}
	if !interrupted("/v1/relay/ok/half") {
		t.Error("half response was not interrupted")
	}
	start := time.Now()
	if !interrupted("/v1/relay/ok/stream") {
		t.Error("endless stream ended without error")
	}
	if d := time.Since(start); d < testRelayLimits.total || d > testRelayLimits.total+2*time.Second {
		t.Errorf("endless stream cut after %v", d)
	}
	// 名額全數釋放
	waitFor(t, func() bool { return len(f.s.relay.slots) == 0 })
}

// T04-TC01、TC07：方法、路徑、query、body、Authorization 原樣到上游，轉送憑證與轉送標頭不到；回應原樣、轉址不跟隨；
// log 只記到標籤，不含 rest、query、token 與 body
func TestTC07RelayForward(t *testing.T) {
	f, a, b := twoUpstreams(t, testRelayLimits)
	resp := f.do(t, "POST", "/v1/relay/a/x/y?q=1&r=%20;s", bearerRelay, strings.NewReader("BODY-MARK"), map[string]string{
		"Authorization":     "Bearer up-cred",
		"X-Forwarded-For":   "203.0.113.9",
		"X-Forwarded-Proto": "http",
		"Forwarded":         "for=203.0.113.9",
		"Connection":        "X-Hop",
		"X-Hop":             "1",
		"X-Keep":            "kept",
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("relay status %d", resp.StatusCode)
	}
	r, body := a.last()
	if r.Method != "POST" || r.URL.EscapedPath() != "/base/x/y" || r.URL.RawQuery != "q=1&r=%20;s" || string(body) != "BODY-MARK" ||
		r.Host != strings.TrimPrefix(a.URL, "https://") {
		t.Errorf("upstream got %s %s ? %s host %s body %q", r.Method, r.URL.EscapedPath(), r.URL.RawQuery, r.Host, body)
	}
	if r.Header.Get("Authorization") != "Bearer up-cred" || r.Header.Get("X-Keep") != "kept" {
		t.Errorf("kept headers = %v", r.Header)
	}
	for _, h := range []string{"Proxy-Authorization", "X-Forwarded-For", "X-Forwarded-Proto", "X-Forwarded-Host", "Forwarded",
		"X-Hop", "Accept-Encoding", "User-Agent"} {
		if _, ok := r.Header[h]; ok {
			t.Errorf("upstream received %s: %v", h, r.Header[h])
		}
	}
	if b.count() != 0 {
		t.Errorf("other upstream received %d", b.count())
	}

	// 回應：狀態、自訂標頭與 body 原樣；302 與 Location 原樣不跟隨
	resp = f.do(t, "GET", "/v1/relay/a/created", bearerRelay, nil, nil)
	if got, _ := io.ReadAll(resp.Body); resp.StatusCode != http.StatusCreated || resp.Header.Get("X-Up") != "yes" || string(got) != "made" {
		t.Errorf("created: %d %v %q", resp.StatusCode, resp.Header, got)
	}
	resp = f.do(t, "GET", "/v1/relay/a/moved", bearerRelay, nil, nil)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "https://elsewhere.example.com/x" {
		t.Errorf("moved: %d %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	// 標籤 b 無 base 路徑、rest 為空
	if resp = f.do(t, "GET", "/v1/relay/b", bearerRelay, nil, nil); resp.StatusCode != http.StatusOK {
		t.Errorf("b: %d", resp.StatusCode)
	}
	if r, _ := b.last(); r.URL.Path != "/" {
		t.Errorf("b path = %q", r.URL.Path)
	}

	// 被拒與成功各有 log；不含 rest、query、token 與 body
	f.do(t, "GET", "/v1/relay/a/secret-rest?k=secret-query", "Bearer wrong-token-value", nil, nil)
	logs := f.logs.String()
	if !strings.Contains(logs, "tag=a") || !strings.Contains(logs, "code=relay_unauthorized") || !strings.Contains(logs, "status=201") {
		t.Errorf("logs = %s", logs)
	}
	for _, s := range []string{"x/y", "q=1", "secret-rest", "secret-query", relayToken, "wrong-token-value", "up-cred", "BODY-MARK"} {
		if strings.Contains(logs, s) {
			t.Errorf("logs contain %q: %s", s, logs)
		}
	}
}

// T04-TC07：轉送關閉時 /v1/relay/ 走原閘門：無 token 401、帶 API token 404，與不存在的路徑相同
func TestTC07RelayDisabled(t *testing.T) {
	s, _ := newTestServer(t, "127.0.0.1:9851", "[]", &recordingStore{})
	for _, path := range []string{"/v1/relay/a/x", "/v1/nope"} {
		req := httptest.NewRequest("GET", path, nil)
		req.Header.Set("Proxy-Authorization", bearerRelay)
		rec := httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		expectRecError(t, rec, http.StatusUnauthorized, CodeUnauthorized)
		req.Header.Set("Authorization", "Bearer "+testToken)
		rec = httptest.NewRecorder()
		s.ServeHTTP(rec, req)
		expectRecError(t, rec, http.StatusNotFound, CodeNotFound)
	}
}

// T04-TC08：URL 改寫（base 尾斜線、rest 為空、編碼字元與 query 原字串）與標頭刪留
func TestTC08RelayRewrite(t *testing.T) {
	for _, c := range []struct {
		base, path, query, want string
		force                   bool // 帶空 query 的 ?
	}{
		{"https://up.test/base", "/v1/relay/a/x/y", "q=1&r=%20", "https://up.test/base/x/y?q=1&r=%20", false},
		{"https://up.test/base/", "/v1/relay/a/x", "", "https://up.test/base/x", false},
		{"https://up.test/base/", "/v1/relay/a", "", "https://up.test/base/", false},
		{"https://up.test/base", "/v1/relay/a/", "", "https://up.test/base/", false},
		{"http://up.test:8080", "/v1/relay/a", "a=%2F", "http://up.test:8080/?a=%2F", false},
		{"https://up.test", "/v1/relay/a/x%2Fy%20z", "", "https://up.test/x%2Fy%20z", false},
		{"https://up.test/base", "/v1/relay/a/items", "", "https://up.test/base/items?", true},
	} {
		base, _ := url.Parse(c.base)
		target := c.path
		if c.query != "" || c.force {
			target += "?" + c.query
		}
		in := httptest.NewRequest("GET", target, nil)
		out := in.Clone(in.Context())
		out.Header = http.Header{
			"Authorization":       {"Bearer up"},
			"Proxy-Authorization": {"Bearer relay"},
			"Forwarded":           {"for=x"},
			"X-Forwarded-For":     {"x"},
			"X-Forwarded-Port":    {"1"},
			"X-Other":             {"o"},
		}
		rewriteTo(base)(&httputil.ProxyRequest{In: in, Out: out})
		if got := out.URL.String(); got != c.want {
			t.Errorf("%s + %s?%s = %s, want %s", c.base, c.path, c.query, got, c.want)
		}
		if out.Host != "" || out.URL.Host != base.Host {
			t.Errorf("host = %q / %q", out.Host, out.URL.Host)
		}
		if len(out.Header) != 2 || out.Header.Get("Authorization") != "Bearer up" || out.Header.Get("X-Other") != "o" {
			t.Errorf("headers = %v", out.Header)
		}
	}
}

// waitFor 每 10 ms 檢查條件，5 秒內未成立即失敗
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if cond() {
			return
		}
	}
	t.Fatal("condition not met in 5 s")
}

// T04-TC07：中央慢送 body 超過總期限時以 504 結束（或連線被斷），上游 0 請求、名額釋放
func TestTC07RelaySlowBody(t *testing.T) {
	f, a, _ := twoUpstreams(t, testRelayLimits)
	pr, pw := io.Pipe()
	go func() {
		_, _ = pw.Write([]byte("x"))
		time.Sleep(2 * testRelayLimits.total)
		pw.Close()
	}()
	req, _ := http.NewRequest("POST", f.front.URL+"/v1/relay/a/x", pr)
	req.Header.Set("Proxy-Authorization", bearerRelay)
	if r, err := f.client.Do(req); err == nil {
		r.Body.Close()
		if r.StatusCode != http.StatusGatewayTimeout {
			t.Errorf("slow body: %d, want 504", r.StatusCode)
		}
	}
	if a.count() != 0 {
		t.Errorf("slow body reached upstream: %d", a.count())
	}
	// 回應可能因寫入期限同時到期而送不出，分類以 log 為準
	waitFor(t, func() bool { return strings.Contains(f.logs.String(), "code=upstream_timeout") })
	if logs := f.logs.String(); !strings.Contains(logs, "status=504") || strings.Contains(logs, "code=invalid_request") {
		t.Errorf("slow body log: %s", logs)
	}
	if r := f.do(t, "GET", "/v1/relay/a/x", bearerRelay, nil, nil); r.StatusCode != http.StatusOK {
		t.Errorf("after slow body: %d", r.StatusCode)
	}
}
