package daemon

// 啟動、reload 與停止（D01-FL01、T01-UT01、T01-IT02）：以 Run 驅動整個組裝，訊號由測試送入，
// 暫存用真 store（外包計數）、時鐘用 FakeClock（起點 t0 取自 scheduler_test.go）、API 用替身或真伺服器。

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"monitor-agent/internal/api"
	"monitor-agent/internal/config"
	"monitor-agent/internal/plugin"
	"monitor-agent/internal/store"
)

// countStore 包住真暫存：計數 SaveDefinitions 與 Append、記下 Close
type countStore struct {
	store.Store
	saves, appends atomic.Int32
	closed         atomic.Bool
}

func (s *countStore) SaveDefinitions(ctx context.Context, v string, items []store.DefinitionItem) error {
	s.saves.Add(1)
	return s.Store.SaveDefinitions(ctx, v, items)
}

func (s *countStore) Append(ctx context.Context, r store.Result) (store.Identity, error) {
	s.appends.Add(1)
	return s.Store.Append(ctx, r)
}

func (s *countStore) Close() error {
	s.closed.Store(true)
	return s.Store.Close()
}

// fakeAPI 是 API 替身：記下健康來源函式，可由測試送出運行期錯誤
type fakeAPI struct {
	health   atomic.Pointer[api.HealthFunc]
	started  atomic.Bool
	shutdown atomic.Bool
	errc     chan error
}

func (a *fakeAPI) Start(context.Context) error        { a.started.Store(true); return nil }
func (a *fakeAPI) Err() <-chan error                  { return a.errc }
func (a *fakeAPI) Shutdown(ctx context.Context) error { a.shutdown.Store(true); return nil }
func (a *fakeAPI) snapshot() api.Health               { return (*a.health.Load())() }

// valueModule 一律回 1
type valueModule struct{}

func (valueModule) Collect(context.Context, plugin.Request) plugin.Outcome { return plugin.Value("1") }
func (valueModule) Close()                                                 {}

func registration(m plugin.Module) plugin.Registration {
	return plugin.Registration{New: func(*plugin.Baselines) plugin.Module { return m },
		Validate: func(string, map[string]any) []plugin.ParamError { return nil }}
}

// harness 是一次 Run 的測試環境；Run 在背景執行，exit code 送到 done
type harness struct {
	env   Env
	clock *FakeClock
	log   *syncBuf
	sig   chan os.Signal
	api   *fakeAPI
	st    atomic.Pointer[countStore]
	done  chan int
}

// newHarness 建立以 FakeClock、t.TempDir 鎖目錄與 API 替身組成的環境；load 為 nil 時用真設定載入
func newHarness(t *testing.T, load func(string, config.Mode, *config.Snapshot) (*config.Snapshot, []config.Error)) *harness {
	t.Helper()
	h := &harness{clock: NewFakeClock(t0), log: &syncBuf{}, sig: make(chan os.Signal, 1),
		api: &fakeAPI{errc: make(chan error, 1)}, done: make(chan int, 1)}
	h.env = Env{
		Clock: h.clock, Log: NewLogger(h.log, slog.LevelDebug), Signals: h.sig, LockDir: t.TempDir(), Load: load,
		OpenStore: func(c store.Config) (store.Store, error) {
			db, err := store.Open(c)
			if err != nil {
				return nil, err
			}
			cs := &countStore{Store: db}
			h.st.Store(cs)
			return cs, nil
		},
		NewAPI: func(_ config.Collector, _ api.Store, hf api.HealthFunc, _ *slog.Logger) (APIServer, error) {
			h.api.health.Store(&hf)
			return h.api, nil
		},
	}
	return h
}

// run 在背景執行 Run，等到 API 啟動且 waiters 個迴圈（含背景探測）在等時鐘
func (h *harness) run(t *testing.T, path string, waiters int) {
	t.Helper()
	go func() { h.done <- Run(path, h.env) }()
	waitLong(t, "daemon started", func() bool { return h.api.started.Load() && h.clock.Waiters() >= waiters })
	t.Cleanup(func() {
		select {
		case h.sig <- syscall.SIGTERM:
			<-h.done
		case <-h.done:
		}
	})
}

// exit 等 Run 返回並回傳 exit code
func (h *harness) exit(t *testing.T) int {
	t.Helper()
	select {
	case code := <-h.done:
		h.done <- code // 讓 Cleanup 不再送訊號
		return code
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
		return -1
	}
}

// reload 送 SIGHUP 並等健康快照的 last_reload 更新
func (h *harness) reload(t *testing.T) *api.ReloadInfo {
	t.Helper()
	prev := h.api.snapshot().Config.LastReload
	h.sig <- syscall.SIGHUP
	var got *api.ReloadInfo
	waitLong(t, "reload recorded", func() bool {
		got = h.api.snapshot().Config.LastReload
		return got != nil && got != prev
	})
	return got
}

// waitLong 輪詢到 cond 成立；含真 script 執行與 race 偵測，期限放寬到 10 秒
func waitLong(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(time.Millisecond)
	}
}

