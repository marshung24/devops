package plugin

// os 模組 Linux 實例探索（D02-IF05、D02-FL03）：列出掛載點、網卡與區塊裝置，並套固定的預設排除。
// 被排除的實例仍可在量測能力中逐一指定；排序與 JSON 輸出在 os.go。

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

// mountFSTypes 是保留的檔案系統類型白名單（D02-ADR05）；虛擬類型不斷增加，黑名單會漏
var mountFSTypes = []string{"ext2", "ext3", "ext4", "xfs", "btrfs", "zfs", "jfs", "reiserfs"}

// mountDropPrefixes 下的掛載點不列：虛擬檔案系統與容器執行環境的掛載
var mountDropPrefixes = []string{"/dev", "/proc", "/sys", "/run", "/var/lib/docker", "/var/lib/containers", "/var/lib/kubelet"}

// blockDropPrefixes 是不列的虛擬區塊裝置名稱前綴
var blockDropPrefixes = []string{"loop", "ram", "zram", "dm-", "md", "nbd", "sr", "fd"}

// errNoMntID 表示核心不支援 STATX_MNT_ID（5.8 以前），無法辨識被遮蔽的掛載，整項回不支援
var errNoMntID = errUnsupported("核心不支援 STATX_MNT_ID（需 5.8 以上）")

// statxMntID 以 statx 取路徑目前可見的 mount ID；不觸發 automount
func statxMntID(path string) (uint64, error) {
	var st unix.Statx_t
	err := unix.Statx(unix.AT_FDCWD, path, unix.AT_NO_AUTOMOUNT, unix.STATX_MNT_ID, &st)
	if errors.Is(err, syscall.ENOSYS) {
		return 0, errNoMntID
	}
	if err != nil {
		return 0, err
	}
	if st.Mask&unix.STATX_MNT_ID == 0 {
		return 0, errNoMntID
	}
	return st.Mnt_id, nil
}

// discoverMounts 讀 /proc/self/mountinfo，依類型白名單、路徑前綴與遮蔽判定篩選
func (s linuxSampler) discoverMounts() ([]mountEntry, error) {
	raw, err := s.readProc("self/mountinfo")
	if err != nil {
		return nil, err
	}
	out := []mountEntry{}
	for _, line := range strings.Split(string(raw), "\n") {
		id, path, fstype, ok := parseMountinfo(line)
		if !ok || !slices.Contains(mountFSTypes, fstype) || underAny(path, mountDropPrefixes) {
			continue
		}
		// 遮蔽判定：路徑目前可見的 mount ID 須等於本筆，被後掛者蓋住的不列；statx 失敗（如無權限）表示不可量測，也不列
		got, err := s.mntID(path)
		if errors.Is(err, errNoMntID) {
			return nil, err
		}
		if err != nil || got != id {
			continue
		}
		out = append(out, mountEntry{Path: path, FSType: fstype})
	}
	return out, nil
}

// parseMountinfo 取 mountinfo 一列的 mount ID（第 1 欄）、掛載點（第 5 欄，已解八進位跳脫）與 "-" 後的類型
func parseMountinfo(line string) (id uint64, path, fstype string, ok bool) {
	f := strings.Fields(line)
	sep := slices.Index(f, "-")
	if len(f) < 5 || sep < 5 || sep+1 >= len(f) {
		return 0, "", "", false
	}
	id, err := strconv.ParseUint(f[0], 10, 64)
	if err != nil {
		return 0, "", "", false
	}
	return id, unescapeMountPath(f[4]), f[sep+1], true
}

// unescapeMountPath 還原核心對掛載點的八進位跳脫（\040 空白、\011 tab、\012 換行、\134 反斜線）
func unescapeMountPath(p string) string {
	if !strings.Contains(p, `\`) {
		return p
	}
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		if p[i] == '\\' && i+3 < len(p) {
			if v, err := strconv.ParseUint(p[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(v))
				i += 3
				continue
			}
		}
		b.WriteByte(p[i])
	}
	return b.String()
}

// underAny 判斷 path 是否等於某前綴或在其下
func underAny(path string, prefixes []string) bool {
	for _, p := range prefixes {
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return false
}

// discoverInterfaces 取 /proc/net/dev 的介面名，只留有 /sys/class/net/<名稱>/device 者（實體或虛擬機 NIC）
func (s linuxSampler) discoverInterfaces() ([]string, error) {
	raw, err := s.readProc("net/dev")
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, line := range strings.Split(string(raw), "\n") {
		name, _, ok := strings.Cut(line, ":")
		name = strings.TrimSpace(name)
		if !ok || !validEntryName(name) {
			continue
		}
		if _, err := os.Lstat(filepath.Join(s.root, "sys/class/net", name, "device")); err == nil {
			out = append(out, name)
		}
	}
	return out, nil
}

// discoverBlockDevices 列 /sys/block 下的整顆裝置，去掉虛擬裝置前綴
func (s linuxSampler) discoverBlockDevices() ([]string, error) {
	ents, err := os.ReadDir(filepath.Join(s.root, "sys/block"))
	if err != nil {
		return nil, err
	}
	out := []string{}
	for _, e := range ents {
		if !slices.ContainsFunc(blockDropPrefixes, func(p string) bool { return strings.HasPrefix(e.Name(), p) }) {
			out = append(out, e.Name())
		}
	}
	return out, nil
}
