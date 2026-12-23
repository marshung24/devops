package plugin

// nifi 模組（D01-FL20）：經 NiFi REST API 取 process group 狀態與 repository 用量。
// 有 username 時 token 依 (base_url, username) 常駐重用，遇 401 只重登一次；Close 時丟棄。
// 用戶端與 TLS 設定沿用 http 模組的 newHTTPClient。

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
)

// nifi 模組 reason；連線失敗與非 JSON 回應沿用 http 模組的 http_request_failed、json_parse_failed
const (
	ReasonNiFiHTTPStatus      = "nifi_http_status"
	ReasonNiFiAuthFailed      = "nifi_auth_failed"
	ReasonFieldMissing        = "field_missing"
	ReasonRepositoryAmbiguous = "repository_ambiguous"
	ReasonRepositoryNotFound  = "repository_not_found"
)

// nifiPGFields 是 pg_status 各欄在 process-group 回應中的 JSON pointer
var nifiPGFields = map[string]string{
	"running_count":  "/runningCount",
	"stopped_count":  "/stoppedCount",
	"invalid_count":  "/invalidCount",
	"disabled_count": "/disabledCount",
	"queued_count":   "/status/aggregateSnapshot/flowFilesQueued",
	"queued_bytes":   "/status/aggregateSnapshot/bytesQueued",
}

// nifiRepoFields 是 repo_usage 各欄在 repository 用量物件中的欄位
var nifiRepoFields = map[string]string{
	"used_bytes":  "usedSpaceBytes",
	"free_bytes":  "freeSpaceBytes",
	"total_bytes": "totalSpaceBytes",
}

// nifiRepoKeys 是 repository 參數值對應的 aggregateSnapshot 鍵；flowfile 為單一物件，其餘為集合
var nifiRepoKeys = map[string]string{
	"flowfile":   "flowFileRepositoryStorageUsage",
	"content":    "contentRepositoryStorageUsage",
	"provenance": "provenanceRepositoryStorageUsage",
}

var uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func init() {
	builtins["nifi"] = Registration{
		New:      func(*Baselines) Module { return &nifiModule{sessions: map[string]*nifiSession{}} },
		Validate: validateNiFi,
	}
}

// nifiModule 常駐保存各 (base_url, username) 的登入狀態，供引用同一 NiFi 帳號的項目共用 token
type nifiModule struct {
	mu       sync.Mutex
	sessions map[string]*nifiSession
}

// nifiSession 是一組帳號的 token；lock 容量 1，持有期間才可讀寫 token，等待可被 ctx 中斷，
// 讓並行項目不重複登入
type nifiSession struct {
	lock  chan struct{}
	token string
}

func (m *nifiModule) Close() {
	m.mu.Lock()
	clear(m.sessions)
	m.mu.Unlock()
}

// nifiError 是帶 reason 的取值失敗，Collect 轉成 Outcome
// nifiBodyLimit、nifiTokenLimit 是資料與登入回應的本文上限，守住異常端點對記憶體的占用
const (
	nifiBodyLimit  = 8 << 20
	nifiTokenLimit = 64 << 10
)

type nifiError struct{ reason, msg string }

func (e *nifiError) Error() string { return e.reason + ": " + e.msg }

// Collect 依能力送一次 GET 取 PG 或 system-diagnostics 回應，再逐欄取值；參數已由 Validate 檢查
func (m *nifiModule) Collect(ctx context.Context, req Request) Outcome {
	var out Outcome
	var err error
	switch req.Capability {
	case "pg_status":
		pgID, _ := req.Params["pg_id"].(string)
		var doc json.RawMessage
		if doc, err = m.get(ctx, req.Params, "/process-groups/"+url.PathEscape(pgID)); err == nil {
			out = nifiNumbers(doc, nifiPGFields)
		}
	case "repo_usage":
		var doc json.RawMessage
		if doc, err = m.get(ctx, req.Params, "/system-diagnostics"); err == nil {
			out = nifiRepoUsage(doc, req.Params)
		}
	default:
		return Fail(KindError, ReasonUnknownCapability, "nifi 模組無此能力")
	}

	var ne *nifiError
	switch {
	case err == nil:
		return out
	case ctx.Err() != nil:
		return Fail(KindError, ReasonCanceled, ctx.Err().Error())
	case errors.As(err, &ne):
		return Fail(KindError, ne.reason, ne.msg)
	}
	return Fail(KindError, ReasonHTTPRequestFailed, err.Error())
}

