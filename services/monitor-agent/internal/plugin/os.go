package plugin

// os 模組（D01-FL15）：平台無關的模組本體、參數驗證與共用計算式。
// 取樣來源依平台由 newOSSampler 提供（os_<平台>.go）；新平台只需實作 osSampler 並提供 newOSSampler。
// 百分比一律先乘 100 再除，只捨入一次。

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// os 模組 reason（D01-ERR04）；unsupported 為本模組對不支援結果採用的 reason
const (
	ReasonPathNotFound      = "path_not_found"
	ReasonInterfaceNotFound = "interface_not_found"
	ReasonDeviceNotFound    = "device_not_found"
	ReasonSourceUnreadable  = "source_unreadable"
	reasonUnsupported       = "unsupported"
)

func init() {
	builtins["os"] = Registration{
		New:      func(b *Baselines) Module { return newOSModule(newOSSampler(), b) },
		Validate: validateOS,
	}
}

// cpuSample 是一次 CPU 累計 ticks 取樣；IOWait 為 -1 表示平台無此分量
type cpuSample struct {
	Ticks        []uint64
	Idle, IOWait int // Ticks 中的索引
	Width        uint
}

// diskStat 是 statfs 結果；Blocks、Bfree、Bavail 以 Bsize 位元組為單位。Files、Ffree、ReadOnly 只有 Linux 取樣器填
type diskStat struct {
	Blocks, Bfree, Bavail, Bsize uint64
	Files, Ffree                 uint64
	ReadOnly                     bool
}

// netCounters 是單一介面的累計計數；RxDropped、TxDropped 只有 Linux 取樣器填
type netCounters struct {
	RxBytes, RxPackets, RxErrors, RxDropped uint64
	TxBytes, TxPackets, TxErrors, TxDropped uint64
}

// blkFields 是 /sys/block/<device>/stat 前 11 欄，索引從 0 起
type blkFields [11]uint64

// blkSector 是 /sys/block/*/stat 的 sector 單位，核心固定為 512 bytes
const blkSector = 512

// cpuModes 是 cpu_stats 的 ticks 欄名；前 10 項依 /proc/stat 首列欄序，total 為前 8 項和（guest 已含在 user、nice）
var cpuModes = []string{"user", "nice", "system", "idle", "iowait", "irq", "softirq", "steal", "guest", "guest_nice", "total"}

// procStat 是 /proc/stat 的累計計數：Ticks 依 cpuModes 前 10 項欄序
type procStat struct {
	Ticks      [10]uint64
	Intr, Ctxt uint64
}

// memInfo 是一次記憶體取樣；AvailErr、SwapErr 非 nil 時對應欄取不到，其餘欄照常
type memInfo struct {
	Total, Avail, SwapTotal, SwapFree uint64
	AvailErr, SwapErr                 error
}

// unameInfo 是 uname(2) 的五欄
type unameInfo struct {
	Sysname, Nodename, Release, Version, Machine string
}

// osSampler 是平台取樣器；每個方法讀一次資料源，一次 Collect 每個方法最多呼叫一次，可由測試注入替身。
// 錯誤以 osError 分類（unsupported、path_not_found、interface_not_found），未分類者視為 source_unreadable。
type osSampler interface {
	cpu() (cpuSample, error)
	memory() (memInfo, error) // Total 取不到時整次失敗
	disk(path string) (diskStat, error)
	loadavg() ([3]float64, error)
	uptime() (float64, error)
	netDev(iface string) (netCounters, error)

	// 以下只支援 Linux（D02-IF02）；其他平台嵌入 linuxOnlyMethods
	procStat() (procStat, error)
	fileHandles() (open, limit uint64, err error)
	cpuCount() (uint64, error)
	osRelease() (string, error)
	uname() (unameInfo, error)
	blockStat(device string) (blkFields, error)
	netAttr(iface, attr string) (string, error) // /sys/class/net/<iface>/<attr> 的內容，已去頭尾空白
	// 列出實例（D02-IF05）：已套預設排除（D02-FL03），順序不拘
	discoverMounts() ([]mountEntry, error)
	discoverInterfaces() ([]string, error)
	discoverBlockDevices() ([]string, error)
}

