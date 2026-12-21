package config

// 有效定義與版本（D01-IF05、D01-FL13）：把通過驗證的設定逐項投影成不含機密的 JSON，
// 以全部投影位元組的摘要作為 def_version；儲存層與 API 層以 def_version＋item_id 對回定義。

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sort"

	"monitor-agent/internal/plugin"
)

// DefSchema 是投影結構的版本；投影欄位或其意義改變時遞增
const DefSchema = 1

// Effective 是一份設定的有效定義：版本與依 item_id 排序的逐項投影
type Effective struct {
	DefVersion string
	Items      []EffectiveItem
}

// EffectiveItem 是單一項目的投影；Body 為決定性 JSON 位元組，同一 def_version＋item_id 恆同
type EffectiveItem struct {
	ItemID string
	Body   []byte
}

// projection 是 body 的結構；欄位順序即序列化順序，指標為 nil 時輸出 null
type projection struct {
	DefSchema       int               `json:"def_schema"`
	ID              string            `json:"id"`
	IntervalMinutes int               `json:"interval_minutes"`
	TimeoutSeconds  int               `json:"timeout_seconds"`
	Source          any               `json:"source"`
	ValueType       *string           `json:"value_type"`
	Kind            *string           `json:"kind"`
	Unit            *string           `json:"unit"`
	Window          *string           `json:"window"`
	Target          string            `json:"target"`
	Tags            map[string]string `json:"tags"`
	Description     *string           `json:"description"`
}

type moduleSource struct {
	Type       string         `json:"type"`
	Module     string         `json:"module"`
	Capability string         `json:"capability"`
	Params     map[string]any `json:"params"`
}

type scriptSource struct {
	Type string         `json:"type"`
	Path string         `json:"path"`
	Args []string       `json:"args"`
	Env  map[string]any `json:"env"`
}

// Project 投影 cfg 的全部項目並算出 def_version。
// cfg 須已通過完整驗證；遇到驗證本應擋下的內容（查無能力、非 JSON 可表示的值）回錯誤，不回部分結果。
func Project(cfg *Config) (Effective, error) {
	items := append([]Item(nil), cfg.Items...)
	sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })

	eff := Effective{Items: make([]EffectiveItem, 0, len(items))}
	h := sha256.New()
	for _, it := range items {
		p, err := toProjection(cfg, it)
		if err != nil {
			return Effective{}, fmt.Errorf("item %s: %w", it.ID, err)
		}
		body, err := canonicalJSON(p)
		if err != nil {
			return Effective{}, fmt.Errorf("item %s: %w", it.ID, err)
		}
		eff.Items = append(eff.Items, EffectiveItem{ItemID: it.ID, Body: body})
		h.Write(body)
		h.Write([]byte{'\n'})
	}
	// 版本 = sha256(各 body 依序接 "\n") 的小寫十六進位前 16 字元
	eff.DefVersion = hex.EncodeToString(h.Sum(nil))[:16]
	return eff, nil
}

// toProjection 組出單一項目的投影：語意欄依值型別與能力目錄定值，secret 引用只留絕對路徑
func toProjection(cfg *Config, it Item) (projection, error) {
	p := projection{
		DefSchema: DefSchema, ID: it.ID, IntervalMinutes: it.IntervalMinutes, TimeoutSeconds: it.TimeoutSeconds,
		Target: it.Target, Tags: it.Tags, Description: it.Description,
	}
	if p.Tags == nil {
		p.Tags = map[string]string{}
	}

	// 語意欄：module 項目逐欄取目錄固定值，目錄為 item 才取項目自填；script 項目全取自填
	vt, kind, unit, window := it.ValueType, it.Kind, it.Unit, it.Window
	if it.Script != "" {
		args := it.Args
		if args == nil {
			args = []string{}
		}
		env, err := projectTree(cfg, it.Env)
		if err != nil {
			return p, err
		}
		p.Source = scriptSource{Type: "script", Path: it.Script, Args: args, Env: env.(map[string]any)}
	} else {
		c, ok := plugin.CatalogLookup(it.Module, it.Capability)
		if !ok {
			return p, fmt.Errorf("capability %s.%s not in catalog", it.Module, it.Capability)
		}
		pick := func(catalog, declared string) string {
			if catalog == plugin.ItemDeclared {
				return declared
			}
			return catalog
		}
		vt, kind, unit, window = pick(c.ValueType, vt), pick(c.Kind, kind), pick(c.Unit, unit), pick(c.Window, window)
		params, err := projectTree(cfg, it.Params)
		if err != nil {
			return p, err
		}
		p.Source = moduleSource{Type: "module", Module: it.Module, Capability: it.Capability, Params: params.(map[string]any)}
	}
	p.ValueType = nullable(vt)
	if vt == "number" {
		p.Kind, p.Unit, p.Window = nullable(kind), nullable(unit), nullable(window)
	}
	return p, nil
}

// nullable 把空字串（未宣告或不適用）轉成 null
func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

// projectTree 複製 params／env 泛型樹：secret 引用改為 {"secret_file": 絕對路徑}，
// 只接受 JSON 可決定性表示的值；TOML 日期時間等其他型別回錯誤（能力參數不接受這些型別）
func projectTree(cfg *Config, node any) (any, error) {
	switch v := node.(type) {
	case nil:
		return map[string]any{}, nil
	case map[string]any:
		if ref, ok := secretRef(v); ok {
			return map[string]any{"secret_file": cfg.Abs(ref)}, nil
		}
		out := make(map[string]any, len(v))
		for k, child := range v {
			c, err := projectTree(cfg, child)
			if err != nil {
				return nil, err
			}
			out[k] = c
		}
		return out, nil
	case []map[string]any: // TOML table 陣列
		a := make([]any, len(v))
		for i := range v {
			a[i] = v[i]
		}
		return projectTree(cfg, a)
	case []any:
		out := make([]any, 0, len(v))
		for _, child := range v {
			c, err := projectTree(cfg, child)
			if err != nil {
				return nil, err
			}
			out = append(out, c)
		}
		return out, nil
	case string, bool, int64:
		return v, nil
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, fmt.Errorf("value %T has no JSON representation", v)
		}
		return v, nil
	default:
		return nil, fmt.Errorf("value of type %T has no JSON representation", v)
	}
}

// canonicalJSON 決定性序列化：結構欄位順序固定、map 鍵排序、不轉義 HTML、無換行
func canonicalJSON(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}), nil
}
