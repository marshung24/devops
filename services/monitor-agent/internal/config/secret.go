package config

// secret 引用解析（設計文件 D01-FL11）：params 與 env 中的 { secret_file = "<路徑>" } 換成檔案內容，
// 內容只存在快照記憶體；任何字串化都只露出引用路徑。

import "strings"

// Secret 是已解析的 secret 引用：Ref 為 secret 檔絕對路徑，內容只能經 Bytes 取得。
// 有效定義投影時只用 Ref；fmt 與 encoding/json 都看不到內容。
type Secret struct {
	Ref   string
	value []byte
}

// Bytes 回傳 secret 內容的副本
func (s Secret) Bytes() []byte { return append([]byte(nil), s.value...) }

// String 只露出引用路徑，避免 log 或錯誤訊息帶出內容
func (s Secret) String() string { return "secret_file(" + s.Ref + ")" }

// GoString 同 String，涵蓋 %#v
func (s Secret) GoString() string { return s.String() }

// SecretOnly 判定相對於解析起點的點號路徑（如 password、headers.Authorization）是否只接受 secret 引用；
// 陣列元素沿用所在鍵的路徑
type SecretOnly func(path string) bool

// AllSecret 表示每個位置都只接受 secret 引用（項目 env）
func AllSecret(string) bool { return true }

// ResolveRefs 遞迴走訪泛型樹（params 或 env），把 secret 引用換成 Secret，回傳新樹，不改動輸入。
// at 提供錯誤定位：File、ItemID 原樣沿用，Key 為起點鍵（如 item.params）；引用的相對路徑以 cfg.Dir 為基準。
// 只接受引用的位置填了字面值記 secret_required；讀檔錯誤的 Key 指向引用所在鍵，訊息帶 secret 檔路徑。
func (t *Trust) ResolveRefs(cfg *Config, node any, at Error, secretOnly SecretOnly) (any, []Error) {
	r := resolver{t: t, cfg: cfg, at: at, secretOnly: secretOnly}
	out := r.walk(node, nil, true)
	return out, r.errs
}

type resolver struct {
	t          *Trust
	cfg        *Config
	at         Error
	secretOnly SecretOnly
	errs       []Error
}

func (r *resolver) fail(code string, path []string, msg string) {
	e := r.at
	e.Code, e.Line, e.Message = code, 0, msg
	if len(path) > 0 {
		e.Key = strings.Join(append([]string{r.at.Key}, path...), ".")
	}
	r.errs = append(r.errs, e)
}

// walk 處理一個節點；root 為解析起點本身，不受 secretOnly 約束
func (r *resolver) walk(node any, path []string, root bool) any {
	if ref, ok := secretRef(node); ok {
		abs := r.cfg.Abs(ref)
		data, e := r.t.ReadSecret(abs)
		if e != nil {
			r.fail(e.Code, path, abs+": "+e.Message)
			return nil
		}
		return Secret{Ref: abs, value: data}
	}
	if !root && r.secretOnly(strings.Join(path, ".")) {
		r.fail(CodeSecretRequired, path, `only a secret reference { secret_file = "<path>" } is accepted here`)
		return nil
	}
	switch v := node.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for _, k := range sortedKeys(v) {
			out[k] = r.walk(v[k], append(append([]string(nil), path...), k), false)
		}
		return out
	case []map[string]any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = r.walk(e, path, false)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = r.walk(e, path, false)
		}
		return out
	}
	return node
}

// secretRef 判定節點是否為 secret 引用：只有 secret_file 一個字串鍵的 table
func secretRef(node any) (string, bool) {
	m, ok := node.(map[string]any)
	if !ok || len(m) != 1 {
		return "", false
	}
	s, ok := m["secret_file"].(string)
	return s, ok
}
