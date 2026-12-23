package daemon

// 常駐服務組裝與生命週期（D01-FL01、D01-ERR01）：載入設定 → 身分鎖與狀態目錄鎖 → 開暫存 → 存定義並啟用 →
// API 監聽成功 → 開始派工；SIGHUP 依序 reload（失敗續用舊版），SIGTERM／SIGINT 優雅停止。
// 啟動失敗與 API 運行期失敗都回 exit 1 交服務管理員重啟，本層不自行重試。

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"monitor-agent/internal/api"
	"monitor-agent/internal/config"
	"monitor-agent/internal/plugin"
	"monitor-agent/internal/store"
)

// shutdownTimeout 是優雅停止時 API 等進行中請求的期限；須短於服務範本的 TimeoutStopSec（20 秒）
const shutdownTimeout = 10 * time.Second

// dirLockName 是狀態目錄鎖的檔名
const dirLockName = "agent.lock"

// APIServer 是 Daemon 層使用的 API 啟停操作（D01-IF15）；*api.Server 滿足此介面。
type APIServer interface {
	Start(ctx context.Context) error
	Err() <-chan error
	Shutdown(ctx context.Context) error
}

// Env 是 Run 的外部依賴；零值欄位由 Run 補上正式實作，測試可替換。
//   - Signals：SIGHUP 觸發 reload，其餘訊號觸發優雅停止；正式由 signal.Notify 提供。
//   - LockDir：身分鎖所在的單機共同鎖目錄（D01-DAT01），須已存在。
//   - Load、Modules、OpenStore、NewAPI：設定載入、內建模組註冊項、暫存開啟與 API 組裝。
type Env struct {
	Clock     Clock
	Log       *slog.Logger
	Build     api.BuildInfo
	Signals   <-chan os.Signal
	LockDir   string
	Load      func(path string, mode config.Mode, running *config.Snapshot) (*config.Snapshot, []config.Error)
	Modules   map[string]plugin.Registration
	OpenStore func(store.Config) (store.Store, error)
	NewAPI    func(cfg config.Collector, st api.Store, health api.HealthFunc, log *slog.Logger) (APIServer, error)
}

// defaultLockDir 回傳本平台的鎖目錄（D01-DAT01）
func defaultLockDir() string {
	if runtime.GOOS == "darwin" {
		return "/usr/local/var/run/monitor-agent"
	}
	return "/run/monitor-agent"
}

func (e *Env) defaults() {
	if e.Clock == nil {
		e.Clock = SystemClock()
	}
	if e.Log == nil {
		e.Log = slog.Default()
	}
	if e.LockDir == "" {
		e.LockDir = defaultLockDir()
	}
	if e.Load == nil {
		e.Load = func(path string, mode config.Mode, running *config.Snapshot) (*config.Snapshot, []config.Error) {
			return config.Load(config.NewTrust(), path, mode, running)
		}
	}
	if e.Modules == nil {
		e.Modules = plugin.Builtins()
	}
	if e.OpenStore == nil {
		e.OpenStore = func(c store.Config) (store.Store, error) {
			db, err := store.Open(c)
			if err != nil {
				return nil, err // 不回帶型別的 nil 介面
			}
			return db, nil
		}
	}
	if e.NewAPI == nil {
		e.NewAPI = func(c config.Collector, st api.Store, h api.HealthFunc, l *slog.Logger) (APIServer, error) {
			s, err := api.New(c, st, h, l)
			if err != nil {
				return nil, err
			}
			return s, nil
		}
	}
}

// runner 是一次 run 的組裝結果；欄位依啟動順序填入，停止時反序釋放已建立者
type runner struct {
	env    Env
	path   string
	cur    *config.Snapshot // 生效中的快照；只在主迴圈讀寫
	locks  []*fileLock
	st     store.Store
	reg    *plugin.Registry
	health *Health
	sched  *Scheduler
	api    APIServer
	cancel context.CancelFunc // 停止背景探測與 API 請求基底 context
	probed chan struct{}      // 背景探測結束時關閉
}

// Run 執行 run 子指令直到停止，回傳 exit code：正常停止 0；啟動失敗或 API 運行期失敗 1（D01-ERR01）。
func Run(path string, env Env) int {
	env.defaults()
	r := &runner{env: env, path: path}
	if !r.start() {
		r.release()
		return 1
	}
	return r.loop()
}