// get 對 base_url + /nifi-api + path 送 GET，回 2xx 的 JSON 本文。
// 有 username 時帶 token：無 token 先登入；401 且 token 未被他人換過時重登一次再重送，仍非 2xx 即失敗。
func (m *nifiModule) get(ctx context.Context, p map[string]any, path string) (json.RawMessage, error) {
	caFile, _ := p["ca_file"].(string)
	skip, _ := p["tls_skip_verify"].(bool)
	client, err := newHTTPClient(caFile, skip)
	if err != nil {
		return nil, err
	}
	base, _ := p["base_url"].(string)
	base = strings.TrimRight(base, "/") + "/nifi-api"
	user, _ := p["username"].(string)
	pass, _ := p["password"].(string)

	var sess *nifiSession
	token := ""
	if user != "" {
		sess = m.session(base, user)
		if token, err = sess.refresh(ctx, "", func() (string, error) { return nifiLogin(ctx, client, base, user, pass) }); err != nil {
			return nil, err
		}
	}
	status, body, err := nifiGet(ctx, client, base+path, token)
	if err == nil && status == http.StatusUnauthorized && sess != nil {
		if token, err = sess.refresh(ctx, token, func() (string, error) { return nifiLogin(ctx, client, base, user, pass) }); err != nil {
			return nil, err
		}
		status, body, err = nifiGet(ctx, client, base+path, token)
	}
	if err != nil {
		return nil, err
	}
	if status < 200 || status > 299 {
		return nil, &nifiError{ReasonNiFiHTTPStatus, fmt.Sprint(status)}
	}
	if !json.Valid(body) {
		return nil, &nifiError{ReasonJSONParseFailed, "回應本文不是合法 JSON"}
	}
	return body, nil
}

// session 取得或建立一組帳號的登入狀態
func (m *nifiModule) session(base, user string) *nifiSession {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := base + "\x00" + user
	s, ok := m.sessions[key]
	if !ok {
		s = &nifiSession{lock: make(chan struct{}, 1)}
		m.sessions[key] = s
	}
	return s
}

// refresh 回可用的 token：目前 token 非空且不等於 stale 時直接沿用，否則呼叫 login 換新
func (s *nifiSession) refresh(ctx context.Context, stale string, login func() (string, error)) (string, error) {
	select {
	case s.lock <- struct{}{}:
	case <-ctx.Done():
		return "", ctx.Err()
	}
	defer func() { <-s.lock }()
	if s.token != "" && s.token != stale {
		return s.token, nil
	}
	tok, err := login()
	if err != nil {
		s.token = ""
		return "", err
	}
	s.token = tok
	return tok, nil
}

// nifiLogin 以表單帳密向 /access/token 取 token；錯誤訊息不含帳號與密碼
func nifiLogin(ctx context.Context, client *http.Client, base, user, pass string) (string, error) {
	form := url.Values{"username": {user}, "password": {pass}}.Encode()
	hreq, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/access/token", strings.NewReader(form))
	if err != nil {
		return "", errors.New("base_url 無法建立請求")
	}
	hreq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(hreq)
	if err != nil {
		return "", unwrapURLError(err)
	}
	defer resp.Body.Close()
	body, err := readCapped(resp.Body, nifiTokenLimit)
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", &nifiError{ReasonNiFiAuthFailed, fmt.Sprintf("登入回 %d", resp.StatusCode)}
	}
	tok := string(bytes.TrimSpace(body))
	if tok == "" {
		return "", &nifiError{ReasonNiFiAuthFailed, "登入回應無 token"}
	}
	return tok, nil
}

