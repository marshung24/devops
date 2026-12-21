// monitor-agent-pull：驗收收集器 API 用的測試取值工具，照中央義務取批、寫出 stdout、確認。
// 契約見 D01-IF14：先驗伺服器憑證才送 token，整批寫出成功才 ACK，有積壓就同一輪取到清空。
package main

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"monitor-agent/internal/api"
)

// 建置時由 -ldflags -X 寫入
var (
	version = "dev"
	commit  = "unknown"
)

const usage = "usage: monitor-agent-pull --url <https URL> --token-file <path> (--fingerprint <sha256> | --ca-file <path>) [--timeout <duration>]"

// exit code 依 D01-IF14
const (
	exitOK    = 0
	exitInput = 1 // 用法錯誤、輸入檔讀不到、stdout 寫出失敗
	exitConn  = 2 // 連線失敗、逾時、伺服器憑證驗證失敗
	exitAPI   = 3 // API 回非 200 或回應不可解析
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// exitError 帶 exit code 的錯誤，run 依此結束
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }

func fail(code int, format string, a ...any) *exitError {
	return &exitError{code, fmt.Errorf(format, a...)}
}

// options 是驗證過的命令列輸入
type options struct {
	base    string // 去掉結尾斜線的 https 基底 URL
	token   string
	tlsConf *tls.Config
	timeout time.Duration
}

// run 解析參數並跑一輪取值；回傳 exit code，錯誤訊息與摘要寫 stderr
func run(args []string, stdout, stderr io.Writer) int {
	opts, err := parseArgs(args)
	if err != nil {
		fmt.Fprintf(stderr, "monitor-agent-pull: %v\n%s\n", err, usage)
		return exitInput
	}
	sum, err := pullRound(opts, stdout)
	if err != nil {
		var ee *exitError
		errors.As(err, &ee)
		fmt.Fprintf(stderr, "monitor-agent-pull: %v\n", ee.err)
		return ee.code
	}
	line, _ := json.Marshal(sum)
	fmt.Fprintf(stderr, "%s\n", line)
	return exitOK
}

