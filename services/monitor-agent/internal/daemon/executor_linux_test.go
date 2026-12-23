package daemon

// 結果判定接真 script（D01-FL08 script 列）：以 testdata 的 probe.sh 執行，經 Execute 寫入。

import (
	"context"
	"strings"
	"testing"

	"monitor-agent/internal/store"
)

// script 的 exit 非 0、被信號終止與無法啟動各寫一筆對應狀態，error_summary 帶 stderr、信號名或固定說明
func TestExecute_Script(t *testing.T) {
	cases := []struct {
		name, script, mode, status, summary string
	}{
		{"nonzero exit", "probe.sh", "fail", store.StatusNonzeroExit, "boom"},
		{"signal", "probe.sh", "signal", store.StatusNonzeroExit, "SIGTERM"},
		{"start failed", "no-such.sh", "", store.StatusStartFailed, noteStartFailed},
		{"exit 0 text", "probe.sh", "exact", store.StatusSuccess, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			out := &appendStore{}
			var rel int
			r := scriptRound(t, c.script, 5, &rel, c.mode)
			r.DefVersion = "v1"
			NewExecutor(SystemClock(), nil, out, nil).Execute(context.Background(), r)
			rs := out.snapshot()
			if len(rs) != 1 || rs[0].Status != c.status || rs[0].DurationMS == nil || rel != 1 {
				t.Fatalf("records = %+v, released = %d", rs, rel)
			}
			if c.status == store.StatusSuccess {
				if v, ok := valueOf(rs[0].Values); !ok || len(v) != scriptStdoutMax {
					t.Fatalf("value missing or wrong size")
				}
				return
			}
			if rs[0].ErrorSummary == nil || !strings.Contains(*rs[0].ErrorSummary, c.summary) {
				t.Fatalf("error_summary = %v", rs[0].ErrorSummary)
			}
		})
	}
}
