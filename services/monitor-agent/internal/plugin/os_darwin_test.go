package plugin

import (
	"errors"
	"strconv"
	"strings"
	"testing"
)

// T01-TC49：purego 符號解析失敗時 CPU 與記憶體可用量類回 unsupported，其他能力不受影響；需 macOS 實機（E-MAC）
func TestTC49MachLoadFailure(t *testing.T) {
	orig := machLoad
	machLoad = func() (*machAPI, error) { return nil, errors.New("dlsym host_statistics: 測試掛鉤") }
	s := newOSSampler()
	machLoad = orig

	for _, c := range []string{"cpu_usage", "mem_available_bytes", "mem_used_percent"} {
		if got := osCollect(s, newBaselines(), c, nil); got.Kind != KindUnsupported ||
			!strings.HasPrefix(got.Summary, reasonUnsupported+": ") || !strings.Contains(got.Summary, "解析失敗") {
			t.Errorf("%s = %+v, want unsupported 註明解析失敗", c, got)
		}
	}
	if got := osCollect(s, newBaselines(), "uptime_seconds", nil); got.Kind != KindValue {
		t.Errorf("uptime_seconds = %+v, want value", got)
	}

	// 2. 移除掛鉤重建：可用量 ≤ 總量
	s = newOSSampler()
	avail := osCollect(s, newBaselines(), "mem_available_bytes", nil)
	total := osCollect(s, newBaselines(), "mem_total_bytes", nil)
	a, errA := strconv.ParseUint(avail.Value, 10, 64)
	tt, errT := strconv.ParseUint(total.Value, 10, 64)
	if avail.Kind != KindValue || total.Kind != KindValue || errA != nil || errT != nil || a > tt {
		t.Errorf("available = %+v, total = %+v", avail, total)
	}
}