// nifiGet 送一次 GET，token 非空時帶 Bearer；回狀態碼與本文
func nifiGet(ctx context.Context, client *http.Client, rawURL, token string) (int, []byte, error) {
	hreq, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return 0, nil, errors.New("base_url 無法建立請求")
	}
	hreq.Header.Set("Accept", "application/json")
	if token != "" {
		hreq.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(hreq)
	if err != nil {
		return 0, nil, unwrapURLError(err)
	}
	defer resp.Body.Close()
	body, err := readCapped(resp.Body, nifiBodyLimit)
	if err != nil {
		return 0, nil, err
	}
	return resp.StatusCode, body, nil
}

// readCapped 讀本文至多 limit bytes；超過回 body_too_large，多讀 1 byte 判斷是否超過
func readCapped(r io.Reader, limit int) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(r, int64(limit)+1))
	if err != nil {
		return nil, fmt.Errorf("讀本文: %w", err)
	}
	if len(body) > limit {
		return nil, &nifiError{ReasonBodyTooLarge, fmt.Sprintf("回應本文超過 %d bytes", limit)}
	}
	return body, nil
}

// nifiNumbers 依各欄的 JSON pointer 取數字原字面；不存在或非數字的欄記 field_missing
func nifiNumbers(doc json.RawMessage, ptrs map[string]string) Outcome {
	out := make(map[string]FieldResult, len(ptrs))
	for name, ptr := range ptrs {
		raw, ok := jsonPointer(doc, ptr)
		if raw = bytes.TrimSpace(raw); !ok || !jsonNumber(raw) {
			out[name] = FieldFail(KindError, ReasonFieldMissing, ptr+" 不存在或不是數字")
			continue
		}
		out[name] = FieldValue(string(raw))
	}
	return Fields(out)
}

// nifiRepoUsage 從 system-diagnostics 選出 repository 用量物件後逐欄取值；選不到時整次失敗。
// flowfile 為單一物件；content、provenance 依 identifier 選集合中相符者，未給時集合須恰一筆
func nifiRepoUsage(doc json.RawMessage, p map[string]any) Outcome {
	repo, _ := p["repository"].(string)
	ptr := "/systemDiagnostics/aggregateSnapshot/" + nifiRepoKeys[repo]
	raw, ok := jsonPointer(doc, ptr)
	if !ok {
		return Fail(KindError, ReasonFieldMissing, ptr+" 不存在")
	}
	ptrs := make(map[string]string, len(nifiRepoFields))
	for name, field := range nifiRepoFields {
		ptrs[name] = "/" + field
	}
	if repo == "flowfile" {
		return nifiNumbers(raw, ptrs)
	}

	var usages []json.RawMessage
	if json.Unmarshal(raw, &usages) != nil {
		return Fail(KindError, ReasonFieldMissing, ptr+" 不是集合")
	}
	id, hasID := p["identifier"].(string)
	var hit []json.RawMessage
	for _, u := range usages {
		var meta struct{ Identifier string }
		if !hasID || json.Unmarshal(u, &meta) == nil && meta.Identifier == id {
			hit = append(hit, u)
		}
	}
	switch {
	case len(hit) == 0:
		return Fail(KindError, ReasonRepositoryNotFound, repo+" repository 無相符項")
	case len(hit) > 1:
		return Fail(KindError, ReasonRepositoryAmbiguous, fmt.Sprintf("%s repository 有 %d 筆，需以 identifier 指定", repo, len(hit)))
	}
	return nifiNumbers(hit[0], ptrs)
}

// validateNiFi 實作 nifi 模組的參數驗證：目錄通用檢查通過後，再檢查各參數限制；不做 I/O
func validateNiFi(capability string, params map[string]any) []ParamError {
	errs := checkCatalogParams("nifi", capability, params)
	if len(errs) > 0 {
		return errs
	}
	add := func(name, reason string) { errs = append(errs, ParamError{Param: name, Reason: reason}) }

	if user, _ := params["username"].(string); user != "" {
		if _, set := params["password"]; !set {
			add("password", "有 username 時必填")
		}
	}
	if id, set := params["pg_id"]; set && !uuidPattern.MatchString(id.(string)) {
		add("pg_id", "須為 UUID")
	}
	if repo, set := params["repository"]; set {
		if _, ok := nifiRepoKeys[repo.(string)]; !ok {
			add("repository", "須為 flowfile、content 或 provenance")
		}
	}
	return errs
}
