package plugin

// http 模組（D01-FL19）：對 url 送一次 GET，三能力共用同一份回應取狀態碼、關鍵字或 JSON 值。
// 用戶端建立與 TLS 設定（newHTTPClient）供同套件的 nifi 模組共用。

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// http 模組 reason
const (
	ReasonHTTPRequestFailed   = "http_request_failed"
	ReasonBodyTooLarge        = "body_too_large"
	ReasonJSONParseFailed     = "json_parse_failed"
	ReasonJSONPointerNotFound = "json_pointer_not_found"
	ReasonTypeMismatch        = "type_mismatch"
)

// httpBodyLimit 是本文讀取上限；多讀 1 byte 判斷是否超過
const httpBodyLimit = 1 << 20

func init() {
	builtins["http"] = Registration{
		New:      func(*Baselines) Module { return httpModule{} },
		Validate: validateHTTP,
	}
}

// newHTTPClient 建立單次取樣用的用戶端：不跟隨重導向、不讀 proxy 環境變數、不保留連線。
// TLS：skipVerify 為真時不驗證；否則有 caFile 時只信任其中的 PEM 憑證，無則用系統信任庫。
// 逾時由呼叫端的 request ctx 控制。
func newHTTPClient(caFile string, skipVerify bool) (*http.Client, error) {
	cfg := &tls.Config{InsecureSkipVerify: skipVerify}
	if caFile != "" && !skipVerify {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("讀 ca_file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, errors.New("ca_file 無可用的 PEM 憑證")
		}
		cfg.RootCAs = pool
	}
	return &http.Client{
		Transport: &http.Transport{
			Proxy:             nil,
			DisableKeepAlives: true,
			TLSClientConfig:   cfg,
			ForceAttemptHTTP2: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, nil
}

// httpModule 無狀態；每次 Collect 各自建立用戶端
type httpModule struct{}

func (httpModule) Close() {}

// Collect 送一次 GET 後依能力取值；參數已由 Validate 檢查
func (httpModule) Collect(ctx context.Context, req Request) Outcome {
	p := req.Params
	if req.Capability == "json_value" && req.Declared == nil {
		return Fail(KindError, ReasonInvalidParams, "json_value 缺項目宣告的 value_type")
	}
	resp, err := httpFetch(ctx, p)
	if err != nil {
		if ctx.Err() != nil {
			return Fail(KindError, ReasonCanceled, ctx.Err().Error())
		}
		return Fail(KindError, ReasonHTTPRequestFailed, err.Error())
	}

	switch req.Capability {
	case "status_code":
		return Value(strconv.Itoa(resp.status))
	case "body_contains":
		// 前 1 MiB 找到即為真；找不到且有截斷時無法判定
		kw, _ := p["keyword"].(string)
		if bytes.Contains(resp.body, []byte(kw)) {
			return Value("true")
		}
		if resp.tooLarge {
			return Fail(KindError, ReasonBodyTooLarge, "前 1 MiB 不含關鍵字且本文超過上限")
		}
		return Value("false")
	case "json_value":
		if resp.tooLarge {
			return Fail(KindError, ReasonBodyTooLarge, "本文超過 1 MiB")
		}
		ptr, _ := p["json_pointer"].(string)
		return jsonValue(resp.body, ptr, req.Declared.ValueType)
	}
	return Fail(KindError, ReasonUnknownCapability, "http 模組無此能力")
}

// httpResponse 是一次 GET 的結果；body 至多 httpBodyLimit bytes，tooLarge 表示本文超過上限
type httpResponse struct {
	status   int
	body     []byte
	tooLarge bool
}

// httpFetch 依參數送 GET 並讀本文；回傳的錯誤訊息不含 URL 與 header 值
func httpFetch(ctx context.Context, p map[string]any) (httpResponse, error) {
	caFile, _ := p["ca_file"].(string)
	skip, _ := p["tls_skip_verify"].(bool)
	client, err := newHTTPClient(caFile, skip)
	if err != nil {
		return httpResponse{}, err
	}
	rawURL, _ := p["url"].(string)
	hreq, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return httpResponse{}, errors.New("url 無法建立請求")
	}
	for k, v := range stringMap(p["headers"]) {
		hreq.Header.Set(k, v)
		if strings.EqualFold(k, "Host") { // net/http 只認 req.Host
			hreq.Host = v
		}
	}

	resp, err := client.Do(hreq)
	if err != nil {
		return httpResponse{}, unwrapURLError(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, httpBodyLimit+1))
	if err != nil {
		return httpResponse{}, fmt.Errorf("讀本文: %w", err)
	}
	out := httpResponse{status: resp.StatusCode, body: body}
	if len(body) > httpBodyLimit {
		out.body, out.tooLarge = body[:httpBodyLimit], true
	}
	return out, nil
}

// unwrapURLError 去掉 *url.Error 外層，避免訊息帶出完整 URL（可能含查詢參數）
func unwrapURLError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return fmt.Errorf("%s: %w", ue.Op, ue.Err)
	}
	return err
}

