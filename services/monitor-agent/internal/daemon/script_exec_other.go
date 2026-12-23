//go:build !unix

package daemon

// 非 unix 平台不在交付目標內，無程序群組可用；script 一律判為無法啟動。

import (
	"errors"
	"os"
	"os/exec"
)

func startGrouped(*exec.Cmd) error { return errors.ErrUnsupported }

func killGroup(int) {}

func exitSignal(*os.ProcessState) (string, bool) { return "", false }
