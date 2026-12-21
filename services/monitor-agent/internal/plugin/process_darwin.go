package plugin

import "golang.org/x/sys/unix"

// sZomb 是 macOS <sys/proc.h> 的 SZOMB，p_stat 為此值表示 zombie
const sZomb = 5

// defaultProcScan 回傳以 sysctl kern.proc.all 讀程序表的取樣（D01-FL16）
func defaultProcScan() procScan {
	return func(visit func(comm string, zombie bool) bool) error {
		procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
		if err != nil {
			return err
		}
		for i := range procs {
			p := &procs[i].Proc
			if visit(unix.ByteSliceToString(p.P_comm[:]), p.P_stat == sZomb) {
				return nil
			}
		}
		return nil
	}
}
