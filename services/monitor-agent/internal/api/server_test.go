package api

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"monitor-agent/internal/store"
)

// IF15：New 對不合法的 TLS 材料回錯，訊息不含材料內容；合法時不開 port
func TestNewRejectsInvalidMaterial(t *testing.T) {
	cert, key := selfSigned(t)
	other, _ := selfSigned(t)
	port := freePort(t)
	c := collector(t, "127.0.0.1:"+port, `[]`, cert, key)
	if _, err := New(c, &recordingStore{}, nil, nil); err != nil {
		t.Fatalf("valid material: %v", err)
	}
	// 合法 New 後該 port 仍可由他人 bind
	ln, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		t.Fatalf("New opened the port: %v", err)
	}
	ln.Close()

	bad := collector(t, "127.0.0.1:"+port, `[]`, other, key) // 憑證與私鑰不成對
	_, err = New(bad, &recordingStore{}, nil, nil)
	if err == nil || strings.Contains(err.Error(), "PRIVATE KEY") {
		t.Errorf("mismatched pair: err = %v", err)
	}
	bad = collector(t, "127.0.0.1:"+port, `[]`, []byte("not a pem"), key)
	if _, err := New(bad, &recordingStore{}, nil, nil); err == nil {
		t.Error("non-PEM certificate accepted")
	}
}

// IF15：port 被占時 Start 同步回錯、不搶占
func TestStartFailsWhenPortBusy(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	s, _ := newTestServer(t, ln.Addr().String(), `[]`, &recordingStore{})
	if err := s.Start(context.Background()); err == nil {
		t.Fatal("Start succeeded on a busy port")
	}
	// 原占用者仍可接受連線
	conn, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("original listener lost: %v", err)
	}
	conn.Close()
}

// IF15、FL27：Start 後只服務 HTTPS（最低 TLS 1.2）；Shutdown 正常停止不送 Err
func TestStartServeShutdown(t *testing.T) {
	addr := "127.0.0.1:" + freePort(t)
	s, _ := newTestServer(t, addr, `[]`, &recordingStore{})
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	req, _ := http.NewRequest("GET", "https://"+addr+"/v1/batch", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("status = %d", resp.StatusCode)
	}

	old := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		InsecureSkipVerify: true, MinVersion: tls.VersionTLS10, MaxVersion: tls.VersionTLS11}}}
	if resp, err := old.Get("https://" + addr + "/v1/batch"); err == nil {
		resp.Body.Close()
		t.Error("TLS 1.1 handshake accepted")
	}
	if resp, err := http.Get("http://" + addr + "/v1/batch"); err == nil {
		resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Error("plain HTTP served")
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	select {
	case err := <-s.Err():
		t.Errorf("Err after Shutdown: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
}

// IF15：Start 的 ctx 是請求基底，取消時進行中的暫存呼叫跟著取消；Shutdown 逾期回期限錯誤
func TestBaseContextCancelAndShutdownDeadline(t *testing.T) {
	addr := "127.0.0.1:" + freePort(t)
	s, _ := newTestServer(t, addr, `[]`, &recordingStore{})
	entered, canceled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	s.routes["/v1/block"] = methods{"GET": func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		close(canceled)
		<-release
	}}
	base, cancelBase := context.WithCancel(context.Background())
	if err := s.Start(base); err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	go func() {
		req, _ := http.NewRequest("GET", "https://"+addr+"/v1/block", nil)
		req.Header.Set("Authorization", "Bearer "+testToken)
		if resp, err := client.Do(req); err == nil {
			resp.Body.Close()
		}
	}()
	<-entered
	cancelBase()
	select {
	case <-canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("request context not canceled with base context")
	}

	// 處理器仍卡著：Shutdown 到期即強制關閉並回期限錯誤
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := s.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Shutdown = %v, want deadline exceeded", err)
	}
	close(release)
}

// ERR05：暫存錯誤映射與錯誤封套
func TestStoreErrorMapping(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{&store.Error{Code: store.CodeInvalidAck}, 400, CodeInvalidRequest},
		{&store.Error{Code: store.CodeEpochMismatch}, 409, CodeEpochMismatch},
		{&store.Error{Code: store.CodeAckBeyondDelivered}, 409, CodeAckBeyondDelivered},
		{&store.Error{Code: store.CodeUnavailable}, 503, CodeStoreUnavailable},
		{&store.Error{Code: store.CodeCorrupt}, 503, CodeStoreUnavailable},
		{&store.Error{Code: store.CodeCanceled, Err: context.DeadlineExceeded}, 503, CodeStoreUnavailable},
		{&store.Error{Code: store.CodeInvalidLimit}, 500, CodeInternalError},
		{errors.New("boom"), 500, CodeInternalError},
	}
	s := &Server{log: slog.New(slog.DiscardHandler)}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		s.storeFailure(rec, httptest.NewRequest("POST", "/v1/ack", nil), c.err)
		expectError(t, rec.Result(), c.status, c.code)
	}
}

// ERR05：被拒或出錯的取批不刪資料由暫存保證；此處確認暫存回錯時閘門後端點回 503 封套
func TestStoreUnavailableThroughGate(t *testing.T) {
	st := &recordingStore{err: &store.Error{Code: store.CodeUnavailable}}
	s, logs := newTestServer(t, "127.0.0.1:9851", `[]`, st)
	req := httptest.NewRequest("GET", "/v1/batch", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)
	expectError(t, rec.Result(), http.StatusServiceUnavailable, CodeStoreUnavailable)
	if !strings.Contains(logs.String(), "code=store_unavailable") {
		t.Errorf("5xx not logged: %q", logs.String())
	}
}
