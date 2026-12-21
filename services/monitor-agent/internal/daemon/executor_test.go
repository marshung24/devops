package daemon

// 結果判定與寫入（D01-FL08、DAT02、ERR02）的測試；替身另見 fake_test.go 與 module_exec_test.go。

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"monitor-agent/internal/plugin"
	"monitor-agent/internal/store"
)

// appendStore 記下每次 Append 的結果；errs 依序作為各次回傳的錯誤，用完後回 nil
type appendStore struct {
	mu      sync.Mutex
	results []store.Result
	errs    []error
}

func (s *appendStore) Append(_ context.Context, r store.Result) (store.Identity, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.results = append(s.results, r)
	if len(s.errs) > 0 {
		err := s.errs[0]
		s.errs = s.errs[1:]
		return store.Identity{}, err
	}
	return store.Identity{Seq: int64(len(s.results))}, nil
}

func (s *appendStore) snapshot() []store.Result {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]store.Result(nil), s.results...)
}

// T01-TC40：判定表每一列對應到正確狀態代碼，只有 success 記值；信號名與固定說明行寫進 error_summary
func TestTC40_JudgeTable(t *testing.T) {
	type row struct {
		name    string
		res     store.Result
		status  string
		summary []string // error_summary 須依序含的片段
	}
	sc := func(vt string, sr ScriptResult) store.Result { return judgeScript(vt, sr) }
	rows := []row{
		{"start_failed", sc("number", ScriptResult{StartErr: errors.New("no such file"), ExitCode: -1}),
			store.StatusStartFailed, []string{noteStartFailed, "no such file"}},
		{"timeout wins over overflow", sc("number", ScriptResult{TimedOut: true, Overflow: true, ExitCode: -1, Signal: "SIGKILL", Stderr: "e"}),
			store.StatusTimeout, []string{noteScriptTimeout, "e"}},
		{"output_too_large", sc("text", ScriptResult{Overflow: true, ExitCode: -1, Signal: "SIGKILL", Stderr: "e"}),
			store.StatusOutputTooLarge, []string{"e"}},
		{"signal", sc("number", ScriptResult{ExitCode: -1, Signal: "SIGTERM", Stdout: []byte("1")}),
			store.StatusNonzeroExit, []string{"SIGTERM"}},
		{"sigkill", sc("number", ScriptResult{ExitCode: -1, Signal: "SIGKILL"}),
			store.StatusNonzeroExit, []string{"SIGKILL"}},
		{"nonzero exit", sc("number", ScriptResult{ExitCode: 2, Stdout: []byte("1"), Stderr: "boom"}),
			store.StatusNonzeroExit, []string{"boom"}},
		{"exit 0 literal ok", sc("number", ScriptResult{Stdout: []byte("42\n"), Stderr: "warn"}), store.StatusSuccess, nil},
		{"exit 0 literal bad", sc("number", ScriptResult{Stdout: []byte("abc"), Stderr: "x"}),
			store.StatusTypeMismatch, []string{"x"}},
		{"module timeout", judgeModule(ModuleResult{TimedOut: true}), store.StatusTimeout, []string{noteModuleTimeout}},
		{"module value", judgeModule(ModuleResult{Outcome: plugin.Value("7")}), store.StatusSuccess, nil},
		{"module unsupported", judgeModule(ModuleResult{Outcome: plugin.Fail(plugin.KindUnsupported, "r", "u")}),
			store.StatusUnsupported, []string{"r: u"}},
		{"module no_baseline", judgeModule(ModuleResult{Outcome: plugin.Fail(plugin.KindNoBaseline, "r", "n")}),
			store.StatusNoBaseline, []string{"r: n"}},
		{"module type_mismatch", judgeModule(ModuleResult{Outcome: plugin.Fail(plugin.KindTypeMismatch, "r", "t")}),
			store.StatusTypeMismatch, []string{"r: t"}},
		{"module error", judgeModule(ModuleResult{Outcome: plugin.Fail(plugin.KindError, "r", "e")}),
			store.StatusModuleError, []string{"r: e"}},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			if r.res.Status != r.status {
				t.Fatalf("status = %q, want %q", r.res.Status, r.status)
			}
			if (r.status == store.StatusSuccess) != (r.res.Value != nil) {
				t.Fatalf("value = %v for %s", r.res.Value, r.status)
			}
			if r.status == store.StatusSuccess {
				if r.res.ErrorSummary != nil {
					t.Fatalf("success has error_summary %q", *r.res.ErrorSummary)
				}
				return
			}
			if r.res.ErrorSummary == nil {
				t.Fatal("error_summary missing")
			}
			s := *r.res.ErrorSummary
			for _, part := range r.summary {
				i := strings.Index(s, part)
				if i < 0 {
					t.Fatalf("error_summary %q lacks %q", s, part)
				}
				s = s[i+len(part):]
			}
		})
	}

	// 值原樣寫入：script 取字面、模組取 Outcome 的值；耗時無條件捨去到毫秒
	if v := rows[6].res.Value; *v != "42" {
		t.Errorf("script value = %q", *v)
	}
	if v := rows[9].res.Value; *v != "7" {
		t.Errorf("module value = %q", *v)
	}
	if d := judgeModule(ModuleResult{Elapsed: 1999 * time.Microsecond, Outcome: plugin.Value("1")}).DurationMS; *d != 1 {
		t.Errorf("duration_ms = %d, want 1", *d)
	}
}