// fixedLoad 啟動時回 first，之後每次 reload 回 next
func fixedLoad(first, next *config.Snapshot) func(string, config.Mode, *config.Snapshot) (*config.Snapshot, []config.Error) {
	return func(_ string, mode config.Mode, _ *config.Snapshot) (*config.Snapshot, []config.Error) {
		if mode == config.ModeStartup {
			return first, nil
		}
		return next, nil
	}
}

// moduleSnap 建立以模組 module 執行、週期 1 分的單項快照
func moduleSnap(t *testing.T, ver, module string) *config.Snapshot {
	s := &config.Snapshot{DefVersion: ver,
		Collector: config.Collector{AgentID: "agent-01", StateDir: t.TempDir(), MaxBytes: 16 << 20, MaxAgeSeconds: 3600, MaxConcurrency: 4},
		Items:     []config.Item{{ID: "a", IntervalMinutes: 1, TimeoutSeconds: 30, Module: module, Capability: "c"}},
		Effective: config.Effective{DefVersion: ver, Items: []config.EffectiveItem{{ItemID: "a", Body: []byte(`{"id":"a"}`)}}},
	}
	return s
}

// TC34：停止時被打斷的輪次不寫結果、暫存被關閉；API 運行期失敗觸發停止並 exit 1
func TestTC34ShutdownAndAPIFailure(t *testing.T) {
	t.Run("sigterm interrupts round", func(t *testing.T) {
		blk := newBlockingModule()
		defer close(blk.release)
		h := newHarness(t, fixedLoad(moduleSnap(t, "v1", "block"), nil))
		h.env.Modules = map[string]plugin.Registration{"block": registration(blk)}
		h.run(t, "cfg", 2)

		h.clock.Advance(30 * time.Second)
		<-blk.entered
		h.sig <- syscall.SIGTERM
		if code := h.exit(t); code != 0 {
			t.Fatalf("exit = %d, want 0", code)
		}
		st := h.st.Load()
		if n := st.appends.Load(); n != 0 {
			t.Fatalf("appends = %d, want 0 for interrupted round", n)
		}
		if !st.closed.Load() || !h.api.shutdown.Load() {
			t.Fatalf("store closed %v, api shutdown %v", st.closed.Load(), h.api.shutdown.Load())
		}
	})

	t.Run("api runtime error", func(t *testing.T) {
		h := newHarness(t, fixedLoad(moduleSnap(t, "v1", "val"), nil))
		h.env.Modules = map[string]plugin.Registration{"val": registration(valueModule{})}
		h.run(t, "cfg", 2)

		h.api.errc <- errors.New("api: server stopped: boom")
		if code := h.exit(t); code != 1 {
			t.Fatalf("exit = %d, want 1", code)
		}
		if !strings.Contains(h.log.String(), "boom") || !h.api.shutdown.Load() || !h.st.Load().closed.Load() {
			t.Fatalf("log or shutdown missing; log:\n%s", h.log.String())
		}
	})
}

// TC29：reload 時新版定義容不下就續用 v1，健康資訊回報 capacity_exceeded 且暫存不變
func TestTC29ReloadCapacityKeepsOld(t *testing.T) {
	v1 := moduleSnap(t, "v1", "val")
	v1.Collector.MaxBytes = 256 << 10 // 繞過設定檔最小值
	v2 := &config.Snapshot{DefVersion: "v2", Collector: v1.Collector, Effective: config.Effective{DefVersion: "v2"}}
	body := []byte(`{"labels":"` + strings.Repeat("x", 600) + `"}`)
	for i := range 2000 {
		id := fmt.Sprintf("i%04d", i)
		v2.Items = append(v2.Items, config.Item{ID: id, IntervalMinutes: 1, TimeoutSeconds: 30, Module: "val", Capability: "c"})
		v2.Effective.Items = append(v2.Effective.Items, config.EffectiveItem{ItemID: id, Body: body})
	}

	h := newHarness(t, fixedLoad(v1, v2))
	h.env.Modules = map[string]plugin.Registration{"val": registration(valueModule{})}
	h.run(t, "cfg", 2)
	st := h.st.Load()
	ctx := context.Background()
	for i := range 50 {
		at := t0.Add(-time.Duration(50-i) * time.Minute).Truncate(time.Minute)
		v, d := "{}", int64(1)
		if _, err := st.Append(ctx, store.Result{ItemID: "a", DefVersion: "v1", SlotAt: at, ObservedAt: at,
			Status: store.StatusSuccess, Values: &v, DurationMS: &d}); err != nil {
			t.Fatal(err)
		}
	}
	before := st.Usage()

	info := h.reload(t)
	if info.Result != "failed" || len(info.Errors) == 0 || info.Errors[0].Code != string(store.CodeCapacityExceeded) {
		t.Fatalf("last_reload = %+v", info)
	}
	if v := h.api.snapshot().Config.ActiveVersion; v != "v1" {
		t.Fatalf("active_version = %q, want v1", v)
	}
	after := st.Usage()
	if after.Records != before.Records || after.DroppedTotal != before.DroppedTotal {
		t.Fatalf("usage changed: before %+v after %+v", before, after)
	}

	h.clock.Advance(30 * time.Second)
	waitLong(t, "round after failed reload", func() bool { return st.Usage().Records == before.Records+1 })
	b, err := st.FetchBatch(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	if last := b.Records[len(b.Records)-1]; last.DefVersion != "v1" {
		t.Fatalf("new round def_version = %q, want v1", last.DefVersion)
	}
}

// writeFile 寫入 dir/name 並回傳路徑
func writeFile(t *testing.T, dir, name, body string, mode os.FileMode) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, mode); err != nil { // 不受 umask 影響
		t.Fatal(err)
	}
	return p
}

