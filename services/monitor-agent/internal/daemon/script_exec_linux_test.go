package daemon

// script 子程序執行（T01-TC39、D01-IF07 呼叫方式與上限）：以 testdata 的真 script 執行，存活判定讀 /proc。

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"monitor-agent/internal/config"
)

// scriptRound 建立指向 testdata/<name> 的輪次；release 被呼叫時累加 *released
func scriptRound(t *testing.T, name string, timeoutSec int, released *int, args ...string) *Round {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return &Round{
		Item:    config.Item{ID: "s.item", Script: p, Args: args, TimeoutSeconds: timeoutSec, ValueType: "text"},
		release: func() { *released++ },
	}
}

// readPIDs 讀 script 寫出的 pid 檔，每行一個 PID
func readPIDs(t *testing.T, path string) []int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var pids []int
	for _, f := range strings.Fields(string(data)) {
		n, err := strconv.Atoi(f)
		if err != nil {
			t.Fatal(err)
		}
		pids = append(pids, n)
	}
	return pids
}

// alive 判定 PID 仍存活：/proc 項目存在且非 zombie（孤兒的回收時機取決於 init，不算存活）
func alive(pid int) bool {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return false
	}
	s := string(data)
	i := strings.LastIndexByte(s, ')')
	return i < 0 || len(s) < i+3 || s[i+2] != 'Z'
}

// TC39：逾時殺整個群組；setsid 脫離的孫程序抓住管線時仍及時返回；無法啟動時釋放名額
func TestRunScriptGroup(t *testing.T) {
	clk := SystemClock()

	t.Run("timeout kills whole group", func(t *testing.T) {
		pidf := filepath.Join(t.TempDir(), "pids")
		var rel int
		res := RunScript(context.Background(), clk, scriptRound(t, "group.sh", 1, &rel, pidf))
		if !res.TimedOut || res.Signal != "SIGKILL" {
			t.Fatalf("TimedOut=%v Signal=%q, want true SIGKILL", res.TimedOut, res.Signal)
		}
		if res.Duration < time.Second || res.Duration > 3*time.Second {
			t.Errorf("Duration=%v, want about 1s", res.Duration)
		}
		pids := readPIDs(t, pidf)
		if len(pids) != 3 {
			t.Fatalf("pids=%v, want leader and two children", pids)
		}
		waitFor(t, "group gone", func() bool {
			for _, p := range pids {
				if alive(p) {
					return false
				}
			}
			return true
		})
		if rel != 1 {
			t.Errorf("released %d times, want 1", rel)
		}
	})

	t.Run("setsid grandchild does not block return", func(t *testing.T) {
		pidf := filepath.Join(t.TempDir(), "pids")
		var rel int
		begin := time.Now()
		res := RunScript(context.Background(), clk, scriptRound(t, "setsid.sh", 10, &rel, pidf))
		took := time.Since(begin)
		pids := readPIDs(t, pidf)
		t.Cleanup(func() {
			for _, p := range pids {
				_ = syscall.Kill(p, syscall.SIGKILL)
			}
		})
		if res.StartErr != nil || res.TimedOut || res.ExitCode != 0 || res.Signal != "" {
			t.Fatalf("res=%+v, want exit 0", res)
		}
		if took > scriptWaitDelay+2*time.Second {
			t.Errorf("returned after %v, want bounded by WaitDelay", took)
		}
		if len(pids) != 1 || !alive(pids[0]) {
			t.Errorf("setsid sleep %v should still be alive", pids)
		}
		if rel != 1 {
			t.Errorf("released %d times, want 1", rel)
		}
	})

	t.Run("start failure releases slot", func(t *testing.T) {
		var rel int
		res := RunScript(context.Background(), clk, scriptRound(t, "no-such.sh", 5, &rel))
		if res.StartErr == nil || res.ExitCode != -1 || res.ObservedAt.IsZero() {
			t.Fatalf("res=%+v, want StartErr", res)
		}
		if rel != 1 {
			t.Errorf("released %d times, want 1", rel)
		}
	})
}

