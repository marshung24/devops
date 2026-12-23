package plugin

// 依能力目錄（D01-IF08）做的通用參數檢查，供各模組的 Validate 先行呼叫，再檢查自身的參數限制。

// checkCatalogParams 依目錄檢查未定義參數、必填與型別；查無能力回 unknown_capability 一筆
func checkCatalogParams(module, capability string, params map[string]any) []ParamError {
	entry, ok := CatalogLookup(module, capability)
	if !ok {
		return []ParamError{{Reason: ReasonUnknownCapability}}
	}
	var errs []ParamError
	add := func(name, reason string) { errs = append(errs, ParamError{Param: name, Reason: reason}) }

	specs := map[string]ParamSpec{}
	for _, s := range entry.Params {
		specs[s.Name] = s
		if _, set := params[s.Name]; s.Required && !set {
			add(s.Name, "必填")
		}
	}
	for name, v := range params {
		s, known := specs[name]
		if !known {
			add(name, "未定義的參數")
			continue
		}
		if !paramTypeOK(s.Type, v) {
			add(name, "型別須為 "+s.Type)
		}
	}
	return errs
}

// paramTypeOK 檢查參數值是否符合目錄型別；secret 引用已解成字串內容，string map 的值須全為字串，table 的值須全為子 table
func paramTypeOK(typ string, v any) bool {
	switch typ {
	case ParamString:
		_, ok := v.(string)
		return ok
	case ParamInt:
		_, ok := paramInt(v)
		return ok
	case ParamBool:
		_, ok := v.(bool)
		return ok
	case ParamTable:
		m, ok := v.(map[string]any)
		for _, x := range m {
			if _, sub := x.(map[string]any); !sub {
				return false
			}
		}
		return ok
	case ParamStringMap:
		switch m := v.(type) {
		case map[string]string:
			return true
		case map[string]any:
			for _, x := range m {
				if _, ok := x.(string); !ok {
					return false
				}
			}
			return true
		}
	}
	return false
}

// paramInt 取整數參數；設定檔解析出的整數為 int64，測試或程式組裝可能為 int
func paramInt(v any) (int64, bool) {
	switch n := v.(type) {
	case int64:
		return n, true
	case int:
		return int64(n), true
	}
	return 0, false
}

// tableParam 取 table 參數的各鍵子 table；設定檔解析出 map[string]any，非 table 的鍵略過
func tableParam(v any) map[string]map[string]any {
	m, _ := v.(map[string]any)
	out := make(map[string]map[string]any, len(m))
	for k, x := range m {
		if sub, ok := x.(map[string]any); ok {
			out[k] = sub
		}
	}
	return out
}

// declaredSem 取子 table 自填的語意欄；非 number 時後三欄不適用
func declaredSem(spec map[string]any) FieldSem {
	str := func(k string) string { s, _ := spec[k].(string); return s }
	f := FieldSem{ValueType: str("value_type")}
	if f.ValueType == "number" {
		f.Kind, f.Unit, f.Window = str("kind"), str("unit"), str("window")
	}
	return f
}
