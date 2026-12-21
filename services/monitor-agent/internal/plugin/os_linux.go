package plugin

// os 模組 Linux 取樣器（D01-FL15、D02-IF02）：直讀 /proc、/sys 與 /etc（D01-ADR11），磁碟用 statfs(2)，主機資訊用 uname(2)。

import (
	"bufio"
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// newOSSampler 回傳本平台的 os 取樣器
func newOSSampler() osSampler {
	return linuxSampler{root: "/", statfs: statfsLinux, unameFn: unameLinux, mntID: statxMntID}
}

// linuxSampler 讀 root 下的 proc、sys、etc 來源檔；root、statfs、unameFn、mntID 可由測試換成假目錄與替身
type linuxSampler struct {
	root    string
	statfs  func(path string) (diskStat, error)
	unameFn func() (unameInfo, error)
	mntID   func(path string) (uint64, error) // 掛載點目前可見的 mount ID；核心不支援時回 errNoMntID
}

// readProc 讀 <root>/proc 下的一個來源檔
func (s linuxSampler) readProc(name string) ([]byte, error) {
	return s.read("proc/" + name)
}

// read 讀 root 下的一個來源檔；name 為相對路徑
func (s linuxSampler) read(name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(s.root, name))
}

// cpu 取 /proc/stat 首列前 8 個分量：user nice system idle iowait irq softirq steal（guest 已含在 user、nice）
func (s linuxSampler) cpu() (cpuSample, error) {
	raw, err := s.readProc("stat")
	if err != nil {
		return cpuSample{}, err
	}
	line, _, _ := bytes.Cut(raw, []byte("\n"))
	f := strings.Fields(string(line))
	if len(f) < 9 || f[0] != "cpu" {
		return cpuSample{}, errors.New("/proc/stat 首列格式不符")
	}
	ticks, err := osParseUints(f[1:9])
	if err != nil {
		return cpuSample{}, errors.New("/proc/stat 首列格式不符")
	}
	return cpuSample{Ticks: ticks, Idle: 3, IOWait: 4, Width: 64}, nil
}

// meminfo 讀 /proc/meminfo 的指定欄，值為 kB 換成 bytes；缺列者不在回傳表中
func (s linuxSampler) meminfo(keys ...string) (map[string]uint64, error) {
	raw, err := s.readProc("meminfo")
	if err != nil {
		return nil, err
	}
	want := map[string]bool{}
	for _, k := range keys {
		want[k] = true
	}
	out := map[string]uint64{}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		k, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok || !want[k] {
			continue
		}
		f := strings.Fields(rest)
		if len(f) != 2 || f[1] != "kB" {
			return nil, errors.New("/proc/meminfo " + k + " 格式不符")
		}
		v, err := strconv.ParseUint(f[0], 10, 64)
		if err != nil {
			return nil, errors.New("/proc/meminfo " + k + " 格式不符")
		}
		out[k] = v * 1024
	}
	return out, nil
}

func (s linuxSampler) memTotal() (uint64, error) {
	m, err := s.meminfo("MemTotal")
	if err != nil {
		return 0, err
	}
	total, ok := m["MemTotal"]
	if !ok {
		return 0, errors.New("/proc/meminfo 缺 MemTotal")
	}
	return total, nil
}

// memAvailable 缺 MemAvailable 列（舊核心）回 unsupported，不以估算值代替
func (s linuxSampler) memAvailable() (uint64, uint64, error) {
	m, err := s.meminfo("MemTotal", "MemAvailable")
	if err != nil {
		return 0, 0, err
	}
	total, ok := m["MemTotal"]
	if !ok {
		return 0, 0, errors.New("/proc/meminfo 缺 MemTotal")
	}
	avail, ok := m["MemAvailable"]
	if !ok {
		return 0, 0, errUnsupported("/proc/meminfo 無 MemAvailable")
	}
	return total, avail, nil
}

func (s linuxSampler) disk(path string) (diskStat, error) { return s.statfs(path) }

// statfsLinux 呼叫 statfs(2)；區塊單位取 f_frsize（df 所用），為 0 時退回 f_bsize
func statfsLinux(path string) (diskStat, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return diskStat{}, statfsError(err)
	}
	unit := uint64(st.Frsize)
	if unit == 0 {
		unit = uint64(st.Bsize)
	}
	return diskStat{Blocks: st.Blocks, Bfree: st.Bfree, Bavail: st.Bavail, Bsize: unit,
		Files: st.Files, Ffree: st.Ffree, ReadOnly: st.Flags&unix.ST_RDONLY != 0}, nil
}

