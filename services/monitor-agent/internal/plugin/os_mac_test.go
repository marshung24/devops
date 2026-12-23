package plugin

import (
	"encoding/binary"
	"strings"
	"testing"
)

// macIfMsg 組一筆 RTM_IFINFO2：if_data64 計數依 c 填入，後接帶介面名的 sockaddr_dl
func macIfMsg(name string, c netCounters) []byte {
	sdl := make([]byte, (macSdlNameStart+len(name)+3)&^3)
	sdl[0], sdl[1], sdl[5] = byte(len(sdl)), 18, byte(len(name)) // sdl_len、AF_LINK、sdl_nlen
	copy(sdl[macSdlNameStart:], name)
	m := make([]byte, macIfm2Size, macIfm2Size+len(sdl))
	m = append(m, sdl...)
	ne := binary.NativeEndian
	ne.PutUint16(m, uint16(len(m)))
	m[macIfm2Type] = macRTMIfinfo2
	ne.PutUint32(m[macIfm2Addrs:], macRTAIfp)
	for off, v := range map[int]uint64{
		macIfd64Ibytes: c.RxBytes, macIfd64Ipkts: c.RxPackets, macIfd64Ierrs: c.RxErrors,
		macIfd64Obytes: c.TxBytes, macIfd64Opkts: c.TxPackets, macIfd64Oerrs: c.TxErrors,
	} {
		ne.PutUint64(m[off:], v)
	}
	return m
}

// NET_RT_IFLIST2 解析：跳過其他訊息型別與介面，依名取計數；找不到為 interface_not_found，長度不符為 source_unreadable
func TestMacIfList2(t *testing.T) {
	other := make([]byte, 8) // RTM_NEWMADDR2 等非 IFINFO2 訊息
	binary.NativeEndian.PutUint16(other, 8)
	other[macIfm2Type] = 0x13
	want := netCounters{RxBytes: 1 << 40, RxPackets: 2, RxErrors: 3, TxBytes: 4, TxPackets: 5, TxErrors: 6}
	var rib []byte
	rib = append(rib, macIfMsg("lo0", netCounters{RxBytes: 99})...)
	rib = append(rib, other...)
	rib = append(rib, macIfMsg("en0", want)...)

	if got, err := macIfList2(rib, "en0"); err != nil || got != want {
		t.Errorf("en0 = %+v, %v; want %+v", got, err, want)
	}
	if got := failFrom(func() error { _, err := macIfList2(rib, "en"); return err }()); got.Kind != KindError ||
		!strings.HasPrefix(got.Summary, ReasonInterfaceNotFound+": ") {
		t.Errorf("名稱前綴不算相符 = %+v", got)
	}
	if got := failFrom(func() error { _, err := macIfList2(rib[:len(rib)-1], "en0"); return err }()); got.Kind != KindError ||
		!strings.HasPrefix(got.Summary, ReasonSourceUnreadable+": ") {
		t.Errorf("截斷 = %+v", got)
	}
	// 帶 RTA_IFP 以外位址時不解讀介面名
	bad := macIfMsg("en0", want)
	binary.NativeEndian.PutUint32(bad[macIfm2Addrs:], macRTAIfp|1)
	if _, err := macIfList2(bad, "en0"); err == nil {
		t.Error("addrs 非僅 RTA_IFP 卻取到值")
	}
}

// vm.loadavg：ldavg / fscale；fscale 非正或長度不足為錯誤
func TestMacLoadavg(t *testing.T) {
	b := make([]byte, 24)
	ne := binary.NativeEndian
	ne.PutUint32(b[0:], 1024)
	ne.PutUint32(b[4:], 2560)
	ne.PutUint32(b[8:], 0)
	ne.PutUint64(b[16:], 2048)
	if got, err := macLoadavg(b); err != nil || got != [3]float64{0.5, 1.25, 0} {
		t.Errorf("= %v, %v", got, err)
	}
	ne.PutUint64(b[16:], 0)
	if _, err := macLoadavg(b); err == nil {
		t.Error("fscale 0 未報錯")
	}
	if _, err := macLoadavg(b[:20]); err == nil {
		t.Error("長度不足未報錯")
	}
}

// hw.pagesize 等整數 sysctl：接受 4 或 8 bytes
func TestMacSysctlUint(t *testing.T) {
	b4, b8 := make([]byte, 4), make([]byte, 8)
	binary.NativeEndian.PutUint32(b4, 16384)
	binary.NativeEndian.PutUint64(b8, 16384)
	for _, b := range [][]byte{b4, b8} {
		if v, err := macSysctlUint(b); err != nil || v != 16384 {
			t.Errorf("%d bytes = %d, %v", len(b), v, err)
		}
	}
	if _, err := macSysctlUint(make([]byte, 2)); err == nil {
		t.Error("長度 2 未報錯")
	}
}

// available = (free_count + inactive_count) × pagesize；不含 active、wire 與另計的 speculative
func TestMacMemAvailable(t *testing.T) {
	vm := make([]uint32, macVMInfo64Count)
	vm[macVMFree], vm[1], vm[macVMInactive], vm[3] = 100, 7000, 50, 9000
	vm[23] = 30 // speculative_count（位移 92），已含在 free_count
	if got, err := macMemAvailable(vm, macVMInfo64Count, 16384); err != nil || got != 150*16384 {
		t.Errorf("= %d, %v", got, err)
	}
	if _, err := macMemAvailable(vm, 2, 16384); err == nil {
		t.Error("回填長度不足未報錯")
	}
}

// HOST_CPU_LOAD_INFO 樣本為 32 位元、idle 為第 3 分量、無 iowait；經共用計算處理繞回
func TestMacCPUSample(t *testing.T) {
	prev := macCPUSample([4]uint32{1<<32 - 10, 0, 1000, 0})
	cur := macCPUSample([4]uint32{90, 0, 1300, 0})
	if got := cpuUsage(prev, cur); !sameOutcome(got, Value("25")) {
		t.Errorf("= %+v, want value 25", got)
	}
}
