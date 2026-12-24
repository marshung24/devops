package api

// 轉送（D04-IF02、D04-FL01）：/v1/relay/<tag>/<rest> 經自己的閘門（來源白名單＋Proxy-Authorization 轉送 token）
// 轉到該標籤的固定上游；並行、body 與時間有上限，回應原樣串流回去。

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"monitor-agent/internal/config"
)

// relayPrefix 是轉送路徑前綴；之後第一段為標籤，其餘原樣接到上游 base URL
const relayPrefix = "/v1/relay/"

// relayAllow 是轉送接受的方法（CONNECT、TRACE 以外），回 405 時放進 Allow
const relayAllow = "DELETE, GET, HEAD, OPTIONS, PATCH, POST, PUT"

// relayLimits 是轉送的上限（D04-FL01）；測試可注入較小的值
type relayLimits struct {
	concurrency int           // 同時進行的轉送數，滿了不排隊直接 503
	maxBody     int64         // 請求 body 上限（bytes）
	dial        time.Duration // 撥出
	handshake   time.Duration // 上游 TLS 握手
	header      time.Duration // 送出請求後等回應標頭
	total       time.Duration // 單次轉送的總期限，含讀 body 與寫回應
}

var defaultRelayLimits = relayLimits{
	concurrency: 16,
	maxBody:     1 << 20,
	dial:        10 * time.Second,
	handshake:   10 * time.Second,
	header:      30 * time.Second,
	total:       60 * time.Second,
}

// relay 是轉送閘門與轉送表；轉送關閉時 Server.relay 為 nil
type relay struct {
	allow    []netip.Prefix
	tokenSum [sha256.Size]byte // 只留轉送 token 摘要
	targets  map[string]*relayTarget
	slots    chan struct{}
	limits   relayLimits
}

// relayTarget 是一個上游的轉送器；transport 各自建立，因 CA 依目標而異
type relayTarget struct {
	proxy *httputil.ReverseProxy
}

// newRelay 依快照組出轉送；未啟用回 nil。上游 URL 已在載入時驗過，這裡只再擋明顯不合法者
func newRelay(cfg config.Collector, lim relayLimits, errLog *slog.Logger) (*relay, error) {
	rc := cfg.Relay
	if !rc.Enabled {
		return nil, nil
	}
	if len(rc.AllowCIDRs) == 0 {
		return nil, errors.New("api: relay.allow_cidrs is empty")
	}
	token := cfg.RelayToken.Bytes()
	if len(token) == 0 {
		return nil, errors.New("api: relay token is empty")
	}
	r := &relay{
		allow:    rc.AllowCIDRs,
		tokenSum: sha256.Sum256(token),
		targets:  map[string]*relayTarget{},
		slots:    make(chan struct{}, lim.concurrency),
		limits:   lim,
	}
	for _, t := range rc.Targets {
		u, err := url.Parse(t.URL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return nil, errors.New("api: relay target url is invalid")
		}
		tlsCfg := &tls.Config{MinVersion: tls.VersionTLS12}
		if len(t.CA) > 0 {
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(t.CA) {
				return nil, errors.New("api: relay target ca_file has no PEM certificate")
			}
			tlsCfg.RootCAs = pool
		}
		tr := &http.Transport{
			Proxy:                 nil, // 不用環境代理
			DialContext:           (&net.Dialer{Timeout: lim.dial}).DialContext,
			TLSClientConfig:       tlsCfg,
			TLSHandshakeTimeout:   lim.handshake,
			ResponseHeaderTimeout: lim.header,
			DisableCompression:    true, // 不自動加 Accept-Encoding，也不解壓上游回應
			MaxIdleConnsPerHost:   lim.concurrency,
			IdleConnTimeout:       90 * time.Second,
		}
		r.targets[t.Tag] = &relayTarget{proxy: &httputil.ReverseProxy{
			Rewrite:      rewriteTo(u),
			Transport:    tr,
			ErrorHandler: relayError,
			ErrorLog:     slog.NewLogLogger(errLog.Handler(), slog.LevelWarn),
		}}
	}
	return r, nil
}

// rewriteTo 回傳把請求改寫到上游的函式：URL＝base 路徑接 rest、query 原字串；Host 為上游主機；
// 刪 Proxy-Authorization、Forwarded 與所有 X-Forwarded-*，不加轉送標頭（其餘 hop-by-hop 已由 ReverseProxy 刪除）
func rewriteTo(base *url.URL) func(*httputil.ProxyRequest) {
	return func(pr *httputil.ProxyRequest) {
		rest := relayRest(pr.In.URL.EscapedPath())
		pr.Out.URL = upstreamURL(base, rest, pr.In.URL.RawQuery)
		pr.Out.URL.ForceQuery = pr.In.URL.ForceQuery // 空 query 的 ? 也原樣保留
		pr.Out.Host = ""
		for k := range pr.Out.Header {
			switch ck := http.CanonicalHeaderKey(k); {
			case ck == "Proxy-Authorization", ck == "Forwarded", strings.HasPrefix(ck, "X-Forwarded-"):
				delete(pr.Out.Header, k)
			}
		}
	}
}

// upstreamURL 組上游 URL：rest（已編碼、含開頭斜線）為空時就是 base 路徑，否則接在去尾斜線的 base 路徑後
func upstreamURL(base *url.URL, rest, rawQuery string) *url.URL {
	escaped := base.EscapedPath()
	if rest != "" {
		escaped = strings.TrimSuffix(escaped, "/") + rest
	}
	if escaped == "" {
		escaped = "/"
	}
	p, err := url.PathUnescape(escaped)
	if err != nil {
		p = escaped // 已在閘門驗過可解碼，這裡只為完整
	}
	return &url.URL{Scheme: base.Scheme, Host: base.Host, Path: p, RawPath: escaped, RawQuery: rawQuery}
}

