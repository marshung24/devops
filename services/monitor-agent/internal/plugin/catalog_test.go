package plugin

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// readmePath 是服務 README，相對於本套件目錄
const readmePath = "../../README.md"

// 目錄規模：能力數與 macOS 全欄 ✘ 的能力數
const (
	wantCapabilities = 24
	wantAllLinuxOnly = 12
)

// TestReadmeCatalog 對帳 README〈模組〉的模組標題、分類標題、能力列與欄位列和 Catalog()：逐行、同序、文字完全一致。
// 每個分類先列能力表、再列欄位表；欄位表依能力列序，各能力內依欄位宣告順序
func TestReadmeCatalog(t *testing.T) {
	raw, err := os.ReadFile(readmePath)
	if err != nil {
		t.Fatalf("讀 README: %v", err)
	}
	got := readmeCapabilityRows(t, string(raw))
	var want, fieldRows []string
	var module, category string
	flush := func() { want, fieldRows = append(want, fieldRows...), nil }
	for _, c := range Catalog() {
		if c.Module != module || c.Category != category {
			flush()
		}
		if c.Module != module {
			module, category = c.Module, ""
			want = append(want, "### `"+module+"` 模組")
		}
		if c.Category != category {
			category = c.Category
			want = append(want, "#### "+category)
		}
		want = append(want, renderRow(c))
		for _, f := range c.Fields {
			fieldRows = append(fieldRows, renderField(c, f))
		}
	}
	flush()
	if len(got) != len(want) {
		t.Errorf("README 標題、能力列與欄位列 %d 行，目錄 %d 行", len(got), len(want))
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

// TestCatalogInvariants 檢查目錄自身符合 D01-IF08、D03-IF04 的語意規則
func TestCatalogInvariants(t *testing.T) {
	name := regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	fieldName := regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
	window := regexp.MustCompile(`^(instant|since_previous_sample|moving_average:[1-9][0-9]*|since_counter_reset|item)$`)
	seen := map[string]bool{}
	cat := Catalog()
	if len(cat) != wantCapabilities {
		t.Errorf("能力數 %d，規格為 %d", len(cat), wantCapabilities)
	}
	allLinuxOnly := 0
	for i, c := range cat {
		n := c.FullName()
		if seen[n] {
			t.Errorf("%s: 重複", n)
		}
		seen[n] = true
		// 導覽欄位（D02-IF06）：標題、簡述必填；分類須在該模組宣告的分類內，不分類的模組為空
		if c.Title == "" || c.Definition == "" {
			t.Errorf("%s: 標題或簡述缺漏", n)
		}
		cats := CatalogCategories(c.Module)
		if (cats == nil) != (c.Category == "") || cats != nil && !slices.Contains(cats, c.Category) {
			t.Errorf("%s: 分類 %q 不在模組宣告的分類內", n, c.Category)
		}
		// 列序：模組名升冪、分類依宣告順序、分類內能力名升冪
		if i > 0 {
			p := cat[i-1]
			pi, ci := slices.Index(cats, p.Category), slices.Index(cats, c.Category)
			if p.Module > c.Module || p.Module == c.Module && (pi > ci || pi == ci && p.Name >= c.Name) {
				t.Errorf("%s: 列序錯誤，排在 %s 之後", n, p.FullName())
			}
		}
		if !name.MatchString(c.Module) || !name.MatchString(c.Name) {
			t.Errorf("%s: 名稱非 snake_case", n)
		}
		if c.SideEffect == "" || c.Cost == "" || len(c.Fields) == 0 {
			t.Errorf("%s: 副作用、成本或欄位缺漏", n)
		}
		for _, p := range c.Params {
			if !name.MatchString(p.Name) || p.Type == "" {
				t.Errorf("%s: 參數 %q 名稱或型別不合法", n, p.Name)
			}
		}
		if x := c.LinuxOnlyFields(); len(x) == len(c.Fields) {
			allLinuxOnly++
		}
		fseen := map[string]bool{}
		for _, f := range c.Fields {
			fn := n + "." + f.Name
			if f.Expand != "" {
				fn = n + ".<" + f.Expand + ">"
				if !slices.ContainsFunc(c.Params, func(p ParamSpec) bool { return p.Name == f.Expand && p.Type == ParamTable }) {
					t.Errorf("%s: Expand 須指向 table 參數", fn)
				}
			} else if !fieldName.MatchString(f.Name) || fseen[f.Name] {
				t.Errorf("%s: 欄位名不合法或重複", fn)
			}
			fseen[f.Name] = true
			if f.Requires != "" && !slices.ContainsFunc(c.Params, func(p ParamSpec) bool { return p.Name == f.Requires }) {
				t.Errorf("%s: Requires 須指向本能力的參數", fn)
			}
			if f.Title == "" || f.Definition == "" {
				t.Errorf("%s: 欄位標題或簡述缺漏", fn)
			}
			// 語意欄：kind、unit、window 只適用 number 或項目宣告
			numeric := f.ValueType == "number" || f.ValueType == ItemDeclared
			switch f.ValueType {
			case "bool", "number", "text", "json", ItemDeclared:
			default:
				t.Errorf("%s: value_type %q 不合法", fn, f.ValueType)
			}
			if numeric && (f.Kind == "" || f.Unit == "" || f.Window == "") || !numeric && f.Kind+f.Unit+f.Window != "" {
				t.Errorf("%s: kind／unit／window 與 value_type 不一致", fn)
			}
			if numeric && !window.MatchString(f.Window) {
				t.Errorf("%s: window %q 不合法", fn, f.Window)
			}
			if numeric && f.Kind != "gauge" && f.Kind != "counter" && f.Kind != ItemDeclared {
				t.Errorf("%s: kind %q 不合法", fn, f.Kind)
			}
			if (f.Kind == "counter") != (f.ResetSource != "") {
				t.Errorf("%s: 重設來源只限且必有於 counter", fn)
			}
			if f.Baseline == "" || f.Linux.Source == "" || f.Darwin.Source == "" {
				t.Errorf("%s: 比對基準或平台資料源缺漏", fn)
			}
			if f.Linux.Level == LevelUnsupported {
				t.Errorf("%s: Linux 欄不得為 ✘", fn)
			}
			// macOS ✘ 只有「只支援 Linux」一種語意（D02-IF01），來源欄須寫原因
			if f.Darwin.Level == LevelUnsupported {
				if reason, ok := strings.CutPrefix(f.Darwin.Source, linuxOnlyPrefix); !ok || strings.TrimSpace(reason) == "" {
					t.Errorf("%s: macOS ✘ 來源欄須為「%s<原因>」", fn, linuxOnlyPrefix)
				}
			}
		}
	}
	if len(catalogNav()) != len(cat) {
		t.Errorf("導覽表 %d 項，目錄 %d 項；導覽表有不存在的能力", len(catalogNav()), len(cat))
	}
	if allLinuxOnly != wantAllLinuxOnly {
		t.Errorf("macOS 全欄 ✘ 能力 %d 項，規格為 %d", allLinuxOnly, wantAllLinuxOnly)
	}
	// 回傳副本：改動不影響下次結果
	cat[0].Name = "mutated"
	cat[0].Params = append(cat[0].Params, ParamSpec{Name: "x"})
	cat[0].Fields[0].Name = "mutated"
	if c, ok := CatalogLookup("os", "cpu_usage"); !ok || len(c.Params) != 0 || c.Fields[0].Name != SingleField {
		t.Errorf("Catalog() 回傳值改動影響目錄")
	}
	if _, ok := CatalogLookup("os", "no_such"); ok {
		t.Errorf("查無能力應回 false")
	}
}

// readmeCapabilityRows 取 README〈模組〉在〈自訂 script 規約〉之前的模組標題（"### `"）、分類標題（"#### "）與能力列（"| `"）
func readmeCapabilityRows(t *testing.T, readme string) []string {
	start := strings.Index(readme, "\n## 模組\n")
	end := strings.Index(readme, "\n### 自訂 script 規約\n")
	if start < 0 || end < start {
		t.Fatalf("README 找不到〈模組〉或〈自訂 script 規約〉")
	}
	var rows []string
	for _, line := range strings.Split(readme[start:end], "\n") {
		if strings.HasPrefix(line, "| `") || strings.HasPrefix(line, "### `") || strings.HasPrefix(line, "#### ") {
			rows = append(rows, line)
		}
	}
	return rows
}

// renderRow 把一個能力排成 README 能力表列；欄序：能力、參數、簡述、副作用、成本、macOS arm64
func renderRow(c CatalogEntry) string {
	return renderCells("`"+c.FullName()+"`<br>"+c.Title, renderParams(c.Params), c.Definition, c.SideEffect, c.Cost, renderDarwin(c))
}

// renderField 把一欄排成 README 欄位表列；欄序：欄位、值語意、重設來源、Linux、macOS arm64、比對基準
func renderField(c CatalogEntry, f FieldSpec) string {
	name := "`" + c.FullName() + "." + f.Name + "`"
	if f.Expand != "" {
		name = "`" + c.FullName() + "` 的 `" + f.Expand + "` 各鍵"
	}
	return renderCells(name+"<br>"+f.Title, renderSemantics(f), orDash(f.ResetSource), renderSupport(f.Linux), renderSupport(f.Darwin), f.Baseline)
}

// renderCells 以表格管線接起各格；格內的管線符號須跳脫
func renderCells(cells ...string) string {
	for i, s := range cells {
		cells[i] = strings.ReplaceAll(s, "|", `\|`)
	}
	return "| " + strings.Join(cells, " | ") + " |"
}

// renderDarwin 是能力表的 macOS 摘要：全欄 ✔ 或條件為 ✔，全欄 ✘ 為 ✘，其餘為部分欄 ✘
func renderDarwin(c CatalogEntry) string {
	switch x := len(c.LinuxOnlyFields()); x {
	case 0:
		return "✔"
	case len(c.Fields):
		return "✘"
	}
	return "部分欄 ✘"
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

// renderSemantics 先接欄位簡述（有 Requires 時註明出現條件），再依序列出 value_type、kind、unit、window 中適用者
func renderSemantics(f FieldSpec) string {
	var fs []string
	for _, v := range []string{f.ValueType, f.Kind, f.Unit, f.Window} {
		if v != "" {
			fs = append(fs, "`"+v+"`")
		}
	}
	def := f.Definition
	if f.Requires != "" {
		def += "；給 `" + f.Requires + "` 時才有此欄"
	}
	return def + "<br>" + strings.Join(fs, "、")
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
