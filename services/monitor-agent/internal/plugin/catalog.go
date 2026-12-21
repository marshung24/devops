package plugin

// 模組能力目錄（D01-IF08）：內建模組能力的唯一來源。Config 層據以驗證與補齊有效定義，
// README〈模組〉由同一份內容整理並以 TestReadmeCatalog 對帳；此處只有唯讀資料與查詢，不含取樣邏輯。

// ItemDeclared 是語意欄的值，表示該欄由項目宣告、目錄不給固定值
const ItemDeclared = "item"

// 參數型別
const (
	ParamString    = "string"
	ParamInt       = "int"
	ParamBool      = "bool"
	ParamStringMap = "string map"
)

// SupportLevel 是能力在某平台的支援程度
type SupportLevel string

const (
	LevelSupported   SupportLevel = "supported"
	LevelUnsupported SupportLevel = "unsupported"
	LevelConditional SupportLevel = "conditional" // 條件不成立時執行結果為 unsupported
)

// PlatformSupport 是單一平台的支援程度與取值來源；LevelConditional 時 Source 一併寫出條件
type PlatformSupport struct {
	Level  SupportLevel
	Source string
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

// CatalogEntry 是目錄的一列。ValueType、Kind、Unit、Window 為結構化語意欄，
// 值為固定值、ItemDeclared，或空字串（不適用）；Kind、Unit、Window 只在 number 或 ItemDeclared 時有值。
type CatalogEntry struct {
	Module      string
	Name        string // 能力名，不含模組前綴
	Params      []ParamSpec
	ValueType   string // bool、number、text、json 或 ItemDeclared
	Kind        string // gauge、counter 或 ItemDeclared
	Unit        string
	Window      string // instant、since_previous_sample、moving_average:<秒>、since_counter_reset 或 ItemDeclared
	Definition  string // 值語意補充說明
	ResetSource string // 只 counter 有
	SideEffect  string // 對目標或主機的影響
	Cost        string // 每次呼叫的開銷
	Linux       PlatformSupport
	Darwin      PlatformSupport // macOS arm64
	Baseline    string          // 與系統指令或管理介面對照的方法與容差
}

// FullName 回傳 <module>.<capability>
func (c CatalogEntry) FullName() string { return c.Module + "." + c.Name }

// Catalog 回傳全部能力，依模組與規格列序；每次呼叫產生新副本，呼叫端修改不影響目錄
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

// buildCatalog 組出整份目錄；以函式回傳新切片，避免暴露可變的套件層級變數
func buildCatalog() []CatalogEntry {
	var cs []CatalogEntry
	cs = append(cs, catalogOS()...)
	cs = append(cs, catalogProcess()...)
	cs = append(cs, catalogNetwork()...)
	cs = append(cs, catalogHTTP()...)
	cs = append(cs, catalogNiFi()...)
	cs = append(cs, catalogFile()...)
	return cs
}

// os 模組：主機 CPU、記憶體、磁碟、負載、開機時間與網卡計數
func catalogOS() []CatalogEntry {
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
	gauge := func(name, unit, window, def string, l, d PlatformSupport, baseline string, params ...ParamSpec) CatalogEntry {
		return CatalogEntry{
			Module: "os", Name: name, Params: params,
			ValueType: "number", Kind: "gauge", Unit: unit, Window: window, Definition: def,
			SideEffect: osSideEffect, Cost: osCostSingle, Linux: l, Darwin: d, Baseline: baseline,
		}
	}
	// netCounter 建一列 net_* counter，資料源與比對基準共用
	netCounter := func(name, unit string) CatalogEntry {
		l, d := both("`/proc/net/dev`", "sysctl `NET_RT_IFLIST2`（`if_data64`）")
		return CatalogEntry{
			Module: "os", Name: name,
			Params:    []ParamSpec{{Name: "interface", Type: ParamString, Required: true, Limit: "介面名"}},
			ValueType: "number", Kind: "counter", Unit: unit, Window: "since_counter_reset",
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

	return []CatalogEntry{
		gauge("cpu_usage", "%", "since_previous_sample", "0～100；首次記 `no_baseline`", cpuL, cpuD,
			"Linux `vmstat <N> 2` 次列 100−id−wa；macOS `top -l 2 -s <N> -n 0` 次份 user＋sys；同窗口 ±5 百分點"),
		gauge("mem_total_bytes", "bytes", "instant", "", memL, memD, "`free -b`、`sysctl -n hw.memsize`；相等"),
		gauge("mem_available_bytes", "bytes", "instant", "", memAvail, memAvailMac, memAvailBase),
		gauge("mem_used_percent", "%", "instant", "", memAvail, memAvailMac, memAvailBase),
		gauge("disk_total_bytes", "bytes", "instant", "", diskL, diskD, diskBase, path),
		gauge("disk_free_bytes", "bytes", "instant", "", diskL, diskD, diskBase, path),
		gauge("disk_used_percent", "%", "instant", "", diskL, diskD, diskBase, path),
		gauge("load_1m", "1", "moving_average:60", "核心指數移動平均", loadL, loadD, loadBase),
		gauge("load_5m", "1", "moving_average:300", "核心指數移動平均", loadL, loadD, loadBase),
		gauge("load_15m", "1", "moving_average:900", "核心指數移動平均", loadL, loadD, loadBase),
		gauge("uptime_seconds", "s", "instant", "", upL, upD, "同源指令；±2 s"),
		netCounter("net_rx_bytes", "bytes"),
		netCounter("net_tx_bytes", "bytes"),
		netCounter("net_rx_packets", "packets"),
		netCounter("net_tx_packets", "packets"),
		netCounter("net_rx_errors", "packets"),
		netCounter("net_tx_errors", "packets"),
	}
}

// process 模組：依程序名判斷存活
func catalogProcess() []CatalogEntry {
	return []CatalogEntry{{
		Module: "process", Name: "alive",
		Params:     []ParamSpec{{Name: "name", Type: ParamString, Required: true, Limit: "1～15 bytes，完全相符"}},
		ValueType:  "bool",
		Definition: "真＝至少一個非 zombie 程序的程序名等於 `name`",
		SideEffect: "無", Cost: "掃描全部程序",
		Linux:    PlatformSupport{LevelSupported, "`/proc/<pid>/comm`、`stat` 狀態欄"},
		Darwin:   PlatformSupport{LevelSupported, "sysctl `kern.proc.all`（`p_comm`、`p_stat`）"},
		Baseline: "`pgrep -x <name>` 的 exit code",
	}}
}

// network 模組：TCP 連線可達性
func catalogNetwork() []CatalogEntry {
	src := PlatformSupport{LevelSupported, "對 `host:port` 發起 TCP 連線"}
	return []CatalogEntry{{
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

// http 模組：對 url 送一次 GET 取狀態碼、關鍵字或 JSON 值
func catalogHTTP() []CatalogEntry {
	common := []ParamSpec{
		{Name: "url", Type: ParamString, Required: true, Limit: "http 或 https，不得含帳密"},
		{Name: "headers", Type: ParamStringMap, Limit: "值可為 secret 引用"},
		{Name: "ca_file", Type: ParamString, Path: true},
		{Name: "tls_skip_verify", Type: ParamBool, Default: "false"},
	}
	src := PlatformSupport{LevelSupported, "`url` 的 GET 回應"}
	// row 建一列 http 能力；共同參數在前、專屬參數在後
	row := func(name string, extra []ParamSpec, vt, kind, unit, window, def, baseline string) CatalogEntry {
		return CatalogEntry{
			Module: "http", Name: name, Params: append(append([]ParamSpec{}, common...), extra...),
			ValueType: vt, Kind: kind, Unit: unit, Window: window, Definition: def,
			SideEffect: "目標端留存取紀錄；有副作用的端點不得設為目標",
			Cost:       "每次一個 GET，不跟隨重導向、不走 proxy；每次重新連線與 TLS 交握，本文最多讀 1 MiB",
			Linux:      src, Darwin: src, Baseline: baseline,
		}
	}
	return []CatalogEntry{
		row("status_code", nil, "number", "gauge", "1", "instant", "第一個回應的狀態碼",
			"`curl -s -o /dev/null -w '%{http_code}' <url>`（不加 `-L`）"),
		row("body_contains", []ParamSpec{{Name: "keyword", Type: ParamString, Required: true, Limit: "非空"}}, "bool", "", "", "",
			"真＝回應本文（任何狀態碼）含 `keyword` 位元組序列，區分大小寫", "`curl -s <url> | grep -F -q <keyword>`"),
		row("json_value", []ParamSpec{{Name: "json_pointer", Type: ParamString, Required: true, Limit: "RFC 6901"}},
			ItemDeclared, ItemDeclared, ItemDeclared, ItemDeclared,
			"`json_pointer` 指到的值；`value_type` 由項目宣告，宣告為 number 時 `kind`、`unit`、`window` 也由項目宣告，其他型別三者不適用",
			"`curl -s <url> | jq` 取同一路徑"),
	}
}

// nifi 模組：經 NiFi REST API 取 process group 狀態與 repository 用量
func catalogNiFi() []CatalogEntry {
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
	row := func(name, unit string, extra []ParamSpec, def, src, cost, baseline string) CatalogEntry {
		s := PlatformSupport{LevelSupported, src}
		return CatalogEntry{
			Module: "nifi", Name: name, Params: append(append([]ParamSpec{}, common...), extra...),
			ValueType: "number", Kind: "gauge", Unit: unit, Window: "instant",
			Definition: def + "；叢集時為 NiFi 合併後的值，合併方式未驗證",
			SideEffect: sideEffect, Cost: cost, Linux: s, Darwin: s, Baseline: baseline,
		}
	}
	pgCost := "每次一個 GET，token 常駐重用到 401 才重取；大型 PG 回應較大"
	pgBase := "該 PG 處理器全停時與 NiFi API 的 PG 狀態逐值相等"
	pg := func(name, unit, field string) CatalogEntry {
		return row(name, unit, []ParamSpec{pgID}, "PG 的 "+field,
			"`GET /nifi-api/process-groups/{id}` 的 `"+field+"`", pgCost, pgBase)
	}
	repoCost := "每次一個 GET，token 常駐重用到 401 才重取；system-diagnostics 回應較大"
	repoBase := "值落在呼叫前後兩次 system-diagnostics 讀值之間（含端點）"
	repo := func(name, field string) CatalogEntry {
		return row(name, "bytes", repoParams, "`repository` 所指 repository 的 "+field,
			"`GET /nifi-api/system-diagnostics` 的 `aggregateSnapshot.<repo>RepositoryStorageUsage` 之 `"+field+"`",
			repoCost, repoBase)
	}
	return []CatalogEntry{
		pg("pg_running_count", "1", "runningCount"),
		pg("pg_stopped_count", "1", "stoppedCount"),
		pg("pg_invalid_count", "1", "invalidCount"),
		pg("pg_disabled_count", "1", "disabledCount"),
		pg("pg_queued_count", "1", "status.aggregateSnapshot.flowFilesQueued"),
		pg("pg_queued_bytes", "bytes", "status.aggregateSnapshot.bytesQueued"),
		repo("repo_used_bytes", "usedSpaceBytes"),
		repo("repo_free_bytes", "freeSpaceBytes"),
		repo("repo_total_bytes", "totalSpaceBytes"),
	}
}

// file 模組：檔案內容校驗
func catalogFile() []CatalogEntry {
	src := PlatformSupport{LevelSupported, "讀取檔案內容"}
	return []CatalogEntry{{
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