// mountEntry 是 discover_mounts 的元素；JSON 欄位名即量測能力的參數名
type mountEntry struct {
	Path   string `json:"path"`
	FSType string `json:"fstype"`
}

// msgLinuxOnly 是只支援 Linux 的欄在其他平台的 unsupported 訊息
const msgLinuxOnly = "本能力只支援 Linux"

// errLinuxOnly 是 Linux 限定方法在其他平台的結果；macOS 上註冊表已先擋下或覆寫，這裡只防其他平台
var errLinuxOnly = errUnsupported(msgLinuxOnly)

// linuxOnlyMethods 讓非 Linux 取樣器與測試替身以嵌入補齊 Linux 限定方法，一律回不支援
type linuxOnlyMethods struct{}

func (linuxOnlyMethods) procStat() (procStat, error)          { return procStat{}, errLinuxOnly }
func (linuxOnlyMethods) fileHandles() (uint64, uint64, error) { return 0, 0, errLinuxOnly }
func (linuxOnlyMethods) cpuCount() (uint64, error)            { return 0, errLinuxOnly }
func (linuxOnlyMethods) osRelease() (string, error)           { return "", errLinuxOnly }
func (linuxOnlyMethods) uname() (unameInfo, error)            { return unameInfo{}, errLinuxOnly }
func (linuxOnlyMethods) blockStat(string) (blkFields, error)  { return blkFields{}, errLinuxOnly }
func (linuxOnlyMethods) netAttr(string, string) (string, error) {
	return "", errLinuxOnly
}
func (linuxOnlyMethods) discoverMounts() ([]mountEntry, error)   { return nil, errLinuxOnly }
func (linuxOnlyMethods) discoverInterfaces() ([]string, error)   { return nil, errLinuxOnly }
func (linuxOnlyMethods) discoverBlockDevices() ([]string, error) { return nil, errLinuxOnly }

// osError 是取樣器回報的已分類失敗；msg 不含參數值
type osError struct {
	kind   Kind
	reason string
	msg    string
}

func (e *osError) Error() string { return e.reason + ": " + e.msg }

func errUnsupported(msg string) error  { return &osError{KindUnsupported, reasonUnsupported, msg} }
func errPathNotFound(msg string) error { return &osError{KindError, ReasonPathNotFound, msg} }
func errInterfaceNotFound() error {
	return &osError{KindError, ReasonInterfaceNotFound, "介面名不在介面表"}
}
func errDeviceNotFound() error {
	return &osError{KindError, ReasonDeviceNotFound, "裝置不在 /sys/block"}
}

// statfsError 分類 statfs(2) 失敗：路徑不存在、無權限或非目錄為 path_not_found，其餘為 source_unreadable
func statfsError(err error) error {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.ENOTDIR) {
		return errPathNotFound(err.Error())
	}
	return errors.New("statfs: " + err.Error())
}

// failFrom 把取樣錯誤轉成整次失敗的 Outcome
func failFrom(err error) Outcome {
	f := fieldFrom(err)
	return Outcome{Kind: f.Kind, Summary: f.Summary}
}

// fieldFrom 把取樣錯誤轉成未取得值的一欄：已分類者依其種類，其餘為 source_unreadable
func fieldFrom(err error) FieldResult {
	var oe *osError
	if errors.As(err, &oe) {
		return FieldFail(oe.kind, oe.reason, oe.msg)
	}
	return FieldFail(KindError, ReasonSourceUnreadable, err.Error())
}

// uintField、floatField 把取樣值轉成欄位字面：整數量 uint64 十進位，其餘 gauge 用 FormatFloat
func uintField(v uint64) FieldResult   { return FieldValue(strconv.FormatUint(v, 10)) }
func floatField(v float64) FieldResult { return FieldValue(strconv.FormatFloat(v, 'f', -1, 64)) }

// percentField 由計算式結果轉成一欄；計算失敗（分母為 0）記 source_unreadable
func percentField(v float64, err error) FieldResult {
	if err != nil {
		return fieldFrom(err)
	}
	return floatField(v)
}

