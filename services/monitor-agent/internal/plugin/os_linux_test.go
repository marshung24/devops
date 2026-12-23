package plugin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// fakeProc 在暫存目錄建出 /proc 片段，回傳以其為根的 linuxSampler（statfs 用真的）
func fakeProc(t *testing.T, files map[string]string) linuxSampler {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, "proc", name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return linuxSampler{root: dir, statfs: statfsLinux, unameFn: unameLinux}
}

const (
	meminfoFull = "MemTotal:        2048000 kB\nMemFree:          100000 kB\nMemAvailable:     512000 kB\n"
	meminfoOld  = "MemTotal:        2048000 kB\nMemFree:          100000 kB\nBuffers:           1000 kB\n"
	netDev      = "Inter-|   Receive                                                |  Transmit\n" +
		" face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n" +
		"    lo:  100       2    0    0    0     0          0         0      100       2    0    0    0     0       0          0\n" +
		"  eth0:12345     67    8    0    0     0          0         0    23456     78    9    0    0     0       0          0\n"
)

// T01-TC48 步驟 3：兩份 meminfo；缺 MemAvailable 時 available_bytes、used_percent 為 unsupported，其餘欄照常
func TestTC48Meminfo(t *testing.T) {
	swap := "SwapTotal:        1000 kB\nSwapFree:          400 kB\n"
	full := fakeProc(t, map[string]string{"meminfo": meminfoFull + swap})
	old := fakeProc(t, map[string]string{"meminfo": meminfoOld + swap})
	wantFields(t, "full", osCollect(full, newBaselines(), "memory", nil), map[string]string{
		"total_bytes": "2097152000", "available_bytes": "524288000", "used_percent": "75",
		"swap_total_bytes": "1024000", "swap_free_bytes": "409600",
	}, nil)
	wantFields(t, "缺 MemAvailable", osCollect(old, newBaselines(), "memory", nil),
		map[string]string{"total_bytes": "2097152000", "swap_total_bytes": "1024000", "swap_free_bytes": "409600"},
		map[string]string{"available_bytes": "unsupported unsupported", "used_percent": "unsupported unsupported"})
}

// T01-TC48 步驟 5：path 不存在、interface 不在介面表回 error
func TestTC48NotFound(t *testing.T) {
	s := fakeProc(t, map[string]string{"net/dev": netDev})
	missing := filepath.Join(t.TempDir(), "missing")
	if got := osCollect(s, newBaselines(), "filesystem", map[string]any{"path": missing}); got.Kind != KindError ||
		!strings.HasPrefix(got.Summary, ReasonPathNotFound+": ") || strings.Contains(got.Summary, missing) {
		t.Errorf("path 不存在 = %+v", got)
	}
	if got := osCollect(s, newBaselines(), "net_stats", map[string]any{"interface": "nope0"}); got.Kind != KindError ||
		!strings.HasPrefix(got.Summary, ReasonInterfaceNotFound+": ") {
		t.Errorf("interface 不存在 = %+v", got)
	}
}

// /proc/stat、loadavg、uptime、net/dev 解析；來源缺檔或格式不符回 source_unreadable
func TestLinuxSamplerParse(t *testing.T) {
	s := fakeProc(t, map[string]string{
		"stat":    "cpu  1 2 3 4 5 6 7 8 9 10\ncpu0 1 2 3 4 5 6 7 8 9 10\n",
		"loadavg": "0.52 0.58 0.59 1/389 12345\n",
		"uptime":  "12345.67 54321.00\n",
		"net/dev": netDev,
	})
	c, err := s.cpu()
	if err != nil || len(c.Ticks) != 8 || c.Ticks[7] != 8 || c.Idle != 3 || c.IOWait != 4 || c.Width != 64 {
		t.Errorf("cpu = %+v, %v", c, err)
	}
	wantFields(t, "load", osCollect(s, newBaselines(), "load", nil),
		map[string]string{"load_1m": "0.52", "load_5m": "0.58", "load_15m": "0.59"}, nil)
	if got := osCollect(s, newBaselines(), "uptime_seconds", nil); val(got) != "12345.67" {
		t.Errorf("uptime_seconds = %+v", got)
	}
	n, err := s.netDev("eth0")
	if err != nil || n != (netCounters{RxBytes: 12345, RxPackets: 67, RxErrors: 8, TxBytes: 23456, TxPackets: 78, TxErrors: 9}) {
		t.Errorf("netDev eth0 = %+v, %v", n, err)
	}

	bad := fakeProc(t, map[string]string{"stat": "cpu 1 2 3\n", "uptime": "x\n"})
	for _, capability := range []string{"cpu_usage", "uptime_seconds", "load", "memory"} {
		if got := osCollect(bad, newBaselines(), capability, nil); got.Kind != KindError ||
			!strings.HasPrefix(got.Summary, ReasonSourceUnreadable+": ") {
			t.Errorf("%s = %+v, want source_unreadable", capability, got)
		}
	}
}

// 真 /proc 與 statfs 可取值（容器內 smoke）
func TestLinuxSamplerReal(t *testing.T) {
	s := newOSSampler()
	if _, err := s.cpu(); err != nil {
		t.Errorf("cpu: %v", err)
	}
	if mi, err := s.memory(); err != nil || mi.AvailErr != nil || mi.SwapErr != nil {
		t.Errorf("memory: %+v, %v", mi, err)
	}
	if st, err := s.disk("/"); err != nil || st.Bsize == 0 {
		t.Errorf("disk /: %+v, %v", st, err)
	}
	if _, err := s.netDev("lo"); err != nil {
		t.Errorf("netDev lo: %v", err)
	}
}
