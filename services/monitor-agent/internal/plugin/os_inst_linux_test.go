package plugin

import (
	"path/filepath"
	"strings"
	"testing"
)

// T02-TC11：逐實例能力取對欄位，速率未知回不支援，找不到目標回錯誤
func TestTC11InstanceCapabilities(t *testing.T) {
	inst := filepath.Join(p2Root, "inst")
	// statfs 替身：f_blocks 1000、f_bfree 400、f_frsize 4096、f_files 0、f_ffree 7、ST_RDONLY
	s := linuxSampler{root: inst, unameFn: fakeUname, statfs: func(string) (diskStat, error) {
		return diskStat{Blocks: 1000, Bfree: 400, Bavail: 300, Bsize: 4096, Files: 0, Ffree: 7, ReadOnly: true}, nil
	}}
	r := NewRegistry(map[string]Registration{
		"os": {New: func(b *Baselines) Module { return newOSModule(s, b) }, Validate: validateOS},
	})
	dev := map[string]any{"device": "sda"}
	eth := func(n string) map[string]any { return map[string]any{"interface": n} }
	root := map[string]any{"path": "/"}

	// 1. 手算預期值與語意欄
	want := []struct {
		full   string
		params map[string]any
		value  string
		vt     string
		kind   string
		unit   string
	}{
		{"os.blk_reads", dev, "1", "number", "counter", "1"},
		{"os.blk_writes", dev, "5", "number", "counter", "1"},
		{"os.blk_read_bytes", dev, "1536", "number", "counter", "bytes"},
		{"os.blk_write_bytes", dev, "3584", "number", "counter", "bytes"},
		{"os.blk_read_time_ms", dev, "4", "number", "counter", "ms"},
		{"os.blk_write_time_ms", dev, "8", "number", "counter", "ms"},
		{"os.blk_io_time_ms", dev, "10", "number", "counter", "ms"},
		{"os.blk_weighted_io_time_ms", dev, "11", "number", "counter", "ms"},
		{"os.net_rx_dropped", eth("eth0"), "4", "number", "counter", "packets"},
		{"os.net_tx_dropped", eth("eth0"), "7", "number", "counter", "packets"},
		{"os.net_operstate", eth("eth0"), "up", "text", "", ""},
		{"os.net_speed_mbps", eth("eth0"), "1000", "number", "gauge", "Mbit/s"},
		{"os.net_type", eth("eth0"), "1", "number", "gauge", "1"},
		{"os.disk_used_bytes", root, "2457600", "number", "gauge", "bytes"},
		{"os.disk_inodes_total", root, "0", "number", "gauge", "1"},
		{"os.disk_inodes_free", root, "7", "number", "gauge", "1"},
		{"os.disk_readonly", root, "true", "bool", "", ""},
	}
	for _, w := range want {
		if got := collectVia(r, w.full, w.params); got != Value(w.value) {
			t.Errorf("%s = %+v, want %s", w.full, got, w.value)
		}
		assertSemantics(t, w.full, w.vt, w.kind, w.unit)
	}
	// 首期 net_* 仍取對欄位
	if got := collectVia(r, "os.net_rx_bytes", eth("eth0")); got != Value("100") {
		t.Errorf("net_rx_bytes = %+v", got)
	}
	if got := collectVia(r, "os.net_tx_errors", eth("eth0")); got != Value("6") {
		t.Errorf("net_tx_errors = %+v", got)
	}

	// 2. speed 為負或不存在時速率未知
	for _, n := range []string{"eth1", "eth2"} {
		if got := collectVia(r, "os.net_speed_mbps", eth(n)); got.Kind != KindUnsupported || got.Summary != "unsupported: 速率未知" {
			t.Errorf("%s net_speed_mbps = %+v", n, got)
		}
	}

	// 3. 找不到目標回錯誤；device 含 / 驗證失敗
	notFound := []struct {
		full   string
		params map[string]any
		reason string
	}{
		{"os.blk_reads", map[string]any{"device": "nope"}, ReasonDeviceNotFound},
		{"os.blk_reads", map[string]any{"device": ".."}, ReasonDeviceNotFound},
		{"os.net_operstate", eth("nope"), ReasonInterfaceNotFound},
		{"os.net_speed_mbps", eth("nope"), ReasonInterfaceNotFound},
		{"os.net_type", eth("../../block"), ReasonInterfaceNotFound},
		{"os.net_rx_dropped", eth("nope"), ReasonInterfaceNotFound},
	}
	for _, c := range notFound {
		if got := collectVia(r, c.full, c.params); got.Kind != KindError || !strings.HasPrefix(got.Summary, c.reason+": ") {
			t.Errorf("%s %v = %+v, want %s", c.full, c.params, got, c.reason)
		}
	}
	assertParamErrors(t, "device=a/b", validateOS("blk_reads", map[string]any{"device": "a/b"}), []string{"device"})
	assertParamErrors(t, "device 空", validateOS("blk_reads", map[string]any{"device": ""}), []string{"device"})
	assertParamErrors(t, "缺 device", validateOS("blk_reads", nil), []string{"device"})
}

// 真 statfs、/sys/block 與 /sys/class/net 可取值（容器內 smoke）
func TestLinuxInstanceReal(t *testing.T) {
	s := newOSSampler()
	if st, err := s.disk("/"); err != nil || st.Blocks == 0 {
		t.Errorf("disk /: %+v, %v", st, err)
	}
	if v, err := s.netAttr("lo", "operstate"); err != nil || v == "" {
		t.Errorf("netAttr lo operstate: %q, %v", v, err)
	}
}
