//go:build unix

package daemon

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"monitor-agent/internal/config"
	"monitor-agent/internal/plugin"
)

// ADR01：鎖被占用時回錯誤並指出 agent_id、鎖檔與持有者 PID；釋放後可再取得；鎖目錄不存在即失敗
func TestADR01LockFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "agent-01.lock")
	l, err := acquireLock(p, "agent-01")
	if err != nil {
		t.Fatal(err)
	}
	_, err = acquireLock(p, "agent-01")
	want := []string{"agent-01", p, fmt.Sprintf("pid %d", os.Getpid())}
	for _, w := range want {
		if err == nil || !strings.Contains(err.Error(), w) {
			t.Fatalf("second acquire err = %v, want containing %q", err, w)
		}
	}
	l.Release()
	l2, err := acquireLock(p, "agent-01")
	if err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
	l2.Release()

	if _, err := acquireLock(filepath.Join(t.TempDir(), "missing", "a.lock"), "agent-01"); err == nil {
		t.Fatal("acquire in missing dir succeeded")
	}
}

// ADR01：同一 agent_id 換狀態目錄、或不同 agent_id 共用狀態目錄的第二個實例都以 exit 1 拒絕啟動
func TestADR01SecondInstance(t *testing.T) {
	first := moduleSnap(t, "v1", "val")
	h := newHarness(t, fixedLoad(first, nil))
	h.env.Modules = map[string]plugin.Registration{"val": registration(valueModule{})}
	h.run(t, "cfg", 2)

	sameID := moduleSnap(t, "v1", "val") // 另一個狀態目錄
	sameDir := moduleSnap(t, "v1", "val")
	sameDir.Collector.AgentID, sameDir.Collector.StateDir = "agent-02", first.Collector.StateDir
	for name, c := range map[string]struct {
		lock string
		snap *config.Snapshot
	}{
		"same agent_id":  {filepath.Join(h.env.LockDir, "agent-01.lock"), sameID},
		"same state_dir": {filepath.Join(first.Collector.StateDir, dirLockName), sameDir},
	} {
		t.Run(name, func(t *testing.T) {
			h2 := newHarness(t, fixedLoad(c.snap, nil))
			h2.env.LockDir = h.env.LockDir
			h2.env.Modules = h.env.Modules
			if code := Run("cfg", h2.env); code != 1 {
				t.Fatalf("exit = %d, want 1", code)
			}
			if !strings.Contains(h2.log.String(), c.lock) {
				t.Fatalf("log lacks lock path %s:\n%s", c.lock, h2.log.String())
			}
		})
	}
}
