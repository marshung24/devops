package plugin

// os 模組 macOS 取樣的資料解析（D01-FL16）：把 Mach 與 sysctl 回傳的原始位元組轉成取樣值。
// 不依賴 darwin 系統呼叫，任何平台都能編譯與測試；呼叫端在 os_darwin.go。位元組序為本機序。

import (
	"encoding/binary"
	"errors"
)

// HOST_CPU_LOAD_INFO 的 CPU_STATE_* 分量順序：user、system、idle、nice
const macCPUIdle = 2

// vm_statistics64 以 natural_t 計的長度（HOST_VM_INFO64_COUNT）與所需欄位索引
const (
	macVMInfo64Count = 38
	macVMFree        = 0 // free_count，已含 speculative
	macVMInactive    = 2 // inactive_count
)

// if_msghdr2 版面：訊息長度、型別、addrs 位元遮罩、if_data64 計數欄的位移與整體大小（os_darwin.go 以 unix.IfMsghdr2 在編譯期核對）
const (
	macIfm2Type     = 3
	macIfm2Addrs    = 4
	macIfm2Data     = 32
	macIfd64Ipkts   = macIfm2Data + 24
	macIfd64Ierrs   = macIfm2Data + 32
	macIfd64Opkts   = macIfm2Data + 40
	macIfd64Oerrs   = macIfm2Data + 48
	macIfd64Ibytes  = macIfm2Data + 64
	macIfd64Obytes  = macIfm2Data + 72
	macIfm2Size     = 160
	macRTMIfinfo2   = 0x12 // RTM_IFINFO2
	macRTAIfp       = 0x10 // RTA_IFP：sockaddr_dl，帶介面名
	macSdlNameStart = 8    // sockaddr_dl 的 sdl_data 起點；sdl_nlen 在位移 5
)

// macCPUSample 把 HOST_CPU_LOAD_INFO 的 4 個 uint32 ticks 轉成樣本；ticks 為 32 位元會繞回，無 iowait
func macCPUSample(t [4]uint32) cpuSample {
	return cpuSample{
		Ticks: []uint64{uint64(t[0]), uint64(t[1]), uint64(t[2]), uint64(t[3])},
		Idle:  macCPUIdle, IOWait: -1, Width: 32,
	}
}

// macMemAvailable = (free_count + inactive_count) × pagesize；n 為 host_statistics64 回填的長度
func macMemAvailable(vm []uint32, n uint32, pagesize uint64) (uint64, error) {
	if n <= macVMInactive || int(n) > len(vm) {
		return 0, errors.New("host_statistics64 回傳長度不符")
	}
	return (uint64(vm[macVMFree]) + uint64(vm[macVMInactive])) * pagesize, nil
}

// macSysctlUint 解析 4 或 8 bytes 的整數 sysctl 值（hw.pagesize 依版本可能為 int 或 quad）
func macSysctlUint(b []byte) (uint64, error) {
	switch len(b) {
	case 4:
		return uint64(binary.NativeEndian.Uint32(b)), nil
	case 8:
		return binary.NativeEndian.Uint64(b), nil
	}
	return 0, errors.New("sysctl 整數長度不符")
}

// macLoadavg 解析 vm.loadavg 的 struct loadavg：3 個 uint32 ldavg（位移 0、4、8）與 long fscale（位移 16）；負載 = ldavg / fscale
func macLoadavg(b []byte) ([3]float64, error) {
	var l [3]float64
	if len(b) < 24 {
		return l, errors.New("vm.loadavg 長度不符")
	}
	fscale := int64(binary.NativeEndian.Uint64(b[16:]))
	if fscale <= 0 {
		return l, errors.New("vm.loadavg fscale 非正值")
	}
	for i := range l {
		l[i] = float64(binary.NativeEndian.Uint32(b[4*i:])) / float64(fscale)
	}
	return l, nil
}

// macIfList2 在 NET_RT_IFLIST2 的回傳中找名為 iface 的 RTM_IFINFO2，取 if_data64 計數；找不到回 interface_not_found
func macIfList2(rib []byte, iface string) (netCounters, error) {
	u64 := func(m []byte, off int) uint64 { return binary.NativeEndian.Uint64(m[off:]) }
	for len(rib) >= 4 {
		n := int(binary.NativeEndian.Uint16(rib))
		if n < 4 || n > len(rib) {
			return netCounters{}, errors.New("NET_RT_IFLIST2 訊息長度不符")
		}
		m := rib[:n]
		rib = rib[n:]
		if m[macIfm2Type] != macRTMIfinfo2 {
			continue
		}
		if n < macIfm2Size {
			return netCounters{}, errors.New("RTM_IFINFO2 長度不符")
		}
		if macIfName(m) != iface {
			continue
		}
		return netCounters{
			RxBytes: u64(m, macIfd64Ibytes), RxPackets: u64(m, macIfd64Ipkts), RxErrors: u64(m, macIfd64Ierrs),
			TxBytes: u64(m, macIfd64Obytes), TxPackets: u64(m, macIfd64Opkts), TxErrors: u64(m, macIfd64Oerrs),
		}, nil
	}
	return netCounters{}, errInterfaceNotFound()
}

// macIfName 取 RTM_IFINFO2 標頭後緊接的 sockaddr_dl 介面名；核心只附 RTA_IFP，帶其他位址或格式不符時回空字串
func macIfName(m []byte) string {
	if binary.NativeEndian.Uint32(m[macIfm2Addrs:])&(macRTAIfp<<1-1) != macRTAIfp {
		return ""
	}
	sa := m[macIfm2Size:]
	if len(sa) < macSdlNameStart || int(sa[0]) > len(sa) {
		return ""
	}
	nlen := int(sa[5])
	if macSdlNameStart+nlen > int(sa[0]) {
		return ""
	}
	return string(sa[macSdlNameStart : macSdlNameStart+nlen])
}
