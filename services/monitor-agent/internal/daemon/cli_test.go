package daemon

import (
	"bytes"
	"fmt"
	"runtime"
	"strings"
	"testing"
)

// asUID 在測試期間把有效 UID 換成 uid
func asUID(t *testing.T, uid int) {
	prev := geteuid
	geteuid = func() int { return uid }
	t.Cleanup(func() { geteuid = prev })
}

// IF01：version 一律可用（含 root）；除 version 外 root 一律 exit 1；用法錯誤 exit 2 並印用法
func TestIF01CommandLine(t *testing.T) {
	cases := []struct {
		name   string
		uid    int
		args   []string
		code   int
		stdout string
		stderr string
	}{
		{"version", 1000, []string{"version"}, 0,
			fmt.Sprintf("monitor-agent 1.2.3 commit=abc123 %s %s/%s\n", runtime.Version(), runtime.GOOS, runtime.GOARCH), ""},
		{"version as root", 0, []string{"version"}, 0, "monitor-agent 1.2.3", ""},
		{"run as root", 0, []string{"run", "--config", "/etc/monitor-agent/agent.toml"}, 1, "", "refuse to run as root"},
		{"no subcommand", 1000, nil, 2, "", "usage:"},
		{"unknown subcommand", 1000, []string{"start"}, 2, "", "usage:"},
		{"version extra arg", 1000, []string{"version", "x"}, 2, "", "usage:"},
		{"run without config", 1000, []string{"run"}, 2, "", "--config is required"},
		{"run bad level", 1000, []string{"run", "--config", "a.toml", "--log-level", "trace"}, 2, "", "invalid --log-level"},
		{"run unknown flag", 1000, []string{"run", "--config", "a.toml", "--foo"}, 2, "", "usage:"},
		{"run extra arg", 1000, []string{"run", "--config", "a.toml", "x"}, 2, "", "unexpected argument"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			asUID(t, c.uid)
			var out, errb bytes.Buffer
			code := cli(c.args, "1.2.3", "abc123", &out, &errb)
			if code != c.code || !strings.HasPrefix(out.String(), c.stdout) || !strings.Contains(errb.String(), c.stderr) {
				t.Fatalf("code %d stdout %q stderr %q", code, out.String(), errb.String())
			}
			if c.stdout == "" && out.Len() > 0 {
				t.Fatalf("unexpected stdout %q", out.String())
			}
		})
	}
}

// IF01：run 的 --log-level 預設 info，四個等級都接受
func TestIF01LogLevel(t *testing.T) {
	cmd, err := parseArgs([]string{"run", "--config", "a.toml"})
	if err != nil || cmd.config != "a.toml" || cmd.level.String() != "INFO" {
		t.Fatalf("default: %+v %v", cmd, err)
	}
	for name, lv := range logLevels {
		cmd, err := parseArgs([]string{"run", "--log-level", name, "--config", "a.toml"})
		if err != nil || cmd.level != lv {
			t.Fatalf("%s: %+v %v", name, cmd, err)
		}
	}
}

// --log-file 預設空字串（走 stderr），給值時帶入
func TestLogFileFlag(t *testing.T) {
	if cmd, _ := parseArgs([]string{"run", "--config", "a.toml"}); cmd.logFile != "" {
		t.Fatalf("default: %q", cmd.logFile)
	}
	if cmd, err := parseArgs([]string{"run", "--config", "a.toml", "--log-file", "/x/agent.log"}); err != nil || cmd.logFile != "/x/agent.log" {
		t.Fatalf("set: %+v %v", cmd, err)
	}
}
