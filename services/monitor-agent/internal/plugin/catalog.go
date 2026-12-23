package plugin

// 模組能力目錄（D01-IF08、D03-IF04）：內建模組能力的唯一來源。Config 層據以驗證與投影有效定義的欄位表，
// 註冊表據以做平台閘門；README〈模組〉由同一份內容整理並以 TestReadmeCatalog 對帳。此處只有唯讀資料與查詢，不含取樣邏輯。

import (
	"slices"
	"strings"
)

// ItemDeclared 是語意欄的值，表示該欄由項目宣告、目錄不給固定值
const ItemDeclared = "item"

// 參數型別
const (
	ParamString    = "string"
	ParamInt       = "int"
	ParamBool      = "bool"
	ParamStringMap = "string map"
	ParamTable     = "table" // 鍵為名稱、值為子 table
)

// SupportLevel 是欄位在某平台的支援程度
type SupportLevel string

const (
	LevelSupported   SupportLevel = "supported"
	LevelUnsupported SupportLevel = "unsupported" // 只用於 macOS 欄，表示只支援 Linux；註冊表在 macOS 依此覆寫為不支援
	LevelConditional SupportLevel = "conditional" // 條件不成立時該欄為 unsupported
)

// linuxOnlyPrefix 是 macOS 欄 ✘ 的來源欄開頭；✘ 只表示只支援 Linux，冒號後寫原因（D02-IF01）
const linuxOnlyPrefix = "本能力只支援 Linux："

// PlatformSupport 是單一平台的支援程度與取值來源；LevelConditional 時 Source 一併寫出條件
type PlatformSupport struct {
	Level  SupportLevel
	Source string
}

// linuxOnlyOn 回傳 macOS 欄的 ✘ 標示；reason 說明 macOS 為何不提供
func linuxOnlyOn(reason string) PlatformSupport {
	return PlatformSupport{LevelUnsupported, linuxOnlyPrefix + reason}
}

// ParamSpec 描述一個能力參數；Secret 者只接受 secret 引用，機密內容不進有效定義
type ParamSpec struct {
	Name     string
	Type     string
	Required bool
	Default  string // 空字串表示無預設
	Limit    string // 人讀限制；空字串表示無額外限制
	Secret   bool
	Path     bool // 檔案路徑：Config 層以設定檔目錄為基準轉成絕對路徑
}

// CatalogEntry 是目錄的一個能力：能力層只有參數、副作用、成本與導覽文字，語意與平台支援逐欄宣告在 Fields
type CatalogEntry struct {
	Module     string
	Name       string // 能力名，不含模組前綴
	Category   string // 模組內的閱讀分類；不分類的模組為空
	Title      string // 人讀短名
	Definition string // 簡述，必填
	Params     []ParamSpec
	SideEffect string // 對目標或主機的影響
	Cost       string // 每次呼叫的開銷
	Fields     []FieldSpec
}

// FieldSpec 是能力的一欄，依顯示順序宣告。ValueType、Kind、Unit、Window 為固定值、ItemDeclared，
// 或空字串（不適用）；Kind、Unit、Window 只在 number 或 ItemDeclared 時有值。
type FieldSpec struct {
	Name        string // 欄位名；Expand 非空時為空
	Title       string
	Definition  string // 簡述：以自然語言說明本欄的值，必填
	ValueType   string // bool、number、text、json 或 ItemDeclared
	Kind        string // gauge、counter 或 ItemDeclared
	Unit        string
	Window      string // instant、since_previous_sample、moving_average:<秒>、since_counter_reset 或 ItemDeclared
	ResetSource string // 只 counter 有
	Linux       PlatformSupport
	Darwin      PlatformSupport // macOS arm64
	Baseline    string          // 與系統指令或管理介面對照的方法與容差
	Requires    string          // 非空時只在項目給了該參數才有此欄
	Expand      string          // 非空時依該 table 參數的每個鍵各成一欄，語意取各鍵自填
}

// FullName 回傳 <module>.<capability>
func (c CatalogEntry) FullName() string { return c.Module + "." + c.Name }

// LinuxOnlyFields 回傳 macOS 欄為 ✘ 的欄位名，依宣告順序
func (c CatalogEntry) LinuxOnlyFields() []string {
	var out []string
	for _, f := range c.Fields {
		if f.Darwin.Level == LevelUnsupported {
			out = append(out, f.Name)
		}
	}
	return out
}

// Catalog 回傳全部能力，依 catalogLess 列序；每次呼叫產生新副本，呼叫端修改不影響目錄
func Catalog() []CatalogEntry {
	return buildCatalog()
}

// CatalogLookup 依模組名與能力名查單一能力；查無回 false
func CatalogLookup(module, capability string) (CatalogEntry, bool) {
	for _, c := range buildCatalog() {
		if c.Module == module && c.Name == capability {
			return c, true
		}
	}
	return CatalogEntry{}, false
}

// FieldSem 是一欄的語意欄；值規則同 FieldSpec
type FieldSem struct{ ValueType, Kind, Unit, Window string }

// ItemFields 回傳模組項目的欄位表（D03-IF01）：依目錄欄位，Requires 參數未給的欄略過，Expand 依該 table 參數的鍵展開；
// 查無能力時 ok 為 false。params 須已通過 Validate
func ItemFields(module, capability string, params map[string]any) (fields map[string]FieldSem, ok bool) {
	c, ok := CatalogLookup(module, capability)
	if !ok {
		return nil, false
	}
	fields = map[string]FieldSem{}
	for _, f := range c.Fields {
		if _, set := params[f.Requires]; f.Requires != "" && !set {
			continue
		}
		if f.Expand == "" {
			fields[f.Name] = FieldSem{f.ValueType, f.Kind, f.Unit, f.Window}
			continue
		}
		for name, spec := range tableParam(params[f.Expand]) {
			fields[name] = declaredSem(spec)
		}
	}
	return fields, true
}

