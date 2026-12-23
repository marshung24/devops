package plugin

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
)

// readCounter 計每個來源的讀取次數：檔案以相對路徑為鍵，statfs、uname、程序掃描各一鍵
type readCounter struct {
	mu sync.Mutex
	n  map[string]int
}

func (c *readCounter) hit(name string) {
	c.mu.Lock()
	c.n[name]++
	c.mu.Unlock()
}

// take 回傳並清空目前的計數
func (c *readCounter) take() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.n
	c.n = map[string]int{}
	return out
}

// mergeTree 把 src 下的檔案複製進 dst（同路徑覆蓋）
func mergeTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		b, err := os.ReadFile(p)
		if err == nil {
			err = os.MkdirAll(filepath.Dir(filepath.Join(dst, rel)), 0o755)
		}
		if err == nil {
			err = os.WriteFile(filepath.Join(dst, rel), b, 0o644)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// T03-TC07：os 與 process 的多值能力一次 Collect 每個來源只讀一次；欄位值由 TC10、TC11 主機與實例測試以同一 fixture 比對手算預期
func TestTC07OneReadPerSource(t *testing.T) {
	root := copyTree(t, filepath.Join(p2Root, "host"))
	mergeTree(t, filepath.Join(p2Root, "inst"), root)
	if err := os.WriteFile(filepath.Join(root, "proc/loadavg"), []byte("0.50 0.40 0.30 1/100 42\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := &readCounter{n: map[string]int{}}
	s := linuxSampler{root: root, onRead: c.hit,
		statfs:  func(p string) (diskStat, error) { c.hit("statfs"); return statfsLinux(p) },
		unameFn: func() (unameInfo, error) { c.hit("uname"); return fakeUname() }}
	procs := linuxProcs{root: filepath.Join(root, "proc"), mounts: filepath.Join(root, "proc/mounts")}
	r := NewRegistry(map[string]Registration{
		"os": {New: func(b *Baselines) Module { return newOSModule(s, b) }, Validate: validateOS},
		"process": {New: func(*Baselines) Module {
			scan := func(visit func(string, bool, bool) bool) error { c.hit("scan"); return procs.scan(visit) }
			return &processModule{scan: scan, pidMax: procs.pidMax}
		}, Validate: validateProcess},
	})

	for _, tc := range []struct {
		full   string
		params map[string]any
		want   map[string]int
	}{
		{"os.memory", nil, map[string]int{"proc/meminfo": 1}},
		{"os.filesystem", map[string]any{"path": "/"}, map[string]int{"statfs": 1}},
		{"os.load", nil, map[string]int{"proc/loadavg": 1}},
		{"os.net_stats", map[string]any{"interface": "eth0"}, map[string]int{"proc/net/dev": 1}},
		{"os.net_info", map[string]any{"interface": "eth0"}, map[string]int{
			"sys/class/net/eth0/operstate": 1, "sys/class/net/eth0/speed": 1, "sys/class/net/eth0/type": 1}},
		{"os.block_stats", map[string]any{"device": "sda"}, map[string]int{"sys/block/sda/stat": 1}},
		{"os.cpu_stats", nil, map[string]int{"proc/stat": 1}},
		{"os.uname", nil, map[string]int{"uname": 1}},
		{"os.file_handles", nil, map[string]int{"proc/sys/fs/file-nr": 1}},
		{"process.counts", nil, map[string]int{"scan": 1}},
	} {
		c.take()
		out := collectVia(r, tc.full, tc.params)
		if out.Fields == nil {
			t.Errorf("%s = %+v, want per-field outcome", tc.full, out)
		}
		for name, f := range out.Fields {
			if f.Kind != KindValue {
				t.Errorf("%s.%s = %+v, want value", tc.full, name, f)
			}
		}
		if got := c.take(); !maps.Equal(got, tc.want) {
			t.Errorf("%s reads = %v, want %v", tc.full, got, tc.want)
		}
	}
}

// T03-TC07：http.response 與 nifi 的多值能力一次 Collect 只送一次 GET
func TestTC07OneRequestPerCollect(t *testing.T) {
	var gets atomic.Int64
	body := `{"runningCount":3,"stoppedCount":2,"invalidCount":0,"disabledCount":1,` +
		`"status":{"aggregateSnapshot":{"flowFilesQueued":7,"bytesQueued":9}},` +
		`"systemDiagnostics":{"aggregateSnapshot":{"flowFileRepositoryStorageUsage":{"usedSpaceBytes":10,"freeSpaceBytes":20,"totalSpaceBytes":30}}},` +
		`"a":{"b":5},"ok":true}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gets.Add(1)
		w.Write([]byte(body))
	}))
	defer srv.Close()

	for _, tc := range []struct {
		module, capability string
		params             map[string]any
		fields             int
	}{
		{"http", "response", map[string]any{"url": srv.URL, "keyword": "ok", "json_fields": map[string]any{
			"b":    map[string]any{"pointer": "/a/b", "value_type": "number", "kind": "gauge", "unit": "1"},
			"flag": map[string]any{"pointer": "/ok", "value_type": "bool"}}}, 4},
		{"nifi", "pg_status", map[string]any{"base_url": srv.URL + "/", "pg_id": testPGID}, 6},
		{"nifi", "repo_usage", map[string]any{"base_url": srv.URL + "/", "repository": "flowfile"}, 3},
	} {
		mod := Builtins()[tc.module].New(nil)
		gets.Store(0)
		out := mod.Collect(context.Background(), Request{ItemID: "i", Module: tc.module, Capability: tc.capability, Params: tc.params})
		mod.Close()
		if n := gets.Load(); n != 1 {
			t.Errorf("%s.%s GETs = %d, want 1", tc.module, tc.capability, n)
		}
		if len(out.Fields) != tc.fields {
			t.Errorf("%s.%s fields = %+v, want %d", tc.module, tc.capability, out, tc.fields)
		}
		for name, f := range out.Fields {
			if f.Kind != KindValue {
				t.Errorf("%s.%s.%s = %+v, want value", tc.module, tc.capability, name, f)
			}
		}
	}
}
