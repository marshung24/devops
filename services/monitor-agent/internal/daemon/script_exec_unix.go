//go:build unix

package daemon

// script 程序群組的 unix 實作：以 Setpgid 讓 script 自成群組，終止時對 −pgid 送 SIGKILL。

import (
	"os"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

// startGrouped 讓 cmd 以自己為 leader 的新程序群組啟動；pgid 即 leader 的 pid
func startGrouped(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd.Start()
}

// killGroup 對 pgid 群組送 SIGKILL（D01-ADR04）；群組已空時忽略錯誤。pgid ≤ 0 不動作，避免誤殺自身群組
func killGroup(pgid int) {
	if pgid > 0 {
		_ = syscall.Kill(-pgid, syscall.SIGKILL)
	}
}

// exitSignal 回傳程序被信號終止時的信號名（如 SIGKILL）
func exitSignal(st *os.ProcessState) (string, bool) {
	ws, ok := st.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() {
		return "", false
	}
	return unix.SignalName(ws.Signal()), true
}