// D01-IF07 呼叫方式：環境變數只給清單內的、secret 以內容帶入、工作目錄 /、stdin 為空、argv 帶參數
func TestRunScriptInvocation(t *testing.T) {
	dir := t.TempDir()
	sec := filepath.Join(dir, "pass")
	if err := os.WriteFile(sec, []byte("s3cr3t\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tree, errs := config.NewTrust().ResolveRefs(&config.Config{Dir: dir},
		map[string]any{"DB_PASS": map[string]any{"secret_file": "pass"}}, config.Error{}, config.AllSecret)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	t.Setenv("TMPDIR", "/tmp/x")
	t.Setenv("LEAK_ME", "1")

	var rel int
	r := scriptRound(t, "probe.sh", 7, &rel, "env", "a b", "c")
	r.Item.Env = tree.(map[string]any)
	res := RunScript(context.Background(), SystemClock(), r)
	if res.ExitCode != 0 || res.Signal != "" || res.TimedOut {
		t.Fatalf("res=%+v", res)
	}

	got := map[string]string{}
	for _, l := range strings.Split(strings.TrimRight(string(res.Stdout), "\n"), "\n") {
		k, v, _ := strings.Cut(l, "=")
		got[k] = v
	}
	want := map[string]string{
		"PATH":                     scriptPath,
		"HOME":                     collectorHome(),
		"LANG":                     "C",
		"TMPDIR":                   "/tmp/x",
		"MONITOR_AGENT_ITEM_ID":    "s.item",
		"MONITOR_AGENT_VALUE_TYPE": "text",
		"MONITOR_AGENT_TIMEOUT_MS": "7000",
		"DB_PASS":                  "s3cr3t",
		"PWD_IS":                   "/",
		"STDIN":                    "",
		"ARGS":                     "a b c",
	}
	// sh 自行補上的 PWD、SHLVL、_ 不屬收集器給的環境
	for _, k := range []string{"PWD", "SHLVL", "_", "OLDPWD"} {
		delete(got, k)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s=%q, want %q", k, got[k], v)
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			t.Errorf("unexpected env %s", k)
		}
	}
}

// D01-IF07 上限與結束方式：超限立即終止群組、恰 64 KiB 不超限、非 0 結束附 stderr、被信號終止記信號名、停機取消終止
func TestRunScriptOutcomes(t *testing.T) {
	clk := SystemClock()
	var rel int

	res := RunScript(context.Background(), clk, scriptRound(t, "probe.sh", 20, &rel, "big"))
	if !res.Overflow || res.TimedOut || res.Stdout != nil || res.Duration > 5*time.Second {
		t.Errorf("big: Overflow=%v TimedOut=%v len=%d Duration=%v", res.Overflow, res.TimedOut, len(res.Stdout), res.Duration)
	}

	res = RunScript(context.Background(), clk, scriptRound(t, "probe.sh", 20, &rel, "exact"))
	if res.Overflow || len(res.Stdout) != scriptStdoutMax || res.ExitCode != 0 {
		t.Errorf("exact: Overflow=%v len=%d exit=%d", res.Overflow, len(res.Stdout), res.ExitCode)
	}

	res = RunScript(context.Background(), clk, scriptRound(t, "probe.sh", 20, &rel, "fail"))
	if res.ExitCode != 3 || res.Stderr != "boom\n" {
		t.Errorf("fail: exit=%d stderr=%q", res.ExitCode, res.Stderr)
	}

	res = RunScript(context.Background(), clk, scriptRound(t, "probe.sh", 20, &rel, "signal"))
	if res.Signal != "SIGTERM" || res.ExitCode != -1 {
		t.Errorf("signal: Signal=%q exit=%d", res.Signal, res.ExitCode)
	}

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(200*time.Millisecond, cancel)
	pidf := filepath.Join(t.TempDir(), "pids")
	res = RunScript(ctx, clk, scriptRound(t, "group.sh", 20, &rel, pidf))
	if res.Signal != "SIGKILL" || res.TimedOut {
		t.Errorf("cancel: Signal=%q TimedOut=%v", res.Signal, res.TimedOut)
	}

	if rel != 5 {
		t.Errorf("released %d times, want 5", rel)
	}
}

// D01-IF07 stderr 摘要：只留尾端、截斷切在字元邊界、非法位元組逐一換 U+FFFD
func TestStderrSummary(t *testing.T) {
	w := &tailWriter{keep: scriptStderrKeep}
	_, _ = w.Write([]byte(strings.Repeat("x", 2000)))
	_, _ = w.Write([]byte("尾")) // 3 bytes；保留的開頭落在 x 上
	if got := stderrSummary(w.bytes(), w.truncated()); len(got) != scriptStderrKeep || !strings.HasSuffix(got, "尾") {
		t.Errorf("tail: len=%d suffix ok=%v", len(got), strings.HasSuffix(got, "尾"))
	}

	// 截斷後開頭剩「中」的後兩個續位元組：略過，不換成 U+FFFD
	w = &tailWriter{keep: 4}
	_, _ = w.Write([]byte("中ab"))
	if got := stderrSummary(w.bytes(), w.truncated()); got != "ab" {
		t.Errorf("boundary: %q, want \"ab\"", got)
	}

	if got := stderrSummary([]byte("a\xff\xfeb"), false); got != "a��b" {
		t.Errorf("invalid: %q", got)
	}
}
