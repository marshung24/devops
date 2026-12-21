package daemon

// 自訂 script 子程序執行（D01-FL07、D01-ADR04）：依 D01-IF07 組命令，在獨立程序群組執行，
// 逾時、stdout 超限或停機時以 SIGKILL 終止整個群組；只回原始結果，狀態判定由結果判定負責。

import (
	"context"
	"os"
	"os/exec"
	"os/user"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"monitor-agent/internal/config"
)

const (
	// scriptStdoutMax 是 stdout 上限（D01-IF07），超過即輸出超限
	scriptStdoutMax = 65536
	// scriptStderrKeep 是 stderr 摘要保留的尾端位元組數（D01-IF07）
	scriptStderrKeep = 1024
	// scriptWaitDelay 是 leader 結束後等管線關閉的上限；群組外的孫程序抓住管線時不無限等
	scriptWaitDelay = 2 * time.Second
	// scriptPath 是 script 的固定 PATH（D01-IF07）
	scriptPath = "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"
)

// ScriptResult 是一次 script 執行的原始結果，供結果判定依 D01-IF07 解讀表轉成 D01-IF09 狀態。
//   - ObservedAt：啟動前一刻的牆鐘（UTC）；Duration：單調時鐘量的耗時，逾時者量到判定逾時。
//   - StartErr：非 nil 表無法啟動，其餘欄位除時間外皆為零值。
//   - TimedOut、Overflow：逾時、stdout 超限；兩者都會終止整個群組，可能同時成立。
//   - ExitCode：正常結束的 exit code；被信號終止或未啟動為 -1。Signal：被信號終止時的信號名（如 SIGKILL）。
//   - Stdout：原文，至多 64 KiB；Overflow 時為 nil。Stderr：摘要，見 stderrSummary。
//
// 停機取消 ctx 時群組同樣被 SIGKILL，結果呈現為被信號終止，由呼叫端以 ctx.Err() 辨識。
type ScriptResult struct {
	ObservedAt time.Time
	Duration   time.Duration
	StartErr   error
	TimedOut   bool
	Overflow   bool
	ExitCode   int
	Signal     string
	Stdout     []byte
	Stderr     string
}

// RunScript 執行 r.Item 的 script 並回傳原始結果；整個程序群組結束後才呼叫 r.ReleaseSlot()，包含無法啟動。
// 逾時以 clk 的單調時鐘計；ctx 取消時終止群組並返回。
func RunScript(ctx context.Context, clk Clock, r *Round) ScriptResult {
	defer r.ReleaseSlot()
	it := r.Item
	timeout := time.Duration(it.TimeoutSeconds) * time.Second

	out := &cappedWriter{max: scriptStdoutMax}
	errw := &tailWriter{keep: scriptStderrKeep}

	// 命令：直接執行（不經 shell）、stdin /dev/null、工作目錄 /、精簡環境、獨立程序群組
	cmd := &exec.Cmd{
		Path:      it.Script,
		Args:      append([]string{it.Script}, it.Args...),
		Env:       scriptEnv(it),
		Dir:       "/",
		Stdout:    out,
		Stderr:    errw,
		WaitDelay: scriptWaitDelay,
	}
	// 輸出管線的複製 goroutine 在 Process 設好後才啟動，讀 cmd.Process 無競態
	kill := func() { killGroup(cmd.Process.Pid) }
	out.onOverflow = kill

	res := ScriptResult{ExitCode: -1, ObservedAt: clk.Now()}
	start := clk.Mono()
	if err := startGrouped(cmd); err != nil {
		res.Duration = clk.Mono() - start
		res.StartErr = err
		return res
	}

	// 看守：逾時或 ctx 取消就殺整個群組；Wait 先返回則不動作
	done := make(chan struct{})
	wctx, stop := context.WithCancel(ctx)
	watched := make(chan struct{})
	var timedAt time.Duration
	go func() {
		defer close(watched)
		fired := clk.SleepUntil(wctx, start+timeout)
		select {
		case <-done:
			return
		default:
		}
		if fired {
			res.TimedOut = true
			timedAt = clk.Mono()
		}
		kill()
	}()

	_ = cmd.Wait() // 結束方式看 ProcessState；WaitDelay 關管線造成的 ErrWaitDelay 不算失敗
	end := clk.Mono()
	close(done)
	stop()
	<-watched
	kill() // 清掉 leader 結束後殘留的同群組程序

	res.Duration = end - start
	if res.TimedOut {
		res.Duration = timedAt - start
	}
	res.Overflow = out.overflowed()
	if !res.Overflow {
		res.Stdout = out.bytes()
	}
	res.Stderr = stderrSummary(errw.bytes(), errw.truncated())

	// 結束方式：被信號終止記信號名，否則記 exit code
	if st := cmd.ProcessState; st != nil {
		if sig, ok := exitSignal(st); ok {
			res.Signal = sig
		} else {
			res.ExitCode = st.ExitCode()
		}
	}
	return res
}

