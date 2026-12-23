//go:build unix

package daemon

// 單一實例鎖（D01-ADR01）：flock(LOCK_EX|LOCK_NB)，程序結束時由核心釋放，kill -9 後不需人工清理。
// 檔內的 PID 與 agent_id 只供被占用時的錯誤訊息，不參與判定。

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"syscall"
)

// fileLock 是持有中的鎖；Release 關檔即釋放，鎖檔本身保留
type fileLock struct{ f *os.File }

// acquireLock 以非阻塞獨占鎖鎖住 path（不存在就建 0600 檔，不建上層目錄），成功後寫入本程序 PID 與 agentID。
// 被占用時錯誤訊息含 agentID、鎖檔路徑與持有者 PID。
func acquireLock(path, agentID string) (*fileLock, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		holder := lockHolder(f)
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("agent_id %s already running: lock %s held by pid %s", agentID, path, holder)
		}
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	// 寫入失敗只影響他人看到的持有者 PID，不影響鎖本身
	_ = f.Truncate(0)
	_, _ = f.WriteAt([]byte(fmt.Sprintf("%d %s\n", os.Getpid(), agentID)), 0)
	return &fileLock{f: f}, nil
}

// lockHolder 讀鎖檔第一欄的 PID；讀不到或格式不符回 unknown
func lockHolder(f *os.File) string {
	b, _ := io.ReadAll(io.NewSectionReader(f, 0, 64))
	fields := bytes.Fields(b)
	if len(fields) > 0 {
		if _, err := strconv.Atoi(string(fields[0])); err == nil {
			return string(fields[0])
		}
	}
	return "unknown"
}

// Release 釋放鎖；重複呼叫無作用
func (l *fileLock) Release() {
	if l != nil && l.f != nil {
		l.f.Close()
		l.f = nil
	}
}