// relayTag 取轉送路徑（已編碼）的標籤段；relayRest 取標籤之後的部分（含開頭斜線，可為空）
func relayTag(escaped string) string {
	tag, _, _ := strings.Cut(strings.TrimPrefix(escaped, relayPrefix), "/")
	return tag
}

func relayRest(escaped string) string {
	_, rest, ok := strings.Cut(strings.TrimPrefix(escaped, relayPrefix), "/")
	if !ok {
		return ""
	}
	return "/" + rest
}

// dotSegment 判定 rest 解碼後是否含 . 或 .. 段（%2e、%2f 等編碼形式一併涵蓋）；無法解碼也視為不合法
func dotSegment(rest string) bool {
	p, err := url.PathUnescape(rest)
	if err != nil {
		return true
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "." || seg == ".." {
			return true
		}
	}
	return false
}

// relayWriter 記下回應狀態與錯誤代碼供 log 用；Unwrap 讓 ResponseController 與 ReverseProxy 拿到原 writer
type relayWriter struct {
	http.ResponseWriter
	status int
	code   string
}

func (w *relayWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *relayWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *relayWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// relayError 是回應標頭送出前的上游錯誤：逾時（撥出、握手、等標頭、總期限）504，其餘（解析、拒連、TLS 驗證）502
func relayError(w http.ResponseWriter, _ *http.Request, err error) {
	code := CodeUpstreamUnreachable
	var ne net.Error
	if errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout() {
		code = CodeUpstreamTimeout
	}
	if rw, ok := w.(*relayWriter); ok {
		rw.code = code
	}
	writeError(w, code)
}

// serveRelay 是轉送閘門與轉送（D04-FL01）；每個請求恰記一筆 log：上游有回應記 info，其餘記 warn
func (s *Server) serveRelay(w http.ResponseWriter, r *http.Request) {
	start := time.Now()
	rl := s.relay
	escaped := r.URL.EscapedPath()
	tag := relayTag(escaped)
	rw := &relayWriter{ResponseWriter: w}
	// 上游回應標頭送出後出錯時 ReverseProxy 以 panic 中斷連線，log 放 defer 才記得到
	defer func() {
		ip := ""
		if a, ok := peerAddr(r); ok {
			ip = a.String()
		}
		attrs := []any{"ip", ip, "tag", clip(tag), "method", clip(r.Method), "status", rw.status,
			"duration_ms", time.Since(start).Milliseconds()}
		if rw.code != "" {
			s.log.Warn("api: relay rejected", append(attrs, "code", rw.code)...)
		} else {
			s.log.Info("api: relay", attrs...)
		}
	}()
	reject := func(code string) {
		rw.code = code
		writeError(rw, code)
	}

	// 身分：只看 TCP 對端與 Proxy-Authorization，不採信轉送標頭，也不接受 API token
	if ip, ok := peerAddr(r); !ok || !containsAddr(rl.allow, ip) {
		reject(CodeForbiddenSource)
		return
	}
	if !bearerMatches(r.Header.Get("Proxy-Authorization"), rl.tokenSum) {
		reject(CodeRelayUnauthorized)
		return
	}

	// 請求形狀：方法、Upgrade、標籤、點段、宣告的 body 長度；都在占名額之前
	if r.Method == http.MethodConnect || r.Method == http.MethodTrace {
		rw.Header().Set("Allow", relayAllow)
		reject(CodeMethodNotAllowed)
		return
	}
	if _, ok := r.Header["Upgrade"]; ok {
		reject(CodeInvalidRequest)
		return
	}
	target, ok := rl.targets[tag]
	if !ok {
		reject(CodeUnknownRelayTarget)
		return
	}
	if dotSegment(relayRest(escaped)) {
		reject(CodeInvalidRequest)
		return
	}
	if r.ContentLength > rl.limits.maxBody {
		reject(CodeRequestTooLarge)
		return
	}
	select {
	case rl.slots <- struct{}{}:
		defer func() { <-rl.slots }()
	default:
		reject(CodeRelayBusy)
		return
	}

	// 期限：ctx 管上游，讀寫 deadline 管與中央的連線（ctx 解不開阻塞中的 Write）
	deadline := start.Add(rl.limits.total)
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(deadline)
	_ = rc.SetWriteDeadline(deadline)

	// body 先完整讀入（chunked 也受同一上限），超限請求不觸及上游
	body, err := io.ReadAll(http.MaxBytesReader(rw, r.Body, rl.limits.maxBody))
	if err != nil {
		var mbe *http.MaxBytesError
		var ne net.Error
		switch {
		case errors.As(err, &mbe):
			reject(CodeRequestTooLarge)
		case errors.As(err, &ne) && ne.Timeout():
			reject(CodeUpstreamTimeout) // 讀 body 超過總期限，同總期限逾時（連線可能已無法回應）
		default:
			reject(CodeInvalidRequest)
		}
		return
	}
	out := r.WithContext(ctx)
	out.Body, out.ContentLength, out.TransferEncoding = http.NoBody, 0, nil
	if len(body) > 0 {
		out.Body, out.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	}
	target.proxy.ServeHTTP(rw, out)
}
