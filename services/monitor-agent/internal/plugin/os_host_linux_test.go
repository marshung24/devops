package plugin

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// p2Root 是 T02-TDAT01 的 fixture 根，路徑同實機
const p2Root = "testdata/p2"

// fakeUname 是 uname(2) 替身
func fakeUname() (unameInfo, error) {
	return unameInfo{"Linux", "h1", "6.8.0", "#1 SMP", "x86_64"}, nil
}

// fixtureRegistry 以 root 為來源根組出 os 與 process 模組的註冊表；mounts 為 process 可見性檢查的掛載表
func fixtureRegistry(root, mounts string) *Registry {
	s := linuxSampler{root: root, statfs: statfsLinux, unameFn: fakeUname}
	procs := linuxProcs{root: filepath.Join(root, "proc"), mounts: mounts}
	return NewRegistry(map[string]Registration{
		"os":      {New: func(b *Baselines) Module { return newOSModule(s, b) }, Validate: validateOS},
		"process": {New: func(*Baselines) Module { return &processModule{scan: procs.scan, pidMax: procs.pidMax} }, Validate: validateProcess},
	})
}

// copyTree 把 fixture 目錄複製到暫存目錄，供變體修改
func copyTree(t *testing.T, src string) string {
	t.Helper()
	dst := t.TempDir()
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

// collectVia 經註冊表 Collect 一項能力
func collectVia(r *Registry, full string, params map[string]any) Outcome {
	module, capability, _ := strings.Cut(full, ".")
	return r.Collect(context.Background(), Request{ItemID: full, Module: module, Capability: capability, Params: params})
}

// assertSemantics 依 D02-IF02〈語意簡記〉核對目錄語意欄：C＝counter、since_counter_reset；G＝gauge、instant。
// full 為 <module>.<capability>，field 為欄位名
func assertSemantics(t *testing.T, full, field, vt, kind, unit string) {
	t.Helper()
	module, capability, _ := strings.Cut(full, ".")
	fs, ok := ItemFields(module, capability, nil)
	window := map[string]string{"counter": "since_counter_reset", "gauge": "instant", "": ""}[kind]
	f := fs[field]
	if !ok || f != (FieldSem{vt, kind, unit, window}) {
		t.Errorf("%s.%s 語意 = %+v, want %s/%s/%s/%s", full, field, f, vt, kind, unit, window)
	}
}

// T02-TC10：主機層能力依來源欄取值，來源異常與 hidepid 回對應 reason
func TestTC10HostCapabilities(t *testing.T) {
	host := filepath.Join(p2Root, "host")
	r := fixtureRegistry(host, filepath.Join(host, "proc/mounts"))

	// 1. 手算預期值與語意欄
	ticks := map[string]string{"interrupts": "12345", "context_switches": "678"}
	for i, mode := range cpuModes {
		ticks[mode] = []string{"10", "20", "30", "40", "50", "60", "70", "80", "90", "100", "360"}[i]
		assertSemantics(t, "os.cpu_stats", mode, "number", "counter", "ticks")
	}
	wantFields(t, "cpu_stats", collectVia(r, "os.cpu_stats", nil), ticks, nil)
	assertSemantics(t, "os.cpu_stats", "interrupts", "number", "counter", "1")
	assertSemantics(t, "os.cpu_stats", "context_switches", "number", "counter", "1")
	wantFields(t, "file_handles", collectVia(r, "os.file_handles", nil), map[string]string{"open": "1024", "max": "65536"}, nil)
	wantFields(t, "uname", collectVia(r, "os.uname", nil),
		map[string]string{"uname": "Linux h1 6.8.0 #1 SMP x86_64", "arch": "x86_64", "hostname": "h1"}, nil)
	wantFields(t, "process.counts", collectVia(r, "process.counts", nil), map[string]string{"count": "3", "running_count": "1"}, nil)
	if got := collectVia(r, "os.memory", nil); vals(got)["swap_total_bytes"] != "2097152" || vals(got)["swap_free_bytes"] != "1048576" {
		t.Errorf("memory swap = %+v", got)
	}
	sem := []struct{ full, field, vt, kind, unit string }{
		{"os.file_handles", "open", "number", "gauge", "1"},
		{"os.file_handles", "max", "number", "gauge", "1"},
		{"os.memory", "swap_total_bytes", "number", "gauge", "bytes"},
		{"os.memory", "swap_free_bytes", "number", "gauge", "bytes"},
		{"os.uname", "uname", "text", "", ""},
		{"os.uname", "arch", "text", "", ""},
		{"os.uname", "hostname", "text", "", ""},
		{"process.counts", "count", "number", "gauge", "1"},
		{"process.counts", "running_count", "number", "gauge", "1"},
	}
	for _, w := range sem {
		assertSemantics(t, w.full, w.field, w.vt, w.kind, w.unit)
	}
	single := []struct{ full, value, vt, kind, unit string }{
		{"os.cpu_count", "5", "number", "gauge", "1"},
		{"os.os_release", `Deb "12"`, "text", "", ""},
		{"process.max", "4194304", "number", "gauge", "1"},
	}
	for _, w := range single {
		if got := collectVia(r, w.full, nil); !sameOutcome(got, Value(w.value)) {
			t.Errorf("%s = %+v, want %s", w.full, got, w.value)
		}
		assertSemantics(t, w.full, SingleField, w.vt, w.kind, w.unit)
	}

	// os-release 變體：只有 /usr/lib/os-release
	alt := copyTree(t, host)
	os.Remove(filepath.Join(alt, "etc/os-release"))
	os.MkdirAll(filepath.Join(alt, "usr/lib"), 0o755)
	os.WriteFile(filepath.Join(alt, "usr/lib/os-release"), []byte("PRETTY_NAME=Alt\n"), 0o644)
	if got := collectVia(fixtureRegistry(alt, ""), "os.os_release", nil); !sameOutcome(got, Value("Alt")) {
		t.Errorf("usr/lib/os-release = %+v, want Alt", got)
	}

	// 2. 來源異常回 source_unreadable；hidepid 時程序計數回 process_visibility_restricted
	noPretty := copyTree(t, host)
	os.WriteFile(filepath.Join(noPretty, "etc/os-release"), []byte("NAME=x\n"), 0o644)
	noStat := copyTree(t, host)
	os.Remove(filepath.Join(noStat, "proc/stat"))
	short := copyTree(t, host)
	os.WriteFile(filepath.Join(short, "proc/stat"), []byte("cpu  1 2 3\nintr 1\nctxt 1\n"), 0o644)
	bad := []struct {
		root string
		caps []string
	}{
		{noPretty, []string{"os.os_release"}},
		{noStat, []string{"os.cpu_stats"}},
		{short, []string{"os.cpu_stats"}},
	}
	for _, b := range bad {
		r := fixtureRegistry(b.root, "")
		for _, full := range b.caps {
			if got := collectVia(r, full, nil); got.Kind != KindError || !strings.HasPrefix(got.Summary, ReasonSourceUnreadable+": ") {
				t.Errorf("%s %s = %+v, want source_unreadable", b.root, full, got)
			}
		}
	}
	hidden := fixtureRegistry(host, "testdata/proc-mounts-hidepid")
	if got := collectVia(hidden, "process.counts", nil); got.Kind != KindError || !strings.HasPrefix(got.Summary, reasonProcessVisibility+": ") {
		t.Errorf("hidepid process.counts = %+v", got)
	}
	if got := collectVia(hidden, "process.max", nil); !sameOutcome(got, Value("4194304")) {
		t.Errorf("hidepid process.max = %+v, want 不受影響", got)
	}

	// cpu_stats 無 mode 參數
	assertParamErrors(t, "cpu_stats 帶 mode", validateOS("cpu_stats", map[string]any{"mode": "user"}), []string{"mode"})
}

// cpu/online 格式與 os-release 引號規則
func TestParseCPUListAndUnquote(t *testing.T) {
	for in, want := range map[string]uint64{"0": 1, "0-3,6": 5, "0-63": 64, "1,3,5-7": 5} {
		if n, err := parseCPUList(in); err != nil || n != want {
			t.Errorf("parseCPUList(%q) = %d, %v, want %d", in, n, err, want)
		}
	}
	for _, in := range []string{"", "a", "3-1", "0-"} {
		if _, err := parseCPUList(in); err == nil {
			t.Errorf("parseCPUList(%q) 應失敗", in)
		}
	}
	for in, want := range map[string]string{`"Deb \"12\""`: `Deb "12"`, `'A \x'`: `A \x`, `Bare`: `Bare`, `"a\\b \$c"`: `a\b $c`, `"Example \q Linux"`: `Example \q Linux`, `A\ b`: `A b`} {
		if got := unquoteOSRelease(in); got != want {
			t.Errorf("unquote(%s) = %q, want %q", in, got, want)
		}
	}
}

// 真 /proc、/sys 與 uname(2) 可取值（容器內 smoke）
func TestLinuxHostReal(t *testing.T) {
	s := newOSSampler()
	if st, err := s.procStat(); err != nil || st.Ctxt == 0 {
		t.Errorf("procStat: %+v, %v", st, err)
	}
	if _, _, err := s.fileHandles(); err != nil {
		t.Errorf("fileHandles: %v", err)
	}
	if n, err := s.cpuCount(); err != nil || n == 0 {
		t.Errorf("cpuCount: %d, %v", n, err)
	}
	if u, err := s.uname(); err != nil || u.Sysname != "Linux" {
		t.Errorf("uname: %+v, %v", u, err)
	}
	if v, err := defaultPidMax()(); err != nil || v == 0 {
		t.Errorf("pidMax: %d, %v", v, err)
	}
}