// loadavg 取 /proc/loadavg 前三欄
func (s linuxSampler) loadavg() ([3]float64, error) {
	var l [3]float64
	raw, err := s.readProc("loadavg")
	if err != nil {
		return l, err
	}
	f := strings.Fields(string(raw))
	if len(f) < 3 {
		return l, errors.New("/proc/loadavg 格式不符")
	}
	for i := range l {
		if l[i], err = strconv.ParseFloat(f[i], 64); err != nil {
			return l, errors.New("/proc/loadavg 格式不符")
		}
	}
	return l, nil
}

// uptime 取 /proc/uptime 第一欄（秒）
func (s linuxSampler) uptime() (float64, error) {
	raw, err := s.readProc("uptime")
	if err != nil {
		return 0, err
	}
	f := strings.Fields(string(raw))
	if len(f) < 1 {
		return 0, errors.New("/proc/uptime 格式不符")
	}
	v, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return 0, errors.New("/proc/uptime 格式不符")
	}
	return v, nil
}

// netDev 依介面名取 /proc/net/dev 一列；冒號後欄位 0～3 為 rx bytes、packets、errs、drop，8～11 為 tx 同序
func (s linuxSampler) netDev(iface string) (netCounters, error) {
	raw, err := s.readProc("net/dev")
	if err != nil {
		return netCounters{}, err
	}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		name, rest, ok := strings.Cut(sc.Text(), ":")
		if !ok || strings.TrimSpace(name) != iface {
			continue
		}
		f := strings.Fields(rest)
		if len(f) < 12 {
			return netCounters{}, errors.New("/proc/net/dev 格式不符")
		}
		v, err := osParseUints([]string{f[0], f[1], f[2], f[3], f[8], f[9], f[10], f[11]})
		if err != nil {
			return netCounters{}, errors.New("/proc/net/dev 格式不符")
		}
		return netCounters{RxBytes: v[0], RxPackets: v[1], RxErrors: v[2], RxDropped: v[3],
			TxBytes: v[4], TxPackets: v[5], TxErrors: v[6], TxDropped: v[7]}, nil
	}
	return netCounters{}, errInterfaceNotFound()
}

// procStat 取 /proc/stat 首列前 10 個分量與 intr 首欄、ctxt；任一缺漏或格式不符即失敗
func (s linuxSampler) procStat() (procStat, error) {
	var st procStat
	raw, err := s.readProc("stat")
	if err != nil {
		return st, err
	}
	bad := errors.New("/proc/stat 格式不符")
	lines := strings.Split(string(raw), "\n")
	f := strings.Fields(lines[0])
	if len(f) < 11 || f[0] != "cpu" {
		return st, bad
	}
	ticks, err := osParseUints(f[1:11])
	if err != nil {
		return st, bad
	}
	copy(st.Ticks[:], ticks)
	var haveIntr, haveCtxt bool
	for _, line := range lines[1:] {
		f := strings.Fields(line)
		if len(f) < 2 || (f[0] != "intr" && f[0] != "ctxt") {
			continue
		}
		v, err := strconv.ParseUint(f[1], 10, 64)
		if err != nil {
			return st, bad
		}
		if f[0] == "intr" {
			st.Intr, haveIntr = v, true
		} else {
			st.Ctxt, haveCtxt = v, true
		}
	}
	if !haveIntr || !haveCtxt {
		return st, errors.New("/proc/stat 缺 intr 或 ctxt")
	}
	return st, nil
}

// fileHandles 取 /proc/sys/fs/file-nr 第 1 欄（已配置的檔案描述子）與 file-max
func (s linuxSampler) fileHandles() (uint64, uint64, error) {
	open, err := s.firstUint("proc/sys/fs/file-nr")
	if err != nil {
		return 0, 0, err
	}
	limit, err := s.firstUint("proc/sys/fs/file-max")
	if err != nil {
		return 0, 0, err
	}
	return open, limit, nil
}

// firstUint 讀來源檔並取第一欄十進位整數
func (s linuxSampler) firstUint(name string) (uint64, error) {
	raw, err := s.read(name)
	if err != nil {
		return 0, err
	}
	f := strings.Fields(string(raw))
	if len(f) < 1 {
		return 0, errors.New("/" + name + " 格式不符")
	}
	v, err := strconv.ParseUint(f[0], 10, 64)
	if err != nil {
		return 0, errors.New("/" + name + " 格式不符")
	}
	return v, nil
}

// swap 取 /proc/meminfo 的 SwapTotal、SwapFree（bytes）
func (s linuxSampler) swap() (uint64, uint64, error) {
	m, err := s.meminfo("SwapTotal", "SwapFree")
	if err != nil {
		return 0, 0, err
	}
	total, ok1 := m["SwapTotal"]
	free, ok2 := m["SwapFree"]
	if !ok1 || !ok2 {
		return 0, 0, errors.New("/proc/meminfo 缺 SwapTotal 或 SwapFree")
	}
	return total, free, nil
}

