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

// cpuModes 是 cpu_ticks 的 mode 參數值；前 10 項依 /proc/stat 首列欄序，total 為前 8 項和（guest 已含在 user、nice）
var cpuModes = []string{"user", "nice", "system", "idle", "iowait", "irq", "softirq", "steal", "guest", "guest_nice", "total"}

// procStat 是 /proc/stat 的累計計數：Ticks 依 cpuModes 前 10 項欄序
type procStat struct {
	Ticks      [10]uint64
	Intr, Ctxt uint64
}

// unameInfo 是 uname(2) 的五欄
type unameInfo struct {
	Sysname, Nodename, Release, Version, Machine string
}

// osSampler 是平台取樣器；每個方法讀一次資料源，可由測試注入替身。
// 錯誤以 osError 分類（unsupported、path_not_found、interface_not_found），未分類者視為 source_unreadable。
type osSampler interface {
	cpu() (cpuSample, error)
	memTotal() (uint64, error)
	memAvailable() (total, avail uint64, err error)
	disk(path string) (diskStat, error)
	loadavg() ([3]float64, error)
	uptime() (float64, error)
	netDev(iface string) (netCounters, error)

	// 以下只支援 Linux（D02-IF02）；其他平台嵌入 linuxOnlyMethods
	procStat() (procStat, error)
	fileHandles() (open, limit uint64, err error)
	swap() (total, free uint64, err error)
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

// errLinuxOnly 是 Linux 限定方法在其他平台的結果；macOS 上註冊表已先擋下，這裡只防其他平台
var errLinuxOnly = errUnsupported("本能力只支援 Linux")

// linuxOnlyMethods 讓非 Linux 取樣器與測試替身以嵌入補齊 Linux 限定方法，一律回不支援
type linuxOnlyMethods struct{}

func (linuxOnlyMethods) procStat() (procStat, error)          { return procStat{}, errLinuxOnly }
func (linuxOnlyMethods) fileHandles() (uint64, uint64, error) { return 0, 0, errLinuxOnly }
func (linuxOnlyMethods) swap() (uint64, uint64, error)        { return 0, 0, errLinuxOnly }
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

// failFrom 把取樣錯誤轉成 Outcome
func failFrom(err error) Outcome {
	var oe *osError
	if errors.As(err, &oe) {
		return Fail(oe.kind, oe.reason, oe.msg)
	}
	return Fail(KindError, ReasonSourceUnreadable, err.Error())
}

// validateOS 先依目錄檢查，再檢查 path 為絕對路徑、interface 非空、device 非空且不含 /、mode 為已知模式
func validateOS(capability string, params map[string]any) []ParamError {
	errs := checkCatalogParams("os", capability, params)
	if len(errs) > 0 {
		return errs
	}
	if s, ok := params["mode"].(string); ok && !slices.Contains(cpuModes, s) {
		errs = append(errs, ParamError{Param: "mode", Reason: "須為 " + strings.Join(cpuModes, "、") + " 之一"})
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

// Collect 依能力取樣並計算；參數已由 Validate 保證。值字面依 D01-IF06：整數量 uint64 十進位，其餘 gauge 用 FormatFloat
func (m *osModule) Collect(_ context.Context, req Request) Outcome {
	name := req.Capability
	switch name {
	case "cpu_usage":
		cur, err := m.s.cpu()
		if err != nil {
			return failFrom(err)
		}
		return m.base.With(req, cur, func(prev, cur any) Outcome {
			return cpuUsage(prev.(cpuSample), cur.(cpuSample))
		})

	case "mem_total_bytes":
		total, err := m.s.memTotal()
		if err != nil {
			return failFrom(err)
		}
		return Value(strconv.FormatUint(total, 10))

	case "mem_available_bytes", "mem_used_percent":
		total, avail, err := m.s.memAvailable()
		if err != nil {
			return failFrom(err)
		}
		if name == "mem_available_bytes" {
			return Value(strconv.FormatUint(avail, 10))
		}
		pct, err := memUsedPercent(total, avail)
		if err != nil {
			return failFrom(err)
		}
		return Value(strconv.FormatFloat(pct, 'f', -1, 64))

	case "disk_total_bytes", "disk_free_bytes", "disk_used_percent":
		path, _ := req.Params["path"].(string)
		st, err := m.s.disk(path)
		if err != nil {
			return failFrom(err)
		}
		switch name {
		case "disk_total_bytes":
			return Value(strconv.FormatUint(st.Blocks*st.Bsize, 10))
		case "disk_free_bytes":
			return Value(strconv.FormatUint(st.Bavail*st.Bsize, 10))
		}
		pct, err := diskUsedPercent(st)
		if err != nil {
			return failFrom(err)
		}
		return Value(strconv.FormatFloat(pct, 'f', -1, 64))

	case "load_1m", "load_5m", "load_15m":
		l, err := m.s.loadavg()
		if err != nil {
			return failFrom(err)
		}
		i := map[string]int{"load_1m": 0, "load_5m": 1, "load_15m": 2}[name]
		return Value(strconv.FormatFloat(l[i], 'f', -1, 64))

	case "uptime_seconds":
		up, err := m.s.uptime()
		if err != nil {
			return failFrom(err)
		}
		return Value(strconv.FormatFloat(up, 'f', -1, 64))

	case "net_rx_bytes", "net_tx_bytes", "net_rx_packets", "net_tx_packets", "net_rx_errors", "net_tx_errors":
		iface, _ := req.Params["interface"].(string)
		c, err := m.s.netDev(iface)
		if err != nil {
			return failFrom(err)
		}
		v := map[string]uint64{
			"net_rx_bytes": c.RxBytes, "net_tx_bytes": c.TxBytes,
			"net_rx_packets": c.RxPackets, "net_tx_packets": c.TxPackets,
			"net_rx_errors": c.RxErrors, "net_tx_errors": c.TxErrors,
		}[name]
		return Value(strconv.FormatUint(v, 10))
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

// collectInstance 取逐實例的檔案系統、區塊裝置與網卡細項（D02-IF03）；不屬這組能力時 ok 為 false
func (m *osModule) collectInstance(req Request) (out Outcome, ok bool) {
	u := func(v uint64) Outcome { return Value(strconv.FormatUint(v, 10)) }
	path, _ := req.Params["path"].(string)
	device, _ := req.Params["device"].(string)
	iface, _ := req.Params["interface"].(string)
	switch name := req.Capability; name {
	case "disk_used_bytes", "disk_inodes_total", "disk_inodes_free", "disk_readonly":
		st, err := m.s.disk(path)
		if err != nil {
			return failFrom(err), true
		}
		switch name {
		case "disk_used_bytes":
			return u((st.Blocks - st.Bfree) * st.Bsize), true
		case "disk_inodes_total":
			return u(st.Files), true
		case "disk_inodes_free":
			return u(st.Ffree), true
		}
		return Value(strconv.FormatBool(st.ReadOnly)), true

	case "blk_reads", "blk_writes", "blk_read_bytes", "blk_write_bytes",
		"blk_read_time_ms", "blk_write_time_ms", "blk_io_time_ms", "blk_weighted_io_time_ms":
		f, err := m.s.blockStat(device)
		if err != nil {
			return failFrom(err), true
		}
		// 欄位（1 起算）：1 讀次數、3 讀 sector、4 讀 ms、5 寫次數、7 寫 sector、8 寫 ms、10 I/O ms、11 加權 I/O ms
		switch name {
		case "blk_read_bytes":
			return u(f[2] * blkSector), true
		case "blk_write_bytes":
			return u(f[6] * blkSector), true
		}
		i := map[string]int{"blk_reads": 0, "blk_read_time_ms": 3, "blk_writes": 4, "blk_write_time_ms": 7,
			"blk_io_time_ms": 9, "blk_weighted_io_time_ms": 10}[name]
		return u(f[i]), true

	case "net_rx_dropped", "net_tx_dropped":
		c, err := m.s.netDev(iface)
		if err != nil {
			return failFrom(err), true
		}
		if name == "net_rx_dropped" {
			return u(c.RxDropped), true
		}
		return u(c.TxDropped), true

	case "net_operstate", "net_type":
		v, err := m.s.netAttr(iface, strings.TrimPrefix(name, "net_"))
		if err != nil {
			return failFrom(err), true
		}
		if name == "net_operstate" {
			return Value(v), true
		}
		n, err := strconv.ParseUint(v, 10, 32)
		if err != nil {
			return Fail(KindError, ReasonSourceUnreadable, "type 格式不符"), true
		}
		return u(n), true

	case "net_speed_mbps":
		// 條件：speed 可讀且非負；介面不存在照常回錯，其餘讀不到（如介面未連線）或負值為速率未知
		v, err := m.s.netAttr(iface, "speed")
		var oe *osError
		if errors.As(err, &oe) {
			return failFrom(err), true
		}
		n, perr := strconv.ParseInt(v, 10, 64)
		if err != nil || perr != nil || n < 0 {
			return Fail(KindUnsupported, reasonUnsupported, "速率未知"), true
		}
		return u(uint64(n)), true
	}
	return Outcome{}, false
}

// collectHost 取主機層計數與資訊（D02-IF02）；不屬這組能力時 ok 為 false
func (m *osModule) collectHost(req Request) (out Outcome, ok bool) {
	u := func(v uint64) Outcome { return Value(strconv.FormatUint(v, 10)) }
	switch name := req.Capability; name {
	case "cpu_ticks", "interrupts", "context_switches":
		st, err := m.s.procStat()
		if err != nil {
			return failFrom(err), true
		}
		switch name {
		case "interrupts":
			return u(st.Intr), true
		case "context_switches":
			return u(st.Ctxt), true
		}
		mode, _ := req.Params["mode"].(string)
		switch i := slices.Index(cpuModes, mode); {
		case i < 0:
			return Fail(KindError, ReasonInvalidParams, "mode 不在清單"), true
		case i < len(st.Ticks):
			return u(st.Ticks[i]), true
		}
		var total uint64
		for _, v := range st.Ticks[:8] {
			total += v
		}
		return u(total), true

	case "fd_open", "fd_max":
		open, limit, err := m.s.fileHandles()
		if err != nil {
			return failFrom(err), true
		}
		if name == "fd_open" {
			return u(open), true
		}
		return u(limit), true

	case "swap_total_bytes", "swap_free_bytes":
		total, free, err := m.s.swap()
		if err != nil {
			return failFrom(err), true
		}
		if name == "swap_total_bytes" {
			return u(total), true
		}
		return u(free), true

	case "cpu_count":
		n, err := m.s.cpuCount()
		if err != nil {
			return failFrom(err), true
		}
		return u(n), true

	case "os_release":
		v, err := m.s.osRelease()
		if err != nil {
			return failFrom(err), true
		}
		return Value(v), true

	case "uname", "arch", "hostname":
		un, err := m.s.uname()
		if err != nil {
			return failFrom(err), true
		}
		switch name {
		case "arch":
			return Value(un.Machine), true
		case "hostname":
			return Value(un.Nodename), true
		}
		return Value(strings.Join([]string{un.Sysname, un.Nodename, un.Release, un.Version, un.Machine}, " ")), true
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
