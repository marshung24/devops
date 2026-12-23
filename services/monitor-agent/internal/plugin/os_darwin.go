package plugin

// os 模組 macOS 取樣器（D01-FL16）：CPU ticks 與記憶體頁數經 purego 呼叫 libSystem 的 Mach API（D01-ADR13），
// 其餘走純 Go sysctl 與 statfs(2)；原始位元組的解析在 os_mac.go。

import (
	"errors"
	"strconv"
	"syscall"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
	"golang.org/x/net/route"
	"golang.org/x/sys/unix"
)

// 編譯期核對 os_mac.go 的 if_msghdr2 位移與 unix.IfMsghdr2 一致；不一致時陣列長度為負而編譯失敗
var (
	_ [unsafe.Sizeof(unix.IfMsghdr2{}) - macIfm2Size]struct{}
	_ [macIfm2Size - unsafe.Sizeof(unix.IfMsghdr2{})]struct{}
	_ [unsafe.Offsetof(unix.IfMsghdr2{}.Data) - macIfm2Data]struct{}
	_ [macIfm2Data - unsafe.Offsetof(unix.IfMsghdr2{}.Data)]struct{}
	_ [unsafe.Offsetof(unix.IfData64{}.Ibytes) - (macIfd64Ibytes - macIfm2Data)]struct{}
	_ [(macIfd64Ibytes - macIfm2Data) - unsafe.Offsetof(unix.IfData64{}.Ibytes)]struct{}
	_ [unsafe.Offsetof(unix.IfData64{}.Ipackets) - (macIfd64Ipkts - macIfm2Data)]struct{}
	_ [(macIfd64Ipkts - macIfm2Data) - unsafe.Offsetof(unix.IfData64{}.Ipackets)]struct{}
)

// Mach 常數：<mach/host_info.h>
const (
	machHostCPULoadInfo = 3 // HOST_CPU_LOAD_INFO
	machHostVMInfo64    = 4 // HOST_VM_INFO64
	libSystemPath       = "/usr/lib/libSystem.B.dylib"
)

// machAPI 是解析後常駐的 Mach 函式與 host port
type machAPI struct {
	host             uint32
	hostStatistics   func(host uint32, flavor int32, info unsafe.Pointer, count *uint32) int32
	hostStatistics64 func(host uint32, flavor int32, info unsafe.Pointer, count *uint32) int32
}

// machLoad 載入 libSystem 並解析 Mach 函式；測試可換成回錯誤的替身（T01-TC49）
var machLoad = func() (*machAPI, error) {
	lib, err := purego.Dlopen(libSystemPath, purego.RTLD_NOW|purego.RTLD_GLOBAL)
	if err != nil {
		return nil, err
	}
	sym := func(name string, fn any) error {
		p, err := purego.Dlsym(lib, name)
		if err != nil {
			return err
		}
		purego.RegisterFunc(fn, p)
		return nil
	}
	var m machAPI
	var hostSelf func() uint32
	for name, fn := range map[string]any{
		"mach_host_self": &hostSelf, "host_statistics": &m.hostStatistics, "host_statistics64": &m.hostStatistics64,
	} {
		if err := sym(name, fn); err != nil {
			return nil, err
		}
	}
	m.host = hostSelf()
	return &m, nil
}

// newOSSampler 在模組建立時解析一次 Mach 函式；失敗時保留原因，cpu_usage 與記憶體可用量回 unsupported
func newOSSampler() osSampler {
	m, err := machLoad()
	if err != nil {
		return darwinSampler{machErr: errUnsupported("libSystem 符號解析失敗：" + err.Error())}
	}
	return darwinSampler{mach: m}
}

// darwinSampler：mach 為 nil 時 machErr 為不支援原因
type darwinSampler struct {
	linuxOnlyMethods // 只支援 Linux 的方法；註冊表在 macOS 先擋下或覆寫，不會用到
	mach             *machAPI
	machErr          error
}

// cpu 取 HOST_CPU_LOAD_INFO 的 4 個 uint32 ticks
func (s darwinSampler) cpu() (cpuSample, error) {
	if s.mach == nil {
		return cpuSample{}, s.machErr
	}
	var t [4]uint32
	n := uint32(len(t))
	if kr := s.mach.hostStatistics(s.mach.host, machHostCPULoadInfo, unsafe.Pointer(&t), &n); kr != 0 {
		return cpuSample{}, errors.New("host_statistics 回 kern_return " + strconv.Itoa(int(kr)))
	}
	if n < uint32(len(t)) {
		return cpuSample{}, errors.New("host_statistics 回傳長度不符")
	}
	return macCPUSample(t), nil
}

// memory 取 hw.memsize 為總量，HOST_VM_INFO64 的 free＋inactive 頁 × hw.pagesize 為可用量；swap 只支援 Linux
func (s darwinSampler) memory() (memInfo, error) {
	total, err := unix.SysctlUint64("hw.memsize")
	if err != nil {
		return memInfo{}, err
	}
	mi := memInfo{Total: total, SwapErr: errLinuxOnly}
	mi.Avail, mi.AvailErr = s.memAvailable()
	return mi, nil
}

// memAvailable 取 HOST_VM_INFO64 的 free＋inactive 頁 × hw.pagesize；Mach 函式解析失敗時回不支援原因
func (s darwinSampler) memAvailable() (uint64, error) {
	if s.mach == nil {
		return 0, s.machErr
	}
	raw, err := unix.SysctlRaw("hw.pagesize")
	if err != nil {
		return 0, err
	}
	pagesize, err := macSysctlUint(raw)
	if err != nil {
		return 0, err
	}
	var vm [macVMInfo64Count]uint32
	n := uint32(len(vm))
	if kr := s.mach.hostStatistics64(s.mach.host, machHostVMInfo64, unsafe.Pointer(&vm), &n); kr != 0 {
		return 0, errors.New("host_statistics64 回 kern_return " + strconv.Itoa(int(kr)))
	}
	return macMemAvailable(vm[:], n, pagesize)
}

// disk 呼叫 statfs(2)；macOS 的 f_blocks 等以 f_bsize 為單位
func (s darwinSampler) disk(path string) (diskStat, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return diskStat{}, statfsError(err)
	}
	return diskStat{Blocks: st.Blocks, Bfree: st.Bfree, Bavail: st.Bavail, Bsize: uint64(st.Bsize)}, nil
}

func (s darwinSampler) loadavg() ([3]float64, error) {
	raw, err := unix.SysctlRaw("vm.loadavg")
	if err != nil {
		return [3]float64{}, err
	}
	return macLoadavg(raw)
}

// uptime = 現在時間 − kern.boottime（兩者皆為牆鐘）
func (s darwinSampler) uptime() (float64, error) {
	tv, err := unix.SysctlTimeval("kern.boottime")
	if err != nil {
		return 0, err
	}
	return time.Since(time.Unix(tv.Unix())).Seconds(), nil
}

func (s darwinSampler) netDev(iface string) (netCounters, error) {
	rib, err := route.FetchRIB(syscall.AF_UNSPEC, unix.NET_RT_IFLIST2, 0)
	if err != nil {
		return netCounters{}, err
	}
	return macIfList2(rib, iface)
}
