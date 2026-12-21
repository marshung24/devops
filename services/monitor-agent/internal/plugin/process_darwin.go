package plugin

import "golang.org/x/sys/unix"

// macOS <sys/proc.h> 的 p_stat：SRUN 為可執行、SZOMB 為 zombie
const (
	sRun  = 2
	sZomb = 5
)

// defaultProcScan 回傳以 sysctl kern.proc.all 讀程序表的取樣（D01-FL16）
func defaultProcScan() procScan {
	return func(visit func(comm string, zombie, running bool) bool) error {
		procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
		if err != nil {
			return err
		}
		for i := range procs {
			p := &procs[i].Proc
			if visit(unix.ByteSliceToString(p.P_comm[:]), p.P_stat == sZomb, p.P_stat == sRun) {
				return nil
			}
		}
		return nil
	}
}

// defaultPidMax：程序數上限只支援 Linux，註冊表在 macOS 先擋下
func defaultPidMax() func() (uint64, error) {
	return func() (uint64, error) { return 0, errLinuxOnly }
}
