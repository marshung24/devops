package plugin

// os 模組 Linux 取樣器（D01-FL15）：直讀 /proc（D01-ADR11），磁碟用 statfs(2)。

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// newOSSampler 回傳本平台的 os 取樣器
func newOSSampler() osSampler { return linuxSampler{proc: "/proc", statfs: statfsLinux} }

// linuxSampler 讀 proc 目錄下的來源檔；proc 與 statfs 可由測試換成假目錄與假數值
type linuxSampler struct {
	proc   string
	statfs func(path string) (diskStat, error)
}

// readProc 讀 proc 下的一個來源檔
func (s linuxSampler) readProc(name string) ([]byte, error) {
	return os.ReadFile(filepath.Join(s.proc, name))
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
	return diskStat{Blocks: st.Blocks, Bfree: st.Bfree, Bavail: st.Bavail, Bsize: unit}, nil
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

// netDev 依介面名取 /proc/net/dev 一列；冒號後欄位 0～2 為 rx bytes、packets、errs，8～10 為 tx 同序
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
		if len(f) < 11 {
			return netCounters{}, errors.New("/proc/net/dev 格式不符")
		}
		v, err := osParseUints([]string{f[0], f[1], f[2], f[8], f[9], f[10]})
		if err != nil {
			return netCounters{}, errors.New("/proc/net/dev 格式不符")
		}
		return netCounters{RxBytes: v[0], RxPackets: v[1], RxErrors: v[2],
			TxBytes: v[3], TxPackets: v[4], TxErrors: v[5]}, nil
	}
	return netCounters{}, errInterfaceNotFound()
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
