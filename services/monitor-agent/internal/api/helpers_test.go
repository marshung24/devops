package api

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"monitor-agent/internal/config"
	"monitor-agent/internal/store"
)

const testToken = "tok-0123456789abcdef0123456789abcdef" // 36 bytes

// selfSigned 產生 127.0.0.1 的自簽憑證與私鑰 PEM
func selfSigned(t *testing.T) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "monitor-agent-test"},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kder, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kder})
}

// collector 經真 config.Load 取得收集器層級設定（憑證、私鑰、token 以內容交付）；allow 為 TOML 陣列字面
func collector(t *testing.T, listen, allow string, cert, key []byte) config.Collector {
	t.Helper()
	return collectorWith(t, listen, allow, cert, key, "", nil)
}

// collectorWith 同 collector，另把 extra 接在設定檔尾端、files（相對路徑 → 內容，0600）寫進同一目錄
func collectorWith(t *testing.T, listen, allow string, cert, key []byte, extra string, files map[string][]byte) config.Collector {
	t.Helper()
	dir := t.TempDir()
	write := func(name string, data []byte, perm os.FileMode) {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, data, perm); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, perm); err != nil {
			t.Fatal(err)
		}
	}
	write("agent.crt", cert, 0o644)
	write("agent.key", key, 0o600)
	write("api-token", []byte(testToken+"\n"), 0o600)
	cfg := fmt.Sprintf(`
[agent]
id        = "agent-01"
state_dir = %q

[api]
listen        = %q
allow_cidrs   = %s
tls_cert_file = "agent.crt"
tls_key_file  = "agent.key"
token_file    = "api-token"
`, dir, listen, allow) + extra
	for name, data := range files {
		write(name, data, 0o600)
	}
	write("agent.toml", []byte(cfg), 0o644)
	snap, errs := config.Load(config.NewTrust(), filepath.Join(dir, "agent.toml"), config.ModeStartup, nil)
	if len(errs) > 0 {
		t.Fatalf("config.Load: %v", errs)
	}
	return snap.Collector
}

// freePort 取一個目前空閒的本機 port
func freePort(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	return strconv.Itoa(ln.Addr().(*net.TCPAddr).Port)
}

// recordingStore 計數 FetchBatch 與 Ack 呼叫，可注入錯誤
type recordingStore struct {
	calls atomic.Int64
	err   error
}

func (r *recordingStore) FetchBatch(context.Context, int) (store.Batch, error) {
	r.calls.Add(1)
	return store.Batch{StreamEpoch: "e"}, r.err
}

func (r *recordingStore) Ack(_ context.Context, epoch string, upto int64) (store.AckResult, error) {
	r.calls.Add(1)
	return store.AckResult{AckedUpto: upto}, r.err
}

// syncBuffer 是可並行寫入的 log 緩衝
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// newTestServer 組出伺服器，log 寫入回傳的緩衝；並以測試端點代替後續工項的取批與 ACK 處理器
func newTestServer(t *testing.T, listen, allow string, st Store) (*Server, *syncBuffer) {
	t.Helper()
	cert, key := selfSigned(t)
	logs := &syncBuffer{}
	s, err := New(collector(t, listen, allow, cert, key), st, func() Health { return Health{} },
		slog.New(slog.NewTextHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	s.routes["/v1/batch"] = methods{"GET": func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := storeContext(r)
		defer cancel()
		b, err := s.store.FetchBatch(ctx, 300)
		if err != nil {
			s.storeFailure(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"stream_epoch": b.StreamEpoch})
	}}
	s.routes["/v1/ack"] = methods{"POST": func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]int{})
	}}
	return s, logs
}
