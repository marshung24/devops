package plugin

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// readmePath 是服務 README，相對於本套件目錄
const readmePath = "../../README.md"

// TestReadmeCatalog 對帳 README〈模組〉的能力列與 Catalog()：逐列、同序、文字完全一致（T01-TC14）
func TestReadmeCatalog(t *testing.T) {
	raw, err := os.ReadFile(readmePath)
	if err != nil {
		t.Fatalf("讀 README: %v", err)
	}
	got := readmeCapabilityRows(t, string(raw))
	var want []string
	for _, c := range Catalog() {
		want = append(want, renderRow(c))
	}
	if len(got) != len(want) {
		t.Errorf("README 能力列 %d 列，目錄 %d 列", len(got), len(want))
	}
	for i := 0; i < len(got) || i < len(want); i++ {
		var g, w string
		if i < len(got) {
			g = got[i]
		}
		if i < len(want) {
			w = want[i]
		}
		if g != w {
			t.Errorf("第 %d 列不符\nREADME: %s\n目錄:   %s", i+1, g, w)
		}
	}
}

// TestCatalogInvariants 檢查目錄自身符合 D01-IF08 語意規則
func TestCatalogInvariants(t *testing.T) {
	name := regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	window := regexp.MustCompile(`^(instant|since_previous_sample|moving_average:[1-9][0-9]*|since_counter_reset|item)$`)
	seen := map[string]bool{}
	cat := Catalog()
	if len(cat) != 67 {
		t.Errorf("能力數 %d，規格為 67", len(cat))
	}
	linuxOnlyCount := 0
	for _, c := range cat {
		n := c.FullName()
		if seen[n] {
			t.Errorf("%s: 重複", n)
		}
		seen[n] = true
		if !name.MatchString(c.Module) || !name.MatchString(c.Name) {
			t.Errorf("%s: 名稱非 snake_case", n)
		}
		// 語意欄：kind、unit、window 只適用 number 或項目宣告
		numeric := c.ValueType == "number" || c.ValueType == ItemDeclared
		switch c.ValueType {
		case "bool", "number", "text", "json", ItemDeclared:
		default:
			t.Errorf("%s: value_type %q 不合法", n, c.ValueType)
		}
		if numeric && (c.Kind == "" || c.Unit == "" || c.Window == "") || !numeric && c.Kind+c.Unit+c.Window != "" {
			t.Errorf("%s: kind／unit／window 與 value_type 不一致", n)
		}
		if numeric && !window.MatchString(c.Window) {
			t.Errorf("%s: window %q 不合法", n, c.Window)
		}
		if numeric && c.Kind != "gauge" && c.Kind != "counter" && c.Kind != ItemDeclared {
			t.Errorf("%s: kind %q 不合法", n, c.Kind)
		}
		if (c.Kind == "counter") != (c.ResetSource != "") {
			t.Errorf("%s: 重設來源只限且必有於 counter", n)
		}
		if c.SideEffect == "" || c.Cost == "" || c.Baseline == "" || c.Linux.Source == "" || c.Darwin.Source == "" {
			t.Errorf("%s: 副作用、成本、比對基準或平台資料源缺漏", n)
		}
		// macOS ✘ 只有「只支援 Linux」一種語意（D02-IF01），來源欄須寫原因
		if c.Darwin.Level == LevelUnsupported {
			linuxOnlyCount++
			if reason, ok := strings.CutPrefix(c.Darwin.Source, linuxOnlyPrefix); !ok || strings.TrimSpace(reason) == "" {
				t.Errorf("%s: macOS ✘ 來源欄須為「%s<原因>」", n, linuxOnlyPrefix)
			}
		}
		for _, p := range c.Params {
			if !name.MatchString(p.Name) || p.Type == "" {
				t.Errorf("%s: 參數 %q 名稱或型別不合法", n, p.Name)
			}
		}
	}
	if linuxOnlyCount != 35 {
		t.Errorf("macOS ✘ 能力 %d 項，規格為 35", linuxOnlyCount)
	}
	// 回傳副本：改動不影響下次結果
	cat[0].Name = "mutated"
	cat[0].Params = append(cat[0].Params, ParamSpec{Name: "x"})
	if c, ok := CatalogLookup("os", "cpu_usage"); !ok || len(c.Params) != 0 {
		t.Errorf("Catalog() 回傳值改動影響目錄")
	}
	if _, ok := CatalogLookup("os", "no_such"); ok {
		t.Errorf("查無能力應回 false")
	}
}

// readmeCapabilityRows 取 README〈模組〉在〈自訂 script 規約〉之前、以 "| `" 開頭的表格列
func readmeCapabilityRows(t *testing.T, readme string) []string {
	start := strings.Index(readme, "\n## 模組\n")
	end := strings.Index(readme, "\n### 自訂 script 規約\n")
	if start < 0 || end < start {
		t.Fatalf("README 找不到〈模組〉或〈自訂 script 規約〉")
	}
	var rows []string
	for _, line := range strings.Split(readme[start:end], "\n") {
		if strings.HasPrefix(line, "| `") {
			rows = append(rows, line)
		}
	}
	return rows
}

// renderRow 把一列目錄排成 README 表格列；欄序：能力、參數、值語意、重設來源、副作用、成本、Linux、macOS arm64、比對基準
func renderRow(c CatalogEntry) string {
	cells := []string{
		"`" + c.FullName() + "`",
		renderParams(c.Params),
		renderSemantics(c),
		orDash(c.ResetSource),
		c.SideEffect,
		c.Cost,
		renderSupport(c.Linux),
		renderSupport(c.Darwin),
		c.Baseline,
	}
	for i, s := range cells {
		cells[i] = strings.ReplaceAll(s, "|", `\|`) // 表格內的管線符號須跳脫
	}
	return "| " + strings.Join(cells, " | ") + " |"
}

// renderParams 每個參數一行：`名稱`（型別；必填或選填；預設；限制；secret）
func renderParams(ps []ParamSpec) string {
	if len(ps) == 0 {
		return "—"
	}
	var out []string
	for _, p := range ps {
		attrs := []string{p.Type, "選填"}
		if p.Required {
			attrs[1] = "必填"
		}
		if p.Default != "" {
			attrs = append(attrs, "預設 `"+p.Default+"`")
		}
		if p.Limit != "" {
			attrs = append(attrs, p.Limit)
		}
		if p.Secret {
			attrs = append(attrs, "`secret`")
		}
		out = append(out, "`"+p.Name+"`（"+strings.Join(attrs, "；")+"）")
	}
	return strings.Join(out, "<br>")
}

// renderSemantics 依序列出 value_type、kind、unit、window 中適用者，再接值語意說明
func renderSemantics(c CatalogEntry) string {
	var fs []string
	for _, f := range []string{c.ValueType, c.Kind, c.Unit, c.Window} {
		if f != "" {
			fs = append(fs, "`"+f+"`")
		}
	}
	s := strings.Join(fs, "、")
	if c.Definition != "" {
		s += "；" + c.Definition
	}
	return s
}

// renderSupport 排成 ✔／✘／條件 加資料源
func renderSupport(s PlatformSupport) string {
	switch s.Level {
	case LevelSupported:
		return "✔ " + s.Source
	case LevelUnsupported:
		return "✘ " + s.Source
	default:
		return "條件：" + s.Source
	}
}

func orDash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}