// validateOS 先依目錄檢查，再檢查 path 為絕對路徑、interface 非空、device 非空且不含 /
func validateOS(capability string, params map[string]any) []ParamError {
	errs := checkCatalogParams("os", capability, params)
	if len(errs) > 0 {
		return errs
	}
	if s, ok := params["path"].(string); ok && !filepath.IsAbs(s) {
		errs = append(errs, ParamError{Param: "path", Reason: "須為絕對路徑"})
	}
	if s, ok := params["interface"].(string); ok && s == "" {
		errs = append(errs, ParamError{Param: "interface", Reason: "不得為空"})
	}
	if s, ok := params["device"].(string); ok && (s == "" || strings.Contains(s, "/")) {
		errs = append(errs, ParamError{Param: "device", Reason: "不得為空或含 /"})
	}
	return errs
}

// osModule 是 os 模組實例；無狀態資源，cpu_usage 的前次樣本存在 Baselines
type osModule struct {
	s    osSampler
	base *Baselines
}

func newOSModule(s osSampler, b *Baselines) *osModule { return &osModule{s: s, base: b} }

func (m *osModule) Close() {}

// Collect 依能力取樣並計算；參數已由 Validate 保證。多欄能力每個資料源只讀一次，欄位依目錄宣告
func (m *osModule) Collect(_ context.Context, req Request) Outcome {
	switch req.Capability {
	case "cpu_usage":
		cur, err := m.s.cpu()
		if err != nil {
			return failFrom(err)
		}
		return m.base.With(req, cur, func(prev, cur any) Outcome {
			return cpuUsage(prev.(cpuSample), cur.(cpuSample))
		})

	case "uptime_seconds":
		up, err := m.s.uptime()
		if err != nil {
			return failFrom(err)
		}
		return Value(strconv.FormatFloat(up, 'f', -1, 64))

	case "memory":
		mi, err := m.s.memory()
		if err != nil {
			return failFrom(err)
		}
		f := map[string]FieldResult{"total_bytes": uintField(mi.Total)}
		if mi.AvailErr != nil {
			f["available_bytes"], f["used_percent"] = fieldFrom(mi.AvailErr), fieldFrom(mi.AvailErr)
		} else {
			f["available_bytes"], f["used_percent"] = uintField(mi.Avail), percentField(memUsedPercent(mi.Total, mi.Avail))
		}
		if mi.SwapErr != nil {
			f["swap_total_bytes"], f["swap_free_bytes"] = fieldFrom(mi.SwapErr), fieldFrom(mi.SwapErr)
		} else {
			f["swap_total_bytes"], f["swap_free_bytes"] = uintField(mi.SwapTotal), uintField(mi.SwapFree)
		}
		return Fields(f)

	case "filesystem":
		path, _ := req.Params["path"].(string)
		st, err := m.s.disk(path)
		if err != nil {
			return failFrom(err)
		}
		return Fields(map[string]FieldResult{
			"total_bytes": uintField(st.Blocks * st.Bsize), "free_bytes": uintField(st.Bavail * st.Bsize),
			"used_bytes": uintField((st.Blocks - st.Bfree) * st.Bsize), "used_percent": percentField(diskUsedPercent(st)),
			"inodes_total": uintField(st.Files), "inodes_free": uintField(st.Ffree),
			"readonly": FieldValue(strconv.FormatBool(st.ReadOnly)),
		})

	case "load":
		l, err := m.s.loadavg()
		if err != nil {
			return failFrom(err)
		}
		return Fields(map[string]FieldResult{"load_1m": floatField(l[0]), "load_5m": floatField(l[1]), "load_15m": floatField(l[2])})

	case "net_stats":
		iface, _ := req.Params["interface"].(string)
		c, err := m.s.netDev(iface)
		if err != nil {
			return failFrom(err)
		}
		return Fields(map[string]FieldResult{
			"rx_bytes": uintField(c.RxBytes), "tx_bytes": uintField(c.TxBytes),
			"rx_packets": uintField(c.RxPackets), "tx_packets": uintField(c.TxPackets),
			"rx_errors": uintField(c.RxErrors), "tx_errors": uintField(c.TxErrors),
			"rx_dropped": uintField(c.RxDropped), "tx_dropped": uintField(c.TxDropped),
		})
	}
	if out, ok := m.collectHost(req); ok {
		return out
	}
	if out, ok := m.collectInstance(req); ok {
		return out
	}
	if out, ok := m.collectDiscovery(req); ok {
		return out
	}
	return Fail(KindError, ReasonUnknownCapability, "os 模組無此能力")
}

