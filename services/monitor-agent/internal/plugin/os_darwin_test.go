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

	if got := osCollect(s, newBaselines(), "cpu_usage", nil); got.Kind != KindUnsupported ||
		!strings.HasPrefix(got.Summary, reasonUnsupported+": ") || !strings.Contains(got.Summary, "解析失敗") {
		t.Errorf("cpu_usage = %+v, want unsupported 註明解析失敗", got)
	}
	mem := osCollect(s, newBaselines(), "memory", nil)
	for _, c := range []string{"available_bytes", "used_percent"} {
		if f := mem.Fields[c]; f.Kind != KindUnsupported || !strings.HasPrefix(f.Summary, reasonUnsupported+": ") || !strings.Contains(f.Summary, "解析失敗") {
			t.Errorf("memory.%s = %+v, want unsupported 註明解析失敗", c, f)
		}
	}
	if vals(mem)["total_bytes"] == "" {
		t.Errorf("memory.total_bytes 應不受影響：%+v", mem)
	}
	if got := osCollect(s, newBaselines(), "uptime_seconds", nil); got.Fields[SingleField].Kind != KindValue {
		t.Errorf("uptime_seconds = %+v, want value", got)
	}

	// 2. 移除掛鉤重建：可用量 ≤ 總量
	s = newOSSampler()
	mem = osCollect(s, newBaselines(), "memory", nil)
	a, errA := strconv.ParseUint(vals(mem)["available_bytes"], 10, 64)
	tt, errT := strconv.ParseUint(vals(mem)["total_bytes"], 10, 64)
	if errA != nil || errT != nil || a > tt {
		t.Errorf("memory = %+v", mem)
	}
}
