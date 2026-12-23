package plugin

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// discRegistry 以 root 為來源根、mntID 為 statx 替身組出 os 模組註冊表
func discRegistry(root string, mntID func(string) (uint64, error)) *Registry {
	s := linuxSampler{root: root, statfs: statfsLinux, unameFn: fakeUname, mntID: mntID}
	return NewRegistry(map[string]Registration{
		"os": {New: func(b *Baselines) Module { return newOSModule(s, b) }, Validate: validateOS},
	})
}

// T02-TC14：只留白名單內未被遮蔽的掛載點、有 device 的網卡與非排除前綴的裝置
func TestTC14Discovery(t *testing.T) {
	disc := filepath.Join(p2Root, "disc")
	// statx 替身：回該掛載點自身的 ID，但 /data 回上層的 27、/srv 無權限
	ids := map[string]uint64{"/": 21, "/mnt/my disk": 23, "/var/lib/docker/volumes": 24, "/data": 27}
	statx := func(p string) (uint64, error) {
		if p == "/srv" {
			return 0, syscall.EACCES
		}
		if id, ok := ids[p]; ok {
			return id, nil
		}
		return 0, syscall.ENOENT
	}
	r := discRegistry(disc, statx)

	// 1、2. 三份清單依第一欄排序
	want := map[string]string{
		"os.discover_mounts":        `[{"path":"/","fstype":"ext4"},{"path":"/mnt/my disk","fstype":"xfs"}]`,
		"os.discover_interfaces":    `[{"interface":"ens3"},{"interface":"eth0"}]`,
		"os.discover_block_devices": `[{"device":"nvme0n1"},{"device":"sda"},{"device":"vda"}]`,
	}
	for full, w := range want {
		if got := collectVia(r, full, nil); !sameOutcome(got, Value(w)) {
			t.Errorf("%s = %+v\nwant %s", full, got, w)
		}
		assertSemantics(t, full, SingleField, "json", "", "")
	}

	// 3. statx 不支援整項回 unsupported；缺 mountinfo 回 source_unreadable；只剩虛擬對象時為 []
	noMntID := func(string) (uint64, error) { return 0, errNoMntID }
	if got := collectVia(discRegistry(disc, noMntID), "os.discover_mounts", nil); got.Kind != KindUnsupported {
		t.Errorf("statx 不支援 = %+v", got)
	}
	noInfo := copyTree(t, disc)
	os.Remove(filepath.Join(noInfo, "proc/self/mountinfo"))
	if got := collectVia(discRegistry(noInfo, statx), "os.discover_mounts", nil); got.Kind != KindError ||
		got.Summary[:len(ReasonSourceUnreadable)] != ReasonSourceUnreadable {
		t.Errorf("缺 mountinfo = %+v", got)
	}
	only := t.TempDir()
	os.MkdirAll(filepath.Join(only, "proc/net"), 0o755)
	os.WriteFile(filepath.Join(only, "proc/net/dev"), []byte("Inter-|\n face |\n    lo: 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0\n"), 0o644)
	os.MkdirAll(filepath.Join(only, "sys/class/net/lo"), 0o755)
	os.MkdirAll(filepath.Join(only, "sys/block/loop0"), 0o755)
	ro := discRegistry(only, statx)
	for _, full := range []string{"os.discover_interfaces", "os.discover_block_devices"} {
		if got := collectVia(ro, full, nil); !sameOutcome(got, Value("[]")) {
			t.Errorf("只剩虛擬對象 %s = %+v, want []", full, got)
		}
	}
	// 無 /sys/block 為 source_unreadable
	if got := collectVia(discRegistry(t.TempDir(), statx), "os.discover_block_devices", nil); got.Kind != KindError {
		t.Errorf("缺 /sys/block = %+v", got)
	}
}

func TestUnescapeMountPath(t *testing.T) {
	for in, want := range map[string]string{`/a\040b`: "/a b", `/t\011x\012`: "/t\tx\n", `/b\134s`: `/b\s`, `/x\04`: `/x\04`, "/plain": "/plain"} {
		if got := unescapeMountPath(in); got != want {
			t.Errorf("unescape(%q) = %q, want %q", in, got, want)
		}
	}
}

// 真 mountinfo、statx 與 /sys 可列出實例（容器內 smoke）：/ 不一定是白名單類型，只驗不出錯
func TestLinuxDiscoveryReal(t *testing.T) {
	s := newOSSampler()
	if _, err := s.discoverMounts(); err != nil && err != errNoMntID {
		t.Errorf("discoverMounts: %v", err)
	}
	if _, err := s.discoverInterfaces(); err != nil {
		t.Errorf("discoverInterfaces: %v", err)
	}
	if _, err := s.discoverBlockDevices(); err != nil {
		t.Errorf("discoverBlockDevices: %v", err)
	}
}