// collectDiscovery 列出實例（D02-IF05）：值為依第一欄排序的 JSON 陣列，無實例為 []；不屬這組能力時 ok 為 false
func (m *osModule) collectDiscovery(req Request) (out Outcome, ok bool) {
	var list any
	var err error
	switch req.Capability {
	case "discover_mounts":
		var ms []mountEntry
		ms, err = m.s.discoverMounts()
		slices.SortFunc(ms, func(a, b mountEntry) int { return strings.Compare(a.Path, b.Path) })
		list = ms
	case "discover_interfaces":
		list, err = namedList("interface", m.s.discoverInterfaces)
	case "discover_block_devices":
		list, err = namedList("device", m.s.discoverBlockDevices)
	default:
		return Outcome{}, false
	}
	if err != nil {
		return failFrom(err), true
	}
	b, err := json.Marshal(list)
	if err != nil {
		return failFrom(err), true
	}
	if string(b) == "null" {
		b = []byte("[]")
	}
	return Value(string(b)), true
}

// namedList 把名稱清單排序後轉成 [{"<key>": 名稱}, ...]
func namedList(key string, src func() ([]string, error)) ([]map[string]string, error) {
	names, err := src()
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	out := make([]map[string]string, 0, len(names))
	for _, n := range names {
		out = append(out, map[string]string{key: n})
	}
	return out, nil
}

// collectInstance 取逐實例的區塊裝置與網卡屬性（D02-IF03）；不屬這組能力時 ok 為 false
func (m *osModule) collectInstance(req Request) (out Outcome, ok bool) {
	device, _ := req.Params["device"].(string)
	iface, _ := req.Params["interface"].(string)
	switch req.Capability {
	case "block_stats":
		f, err := m.s.blockStat(device)
		if err != nil {
			return failFrom(err), true
		}
		// 欄位（1 起算）：1 讀次數、3 讀 sector、4 讀 ms、5 寫次數、7 寫 sector、8 寫 ms、10 I/O ms、11 加權 I/O ms
		return Fields(map[string]FieldResult{
			"reads": uintField(f[0]), "writes": uintField(f[4]),
			"read_bytes": uintField(f[2] * blkSector), "write_bytes": uintField(f[6] * blkSector),
			"read_time_ms": uintField(f[3]), "write_time_ms": uintField(f[7]),
			"io_time_ms": uintField(f[9]), "weighted_io_time_ms": uintField(f[10]),
		}), true

	case "net_info":
		// 三個屬性檔各讀一次；介面不存在時整次失敗
		attrs := map[string]string{}
		errs := map[string]error{}
		for _, a := range []string{"operstate", "speed", "type"} {
			attrs[a], errs[a] = m.s.netAttr(iface, a)
			var oe *osError
			if errors.As(errs[a], &oe) && oe.reason == ReasonInterfaceNotFound {
				return failFrom(errs[a]), true
			}
		}
		f := map[string]FieldResult{"operstate": FieldValue(attrs["operstate"])}
		if errs["operstate"] != nil {
			f["operstate"] = fieldFrom(errs["operstate"])
		}
		// 條件：speed 可讀且非負；讀不到（如介面未連線）或負值為速率未知
		n, perr := strconv.ParseInt(attrs["speed"], 10, 64)
		var oe *osError
		switch {
		case errors.As(errs["speed"], &oe):
			f["speed_mbps"] = fieldFrom(errs["speed"])
		case errs["speed"] != nil || perr != nil || n < 0:
			f["speed_mbps"] = FieldFail(KindUnsupported, reasonUnsupported, "速率未知")
		default:
			f["speed_mbps"] = uintField(uint64(n))
		}
		t, terr := strconv.ParseUint(attrs["type"], 10, 32)
		switch {
		case errs["type"] != nil:
			f["type"] = fieldFrom(errs["type"])
		case terr != nil:
			f["type"] = FieldFail(KindError, ReasonSourceUnreadable, "type 格式不符")
		default:
			f["type"] = uintField(t)
		}
		return Fields(f), true
	}
	return Outcome{}, false
}