// T01-TC41：script 的型別字面依 D01-IF07 判定合格與否
func TestTC41_ScriptLiteral(t *testing.T) {
	cases := []struct {
		vt, out string
		want    string // 空字串表示 type_mismatch
	}{
		{"bool", "1\n", "true"}, {"bool", "0", "false"}, {"bool", " true ", "true"}, {"bool", "TRUE", ""},
		{"number", "-1.50e3", "-1.50e3"}, {"number", " 7 \r\n", "7"}, {"number", "+1", ""},
		{"number", "0x10", ""}, {"number", "NaN", ""}, {"number", "1.", ""},
		{"text", "  hi  \n", "  hi  "}, {"text", "a\xffb", ""},
		{"json", `{"a":1} {"b":2}`, ""}, {"json", "[1,", ""},
	}
	for _, c := range cases {
		got, ok := scriptLiteral(c.vt, []byte(c.out))
		if c.want == "" {
			if ok {
				t.Errorf("%s %q = %q, want type_mismatch", c.vt, c.out, got)
			}
			continue
		}
		if !ok || got != c.want {
			t.Errorf("%s %q = %q, %v; want %q", c.vt, c.out, got, ok, c.want)
		}
	}
	// 合格的 json 原文不重排；空 text 合格
	if got, ok := scriptLiteral("json", []byte("{\"b\":1,\"a\":[2]}\n")); !ok || got != `{"b":1,"a":[2]}` {
		t.Errorf("json = %q, %v", got, ok)
	}
	if got, ok := scriptLiteral("text", []byte("\n")); !ok || got != "" {
		t.Errorf("empty text = %q, %v", got, ok)
	}
}