// scriptEnv 組 D01-IF07 的環境變數：固定變數、收集器有設的 TMPDIR、項目 env（secret 內容）；依名稱排序
func scriptEnv(it config.Item) []string {
	env := []string{
		"PATH=" + scriptPath,
		"LANG=C",
		"MONITOR_AGENT_ITEM_ID=" + it.ID,
		"MONITOR_AGENT_VALUE_TYPE=" + it.ValueType,
		"MONITOR_AGENT_TIMEOUT_MS=" + strconv.Itoa(it.TimeoutSeconds*1000),
	}
	if h := collectorHome(); h != "" {
		env = append(env, "HOME="+h)
	}
	if v, ok := os.LookupEnv("TMPDIR"); ok {
		env = append(env, "TMPDIR="+v)
	}
	for k, v := range it.Env {
		if s, ok := v.(config.Secret); ok {
			env = append(env, k+"="+string(s.Bytes()))
		}
	}
	slices.Sort(env)
	return env
}

// collectorHome 取收集器帳號的家目錄：帳號資料庫為準，查不到才退回程序的 HOME
var collectorHome = sync.OnceValue(func() string {
	if u, err := user.Current(); err == nil && u.HomeDir != "" {
		return u.HomeDir
	}
	return os.Getenv("HOME")
})

// stderrSummary 把 stderr 尾端轉成摘要：截斷過時先略過開頭殘缺的 UTF-8 續位元組，非法位元組逐一換 U+FFFD
func stderrSummary(b []byte, truncated bool) string {
	if truncated {
		for i := 0; i < utf8.UTFMax-1 && len(b) > 0 && !utf8.RuneStart(b[0]); i++ {
			b = b[1:]
		}
	}
	var sb strings.Builder
	for len(b) > 0 {
		r, n := utf8.DecodeRune(b)
		sb.WriteRune(r) // 非法位元組 DecodeRune 回 RuneError、寬度 1
		b = b[n:]
	}
	return sb.String()
}

// cappedWriter 收 stdout；累計超過 max 即標記超限並觸發 onOverflow 一次，之後的資料丟棄但照常回報寫入成功
type cappedWriter struct {
	max        int
	onOverflow func()

	mu   sync.Mutex
	buf  []byte
	over bool
}

func (w *cappedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.over {
		return len(p), nil
	}
	if len(w.buf)+len(p) > w.max {
		w.over = true
		w.buf = nil
		w.onOverflow()
		return len(p), nil
	}
	w.buf = append(w.buf, p...)
	return len(p), nil
}

func (w *cappedWriter) overflowed() bool { w.mu.Lock(); defer w.mu.Unlock(); return w.over }
func (w *cappedWriter) bytes() []byte    { w.mu.Lock(); defer w.mu.Unlock(); return w.buf }

// tailWriter 只保留最後 keep 個位元組，並記住是否丟過開頭
type tailWriter struct {
	keep int

	mu    sync.Mutex
	buf   []byte
	trunc bool
}

func (w *tailWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	if d := len(w.buf) - w.keep; d > 0 {
		w.buf = append(w.buf[:0], w.buf[d:]...)
		w.trunc = true
	}
	return len(p), nil
}

func (w *tailWriter) bytes() []byte   { w.mu.Lock(); defer w.mu.Unlock(); return w.buf }
func (w *tailWriter) truncated() bool { w.mu.Lock(); defer w.mu.Unlock(); return w.trunc }
