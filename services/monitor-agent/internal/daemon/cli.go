package daemon

// 命令列與子指令（D01-IF01）：run 前景常駐、version 印版本；除 version 外拒絕以 root 執行。
// exit code：0 正常、1 拒絕 root／啟動失敗／API 運行期失敗、2 用法錯誤。

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"runtime"
	"syscall"

	"monitor-agent/internal/api"
)

const usage = `usage:
  monitor-agent run --config <path> [--log-level debug|info|warn|error] [--log-file <path>]
  monitor-agent version
`

// geteuid 取有效 UID；測試替換以模擬 root 或一般帳號
var geteuid = os.Geteuid

// logLevels 是 --log-level 接受的值
var logLevels = map[string]slog.Level{
	"debug": slog.LevelDebug, "info": slog.LevelInfo, "warn": slog.LevelWarn, "error": slog.LevelError,
}

// command 是解析後的子指令；config、level、logFile 只在 run 有意義
type command struct {
	name    string
	config  string
	level   slog.Level
	logFile string // 空字串表示 log 走 stderr
}

// Main 是 monitor-agent 的進入點：args 不含程式名，version、commit 由建置寫入；回傳 exit code。
func Main(args []string, version, commit string) int {
	return cli(args, version, commit, os.Stdout, os.Stderr)
}

func cli(args []string, version, commit string, stdout, stderr io.Writer) int {
	b := api.BuildInfo{Version: version, Commit: commit, GoVersion: runtime.Version(), Platform: runtime.GOOS + "/" + runtime.GOARCH}
	cmd, err := parseArgs(args)
	if err == nil && cmd.name == "version" {
		fmt.Fprintf(stdout, "monitor-agent %s commit=%s %s %s\n", b.Version, b.Commit, b.GoVersion, b.Platform)
		return 0
	}
	if geteuid() == 0 {
		fmt.Fprintln(stderr, "refuse to run as root")
		return 1
	}
	if err != nil {
		fmt.Fprintf(stderr, "%v\n%s", err, usage)
		return 2
	}

	// run：log 走 stderr 或 --log-file；其他層經 slog 預設 logger 輸出的紀錄同樣套用白名單
	w := stderr
	if cmd.logFile != "" {
		f, err := openLogFile(cmd.logFile)
		if err != nil {
			fmt.Fprintf(stderr, "open --log-file: %v\n", err)
			return 1
		}
		w = f
	}
	log := NewLogger(w, cmd.level)
	slog.SetDefault(log)
	sig := make(chan os.Signal, 4)
	signal.Notify(sig, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sig)
	return Run(cmd.config, Env{Log: log, Build: b, Signals: sig})
}

// parseArgs 解析子指令與旗標；不認得的子指令、多餘參數、缺 --config 或等級不合法都回用法錯誤
func parseArgs(args []string) (command, error) {
	if len(args) == 0 {
		return command{}, errors.New("missing subcommand")
	}
	switch args[0] {
	case "version":
		if len(args) > 1 {
			return command{}, errors.New("version takes no arguments")
		}
		return command{name: "version"}, nil
	case "run":
	default:
		return command{}, fmt.Errorf("unknown subcommand %q", args[0])
	}

	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	path := fs.String("config", "", "")
	level := fs.String("log-level", "info", "")
	logFile := fs.String("log-file", "", "")
	if err := fs.Parse(args[1:]); err != nil {
		return command{}, err
	}
	if fs.NArg() > 0 {
		return command{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *path == "" {
		return command{}, errors.New("--config is required")
	}
	lv, ok := logLevels[*level]
	if !ok {
		return command{}, fmt.Errorf("invalid --log-level %q", *level)
	}
	return command{name: "run", config: *path, level: lv, logFile: *logFile}, nil
}
