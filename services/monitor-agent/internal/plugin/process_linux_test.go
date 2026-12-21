package plugin

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// startNamed 以指定程序名啟動 target：comm 取自執行檔名，故經同名 symlink 執行
func startNamed(t *testing.T, name, target string, args ...string) *exec.Cmd {
	t.Helper()
	link := filepath.Join(t.TempDir(), name)
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(link, args...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	return cmd
}

// waitState 等 pid 的 stat 狀態變為 want
func waitState(t *testing.T, pid int, want byte) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil {
			if _, s, ok := parseProcStat(b); ok && s == want {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("pid %d 未進入狀態 %c", pid, want)
}

// TestProcessAliveLinux：zombie 不算存活，hidepid 限制可見性時回錯誤而不是假（T01-TC50）
func TestProcessAliveLinux(t *testing.T) {
	suffix := fmt.Sprint(os.Getpid() % 100000)
	zombieName, liveName := "mazomb"+suffix, "malive"+suffix

	// 未 Wait 的已結束子程序維持 zombie，清理時才回收
	zombie := startNamed(t, zombieName, "/bin/true")
	defer zombie.Wait()
	live := startNamed(t, liveName, "/bin/sleep", "60")
	defer func() { live.Process.Kill(); live.Wait() }()
	waitState(t, zombie.Process.Pid, 'Z')

	m := &processModule{scan: defaultProcScan()}
	alive := func(m *processModule, name string) Outcome {
		return m.Collect(context.Background(), Request{Capability: "alive", Params: map[string]any{"name": name}})
	}
	if out := alive(m, zombieName); out.Kind != KindValue || out.Value != "false" {
		t.Errorf("zombie: %+v，期望 false", out)
	}
	if out := alive(m, liveName); out.Kind != KindValue || out.Value != "true" {
		t.Errorf("存活程序: %+v，期望 true", out)
	}

	hidden := &processModule{scan: linuxProcs{root: "/proc", mounts: "testdata/proc-mounts-hidepid"}.scan}
	if out := alive(hidden, liveName); out.Kind != KindError ||
		!strings.HasPrefix(out.Summary, reasonProcessVisibility+": ") {
		t.Errorf("hidepid=2: %+v，期望 error/%s", out, reasonProcessVisibility)
	}
}

// TestCheckVisibility 檢查 hidepid 值的判定：0／off 或無選項不受限，以最後一筆 /proc 掛載為準
func TestCheckVisibility(t *testing.T) {
	cases := map[string]bool{
		"proc /proc proc rw 0 0\n":                                       false,
		"proc /proc proc rw,hidepid=0 0 0\n":                             false,
		"proc /proc proc rw,hidepid=off 0 0\n":                           false,
		"proc /proc proc rw,hidepid=invisible 0 0\n":                     true,
		"proc /proc proc rw,hidepid=1 0 0\n":                             true,
		"proc /proc proc rw,hidepid=2 0 0\nproc /proc proc rw 0 0\n":     false,
		"proc /other proc rw,hidepid=2 0 0\nproc /proc proc rw 0 0\n":    false,
		"proc /proc proc rw 0 0\nproc /proc proc rw,hidepid=2,gid=1 0 0": true,
	}
	for content, want := range cases {
		p := filepath.Join(t.TempDir(), "mounts")
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		err := linuxProcs{root: "/proc", mounts: p}.checkVisibility()
		if (err != nil) != want {
			t.Errorf("%q: err=%v，期望受限=%v", content, err, want)
		}
	}
}

// TestParseProcStat 檢查程序名含括號與空白時仍取對狀態
func TestParseProcStat(t *testing.T) {
	comm, s, ok := parseProcStat([]byte("42 (a) b (c) S 1 2 3"))
	if !ok || comm != "a) b (c" || s != 'S' {
		t.Errorf("得 %q %c %v", comm, s, ok)
	}
	if _, _, ok := parseProcStat([]byte("42 (trunc")); ok {
		t.Errorf("殘缺內容應回 false")
	}
}