// parseArgs 檢查旗標組合並讀入 token 與 CA；回傳的錯誤一律以 exit 1 結束
func parseArgs(args []string) (options, error) {
	fs := flag.NewFlagSet("monitor-agent-pull", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rawURL := fs.String("url", "", "")
	tokenFile := fs.String("token-file", "", "")
	fingerprint := fs.String("fingerprint", "", "")
	caFile := fs.String("ca-file", "", "")
	timeout := fs.Duration("timeout", 30*time.Second, "")
	if err := fs.Parse(args); err != nil {
		return options{}, err
	}
	if fs.NArg() > 0 {
		return options{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	u, err := url.Parse(*rawURL)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return options{}, errors.New("--url must be an https URL")
	}
	if *tokenFile == "" {
		return options{}, errors.New("--token-file is required")
	}
	if (*fingerprint == "") == (*caFile == "") {
		return options{}, errors.New("exactly one of --fingerprint or --ca-file is required")
	}
	if *timeout <= 0 {
		return options{}, errors.New("--timeout must be positive")
	}

	tokenBytes, err := os.ReadFile(*tokenFile)
	if err != nil {
		return options{}, fmt.Errorf("read token file: %v", err)
	}
	// token 只去尾端換行，其餘字元原樣送出
	token := strings.TrimRight(string(tokenBytes), "\r\n")

	var conf *tls.Config
	if *fingerprint != "" {
		want, err := parseFingerprint(*fingerprint)
		if err != nil {
			return options{}, err
		}
		conf = pinnedConfig(want)
	} else {
		pem, err := os.ReadFile(*caFile)
		if err != nil {
			return options{}, fmt.Errorf("read CA file: %v", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return options{}, errors.New("read CA file: no PEM certificate found")
		}
		conf = &tls.Config{RootCAs: pool}
	}
	return options{strings.TrimRight(u.String(), "/"), token, conf, *timeout}, nil
}

// parseFingerprint 接受 64 個十六進位字元，冒號可有可無、不分大小寫
func parseFingerprint(s string) ([]byte, error) {
	b, err := hex.DecodeString(strings.ReplaceAll(s, ":", ""))
	if err != nil || len(b) != sha256.Size {
		return nil, errors.New("--fingerprint must be 64 hex digits (SHA-256)")
	}
	return b, nil
}

// pinnedConfig 指紋模式：略過鏈驗證，改在握手中比對葉憑證 DER 的 SHA-256；不符即中止握手，token 不送出
func pinnedConfig(want []byte) *tls.Config {
	return &tls.Config{
		InsecureSkipVerify: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("server presented no certificate")
			}
			got := sha256.Sum256(cs.PeerCertificates[0].Raw)
			if subtle.ConstantTimeCompare(got[:], want) != 1 {
				return errors.New("server certificate fingerprint mismatch")
			}
			return nil
		},
	}
}

// defKey 是紀錄對回定義的鍵（def_version＋item_id）
type defKey struct{ defVersion, itemID string }

// acked 是摘要中最後一次確認的世代與上界（D01-IF14）
type acked struct {
	StreamEpoch string `json:"stream_epoch"`
	AckedUpto   int64  `json:"acked_upto"`
}

// summary 是結束時印到 stderr 的一行摘要；沒有確認時 acked 為 null
type summary struct {
	Requests int    `json:"requests"`
	Batches  int    `json:"batches"`
	Records  int    `json:"records"`
	Acked    *acked `json:"acked"`
}

// pullRound 連續取批、寫出、確認，直到 more 為 false 或沒有可確認的 seq（D01-FL28）
func pullRound(opts options, stdout io.Writer) (summary, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = opts.tlsConf
	client := &http.Client{
		Transport: tr,
		Timeout:   opts.timeout,
		// 不跟隨重新導向，3xx 交由 call 視為 API 錯誤
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	var sum summary
	for {
		var b api.Batch
		sum.Requests++
		if err := call(client, opts, http.MethodGet, "/v1/batch", nil, &b); err != nil {
			return sum, err
		}
		sum.Batches++

		lines, upto, err := renderBatch(&b)
		if err != nil {
			return sum, err
		}
		// 整批一次寫出；失敗就不 ACK，資料留在收集器
		if len(lines) > 0 {
			if _, err := stdout.Write(lines); err != nil {
				return sum, fail(exitInput, "write stdout: %v (not acknowledged)", err)
			}
		}
		sum.Records += len(b.Records)
		if upto == 0 {
			break
		}

		var a api.AckResponse
		sum.Requests++
		ackBody, _ := json.Marshal(api.AckRequest{StreamEpoch: b.StreamEpoch, UptoSeq: upto})
		if err := call(client, opts, http.MethodPost, "/v1/ack", ackBody, &a); err != nil {
			return sum, err
		}
		sum.Acked = &acked{StreamEpoch: a.StreamEpoch, AckedUpto: a.AckedUpto}
		if !b.More {
			break
		}
	}
	return sum, nil
}

// renderBatch 產生本批的 JSON Lines（有缺口或丟棄時缺口行在前）與 ACK 上界；上界 0 表示無可確認
func renderBatch(b *api.Batch) ([]byte, int64, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if b.PendingGap != nil || b.DroppedTotal > 0 {
		gapLine := struct {
			Kind         string   `json:"kind"`
			AgentID      string   `json:"agent_id"`
			StreamEpoch  string   `json:"stream_epoch"`
			PendingGap   *api.Gap `json:"pending_gap"`
			DroppedTotal int64    `json:"dropped_total"`
		}{"gap", b.AgentID, b.StreamEpoch, b.PendingGap, b.DroppedTotal}
		_ = enc.Encode(gapLine)
	}

	defs := make(map[defKey]api.Definition, len(b.Definitions))
	for _, d := range b.Definitions {
		defs[defKey{d.DefVersion, d.ItemID}] = d
	}

	var upto int64
	for _, r := range b.Records {
		def, ok := defs[defKey{r.DefVersion, r.ItemID}]
		if !ok {
			return nil, 0, fail(exitAPI, "GET /v1/batch: record seq %d has no matching definition", r.Seq)
		}
		// 紀錄與定義依線上型別重新編碼；定義本體為原始位元組，不轉義 HTML 以免被改寫
		line := struct {
			Kind       string         `json:"kind"`
			Record     api.Record     `json:"record"`
			Definition api.Definition `json:"definition"`
		}{"record", r, def}
		if err := enc.Encode(line); err != nil {
			return nil, 0, fail(exitAPI, "GET /v1/batch: invalid record seq %d: %v", r.Seq, err)
		}
		upto = max(upto, r.Seq)
	}
	// 缺口已寫出，ACK 一併涵蓋其終點
	if b.PendingGap != nil {
		upto = max(upto, b.PendingGap.ToSeq)
	}
	return buf.Bytes(), upto, nil
}

// call 送出一個帶 token 的請求並解碼 200 回應；傳輸層錯誤 exit 2，非 200 或解不開 exit 3
func call(client *http.Client, opts options, method, path string, body []byte, out any) error {
	req, err := http.NewRequest(method, opts.base+path, bytes.NewReader(body))
	if err != nil {
		return fail(exitInput, "build request: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+opts.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		return fail(exitConn, "%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return fail(exitConn, "%s %s: read response: %v", method, path, err)
	}
	if resp.StatusCode != http.StatusOK {
		// 依 D01-ERR05 封套取 error.code；3xx 等無封套時 code 為空
		var env api.ErrorEnvelope
		_ = json.Unmarshal(data, &env)
		return fail(exitAPI, "%s %s: HTTP %d error.code=%q message=%q",
			method, path, resp.StatusCode, env.Error.Code, env.Error.Message)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return fail(exitAPI, "%s %s: invalid response body: %v", method, path, err)
	}
	return nil
}