// buildCatalog 組出整份目錄並依 catalogLess 排序；以函式回傳新切片，避免暴露可變的套件層級變數
func buildCatalog() []CatalogEntry {
	cs := slices.Concat(catalogOS(), catalogProcess(), entries(catalogNetwork()...), catalogHTTP(), catalogNiFi(),
		entries(catalogFile()...))
	nav := catalogNav()
	for i := range cs {
		n := nav[cs[i].FullName()]
		cs[i].Category, cs[i].Title = n.category, n.title
		if cs[i].Fields[0].Title == "" {
			cs[i].Fields[0].Title = n.title
		}
	}
	slices.SortStableFunc(cs, catalogLess)
	return cs
}

// capRow 是單值能力的扁平寫法：一列即一個能力，唯一欄位為 value，語意、平台與比對基準即該欄
type capRow struct {
	Module      string
	Name        string
	Params      []ParamSpec
	ValueType   string
	Kind        string
	Unit        string
	Window      string
	Definition  string
	ResetSource string
	SideEffect  string
	Cost        string
	Linux       PlatformSupport
	Darwin      PlatformSupport
	Baseline    string
}

func (r capRow) FullName() string { return r.Module + "." + r.Name }

// entry 把單值列轉成單欄 value 的目錄能力；欄位標題由 buildCatalog 補上能力標題
func (r capRow) entry() CatalogEntry {
	return CatalogEntry{
		Module: r.Module, Name: r.Name, Definition: r.Definition, Params: r.Params, SideEffect: r.SideEffect, Cost: r.Cost,
		Fields: []FieldSpec{{
			Name: SingleField, Definition: r.Definition, ValueType: r.ValueType, Kind: r.Kind, Unit: r.Unit, Window: r.Window,
			ResetSource: r.ResetSource, Linux: r.Linux, Darwin: r.Darwin, Baseline: r.Baseline,
		}},
	}
}

// entries 把單值列逐一轉成目錄能力
func entries(rows ...capRow) []CatalogEntry {
	out := make([]CatalogEntry, len(rows))
	for i, r := range rows {
		out[i] = r.entry()
	}
	return out
}

// field 取單值列的語意、平台與比對基準作為多欄能力的一欄
func (r capRow) field(name, title string) FieldSpec {
	return FieldSpec{
		Name: name, Title: title, Definition: r.Definition, ValueType: r.ValueType, Kind: r.Kind, Unit: r.Unit, Window: r.Window,
		ResetSource: r.ResetSource, Linux: r.Linux, Darwin: r.Darwin, Baseline: r.Baseline,
	}
}

// multi 組出多欄能力；各欄取自同一次讀取，共用 params
func multi(module, name, def, cost string, params []ParamSpec, fields ...FieldSpec) CatalogEntry {
	return CatalogEntry{Module: module, Name: name, Definition: def, Params: params, SideEffect: "無", Cost: cost, Fields: fields}
}

// catalogLess 是目錄列序：模組名升冪 → 分類依 CatalogCategories 宣告順序 → 能力名升冪
func catalogLess(a, b CatalogEntry) int {
	if c := strings.Compare(a.Module, b.Module); c != 0 {
		return c
	}
	cats := CatalogCategories(a.Module)
	if c := slices.Index(cats, a.Category) - slices.Index(cats, b.Category); c != 0 {
		return c
	}
	return strings.Compare(a.Name, b.Name)
}

// CatalogCategories 回傳模組的分類與閱讀順序；不分類的模組回 nil
func CatalogCategories(module string) []string {
	switch module {
	case "os":
		return []string{"主機資訊與運行時間", "CPU、負載與排程", "記憶體與 Swap", "檔案描述符", "檔案系統容量與狀態", "區塊裝置 I/O", "網路介面"}
	case "nifi":
		return []string{"Process Group 狀態與佇列", "Repository 容量"}
	}
	return nil
}

// navText 是一個能力的分類與標題
type navText struct{ category, title string }

// catalogNav 回傳各能力的分類與標題，鍵為 <module>.<capability>；不分類的模組 category 為空
func catalogNav() map[string]navText {
	const (
		host = "主機資訊與運行時間"
		cpu  = "CPU、負載與排程"
		mem  = "記憶體與 Swap"
		fd   = "檔案描述符"
		fs   = "檔案系統容量與狀態"
		blk  = "區塊裝置 I/O"
		net  = "網路介面"
		pg   = "Process Group 狀態與佇列"
		repo = "Repository 容量"
	)
	return map[string]navText{
		"os.os_release":     {host, "作業系統發行版"},
		"os.uname":          {host, "核心與系統識別"},
		"os.uptime_seconds": {host, "開機以來時間"},

		"os.cpu_count": {cpu, "線上 CPU 數"},
		"os.cpu_stats": {cpu, "CPU 時間與中斷累計"},
		"os.cpu_usage": {cpu, "CPU 使用率"},
		"os.load":      {cpu, "系統負載"},

		"os.memory": {mem, "記憶體與 Swap 用量"},

		"os.file_handles": {fd, "檔案描述符用量"},

		"os.discover_mounts": {fs, "列出掛載點"},
		"os.filesystem":      {fs, "檔案系統用量與狀態"},

		"os.block_stats":            {blk, "區塊裝置 I/O 累計"},
		"os.discover_block_devices": {blk, "列出區塊裝置"},

		"os.discover_interfaces": {net, "列出網卡"},
		"os.net_info":            {net, "網卡屬性"},
		"os.net_stats":           {net, "網卡收送累計"},

		"process.alive":  {"", "程序存活"},
		"process.counts": {"", "程序數"},
		"process.max":    {"", "程序 ID 上限"},

		"network.tcp_connect": {"", "TCP 連線可達"},

		"http.response": {"", "HTTP 回應檢查"},

		"nifi.pg_status":  {pg, "PG 元件狀態與佇列"},
		"nifi.repo_usage": {repo, "Repository 用量"},

		"file.sha256": {"", "檔案 SHA-256"},
	}
}