// T01-TC38 寫入部分：到期即寫入 timeout（耗時 ≥ 逾時、含固定說明），下一格點寫 previous_running 略過，遲到結果不寫
func TestTC38_TimeoutWritten(t *testing.T) {
	clk := NewFakeClock(t0)
	st, out := &recStore{}, &appendStore{}
	m := newBlockingModule()
	reg := plugin.NewRegistry(map[string]plugin.Registration{"block": {New: func(*plugin.Baselines) plugin.Module { return m }}})
	ex := NewExecutor(clk, reg, out, nil)
	snap := snapOf("v1", "a", 1)
	snap.Items[0].Module, snap.Items[0].TimeoutSeconds = "block", 1 // 逾時以秒為單位，以 1 秒代 100 ms

	s := New(clk, st, &fakeReg{}, ex, 8)
	defer s.Stop()
	apply(t, s, clk, snap)

	// 步驟 1：10:01 派出 a，推進 1 秒到期，寫入 timeout
	clk.Advance(30 * time.Second)
	<-m.entered
	waitFor(t, "loop and deadline sleeping", func() bool { return clk.Waiters() == 2 })
	clk.Advance(time.Second)
	waitFor(t, "timeout written", func() bool { return len(out.snapshot()) == 1 })
	r := out.snapshot()[0]
	slot := t0.Add(30 * time.Second)
	if r.Status != store.StatusTimeout || r.ItemID != "a" || r.DefVersion != "v1" || !r.SlotAt.Equal(slot) ||
		!r.ObservedAt.Equal(slot) || r.Value != nil || *r.DurationMS < 1000 {
		t.Fatalf("timeout record = %+v", r)
	}
	if r.ErrorSummary == nil || !strings.Contains(*r.ErrorSummary, noteModuleTimeout) {
		t.Fatalf("error_summary = %v", r.ErrorSummary)
	}

	// 步驟 2：10:02 上一輪仍未返回，寫入 previous_running 略過，observed_at 為判定時刻、duration_ms 為空
	clk.Advance(59 * time.Second)
	waitFor(t, "skip written", func() bool { return len(out.snapshot()) == 2 })
	r = out.snapshot()[1]
	if r.Status != store.StatusSkipped || r.SkipReason != store.SkipPreviousRunning || r.DurationMS != nil ||
		r.ErrorSummary != nil || !r.SlotAt.Equal(slot.Add(time.Minute)) || !r.ObservedAt.Equal(clk.Now()) {
		t.Fatalf("skip record = %+v", r)
	}

	// 步驟 3：放行模組回傳 1，名額收回後仍只有兩筆，第一個格點沒有 success
	m.release <- plugin.Value("1")
	waitFor(t, "slot released", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return !s.running["a"] && len(s.sem) == 0 })
	if rs := out.snapshot(); len(rs) != 2 {
		t.Fatalf("records = %+v", rs)
	}
}

// 停機取消的輪次視同被打斷：不判定、不寫入
func TestExecute_CanceledNotWritten(t *testing.T) {
	clk := NewFakeClock(t0)
	out := &appendStore{}
	m := newBlockingModule()
	reg := plugin.NewRegistry(map[string]plugin.Registration{"block": {New: func(*plugin.Baselines) plugin.Module { return m }}})
	ex := NewExecutor(clk, reg, out, nil)
	r, _ := roundOf(snapOf("v1", "a", 1).Items[0], 1)
	r.Item.Module = "block"

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { ex.Execute(ctx, r); close(done) }()
	<-m.entered
	cancel()
	<-done
	m.release <- plugin.Value("1")
	if rs := out.snapshot(); len(rs) != 0 {
		t.Fatalf("records = %+v", rs)
	}
}

// D01-ERR02：寫入失敗不重試；log 只在轉為失敗與恢復成功時各記一次，canceled 不算失敗
func TestERR02_WriteFailureLoggedOnTransition(t *testing.T) {
	clk := NewFakeClock(t0)
	unavailable := &store.Error{Code: store.CodeUnavailable}
	out := &appendStore{errs: []error{
		unavailable, unavailable, &store.Error{Code: store.CodeCanceled}, &store.Error{Code: store.CodeCorrupt}, nil, nil,
	}}
	var logs bytes.Buffer
	ex := NewExecutor(clk, nil, out, slog.New(slog.NewTextHandler(&logs, nil)))
	r := &Round{Item: snapOf("v1", "a", 1).Items[0], DefVersion: "v1", SlotAt: t0}

	for range 6 {
		ex.Skip(context.Background(), r, store.SkipConcurrencyFull, clk.Now())
	}
	if n := len(out.snapshot()); n != 6 {
		t.Fatalf("appends = %d, want 6 (no retry)", n)
	}
	got := logs.String()
	if c := strings.Count(got, "store write failed"); c != 1 || !strings.Contains(got, "code=store_unavailable") {
		t.Fatalf("failed logs = %d:\n%s", c, got)
	}
	if c := strings.Count(got, "store write recovered"); c != 1 {
		t.Fatalf("recovered logs = %d:\n%s", c, got)
	}
}