// collectHost 取主機層計數與資訊（D02-IF02）；不屬這組能力時 ok 為 false
func (m *osModule) collectHost(req Request) (out Outcome, ok bool) {
	switch req.Capability {
	case "cpu_stats":
		st, err := m.s.procStat()
		if err != nil {
			return failFrom(err), true
		}
		f := map[string]FieldResult{"interrupts": uintField(st.Intr), "context_switches": uintField(st.Ctxt)}
		var total uint64
		for i, v := range st.Ticks {
			f[cpuModes[i]] = uintField(v)
			if i < 8 {
				total += v
			}
		}
		f["total"] = uintField(total)
		return Fields(f), true

	case "file_handles":
		open, limit, err := m.s.fileHandles()
		if err != nil {
			return failFrom(err), true
		}
		return Fields(map[string]FieldResult{"open": uintField(open), "max": uintField(limit)}), true

	case "cpu_count":
		n, err := m.s.cpuCount()
		if err != nil {
			return failFrom(err), true
		}
		return Value(strconv.FormatUint(n, 10)), true

	case "os_release":
		v, err := m.s.osRelease()
		if err != nil {
			return failFrom(err), true
		}
		return Value(v), true

	case "uname":
		un, err := m.s.uname()
		if err != nil {
			return failFrom(err), true
		}
		return Fields(map[string]FieldResult{
			"uname":    FieldValue(strings.Join([]string{un.Sysname, un.Nodename, un.Release, un.Version, un.Machine}, " ")),
			"arch":     FieldValue(un.Machine),
			"hostname": FieldValue(un.Nodename),
		}), true
	}
	return Outcome{}, false
}

// cpuUsage：各分量模 2^Width 相減，(總差 − idle − iowait) / 總差 × 100，夾在 0～100。
// 總差為 0，或 64 位元分量下降（Linux CPU 離線使累計值下降）時視為計數不連續。
func cpuUsage(prev, cur cpuSample) Outcome {
	if len(prev.Ticks) != len(cur.Ticks) || prev.Width != cur.Width {
		return Fail(KindNoBaseline, "no_baseline", "計數不連續")
	}
	mask := ^uint64(0)
	if cur.Width < 64 {
		mask = 1<<cur.Width - 1
	}
	d := make([]uint64, len(cur.Ticks))
	var total uint64
	for k := range cur.Ticks {
		if cur.Width == 64 && cur.Ticks[k] < prev.Ticks[k] {
			return Fail(KindNoBaseline, "no_baseline", "計數不連續")
		}
		d[k] = (cur.Ticks[k] - prev.Ticks[k]) & mask
		total += d[k]
	}
	if total == 0 {
		return Fail(KindNoBaseline, "no_baseline", "計數不連續")
	}
	idle := d[cur.Idle]
	if cur.IOWait >= 0 {
		idle += d[cur.IOWait]
	}
	pct := (float64(total) - float64(idle)) * 100 / float64(total)
	return Value(strconv.FormatFloat(min(max(pct, 0), 100), 'f', -1, 64))
}

// memUsedPercent = (total − available) / total × 100；total 為 0 視為來源格式不符
func memUsedPercent(total, avail uint64) (float64, error) {
	if total == 0 {
		return 0, errors.New("記憶體總量為 0")
	}
	return (float64(total) - float64(avail)) * 100 / float64(total), nil
}

// diskUsedPercent = used / (used + free) × 100，同 df：used 為已用、free 為非特權可用（不含 root 保留區）
func diskUsedPercent(st diskStat) (float64, error) {
	used := (float64(st.Blocks) - float64(st.Bfree)) * float64(st.Bsize)
	free := float64(st.Bavail) * float64(st.Bsize)
	if used+free == 0 {
		return 0, errors.New("檔案系統容量為 0")
	}
	return used * 100 / (used + free), nil
}
