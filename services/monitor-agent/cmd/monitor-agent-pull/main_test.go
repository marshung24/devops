package main

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakeAPI 依 D01-IF11、IF12 契約回應的 httptest TLS 假 API：取批依序回編排好的批次，ACK 照收照記
type fakeAPI struct {
	srv     *httptest.Server
	mu      sync.Mutex
	batches []string // 依序回給 GET /v1/batch 的 body
	calls   []string // "GET /v1/batch" 或 "POST /v1/ack <upto_seq>"
}

func newFakeAPI(t *testing.T, batches ...string) *fakeAPI {
	f := &fakeAPI{batches: batches}
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeAPI) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.Header.Get("Authorization") != "Bearer tok" {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, `{"error":{"code":"unauthorized","message":"bad token"}}`)
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /v1/batch":
		f.calls = append(f.calls, "GET /v1/batch")
		io.WriteString(w, f.batches[0])
		if len(f.batches) > 1 {
			f.batches = f.batches[1:]
		}
	case "POST /v1/ack":
		var req struct {
			StreamEpoch string `json:"stream_epoch"`
			UptoSeq     int64  `json:"upto_seq"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		f.calls = append(f.calls, fmt.Sprintf("POST /v1/ack %d", req.UptoSeq))
		fmt.Fprintf(w, `{"stream_epoch":%q,"acked_upto":%d,"deleted":1}`, req.StreamEpoch, req.UptoSeq)
	default:
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{"error":{"code":"not_found","message":"no route"}}`)
	}
}

func (f *fakeAPI) fingerprint() string {
	sum := sha256.Sum256(f.srv.Certificate().Raw)
	return hex.EncodeToString(sum[:])
}

func (f *fakeAPI) callLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

const epoch = "0123456789abcdef0123456789abcdef"

// batchJSON 組一個取批回應：seqs 為紀錄序號（同一定義），gap 為 pending_gap 的 JSON 或 null
func batchJSON(seqs []int, gap string, more bool) string {
	recs := make([]string, len(seqs))
	for i, s := range seqs {
		recs[i] = fmt.Sprintf(`{"agent_id":"a1","stream_epoch":%q,"seq":%d,"item_id":"it","def_version":"v1","value":"42"}`, epoch, s)
	}
	defs := "[]"
	if len(seqs) > 0 {
		defs = `[{"def_version":"v1","item_id":"it","definition":{"module":"script"}}]`
	}
	return fmt.Sprintf(`{"agent_id":"a1","stream_epoch":%q,"records":[%s],"definitions":%s,"pending_gap":%s,"dropped_total":0,"more":%t}`,
		epoch, strings.Join(recs, ","), defs, gap, more)
}

func tokenFile(t *testing.T) string {
	p := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(p, []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

// errWriter 模擬 stdout 寫不出
type errWriter struct{}

func (errWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

// T01-TC61：ACK 涵蓋缺口終點，取到 more 為 false 才停，stdout 寫出失敗時不 ACK
func TestTC61PullRound(t *testing.T) {
	const gap3 = `{"from_seq":1,"to_seq":3,"count":3}`

	t.Run("連續取批到 more 為 false，缺口行在前", func(t *testing.T) {
		f := newFakeAPI(t, batchJSON([]int{4, 5, 6, 7, 8}, gap3, true), batchJSON([]int{9}, "null", false))
		var out, errOut strings.Builder
		code := run([]string{"--url", f.srv.URL, "--token-file", tokenFile(t), "--fingerprint", f.fingerprint()}, &out, &errOut)
		if code != exitOK {
			t.Fatalf("exit %d, stderr %s", code, errOut.String())
		}
		want := []string{"GET /v1/batch", "POST /v1/ack 8", "GET /v1/batch", "POST /v1/ack 9"}
		if got := f.callLog(); strings.Join(got, "|") != strings.Join(want, "|") {
			t.Fatalf("calls %v, want %v", got, want)
		}
		// 只有第一批帶缺口，缺口行在該批紀錄行之前
		lines := jsonLines(t, out.String())
		kinds := make([]string, len(lines))
		for i, l := range lines {
			kinds[i] = l["kind"].(string)
		}
		if got := strings.Join(kinds, ","); got != "gap,record,record,record,record,record,record" {
			t.Fatalf("kinds %s", got)
		}
		if def := lines[1]["definition"].(map[string]any); def["item_id"] != "it" || def["def_version"] != "v1" {
			t.Fatalf("definition not matched: %v", def)
		}
		var sum summary
		if err := json.Unmarshal([]byte(errOut.String()), &sum); err != nil {
			t.Fatalf("summary %q: %v", errOut.String(), err)
		}
		if sum.Requests != 4 || sum.Batches != 2 || sum.Records != 6 || sum.Acked == nil || sum.Acked.AckedUpto != 9 {
			t.Fatalf("summary %+v", sum)
		}
	})

	t.Run("空批次只帶缺口時 ACK 缺口終點", func(t *testing.T) {
		f := newFakeAPI(t, batchJSON(nil, gap3, false))
		var out, errOut strings.Builder
		code := run([]string{"--url", f.srv.URL, "--token-file", tokenFile(t), "--fingerprint", f.fingerprint()}, &out, &errOut)
		if code != exitOK {
			t.Fatalf("exit %d, stderr %s", code, errOut.String())
		}
		if lines := jsonLines(t, out.String()); len(lines) != 1 || lines[0]["kind"] != "gap" {
			t.Fatalf("stdout %q", out.String())
		}
		want := []string{"GET /v1/batch", "POST /v1/ack 3"}
		if got := f.callLog(); strings.Join(got, "|") != strings.Join(want, "|") {
			t.Fatalf("calls %v, want %v", got, want)
		}
	})

	t.Run("stdout 寫出失敗時 exit 1 且不 ACK", func(t *testing.T) {
		f := newFakeAPI(t, batchJSON([]int{4, 5}, gap3, false))
		var errOut strings.Builder
		code := run([]string{"--url", f.srv.URL, "--token-file", tokenFile(t), "--fingerprint", f.fingerprint()}, errWriter{}, &errOut)
		if code != exitInput {
			t.Fatalf("exit %d, want 1", code)
		}
		for _, c := range f.callLog() {
			if strings.HasPrefix(c, "POST /v1/ack") {
				t.Fatalf("ACK sent: %v", f.callLog())
			}
		}
	})
}

// 伺服器憑證不符指紋或指定 CA 時 exit 2，且伺服器沒收到任何 HTTP 請求（token 未送出）
func TestServerCertMismatch(t *testing.T) {
	f := newFakeAPI(t, batchJSON([]int{1}, "null", false))
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, otherCertPEM(t), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, verify := range map[string][]string{
		"fingerprint": {"--fingerprint", strings.Repeat("0", 64)},
		"ca-file":     {"--ca-file", caFile},
	} {
		args := append([]string{"--url", f.srv.URL, "--token-file", tokenFile(t)}, verify...)
		if code := run(args, io.Discard, io.Discard); code != exitConn {
			t.Errorf("%s: exit %d, want 2", name, code)
		}
	}
	if got := f.callLog(); len(got) != 0 {
		t.Fatalf("server received requests: %v", got)
	}
}

// otherCertPEM 產生一張與假 API 無關的自簽 CA 憑證（httptest 各伺服器共用同一張，不能拿來當「另一張」）
func otherCertPEM(t *testing.T) []byte {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "other"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func jsonLines(t *testing.T, s string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	sc := bufio.NewScanner(strings.NewReader(s))
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatalf("line %q: %v", sc.Text(), err)
		}
		lines = append(lines, m)
	}
	return lines
}
