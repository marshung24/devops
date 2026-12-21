package plugin

// os 模組（D01-FL15）：平台無關的模組本體、參數驗證與共用計算式。
// 取樣來源依平台由 newOSSampler 提供（os_<平台>.go）；新平台只需實作 osSampler 並提供 newOSSampler。
// 百分比一律先乘 100 再除，只捨入一次。

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"strconv"
	"syscall"
)

// os 模組 reason（D01-ERR04）；unsupported 為本模組對不支援結果採用的 reason
const (
	ReasonPathNotFound      = "path_not_found"
	ReasonInterfaceNotFound = "interface_not_found"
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

// diskStat 是 statfs 結果；Blocks、Bfree、Bavail 以 Bsize 位元組為單位
type diskStat struct {
	Blocks, Bfree, Bavail, Bsize uint64
}

// netCounters 是單一介面的累計計數
type netCounters struct {
	RxBytes, RxPackets, RxErrors uint64
	TxBytes, TxPackets, TxErrors uint64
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
}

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

// validateOS 先依目錄檢查，再檢查 path 為絕對路徑、interface 非空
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
	return Fail(KindError, ReasonUnknownCapability, "os 模組無此能力")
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