// os 模組：主機 CPU、記憶體、磁碟、負載、開機時間與網卡計數。同一次讀取、同一實例參數的量合成一個多欄能力，
// 各欄語意、平台與比對基準取自 osRows 的單值列
func catalogOS() []CatalogEntry {
	r := map[string]capRow{}
	for _, row := range osRows() {
		r[row.Name] = row
	}
	const cost = "讀一個檔或一次 syscall"
	path, iface, device := r["disk_total_bytes"].Params, r["net_rx_bytes"].Params, r["blk_reads"].Params

	// cpu_stats：/proc/stat 一次讀取，首列各模式 ticks 與 intr、ctxt
	ticks := r["cpu_ticks"]
	cpuFields := make([]FieldSpec, 0, len(cpuModes)+2)
	for _, m := range cpuModes {
		f := ticks
		f.Definition = "`" + m + "` 模式累計的 CPU 時間，單位 USER_HZ（通常 1/100 秒）"
		f.Linux.Source = "`/proc/stat` 首列 " + m + " 欄"
		title := m + " 模式 CPU 時間"
		if m == "total" {
			f.Definition = "user～steal 八項和，單位 USER_HZ（guest 已含在 user、nice）"
			f.Linux.Source = "`/proc/stat` 首列前 8 欄和"
			title = "CPU 時間合計"
		}
		f.Baseline = "呼叫前後各讀一次 " + f.Linux.Source + "，值落在兩者之間（含端點）"
		cpuFields = append(cpuFields, f.field(m, title))
	}
	cpuFields = append(cpuFields, r["interrupts"].field("interrupts", "中斷累計"), r["context_switches"].field("context_switches", "Context switch 累計"))

	// file_handles：open、max 都取自 file-nr 一次讀取；max 仍以 file-max 為比對基準
	fdMax := r["fd_max"]
	fdMax.Linux.Source = "`/proc/sys/fs/file-nr` 第 3 欄"
	fdMax.Baseline = "`/proc/sys/fs/file-max`；相等"

	return append(entries(r["cpu_usage"], r["uptime_seconds"], r["cpu_count"], r["os_release"],
		r["discover_mounts"], r["discover_interfaces"], r["discover_block_devices"]),
		multi("os", "memory", "主機實體記憶體與 swap 的容量與用量", cost, nil,
			r["mem_total_bytes"].field("total_bytes", "實體記憶體總量"),
			r["mem_available_bytes"].field("available_bytes", "可用記憶體"),
			r["mem_used_percent"].field("used_percent", "記憶體使用率"),
			r["swap_total_bytes"].field("swap_total_bytes", "Swap 總量"),
			r["swap_free_bytes"].field("swap_free_bytes", "Swap 剩餘")),
		multi("os", "filesystem", "`path` 所在檔案系統的容量、inode 與唯讀狀態", cost, path,
			r["disk_total_bytes"].field("total_bytes", "檔案系統總容量"),
			r["disk_free_bytes"].field("free_bytes", "檔案系統可用空間"),
			r["disk_used_bytes"].field("used_bytes", "檔案系統已用空間"),
			r["disk_used_percent"].field("used_percent", "檔案系統使用率"),
			r["disk_inodes_total"].field("inodes_total", "inode 總數"),
			r["disk_inodes_free"].field("inodes_free", "可用 inode"),
			r["disk_readonly"].field("readonly", "唯讀掛載")),
		multi("os", "load", "等待 CPU 或不可中斷 I/O 的平均程序數，1、5、15 分鐘三個移動平均", cost, nil,
			r["load_1m"].field("load_1m", "1 分鐘負載"),
			r["load_5m"].field("load_5m", "5 分鐘負載"),
			r["load_15m"].field("load_15m", "15 分鐘負載")),
		multi("os", "net_stats", "`interface` 的收送位元組、封包、錯誤與丟包累計", "讀一張介面表", iface,
			r["net_rx_bytes"].field("rx_bytes", "接收位元組累計"),
			r["net_tx_bytes"].field("tx_bytes", "傳送位元組累計"),
			r["net_rx_packets"].field("rx_packets", "接收封包累計"),
			r["net_tx_packets"].field("tx_packets", "傳送封包累計"),
			r["net_rx_errors"].field("rx_errors", "接收錯誤累計"),
			r["net_tx_errors"].field("tx_errors", "傳送錯誤累計"),
			r["net_rx_dropped"].field("rx_dropped", "接收丟包累計"),
			r["net_tx_dropped"].field("tx_dropped", "傳送丟包累計")),
		multi("os", "net_info", "`interface` 的狀態、速率與硬體類型", "讀三個檔，各一次", iface,
			r["net_operstate"].field("operstate", "網卡狀態"),
			r["net_speed_mbps"].field("speed_mbps", "網卡速率"),
			r["net_type"].field("type", "網卡類型")),
		multi("os", "block_stats", "`device` 的讀寫次數、位元組與耗時累計", cost, device,
			r["blk_reads"].field("reads", "讀取次數累計"),
			r["blk_writes"].field("writes", "寫入次數累計"),
			r["blk_read_bytes"].field("read_bytes", "讀取位元組累計"),
			r["blk_write_bytes"].field("write_bytes", "寫入位元組累計"),
			r["blk_read_time_ms"].field("read_time_ms", "讀取耗時累計"),
			r["blk_write_time_ms"].field("write_time_ms", "寫入耗時累計"),
			r["blk_io_time_ms"].field("io_time_ms", "裝置忙碌時間累計"),
			r["blk_weighted_io_time_ms"].field("weighted_io_time_ms", "加權 I/O 時間累計")),
		multi("os", "cpu_stats", "各模式 CPU 時間、中斷與 context switch 的開機以來累計", cost, nil, cpuFields...),
		multi("os", "uname", "uname(2) 的核心與系統識別、硬體架構與主機名", "一次 syscall", nil,
			r["uname"].field("uname", "核心與系統識別"),
			r["arch"].field("arch", "硬體架構"),
			r["hostname"].field("hostname", "主機名")),
		multi("os", "file_handles", "全系統已配置的檔案描述符數與上限", cost, nil,
			r["fd_open"].field("open", "已配置檔案描述符"),
			fdMax.field("max", "檔案描述符上限")),
	)
}