// cpuCount 加總 /sys/devices/system/cpu/online 的各區間，格式如 0-3,6
func (s linuxSampler) cpuCount() (uint64, error) {
	raw, err := s.read("sys/devices/system/cpu/online")
	if err != nil {
		return 0, err
	}
	return parseCPUList(strings.TrimSpace(string(raw)))
}

// parseCPUList 解析核心的 CPU 清單格式（逗號分隔的編號或 a-b 區間）並回傳 CPU 數
func parseCPUList(list string) (uint64, error) {
	bad := errors.New("cpu/online 格式不符")
	if list == "" {
		return 0, bad
	}
	var n uint64
	for _, part := range strings.Split(list, ",") {
		lo, hi, isRange := strings.Cut(part, "-")
		if !isRange {
			hi = lo
		}
		a, err1 := strconv.ParseUint(lo, 10, 32)
		b, err2 := strconv.ParseUint(hi, 10, 32)
		if err1 != nil || err2 != nil || b < a {
			return 0, bad
		}
		n += b - a + 1
	}
	return n, nil
}

// osRelease 取 /etc/os-release 的 PRETTY_NAME；該檔不存在時改讀 /usr/lib/os-release
func (s linuxSampler) osRelease() (string, error) {
	raw, err := s.read("etc/os-release")
	if errors.Is(err, fs.ErrNotExist) {
		raw, err = s.read("usr/lib/os-release")
	}
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), "PRETTY_NAME="); ok {
			return unquoteOSRelease(v), nil
		}
	}
	return "", errors.New("os-release 缺 PRETTY_NAME")
}

// unquoteOSRelease 依 os-release(5) 的 shell 引號規則去引號：單引號內原樣；雙引號內反斜線只跳脫 $ ` " \；無引號時跳脫任一字元
func unquoteOSRelease(v string) string {
	if len(v) >= 2 && v[0] == '\'' && v[len(v)-1] == '\'' {
		return v[1 : len(v)-1]
	}
	quoted := len(v) >= 2 && v[0] == '"' && v[len(v)-1] == '"'
	if quoted {
		v = v[1 : len(v)-1]
	}
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		if v[i] == '\\' && i+1 < len(v) && (!quoted || strings.IndexByte("$`\"\\", v[i+1]) >= 0) {
			i++
		}
		b.WriteByte(v[i])
	}
	return b.String()
}

func (s linuxSampler) uname() (unameInfo, error) { return s.unameFn() }

// unameLinux 呼叫 uname(2)
func unameLinux() (unameInfo, error) {
	var u unix.Utsname
	if err := unix.Uname(&u); err != nil {
		return unameInfo{}, err
	}
	str := func(b [65]byte) string { return unix.ByteSliceToString(b[:]) }
	return unameInfo{str(u.Sysname), str(u.Nodename), str(u.Release), str(u.Version), str(u.Machine)}, nil
}

// blockStat 取 /sys/block/<device>/stat 前 11 欄；裝置目錄不存在回 device_not_found
func (s linuxSampler) blockStat(device string) (blkFields, error) {
	var f blkFields
	if !validEntryName(device) {
		return f, errDeviceNotFound()
	}
	if _, err := os.Stat(filepath.Join(s.root, "sys/block", device)); errors.Is(err, fs.ErrNotExist) {
		return f, errDeviceNotFound()
	}
	raw, err := s.read("sys/block/" + device + "/stat")
	if err != nil {
		return f, err
	}
	fields := strings.Fields(string(raw))
	if len(fields) < len(f) {
		return f, errors.New("/sys/block/*/stat 格式不符")
	}
	v, err := osParseUints(fields[:len(f)])
	if err != nil {
		return f, errors.New("/sys/block/*/stat 格式不符")
	}
	copy(f[:], v)
	return f, nil
}

// netAttr 讀 /sys/class/net/<iface>/<attr>；介面目錄不存在回 interface_not_found
func (s linuxSampler) netAttr(iface, attr string) (string, error) {
	if !validEntryName(iface) {
		return "", errInterfaceNotFound()
	}
	if _, err := os.Stat(filepath.Join(s.root, "sys/class/net", iface)); errors.Is(err, fs.ErrNotExist) {
		return "", errInterfaceNotFound()
	}
	raw, err := s.read("sys/class/net/" + iface + "/" + attr)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(raw)), nil
}

// validEntryName 判斷名稱可作為單層目錄名：非空、不含 /、不是 . 或 ..，避免參數跳出 /sys 目錄
func validEntryName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.Contains(name, "/")
}

// osParseUints 把十進位字串逐一轉成 uint64
func osParseUints(ss []string) ([]uint64, error) {
	out := make([]uint64, len(ss))
	for i, s := range ss {
		v, err := strconv.ParseUint(s, 10, 64)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}
