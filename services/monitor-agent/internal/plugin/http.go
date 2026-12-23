package plugin

// http 模組（D01-FL19、D03-IF06）：response 能力對 url 送一次 GET，同一份回應取狀態碼、關鍵字與具名 JSON 欄。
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
	"regexp"
	"strconv"
	"strings"
)

// http 模組 reason
const (
	ReasonHTTPRequestFailed   = "http_request_failed"
	ReasonBodyTooLarge        = "body_too_large"
	ReasonBodyReadFailed      = "body_read_failed"  // 已取得回應，本文讀取中斷
	ReasonJSONInvalid         = "json_invalid"      // http.response：本文不是 JSON
	ReasonJSONParseFailed     = "json_parse_failed" // nifi：回應不是 JSON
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

// Collect 送一次 GET 後逐欄取值；參數已由 Validate 檢查。連線失敗整次失敗；取得回應後 status_code 必有值，
// 其餘欄各自判定：本文讀取中斷為 body_read_failed、超過上限為 body_too_large，本文非 JSON 時 JSON 欄為 json_invalid
func (httpModule) Collect(ctx context.Context, req Request) Outcome {
	if req.Capability != "response" {
		return Fail(KindError, ReasonUnknownCapability, "http 模組無此能力")
	}
	p := req.Params
	resp, err := httpFetch(ctx, p)
	if err != nil {
		if ctx.Err() != nil {
			return Fail(KindError, ReasonCanceled, ctx.Err().Error())
		}
		return Fail(KindError, ReasonHTTPRequestFailed, err.Error())
	}

	out := map[string]FieldResult{"status_code": FieldValue(strconv.Itoa(resp.status))}
	bodyFail := FieldFail(KindError, ReasonBodyTooLarge, "本文超過 1 MiB") // 本文不可用時依賴本文的欄共用此結果
	if resp.readErr != nil {
		bodyFail = FieldFail(KindError, ReasonBodyReadFailed, resp.readErr.Error())
	}
	bodyBad := resp.tooLarge || resp.readErr != nil
	if kw, ok := p["keyword"].(string); ok {
		switch {
		case bodyBad:
			out["body_contains"] = bodyFail
		default:
			out["body_contains"] = FieldValue(strconv.FormatBool(bytes.Contains(resp.body, []byte(kw))))
		}
	}
	fields := tableParam(p["json_fields"])
	valid := !bodyBad && json.Valid(resp.body)
	for name, spec := range fields {
		switch {
		case bodyBad:
			out[name] = bodyFail
		case !valid:
			out[name] = FieldFail(KindError, ReasonJSONInvalid, "回應本文不是合法 JSON")
		default:
			ptr, _ := spec["pointer"].(string)
			vt, _ := spec["value_type"].(string)
			out[name] = jsonValue(resp.body, ptr, vt)
		}
	}
	return Fields(out)
}

// httpResponse 是一次 GET 的結果；body 至多 httpBodyLimit bytes，tooLarge 表示本文超過上限，readErr 表示本文讀取中斷
type httpResponse struct {
	status   int
	body     []byte
	tooLarge bool
	readErr  error
}

// httpFetch 依參數送 GET 並讀本文；取得回應前失敗才回 error，本文讀取失敗記在 readErr；錯誤訊息不含 URL 與 header 值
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
	out := httpResponse{status: resp.StatusCode, body: body}
	if err != nil {
		if ctx.Err() != nil {
			return httpResponse{}, ctx.Err()
		}
		out.readErr = fmt.Errorf("讀本文: %w", err)
		return out, nil
	}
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

// jsonValue 依 pointer 在已驗證的 JSON 取值，並依宣告的 value_type 產出字面：
// bool←JSON 布林、number←JSON 數字原字面、text←JSON 字串內容、json←任意值原文；不存在為 json_pointer_not_found，不符為 type_mismatch
func jsonValue(body []byte, ptr, valueType string) FieldResult {
	raw, ok := jsonPointer(json.RawMessage(body), ptr)
	if !ok {
		return FieldFail(KindError, ReasonJSONPointerNotFound, "pointer 指到的值不存在")
	}
	raw = bytes.TrimSpace(raw)
	switch first := raw[0]; valueType {
	case "bool":
		if first == 't' || first == 'f' {
			return FieldValue(string(raw))
		}
	case "number":
		if jsonNumber(raw) {
			return FieldValue(string(raw))
		}
	case "text":
		var s string
		if first == '"' && json.Unmarshal(raw, &s) == nil {
			return FieldValue(s)
		}
	case "json":
		return FieldValue(string(raw))
	}
	return FieldFail(KindTypeMismatch, ReasonTypeMismatch, "JSON 值型別不符宣告的 "+valueType)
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
	for name, spec := range tableParam(params["json_fields"]) {
		for _, reason := range jsonFieldErrors(name, spec) {
			add("json_fields."+name, reason)
		}
	}
	return errs
}

// jsonFieldNamePattern 是 json_fields 鍵（欄位名）的格式
var jsonFieldNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// jsonFieldWindowPattern 是 window 的合法值，同項目層 window
var jsonFieldWindowPattern = regexp.MustCompile(`^(instant|since_previous_sample|since_counter_reset|moving_average:[1-9][0-9]*)$`)

// jsonFieldErrors 檢查 json_fields 的一個鍵：名稱格式與保留名、只收 pointer 與語意欄、
// pointer 符合 RFC 6901，語意欄規則同 script 項目（value_type 必填；number 須 kind、unit，window 選填；其他型別三者不適用）
func jsonFieldErrors(name string, spec map[string]any) []string {
	var out []string
	if !jsonFieldNamePattern.MatchString(name) || name == "status_code" || name == "body_contains" {
		out = append(out, "欄位名須符合 ^[a-z][a-z0-9_]{0,31}$，且不得為 status_code、body_contains")
	}
	str := map[string]string{}
	for k, v := range spec {
		s, ok := v.(string)
		switch k {
		case "pointer", "value_type", "kind", "unit", "window":
			if !ok {
				out = append(out, k+" 須為字串")
			}
			str[k] = s
		default:
			out = append(out, "不認得的鍵 "+k)
		}
	}
	if _, ok := spec["pointer"]; !ok || !validJSONPointer(str["pointer"]) {
		out = append(out, "pointer 必填且須符合 RFC 6901")
	}
	_, hasKind := spec["kind"]
	_, hasUnit := spec["unit"]
	_, hasWindow := spec["window"]
	switch str["value_type"] {
	case "number":
		if k := str["kind"]; k != "gauge" && k != "counter" {
			out = append(out, "value_type 為 number 時 kind 必填，須為 gauge 或 counter")
		}
		if str["unit"] == "" {
			out = append(out, "value_type 為 number 時 unit 必填")
		}
		if hasWindow && !jsonFieldWindowPattern.MatchString(str["window"]) {
			out = append(out, "window 不合法")
		}
	case "bool", "text", "json":
		if hasKind || hasUnit || hasWindow {
			out = append(out, "kind、unit、window 只適用 value_type number")
		}
	default:
		out = append(out, "value_type 必填，須為 bool、number、text 或 json")
	}
	return out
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