// osRows 是 os 模組各量的單值列；多欄能力的欄位與單值能力都取自這裡
func osRows() []capRow {
	// 共用：無副作用；成本依資料源分兩種
	const (
		osSideEffect = "無"
		osCostSingle = "讀一個檔或一次 syscall"
		osCostNet    = "讀一張介面表"
		netReset     = "主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；介面移除後重建，例如驅動重載或虛擬介面重建" +
			"（收集器無法標記，中央見數值下降時視為重設，辨識不到的區間標未知）；64 位元計數溢位實務上不發生"
	)
	both := func(linux, darwin string) (PlatformSupport, PlatformSupport) {
		return PlatformSupport{LevelSupported, linux}, PlatformSupport{LevelSupported, darwin}
	}
	// gauge 建一列 number gauge；params 依能力而定
	gauge := func(name, unit, window, def string, l, d PlatformSupport, baseline string, params ...ParamSpec) capRow {
		return capRow{
			Module: "os", Name: name, Params: params,
			ValueType: "number", Kind: "gauge", Unit: unit, Window: window, Definition: def,
			SideEffect: osSideEffect, Cost: osCostSingle, Linux: l, Darwin: d, Baseline: baseline,
		}
	}
	// netCounter 建一列 net_* counter，資料源與比對基準共用
	netCounter := func(name, unit, def string) capRow {
		l, d := both("`/proc/net/dev`", "sysctl `NET_RT_IFLIST2`（`if_data64`）")
		return capRow{
			Module: "os", Name: name,
			Params:    []ParamSpec{{Name: "interface", Type: ParamString, Required: true, Limit: "介面名"}},
			ValueType: "number", Kind: "counter", Unit: unit, Window: "since_counter_reset", Definition: def,
			ResetSource: netReset, SideEffect: osSideEffect, Cost: osCostNet, Linux: l, Darwin: d,
			Baseline: "呼叫前後各以 `/proc/net/dev`、`netstat -ibn` 讀一次，值落在兩者之間（含端點）",
		}
	}
	path := ParamSpec{Name: "path", Type: ParamString, Required: true, Limit: "絕對路徑，取其所在檔案系統"}

	memAvail := PlatformSupport{LevelConditional, "`/proc/meminfo` 有 MemAvailable 時取該欄，否則 `unsupported`"}
	memAvailMac := PlatformSupport{LevelSupported, "`host_statistics64(HOST_VM_INFO64)` free＋inactive 頁 × `hw.pagesize`"}
	memAvailBase := "Linux `free -b` available；macOS `vm_stat` 的 free＋speculative＋inactive 頁 × page size；總量 ±2%、百分比 ±2 百分點"
	diskL, diskD := both("`statfs(2)`", "`statfs(2)`")
	diskBase := "`df -k <path>`；總量差 ≤ 1 KiB、free ±1% 總量、Use% ±1 百分點"
	loadL, loadD := both("`/proc/loadavg`", "sysctl `vm.loadavg`")
	loadBase := "`cat /proc/loadavg`、`sysctl -n vm.loadavg`；差 ≤ max(0.1, 10%)"
	cpuL, cpuD := both("`/proc/stat` 首列", "`host_statistics(HOST_CPU_LOAD_INFO)`")
	memL, memD := both("`/proc/meminfo` MemTotal", "sysctl `hw.memsize`")
	upL, upD := both("`/proc/uptime`", "現在時間 − sysctl `kern.boottime`")

	return append([]capRow{
		gauge("cpu_usage", "%", "since_previous_sample", "取樣窗口內 CPU 忙碌時間的占比（不含 idle 與 iowait），0～100；首次記 `no_baseline`", cpuL, cpuD,
			"Linux `vmstat <N> 2` 次列 100−id−wa；macOS `top -l 2 -s <N> -n 0` 次份 user＋sys；同窗口 ±5 百分點"),
		gauge("mem_total_bytes", "bytes", "instant", "主機實體記憶體總量", memL, memD, "`free -b`、`sysctl -n hw.memsize`；相等"),
		gauge("mem_available_bytes", "bytes", "instant", "不必換出即可再配置給程式的記憶體量", memAvail, memAvailMac, memAvailBase),
		gauge("mem_used_percent", "%", "instant", "（總量 − 可用）÷ 總量 × 100", memAvail, memAvailMac, memAvailBase),
		gauge("disk_total_bytes", "bytes", "instant", "`path` 所在檔案系統的總容量", diskL, diskD, diskBase, path),
		gauge("disk_free_bytes", "bytes", "instant", "一般帳號可用的剩餘空間，不含保留給 root 的區塊", diskL, diskD, diskBase, path),
		gauge("disk_used_percent", "%", "instant", "已用 ÷（已用＋一般帳號可用）× 100，同 `df` 的 Use%", diskL, diskD, diskBase, path),
		gauge("load_1m", "1", "moving_average:60", "等待 CPU 或不可中斷 I/O 的平均程序數，核心以 1 分鐘指數移動平均", loadL, loadD, loadBase),
		gauge("load_5m", "1", "moving_average:300", "等待 CPU 或不可中斷 I/O 的平均程序數，核心以 5 分鐘指數移動平均", loadL, loadD, loadBase),
		gauge("load_15m", "1", "moving_average:900", "等待 CPU 或不可中斷 I/O 的平均程序數，核心以 15 分鐘指數移動平均", loadL, loadD, loadBase),
		gauge("uptime_seconds", "s", "instant", "主機開機至今的秒數", upL, upD, "同源指令；±2 s"),
		netCounter("net_rx_bytes", "bytes", "介面收到的位元組數"),
		netCounter("net_tx_bytes", "bytes", "介面送出的位元組數"),
		netCounter("net_rx_packets", "packets", "介面收到的封包數"),
		netCounter("net_tx_packets", "packets", "介面送出的封包數"),
		netCounter("net_rx_errors", "packets", "接收時發生錯誤的封包數"),
		netCounter("net_tx_errors", "packets", "傳送時發生錯誤的封包數"),
	}, slices.Concat(catalogOSHost(), catalogOSInstance(path, netReset), catalogOSDiscovery())...)
}

