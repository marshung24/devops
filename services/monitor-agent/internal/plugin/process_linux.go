package plugin

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// defaultProcScan 回傳讀本機 /proc 的程序表取樣
func defaultProcScan() procScan {
	return linuxProcs{root: "/proc", mounts: "/proc/mounts"}.scan
}

// defaultPidMax 回傳讀本機 /proc/sys/kernel/pid_max 的上限來源
func defaultPidMax() func() (uint64, error) { return linuxProcs{root: "/proc"}.pidMax }

// pidMax 取 <root>/sys/kernel/pid_max
func (l linuxProcs) pidMax() (uint64, error) {
	b, err := os.ReadFile(filepath.Join(l.root, "sys/kernel/pid_max"))
	if err != nil {
		return 0, err
	}
	v, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
	if err != nil {
		return 0, errors.New("pid_max 格式不符")
	}
	return v, nil
}

// linuxProcs 讀 Linux 程序表；root 為 proc 掛載點，mounts 為掛載表，測試可指向假檔
type linuxProcs struct {
	root, mounts string
}

// scan 先確認 /proc 未以 hidepid 隱藏他人程序，再逐一讀 <pid>/stat 取程序名與狀態
func (l linuxProcs) scan(visit func(comm string, zombie, running bool) bool) error {
	if err := l.checkVisibility(); err != nil {
		return err
	}
	ents, err := os.ReadDir(l.root)
	if err != nil {
		return err
	}
	for _, e := range ents {
		if !isPID(e.Name()) {
			continue
		}
		b, err := os.ReadFile(filepath.Join(l.root, e.Name(), "stat"))
		if err != nil {
			// 讀取途中程序結束：略過該 pid
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ESRCH) {
				continue
			}
			return err
		}
		comm, state, ok := parseProcStat(b)
		if !ok {
			continue // 程序結束中讀到殘缺內容
		}
		if visit(comm, state == 'Z', state == 'R') {
			return nil
		}
	}
	return nil
}

// checkVisibility 取掛載表中最後一筆 proc 掛在 root 的 hidepid 選項；值不為 0／off 即受限
func (l linuxProcs) checkVisibility() error {
	b, err := os.ReadFile(l.mounts)
	if err != nil {
		return err
	}
	hidepid := ""
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || f[1] != "/proc" || f[2] != "proc" {
			continue
		}
		hidepid = ""
		for _, opt := range strings.Split(f[3], ",") {
			if v, ok := strings.CutPrefix(opt, "hidepid="); ok {
				hidepid = v
			}
		}
	}
	if hidepid != "" && hidepid != "0" && hidepid != "off" {
		return fmt.Errorf("%w：/proc 以 hidepid=%s 掛載，其他帳號的程序看不到", errProcessHidden, hidepid)
	}
	return nil
}

// parseProcStat 解析 stat「pid (comm) state ...」；comm 可含括號與空白，以最後一個 ") " 為界
func parseProcStat(b []byte) (comm string, state byte, ok bool) {
	open := bytes.IndexByte(b, '(')
	end := bytes.LastIndex(b, []byte(") "))
	if open < 0 || end <= open || end+2 >= len(b) {
		return "", 0, false
	}
	return string(b[open+1 : end]), b[end+2], true
}

// isPID 判斷目錄名是否全為數字
func isPID(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