// start 依 D01-FL01 組裝各層；任何一步失敗記 log 並回 false，已建立者由呼叫端 release
func (r *runner) start() bool {
	log, clk := r.env.Log, r.env.Clock
	snap, errs := r.env.Load(r.path, config.ModeStartup, nil)
	if len(errs) > 0 {
		for _, e := range errs {
			log.Error("daemon: config invalid", "code", e.Code, "message", e.Error(), "config_path", r.path)
		}
		return false
	}
	c := snap.Collector

	// 狀態目錄由安裝步驟建立；不存在時比照暫存開啟的權限建立，鎖檔才放得進去
	if err := os.MkdirAll(c.StateDir, 0o700); err != nil {
		log.Error("daemon: state_dir unavailable", "message", err.Error())
		return false
	}
	for _, p := range []string{filepath.Join(r.env.LockDir, c.AgentID+".lock"), filepath.Join(c.StateDir, dirLockName)} {
		l, err := acquireLock(p, c.AgentID)
		if err != nil {
			log.Error("daemon: lock failed", "message", err.Error())
			return false
		}
		r.locks = append(r.locks, l)
	}

	st, err := r.env.OpenStore(store.Config{StateDir: c.StateDir, AgentID: c.AgentID,
		MaxBytes: c.MaxBytes, MaxAgeSeconds: c.MaxAgeSeconds, Now: clk.Now})
	if err != nil {
		log.Error("daemon: store open failed", "code", string(storeCode(err)), "message", err.Error())
		return false
	}
	r.st = st
	r.reg = plugin.NewRegistry(r.env.Modules)
	r.health = NewHealth(clk, c.AgentID, r.env.Build, st.Usage, log)
	r.sched = New(clk, st, r.reg, NewExecutor(clk, r.reg, r.health.Results(st), log), c.MaxConcurrency)

	// 先存定義並啟用，之後才可能有引用它的結果
	if err := r.sched.SwitchTo(context.Background(), snap); err != nil {
		log.Error("daemon: save definitions failed", "code", string(storeCode(err)), "message", err.Error())
		return false
	}
	r.health.Activate(snap)
	r.cur = snap

	ctx, cancel := context.WithCancel(context.Background())
	r.cancel, r.probed = cancel, make(chan struct{})
	go func() {
		defer close(r.probed)
		r.health.RunProbe(ctx, c.StateDir)
	}()

	// API 同步 bind 成功才派工；port 被占用即啟動失敗，不搶占
	srv, err := r.env.NewAPI(c, st, func() api.Health { return r.health.Snapshot(r.sched) }, log)
	if err != nil {
		log.Error("daemon: api setup failed", "message", err.Error())
		return false
	}
	if err := srv.Start(ctx); err != nil {
		log.Error("daemon: api start failed", "message", err.Error())
		return false
	}
	r.api = srv
	r.sched.Apply(snap)

	// 白名單外的識別資訊放進訊息本文；均非機密
	b := r.env.Build
	log.Info(fmt.Sprintf("daemon: started monitor-agent %s commit=%s agent_id=%s items=%d", b.Version, b.Commit, c.AgentID, len(snap.Items)),
		"version", snap.DefVersion, "pid", os.Getpid(), "config_path", r.path)
	return true
}

// loop 是主迴圈：reload 與停止都在此依序處理，不並行
func (r *runner) loop() int {
	for {
		select {
		case sig := <-r.env.Signals:
			if sig == syscall.SIGHUP {
				r.reload()
				continue
			}
			r.shutdown()
			r.env.Log.Info("daemon: stopped", "version", r.cur.DefVersion)
			return 0
		case err := <-r.api.Err():
			r.env.Log.Error("daemon: api failed", "message", err.Error())
			r.shutdown()
			return 1
		}
	}
}

// reload 載入新快照並切換；任何失敗都續用舊版並記到健康快照。版本相同也切換，secret 內容可能已換
func (r *runner) reload() {
	next, errs := r.env.Load(r.path, config.ModeReload, r.cur)
	if len(errs) > 0 {
		r.health.RecordReload(errs, nil)
		return
	}
	if err := r.sched.SwitchTo(context.Background(), next); err != nil {
		r.health.RecordReload(nil, err)
		return
	}
	r.health.Activate(next)
	r.sched.Apply(next)
	r.cur = next
	r.health.RecordReload(nil, nil)
}

// shutdown 是優雅停止：先停派工（被打斷的輪次不寫結果），再停 API，最後釋放其餘資源
func (r *runner) shutdown() {
	r.sched.Stop()
	ctx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := r.api.Shutdown(ctx); err != nil {
		r.env.Log.Warn("daemon: api shutdown incomplete", "message", err.Error())
	}
	r.release()
}

// release 依啟動反序釋放已建立的資源：背景探測與 API 基底 context、註冊表、暫存、狀態目錄鎖、身分鎖
func (r *runner) release() {
	if r.cancel != nil {
		r.cancel()
		<-r.probed
	}
	if r.reg != nil {
		r.reg.Close()
	}
	if r.st != nil {
		if err := r.st.Close(); err != nil {
			r.env.Log.Warn("daemon: store close failed", "code", string(storeCode(err)), "message", err.Error())
		}
	}
	for i := len(r.locks) - 1; i >= 0; i-- {
		r.locks[i].Release()
	}
}
