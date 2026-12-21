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

// nifiPGFields 是 pg_* 能力在 process-group 回應中的 JSON pointer
var nifiPGFields = map[string]string{
	"pg_running_count":  "/runningCount",
	"pg_stopped_count":  "/stoppedCount",
	"pg_invalid_count":  "/invalidCount",
	"pg_disabled_count": "/disabledCount",
	"pg_queued_count":   "/status/aggregateSnapshot/flowFilesQueued",
	"pg_queued_bytes":   "/status/aggregateSnapshot/bytesQueued",
}

// nifiRepoFields 是 repo_* 能力在 repository 用量物件中的欄位
var nifiRepoFields = map[string]string{
	"repo_used_bytes":  "usedSpaceBytes",
	"repo_free_bytes":  "freeSpaceBytes",
	"repo_total_bytes": "totalSpaceBytes",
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
type nifiError struct{ reason, msg string }

func (e *nifiError) Error() string { return e.reason + ": " + e.msg }

// Collect 依能力取 PG 或 system-diagnostics 回應並取值；參數已由 Validate 檢查
func (m *nifiModule) Collect(ctx context.Context, req Request) Outcome {
	var out Outcome
	var err error
	if ptr, ok := nifiPGFields[req.Capability]; ok {
		pgID, _ := req.Params["pg_id"].(string)
		var doc json.RawMessage
		if doc, err = m.get(ctx, req.Params, "/process-groups/"+url.PathEscape(pgID)); err == nil {
			out = nifiNumber(doc, ptr)
		}
	} else if field, ok := nifiRepoFields[req.Capability]; ok {
		var doc json.RawMessage
		if doc, err = m.get(ctx, req.Params, "/system-diagnostics"); err == nil {
			out = nifiRepoValue(doc, req.Params, field)
		}
	} else {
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
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("讀登入回應: %w", err)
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
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, fmt.Errorf("讀本文: %w", err)
	}
	return resp.StatusCode, body, nil
}

// nifiNumber 取 ptr 處的 JSON 數字原字面；不存在或非數字回 field_missing
func nifiNumber(doc json.RawMessage, ptr string) Outcome {
	raw, ok := jsonPointer(doc, ptr)
	if raw = bytes.TrimSpace(raw); !ok || !jsonNumber(raw) {
		return Fail(KindError, ReasonFieldMissing, ptr+" 不存在或不是數字")
	}
	return Value(string(raw))
}

// nifiRepoValue 從 system-diagnostics 取 repository 用量的 field。
// flowfile 為單一物件；content、provenance 依 identifier 選集合中相符者，未給時集合須恰一筆
func nifiRepoValue(doc json.RawMessage, p map[string]any, field string) Outcome {
	repo, _ := p["repository"].(string)
	ptr := "/systemDiagnostics/aggregateSnapshot/" + nifiRepoKeys[repo]
	raw, ok := jsonPointer(doc, ptr)
	if !ok {
		return Fail(KindError, ReasonFieldMissing, ptr+" 不存在")
	}
	if repo == "flowfile" {
		return nifiNumber(raw, "/"+field)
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
	return nifiNumber(hit[0], "/"+field)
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