// 只支援 Linux 能力共用的比對基準與原因用語（D02-IF02 語意簡記）
const (
	baseDynamic = "呼叫前後各跑一次，值落在兩者區間外擴 max(3, 5%) 內"
	reasonProc  = "取自 `/proc`，macOS 無此來源"
	reasonSys   = "取自 `/sys`，macOS 無此來源"
	reasonLinux = "本期只實作 Linux 版"
	rebootReset = "主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；中央見數值下降時視為重設"
)

// linuxRow 建一列只支援 Linux 的 os 或 process 能力；單位為空時表示非 number
func linuxRow(module, name, vt, kind, unit, window, def, reset, cost, linuxSrc, darwinReason, baseline string, params ...ParamSpec) capRow {
	return capRow{
		Module: module, Name: name, Params: params,
		ValueType: vt, Kind: kind, Unit: unit, Window: window, Definition: def, ResetSource: reset,
		SideEffect: "無", Cost: cost,
		Linux: PlatformSupport{LevelSupported, linuxSrc}, Darwin: linuxOnlyOn(darwinReason), Baseline: baseline,
	}
}

// catalogOSHost：主機層計數與資訊（D02-IF02），只支援 Linux
func catalogOSHost() []capRow {
	const cost = "讀一個檔或一次 syscall"
	counter := func(name, unit, def, reset, src string, params ...ParamSpec) capRow {
		return linuxRow("os", name, "number", "counter", unit, "since_counter_reset", def, reset, cost, src, reasonProc,
			"呼叫前後各讀一次 "+src+"，值落在兩者之間（含端點）", params...)
	}
	gauge := func(name, unit, def, src, reason, baseline string) capRow {
		return linuxRow("os", name, "number", "gauge", unit, "instant", def, "", cost, src, reason, baseline)
	}
	text := func(name, def, src, reason, baseline string) capRow {
		return linuxRow("os", name, "text", "", "", "", def, "", cost, src, reason, baseline)
	}
	mode := ParamSpec{Name: "mode", Type: ParamString, Required: true, Limit: strings.Join(cpuModes, "、")}
	uname := "`uname(2)`"
	return []capRow{
		counter("cpu_ticks", "ticks", "`mode` 模式累計的 CPU 時間，單位 USER_HZ（通常 1/100 秒）；total 為 user～steal 八項和（guest 已含在 user、nice）",
			rebootReset+"；CPU 離線時首列累計值可能下降", "`/proc/stat` 首列同名欄", mode),
		counter("interrupts", "1", "開機以來的中斷總數", rebootReset, "`/proc/stat` 的 `intr` 首欄"),
		counter("context_switches", "1", "開機以來的 context switch 總數", rebootReset, "`/proc/stat` 的 `ctxt`"),
		gauge("fd_open", "1", "全系統已配置的檔案描述符數", "`/proc/sys/fs/file-nr` 第 1 欄", reasonProc, "`/proc/sys/fs/file-nr` 第 1 欄；"+baseDynamic),
		gauge("fd_max", "1", "全系統可配置的檔案描述符上限", "`/proc/sys/fs/file-max`", reasonProc, "同源讀值；相等"),
		gauge("swap_total_bytes", "bytes", "已啟用 swap 的總容量，未啟用為 0", "`/proc/meminfo` SwapTotal", reasonProc, "`free -b` Swap total；相等"),
		gauge("swap_free_bytes", "bytes", "尚未使用的 swap 空間", "`/proc/meminfo` SwapFree", reasonProc, "`free -b` Swap free；"+baseDynamic),
		gauge("cpu_count", "1", "目前上線的邏輯 CPU 數", "`/sys/devices/system/cpu/online` 各區間 CPU 數和", reasonSys, "`getconf _NPROCESSORS_ONLN`；相等"),
		text("os_release", "發行版全名（PRETTY_NAME，已去引號與跳脫）",
			"`/etc/os-release` 的 PRETTY_NAME；無此檔改讀 `/usr/lib/os-release`", "取自 `/etc/os-release`，macOS 無此檔",
			"`. /etc/os-release && echo \"$PRETTY_NAME\"`；相等"),
		text("uname", "核心名稱、主機名、核心版本、建置資訊、硬體架構五欄（uname 的 sysname～machine）以空白串接", uname+" 五欄", reasonLinux, "`uname -snrvm`；相等"),
		text("arch", "硬體架構名稱，如 `x86_64`、`aarch64`", uname+" machine", reasonLinux, "`uname -m`；相等"),
		text("hostname", "核心回報的主機名（uname 的 nodename）", uname+" nodename", reasonLinux, "`uname -n`；相等"),
	}
}

// process 模組：依程序名判斷存活，及程序數與上限；程序總數與執行中數取自同一次掃描
func catalogProcess() []CatalogEntry {
	r := map[string]capRow{}
	for _, row := range processRows() {
		r[row.Name] = row
	}
	return append(entries(r["alive"], r["max"]),
		multi("process", "counts", "程序總數與其中執行中者，取自同一次程序表掃描", "掃描全部程序", nil,
			r["count"].field("count", "程序數"), r["running_count"].field("running_count", "執行中程序數")))
}

