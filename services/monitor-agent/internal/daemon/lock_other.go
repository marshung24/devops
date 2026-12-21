//go:build !unix

package daemon

// 非 unix 平台不在交付目標內，無 flock 可用；run 一律啟動失敗。

import "errors"

type fileLock struct{}

func acquireLock(path, agentID string) (*fileLock, error) {
	return nil, errors.New("lock " + path + ": unsupported platform")
}

func (l *fileLock) Release() {}