// stringMap 把 string map 參數轉成 map[string]string；Config 層產出 map[string]any，測試可傳 map[string]string
func stringMap(v any) map[string]string {
	switch m := v.(type) {
	case map[string]string:
		return m
	case map[string]any:
		out := make(map[string]string, len(m))
		for k, x := range m {
			if s, ok := x.(string); ok {
				out[k] = s
			}
		}
		return out
	}
	return nil
}

// jsonValue 依 json_pointer 取值，並依宣告的 value_type 產出字面：
// bool←JSON 布林、number←JSON 數字原字面、text←JSON 字串內容、json←任意值原文；不符回 type_mismatch
func jsonValue(body []byte, ptr, valueType string) Outcome {
	if !json.Valid(body) {
		return Fail(KindError, ReasonJSONParseFailed, "回應本文不是合法 JSON")
	}
	raw, ok := jsonPointer(json.RawMessage(body), ptr)
	if !ok {
		return Fail(KindError, ReasonJSONPointerNotFound, "json_pointer 指到的值不存在")
	}
	raw = bytes.TrimSpace(raw)
	mismatch := Fail(KindTypeMismatch, ReasonTypeMismatch, "JSON 值型別不符宣告的 "+valueType)

	switch first := raw[0]; valueType {
	case "bool":
		if first == 't' || first == 'f' {
			return Value(string(raw))
		}
	case "number":
		if jsonNumber(raw) {
			return Value(string(raw))
		}
	case "text":
		var s string
		if first == '"' && json.Unmarshal(raw, &s) == nil {
			return Value(s)
		}
	case "json":
		return Value(string(raw))
	}
	return mismatch
}

// jsonNumber 判斷已驗證的 JSON 值（已去空白）是否為數字
func jsonNumber(raw []byte) bool {
	return len(raw) > 0 && (raw[0] == '-' || raw[0] >= '0' && raw[0] <= '9')
}

// jsonPointer 依 RFC 6901 逐段走訪已驗證的 JSON；空字串指整份文件
func jsonPointer(doc json.RawMessage, ptr string) (json.RawMessage, bool) {
	if ptr == "" {
		return doc, true
	}
	cur := doc
	for _, tok := range strings.Split(ptr[1:], "/") {
		tok = strings.NewReplacer("~1", "/", "~0", "~").Replace(tok)
		switch t := bytes.TrimSpace(cur); {
		case len(t) > 0 && t[0] == '{':
			var obj map[string]json.RawMessage
			if json.Unmarshal(t, &obj) != nil {
				return nil, false
			}
			v, ok := obj[tok]
			if !ok {
				return nil, false
			}
			cur = v
		case len(t) > 0 && t[0] == '[':
			// 陣列索引為不含正負號、前導零的十進位；"-" 指陣列尾後一格，視為不存在
			if tok == "" || tok[0] < '0' || tok[0] > '9' || len(tok) > 1 && tok[0] == '0' {
				return nil, false
			}
			i, err := strconv.Atoi(tok)
			if err != nil || i < 0 {
				return nil, false
			}
			var arr []json.RawMessage
			if json.Unmarshal(t, &arr) != nil || i >= len(arr) {
				return nil, false
			}
			cur = arr[i]
		default:
			return nil, false
		}
	}
	return cur, true
}

// validateHTTP 實作 http 模組的參數驗證：目錄通用檢查通過後，再檢查各參數限制；不做 I/O
func validateHTTP(capability string, params map[string]any) []ParamError {
	errs := checkCatalogParams("http", capability, params)
	if len(errs) > 0 {
		return errs
	}
	add := func(name, reason string) { errs = append(errs, ParamError{Param: name, Reason: reason}) }

	// 各參數限制
	if u, err := url.Parse(params["url"].(string)); err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		add("url", "須為含主機的 http 或 https URL")
	} else if u.User != nil {
		add("url", "不得含帳密")
	}
	if kw, set := params["keyword"]; set && kw.(string) == "" {
		add("keyword", "不得為空")
	}
	if ptr, set := params["json_pointer"]; set && !validJSONPointer(ptr.(string)) {
		add("json_pointer", "須符合 RFC 6901")
	}
	return errs
}

// validJSONPointer 依 RFC 6901：空字串或以 "/" 開頭，"~" 後只能接 0 或 1
func validJSONPointer(p string) bool {
	if p != "" && p[0] != '/' {
		return false
	}
	for i := 0; i < len(p); i++ {
		if p[i] == '~' && (i+1 >= len(p) || p[i+1] != '0' && p[i+1] != '1') {
			return false
		}
	}
	return true
}