// processRows 是 process 模組各量的單值列
func processRows() []capRow {
	count := func(name, def, src, baseline string) capRow {
		return linuxRow("process", name, "number", "gauge", "1", "instant", def, "", "掃描全部程序", src, reasonProc,
			baseline+"；"+baseDynamic)
	}
	return []capRow{{
		Module: "process", Name: "alive",
		Params:     []ParamSpec{{Name: "name", Type: ParamString, Required: true, Limit: "1～15 bytes，完全相符"}},
		ValueType:  "bool",
		Definition: "真＝至少一個非 zombie 程序的程序名等於 `name`",
		SideEffect: "無", Cost: "掃描全部程序",
		Linux:    PlatformSupport{LevelSupported, "`/proc/<pid>/comm`、`stat` 狀態欄"},
		Darwin:   PlatformSupport{LevelSupported, "sysctl `kern.proc.all`（`p_comm`、`p_stat`）"},
		Baseline: "`pgrep -x <name>` 的 exit code",
	},
		count("count", "程序數，含 zombie", "`/proc` 下數字目錄數", "`ls -d /proc/[0-9]*` 計數"),
		count("running_count", "狀態為 R（執行中或可執行）的程序數", "`/proc/<pid>/stat` 狀態欄為 R 者", "`ps -eo stat=` 中 R 開頭者計數"),
		linuxRow("process", "max", "number", "gauge", "1", "instant", "程序 ID 的上限值，約等於可同時存在的程序數上限", "", "讀一個檔",
			"`/proc/sys/kernel/pid_max`", reasonProc, "同源讀值；相等"),
	}
}

// network 模組：TCP 連線可達性
func catalogNetwork() []capRow {
	src := PlatformSupport{LevelSupported, "對 `host:port` 發起 TCP 連線"}
	return []capRow{{
		Module: "network", Name: "tcp_connect",
		Params: []ParamSpec{
			{Name: "host", Type: ParamString, Required: true},
			{Name: "port", Type: ParamInt, Required: true, Limit: "1～65535"},
			{Name: "connect_timeout_ms", Type: ParamInt, Default: "3000", Limit: "應小於項目逾時，否則連不上會記成逾時而不是假"},
		},
		ValueType: "bool",
		Definition: "真＝三向交握完成；假＝被拒、被重設、不可達或超過 `connect_timeout_ms`；" +
			"只代表從收集器主機連得上，不代表外部入口可用",
		SideEffect: "目標端留連線紀錄，可能觸發連線封鎖規則", Cost: "一次交握",
		Linux: src, Darwin: src,
		Baseline: "`nc -z -w <秒> host port`",
	}}
}

// http 模組：對 url 送一次 GET，同一份回應取狀態碼、關鍵字與具名 JSON 欄
func catalogHTTP() []CatalogEntry {
	src := PlatformSupport{LevelSupported, "`url` 的 GET 回應"}
	field := func(name, title, vt, kind, unit, window, def, baseline string) FieldSpec {
		return FieldSpec{Name: name, Title: title, Definition: def, ValueType: vt, Kind: kind, Unit: unit, Window: window,
			Linux: src, Darwin: src, Baseline: baseline}
	}
	status := field("status_code", "HTTP 狀態碼", "number", "gauge", "1", "instant", "第一個回應的狀態碼；取得回應即有值",
		"`curl -s -o /dev/null -w '%{http_code}' <url>`（不加 `-L`）")
	body := field("body_contains", "本文含關鍵字", "bool", "", "", "",
		"真＝回應本文（任何狀態碼）含 `keyword` 位元組序列，區分大小寫", "`curl -s <url> | grep -F -q <keyword>`")
	body.Requires = "keyword"
	jsonField := field("", "JSON 欄位", ItemDeclared, ItemDeclared, ItemDeclared, ItemDeclared,
		"`pointer` 指到的值；欄名為鍵，`value_type` 由各鍵自填，為 number 時 `kind`、`unit` 必填、`window` 選填，其他型別三者不適用",
		"`curl -s <url> | jq` 取同一路徑")
	jsonField.Expand = "json_fields"
	return []CatalogEntry{{
		Module: "http", Name: "response",
		Definition: "對 `url` 送一次 GET，取狀態碼，並依參數檢查本文關鍵字與取 JSON 欄",
		Params: []ParamSpec{
			{Name: "url", Type: ParamString, Required: true, Limit: "http 或 https，不得含帳密"},
			{Name: "headers", Type: ParamStringMap, Limit: "值可為 secret 引用"},
			{Name: "ca_file", Type: ParamString, Path: true},
			{Name: "tls_skip_verify", Type: ParamBool, Default: "false"},
			{Name: "keyword", Type: ParamString, Limit: "非空；給了才有 `body_contains` 欄"},
			{Name: "json_fields", Type: ParamTable, Limit: "鍵為欄位名（`^[a-z][a-z0-9_]{0,31}$`，不得為 `status_code`、`body_contains`）；" +
				"值為 `{pointer, value_type, kind, unit, window}`，`pointer` 為 RFC 6901"},
		},
		SideEffect: "目標端留存取紀錄；有副作用的端點不得設為目標",
		Cost:       "每次一個 GET，不跟隨重導向、不走 proxy；每次重新連線與 TLS 交握，本文最多讀 1 MiB",
		Fields:     []FieldSpec{status, body, jsonField},
	}}
}

