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
	wantFields(t, "block_stats", collectVia(r, "os.block_stats", dev), map[string]string{
		"reads": "1", "writes": "5", "read_bytes": "1536", "write_bytes": "3584",
		"read_time_ms": "4", "write_time_ms": "8", "io_time_ms": "10", "weighted_io_time_ms": "11",
	}, nil)
	wantFields(t, "net_info eth0", collectVia(r, "os.net_info", eth("eth0")),
		map[string]string{"operstate": "up", "speed_mbps": "1000", "type": "1"}, nil)
	if got := vals(collectVia(r, "os.filesystem", root)); got["used_bytes"] != "2457600" || got["inodes_total"] != "0" ||
		got["inodes_free"] != "7" || got["readonly"] != "true" {
		t.Errorf("filesystem = %v", got)
	}
	if got := vals(collectVia(r, "os.net_stats", eth("eth0"))); got["rx_dropped"] != "4" || got["tx_dropped"] != "7" ||
		got["rx_bytes"] != "100" || got["tx_errors"] != "6" {
		t.Errorf("net_stats = %v", got)
	}
	sem := []struct{ full, field, vt, kind, unit string }{
		{"os.block_stats", "reads", "number", "counter", "1"},
		{"os.block_stats", "writes", "number", "counter", "1"},
		{"os.block_stats", "read_bytes", "number", "counter", "bytes"},
		{"os.block_stats", "write_bytes", "number", "counter", "bytes"},
		{"os.block_stats", "read_time_ms", "number", "counter", "ms"},
		{"os.block_stats", "write_time_ms", "number", "counter", "ms"},
		{"os.block_stats", "io_time_ms", "number", "counter", "ms"},
		{"os.block_stats", "weighted_io_time_ms", "number", "counter", "ms"},
		{"os.net_stats", "rx_dropped", "number", "counter", "packets"},
		{"os.net_stats", "tx_dropped", "number", "counter", "packets"},
		{"os.net_info", "operstate", "text", "", ""},
		{"os.net_info", "speed_mbps", "number", "gauge", "Mbit/s"},
		{"os.net_info", "type", "number", "gauge", "1"},
		{"os.filesystem", "used_bytes", "number", "gauge", "bytes"},
		{"os.filesystem", "inodes_total", "number", "gauge", "1"},
		{"os.filesystem", "inodes_free", "number", "gauge", "1"},
		{"os.filesystem", "readonly", "bool", "", ""},
	}
	for _, w := range sem {
		assertSemantics(t, w.full, w.field, w.vt, w.kind, w.unit)
	}

	// 2. speed 為負或不存在時速率未知，其餘欄照常
	for _, n := range []string{"eth1", "eth2"} {
		got := collectVia(r, "os.net_info", eth(n))
		if f := got.Fields["speed_mbps"]; f.Kind != KindUnsupported || f.Summary != "unsupported: 速率未知" || vals(got)["operstate"] == "" {
			t.Errorf("%s net_info = %+v", n, got)
		}
	}

	// 3. 找不到目標整次回錯誤；device 含 / 驗證失敗
	notFound := []struct {
		full   string
		params map[string]any
		reason string
	}{
		{"os.block_stats", map[string]any{"device": "nope"}, ReasonDeviceNotFound},
		{"os.block_stats", map[string]any{"device": ".."}, ReasonDeviceNotFound},
		{"os.net_info", eth("nope"), ReasonInterfaceNotFound},
		{"os.net_info", eth("../../block"), ReasonInterfaceNotFound},
		{"os.net_stats", eth("nope"), ReasonInterfaceNotFound},
	}
	for _, c := range notFound {
		if got := collectVia(r, c.full, c.params); got.Kind != KindError || got.Fields != nil || !strings.HasPrefix(got.Summary, c.reason+": ") {
			t.Errorf("%s %v = %+v, want %s", c.full, c.params, got, c.reason)
		}
	}
	assertParamErrors(t, "device=a/b", validateOS("block_stats", map[string]any{"device": "a/b"}), []string{"device"})
	assertParamErrors(t, "device 空", validateOS("block_stats", map[string]any{"device": ""}), []string{"device"})
	assertParamErrors(t, "缺 device", validateOS("block_stats", nil), []string{"device"})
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