// configDir 建立合格的 TLS 材料與 token，回傳目錄；憑證為自簽 ECDSA
func configDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "agent.lan.example.com"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kder, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "agent.crt", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})), 0o644)
	writeFile(t, dir, "agent.key", string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder})), 0o600)
	writeFile(t, dir, "api-token", strings.Repeat("t", 40)+"\n", 0o600)
	return dir
}

// collectorConfig 是設定檔的收集器層級區段；listen 為空時用預設
func collectorConfig(dir, listen string) string {
	s := fmt.Sprintf("[agent]\nid = \"agent-01\"\nstate_dir = %q\n\n[api]\n", filepath.Join(dir, "state"))
	if listen != "" {
		s += fmt.Sprintf("listen = %q\n", listen)
	}
	return s + "tls_cert_file = \"agent.crt\"\ntls_key_file = \"agent.key\"\ntoken_file = \"api-token\"\n\n"
}

func sha(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// TC62：同版本 reload 換掉 secret 檔內容後，新輪次使用新 secret 且不重存定義
func TestTC62SameVersionReloadNewSecret(t *testing.T) {
	dir := configDir(t)
	writeFile(t, dir, "hashenv.sh", "#!/bin/sh\nprintf %s \"$DB_PASS\" | sha256sum | cut -d' ' -f1\n", 0o755)
	writeFile(t, dir, "db-pass", "S1\n", 0o600)
	path := writeFile(t, dir, "agent.toml", collectorConfig(dir, "")+`[[item]]
id = "sec"
interval_minutes = 1
script = "hashenv.sh"
value_type = "text"
env = { DB_PASS = { secret_file = "db-pass" } }
`, 0o644)

	h := newHarness(t, nil)
	h.run(t, path, 2)
	st := h.st.Load()
	since0 := h.api.snapshot().Config.ActiveSince
	ver0 := h.api.snapshot().Config.ActiveVersion

	h.clock.Advance(30 * time.Second)
	waitLong(t, "first round", func() bool { return st.Usage().Records == 1 })

	writeFile(t, dir, "db-pass", "S2\n", 0o600)
	h.clock.Advance(10 * time.Second)
	info := h.reload(t)
	cfg := h.api.snapshot().Config
	if info.Result != "ok" || cfg.ActiveVersion != ver0 || time.Time(cfg.ActiveSince).Equal(time.Time(since0)) {
		t.Fatalf("reload = %+v, config = %+v (before: %s %v)", info, cfg, ver0, since0)
	}

	h.clock.Advance(50 * time.Second)
	waitLong(t, "second round", func() bool { return st.Usage().Records == 2 })
	b, err := st.FetchBatch(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{sha("S1"), sha("S2")}
	for i, r := range b.Records {
		if v, _ := valueOf(r.Values); r.Status != store.StatusSuccess || v != want[i] || r.DefVersion != ver0 {
			t.Fatalf("record %d = %s %v %s, want value %s def_version %s", i, r.Status, r.Values, r.DefVersion, want[i], ver0)
		}
	}
	if n := st.saves.Load(); n != 1 {
		t.Fatalf("SaveDefinitions calls = %d, want 1", n)
	}
}

// TC30：API 監聽 port 已被占用時 run 以 exit 1 結束、從未派工且不搶占
func TestTC30PortInUse(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	dir := configDir(t)
	path := writeFile(t, dir, "agent.toml", collectorConfig(dir, ln.Addr().String())+`[[item]]
id = "up"
interval_minutes = 1
module = "os"
capability = "uptime_seconds"
`, 0o644)
	h := newHarness(t, nil)
	h.env.NewAPI = nil // 真 API 伺服器
	if code := Run(path, h.env); code != 1 {
		t.Fatalf("exit = %d, want 1; log:\n%s", code, h.log.String())
	}
	if !strings.Contains(h.log.String(), "api start failed") || !strings.Contains(h.log.String(), ln.Addr().String()) {
		t.Fatalf("log lacks listen failure:\n%s", h.log.String())
	}
	st := h.st.Load()
	if st.appends.Load() != 0 || st.Usage().Records != 0 || h.clock.Waiters() != 0 {
		t.Fatalf("dispatched: appends %d records %d waiters %d", st.appends.Load(), st.Usage().Records, h.clock.Waiters())
	}

	// 原程序仍監聽該 port
	go func() {
		if c, err := net.Dial("tcp", ln.Addr().String()); err == nil {
			c.Close()
		}
	}()
	c, err := ln.Accept()
	if err != nil {
		t.Fatalf("original listener lost the port: %v", err)
	}
	c.Close()
}