// nifi 模組：經 NiFi REST API 取 process group 狀態與 repository 用量；同一回應的量合成一個多欄能力
func catalogNiFi() []CatalogEntry {
	r := map[string]capRow{}
	for _, row := range nifiRows() {
		r[row.Name] = row
	}
	const merged = "；叢集時為 NiFi 合併後的值，合併方式未驗證"
	pg := multi("nifi", "pg_status", "NiFi 回報該 PG 的元件狀態計數與佇列量"+merged, r["pg_running_count"].Cost, r["pg_running_count"].Params,
		r["pg_running_count"].field("running_count", "PG 執行中元件數"),
		r["pg_stopped_count"].field("stopped_count", "PG 停止元件數"),
		r["pg_invalid_count"].field("invalid_count", "PG 無效元件數"),
		r["pg_disabled_count"].field("disabled_count", "PG 停用元件數"),
		r["pg_queued_count"].field("queued_count", "PG 佇列 FlowFile 數"),
		r["pg_queued_bytes"].field("queued_bytes", "PG 佇列資料量"))
	repo := multi("nifi", "repo_usage", "`repository` 所在儲存空間的已用量、剩餘量與總容量"+merged, r["repo_used_bytes"].Cost,
		r["repo_used_bytes"].Params,
		r["repo_used_bytes"].field("used_bytes", "Repository 已用空間"),
		r["repo_free_bytes"].field("free_bytes", "Repository 可用空間"),
		r["repo_total_bytes"].field("total_bytes", "Repository 總容量"))
	pg.SideEffect, repo.SideEffect = r["pg_running_count"].SideEffect, r["repo_used_bytes"].SideEffect
	return []CatalogEntry{pg, repo}
}

// nifiRows 是 nifi 模組各量的單值列
func nifiRows() []capRow {
	common := []ParamSpec{
		{Name: "base_url", Type: ParamString, Required: true},
		{Name: "username", Type: ParamString},
		{Name: "password", Type: ParamString, Limit: "有 `username` 時必填", Secret: true},
		{Name: "ca_file", Type: ParamString, Path: true},
		{Name: "tls_skip_verify", Type: ParamBool, Default: "false"},
	}
	pgID := ParamSpec{Name: "pg_id", Type: ParamString, Required: true, Limit: "UUID"}
	repoParams := []ParamSpec{
		{Name: "repository", Type: ParamString, Required: true, Limit: "flowfile、content、provenance"},
		{Name: "identifier", Type: ParamString},
	}
	sideEffect := "有帳號時取 token 會在 NiFi 留登入紀錄；其餘只送 GET"
	// row 建一列 nifi number gauge；src 為兩平台共用的 API 資料源
	row := func(name, unit string, extra []ParamSpec, def, src, cost, baseline string) capRow {
		s := PlatformSupport{LevelSupported, src}
		return capRow{
			Module: "nifi", Name: name, Params: append(append([]ParamSpec{}, common...), extra...),
			ValueType: "number", Kind: "gauge", Unit: unit, Window: "instant",
			Definition: def + "；叢集時為 NiFi 合併後的值，合併方式未驗證",
			SideEffect: sideEffect, Cost: cost, Linux: s, Darwin: s, Baseline: baseline,
		}
	}
	pgCost := "每次一個 GET，token 常駐重用到 401 才重取；大型 PG 回應較大"
	pgBase := "該 PG 處理器全停時與 NiFi API 的 PG 狀態逐值相等"
	pg := func(name, unit, def, field string) capRow {
		return row(name, unit, []ParamSpec{pgID}, def,
			"`GET /nifi-api/process-groups/{id}` 的 `"+field+"`", pgCost, pgBase)
	}
	repoCost := "每次一個 GET，token 常駐重用到 401 才重取；system-diagnostics 回應較大"
	repoBase := "值落在呼叫前後兩次 system-diagnostics 讀值之間（含端點）"
	repo := func(name, def, field string) capRow {
		return row(name, "bytes", repoParams, def,
			"`GET /nifi-api/system-diagnostics` 的 `aggregateSnapshot.<repo>RepositoryStorageUsage` 之 `"+field+"`",
			repoCost, repoBase)
	}
	return []capRow{
		pg("pg_running_count", "1", "NiFi 回報該 PG 處於執行中的元件數", "runningCount"),
		pg("pg_stopped_count", "1", "NiFi 回報該 PG 已停止的元件數", "stoppedCount"),
		pg("pg_invalid_count", "1", "NiFi 回報該 PG 設定無效、無法啟動的元件數", "invalidCount"),
		pg("pg_disabled_count", "1", "NiFi 回報該 PG 已停用的元件數", "disabledCount"),
		pg("pg_queued_count", "1", "該 PG 各連線佇列中等待處理的 FlowFile 數", "status.aggregateSnapshot.flowFilesQueued"),
		pg("pg_queued_bytes", "bytes", "該 PG 各連線佇列中 FlowFile 的總位元組數", "status.aggregateSnapshot.bytesQueued"),
		repo("repo_used_bytes", "`repository` 所在儲存空間的已用量", "usedSpaceBytes"),
		repo("repo_free_bytes", "`repository` 所在儲存空間的剩餘量", "freeSpaceBytes"),
		repo("repo_total_bytes", "`repository` 所在儲存空間的總容量", "totalSpaceBytes"),
	}
}

// file 模組：檔案內容校驗
func catalogFile() []capRow {
	src := PlatformSupport{LevelSupported, "讀取檔案內容"}
	return []capRow{{
		Module: "file", Name: "sha256",
		Params:     []ParamSpec{{Name: "path", Type: ParamString, Required: true, Limit: "絕對路徑，跟隨 symlink；只收一般檔"}},
		ValueType:  "text",
		Definition: "檔案內容的 SHA-256，64 字元小寫 hex",
		SideEffect: "無",
		Cost:       "每次讀完整個檔案；大檔要調高 `timeout_seconds` 或拉長週期",
		Linux:      src, Darwin: src,
		Baseline: "`sha256sum <path>` 第一欄；相等",
	}}
}

// catalogOSInstance：逐實例的檔案系統、區塊裝置與網卡細項（D02-IF03），只支援 Linux；path、netReset 沿用既有 disk_*、net_*
func catalogOSInstance(path ParamSpec, netReset string) []capRow {
	device := ParamSpec{Name: "device", Type: ParamString, Required: true, Limit: "`/sys/block` 下的名稱，不得含 `/`"}
	iface := ParamSpec{Name: "interface", Type: ParamString, Required: true, Limit: "介面名"}
	const (
		costFile = "讀一個檔或一次 syscall"
		blkSrc   = "`/sys/block/<device>/stat` 第 "
		sysNet   = "`/sys/class/net/<interface>/"
	)
	blkReset := "主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；裝置移除後重建；中央見數值下降時視為重設"
	statfs := func(name, vt, kind, unit, def, src, baseline string) capRow {
		window := ""
		if vt == "number" {
			window = "instant"
		}
		return linuxRow("os", name, vt, kind, unit, window, def, "", costFile, "`statfs(2)` "+src, reasonLinux, baseline, path)
	}
	blk := func(name, unit, def, col, reset string) capRow {
		src := blkSrc + col + " 欄"
		return linuxRow("os", name, "number", "counter", unit, "since_counter_reset", def, reset, costFile, src, reasonSys,
			"呼叫前後各讀一次 "+src+"，值落在兩者之間（含端點）", device)
	}
	timeReset := blkReset + "；部分核心以 32 位元輸出，滿 2^32 ms 繞回"
	netAttr := func(name, vt, kind, unit, def string, l PlatformSupport) capRow {
		window := ""
		if vt == "number" {
			window = "instant"
		}
		e := linuxRow("os", name, vt, kind, unit, window, def, "", costFile, "", reasonSys, "同源讀值；相等", iface)
		e.Linux = l
		return e
	}
	dropped := func(name, def, col string) capRow {
		src := "`/proc/net/dev` 冒號後第 " + col + " 欄"
		return linuxRow("os", name, "number", "counter", "packets", "since_counter_reset", def, netReset, "讀一張介面表", src,
			reasonLinux, "呼叫前後各讀一次 "+src+"，值落在兩者之間（含端點）", iface)
	}
	sup := func(src string) PlatformSupport { return PlatformSupport{LevelSupported, src} }
	return []capRow{
		statfs("disk_used_bytes", "number", "gauge", "bytes", "已使用的空間（總區塊減全部空閒區塊）", "（f_blocks − f_bfree）× f_frsize", "`df -B1 <path>` Used；差 ≤ 總量 1%"),
		statfs("disk_inodes_total", "number", "gauge", "1", "檔案系統的 inode 總數；inode 數不固定的檔案系統（如 btrfs）為 0", "f_files", "`df -i <path>` Inodes；相等"),
		statfs("disk_inodes_free", "number", "gauge", "1", "尚未使用的 inode 數", "f_ffree", "`df -i <path>` IFree；"+baseDynamic),
		statfs("disk_readonly", "bool", "", "", "真＝所在檔案系統以唯讀掛載", "f_flags 含 ST_RDONLY",
			"`findmnt -T <path> -no OPTIONS` 首項為 `ro` 時為真；相等"),
		blk("blk_reads", "1", "完成的讀取次數", "1", blkReset),
		blk("blk_writes", "1", "完成的寫入次數", "5", blkReset),
		blk("blk_read_bytes", "bytes", "讀取 sector 數 × 512", "3", blkReset),
		blk("blk_write_bytes", "bytes", "寫入 sector 數 × 512", "7", blkReset),
		blk("blk_read_time_ms", "ms", "讀取累計耗時", "4", timeReset),
		blk("blk_write_time_ms", "ms", "寫入累計耗時", "8", timeReset),
		blk("blk_io_time_ms", "ms", "裝置忙碌累計時間", "10", timeReset),
		blk("blk_weighted_io_time_ms", "ms", "各 I/O 等待時間加權累計", "11", timeReset),
		dropped("net_rx_dropped", "接收時被核心丟棄的封包數", "4"),
		dropped("net_tx_dropped", "傳送時被丟棄的封包數", "12"),
		netAttr("net_operstate", "text", "", "", "核心回報的介面狀態，如 `up`、`down`、`unknown`",
			sup(sysNet+"operstate`")),
		netAttr("net_speed_mbps", "number", "gauge", "Mbit/s", "驅動回報的連線速率",
			PlatformSupport{LevelConditional, sysNet + "speed` 可讀且非負時取該值，否則 `unsupported`（摘要「速率未知」）"}),
		netAttr("net_type", "number", "gauge", "1", "介面的硬體類型，為 ARPHRD 代碼，如 1 為 Ethernet", sup(sysNet+"type`")),
	}
}

// catalogOSDiscovery：列出實例（D02-IF05），只支援 Linux；排除規則（D02-FL03）寫在 README os 表後
func catalogOSDiscovery() []capRow {
	row := func(name, what, elem string, l PlatformSupport, reason, cost string) capRow {
		e := linuxRow("os", name, "json", "", "", "", what+"；依第一欄排序的 JSON 陣列，元素 "+elem+"，無實例為 `[]`；已套預設排除", "", cost,
			"", reason, "同源依預設排除規則篩選後集合相等")
		e.Linux = l
		return e
	}
	sup := func(src string) PlatformSupport { return PlatformSupport{LevelSupported, src} }
	return []capRow{
		row("discover_mounts", "可量測的掛載點清單", "`{\"path\",\"fstype\"}`",
			PlatformSupport{LevelConditional, "`/proc/self/mountinfo`，以 statx 的 mount ID 濾掉被遮蔽者；核心不支援 `STATX_MNT_ID`（5.8 以前）時 `unsupported`"},
			reasonProc, "讀一個檔，每個候選掛載點一次 statx"),
		row("discover_interfaces", "可量測的網卡清單", "`{\"interface\"}`", sup("`/proc/net/dev`，留 `/sys/class/net/<名稱>/device` 存在者"),
			reasonProc, "讀一個檔，每個介面一次 lstat"),
		row("discover_block_devices", "可量測的區塊裝置清單", "`{\"device\"}`", sup("`/sys/block`（整顆裝置，不含分割區）"),
			reasonSys, "讀一個目錄"),
	}
}
