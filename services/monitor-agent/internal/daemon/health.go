package daemon

// 健康彙整（D01-IF02、D01-FL09）：累計每個項目與模組的執行統計、背景探測暫存可寫、算新鮮度，
// 產出只讀記憶體的快照交給 API 層。快照不含項目參數、環境變數、script 參數與任何輸出。

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"monitor-agent/internal/api"
	"monitor-agent/internal/config"
	"monitor-agent/internal/store"
)

// probeInterval 是背景可寫探測的間隔；不可寫最多延遲這麼久反映
const probeInterval = 60 * time.Second

// probeFile 是探測用的暫時檔名；不開 store.db 及其 -wal、-shm，否則會釋放 SQLite 的鎖
const probeFile = ".write-probe"

// Health 彙整健康資訊。用法：NewHealth 後以 Results 包住暫存交給 NewExecutor；每次 SwitchTo 成功後呼叫 Activate，
// reload 結束呼叫 RecordReload；背景跑 RunProbe；API 層的來源函式呼叫 Snapshot。可並行使用。
type Health struct {
	clock   Clock
	agentID string
	build   api.BuildInfo
	started time.Time
	usage   func() store.UsageStats // 暫存 Usage，只讀記憶體計數
	log     *slog.Logger

	mu          sync.Mutex // 保護以下欄位；只做記憶體操作，不在鎖內呼叫外部
	activeVer   string
	activeSince time.Time
	lastReload  *api.ReloadInfo
	order       []string // 生效設定中的項目，依設定順序
	items       map[string]*itemStats
	modules     map[string]*api.ModuleHealth // 自程序啟動起累計，不因 reload 刪除
	writable    *bool
	probedAt    *time.Time
}

// itemStats 是一個項目的累計狀態；trackedSince 是進入生效設定的時刻，reload 不重設
type itemStats struct {
	module        string
	staleAfter    time.Duration
	trackedSince  time.Time
	lastRunAt     *time.Time
	lastStatus    *string
	lastSuccessAt *time.Time
}

// NewHealth 建立彙整器，以 clk.Now() 為 started_at；usage 通常為 store.Store 的 Usage，log 為 nil 時用 slog.Default()。
func NewHealth(clk Clock, agentID string, build api.BuildInfo, usage func() store.UsageStats, log *slog.Logger) *Health {
	if log == nil {
		log = slog.Default()
	}
	return &Health{clock: clk, agentID: agentID, build: build, started: clk.Now(), usage: usage, log: log,
		items: map[string]*itemStats{}, modules: map[string]*api.ModuleHealth{}}
}

// moduleOf 回傳項目的模組名稱；自訂 script 一律為 script
func moduleOf(it config.Item) string {
	if it.Script != "" {
		return "script"
	}
	return it.Module
}

// staleAfter 依 D01-FL09：容許漏一輪（2 × 週期），加上一次最長執行（逾時）
func staleAfter(it config.Item) time.Duration {
	return 2*periodOf(it) + time.Duration(it.TimeoutSeconds)*time.Second
}

// Activate 記下 snap 已生效：active_since 取現在；新進項目從現在起追蹤，留下的項目保留統計並改用新週期與逾時，
// 移出的項目不再列出。
func (h *Health) Activate(snap *config.Snapshot) {
	now := h.clock.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.activeVer, h.activeSince = snap.DefVersion, now
	next := make(map[string]*itemStats, len(snap.Items))
	h.order = h.order[:0]
	for _, it := range snap.Items {
		st := h.items[it.ID]
		if st == nil {
			st = &itemStats{trackedSince: now}
		}
		st.module, st.staleAfter = moduleOf(it), staleAfter(it)
		next[it.ID] = st
		h.order = append(h.order, it.ID)
		if h.modules[st.module] == nil {
			h.modules[st.module] = &api.ModuleHealth{Module: st.module}
		}
	}
	h.items = next
}

// RecordReload 記下一次 reload 的結果並記 log：cfgErrs 為設定載入錯誤，switchErr 為 SwitchTo 的錯誤；兩者皆空為成功。
// 成功時須先呼叫 Activate。
func (h *Health) RecordReload(cfgErrs []config.Error, switchErr error) {
	errs := make([]api.ReloadError, 0, len(cfgErrs)+1)
	for _, e := range cfgErrs {
		re := api.ReloadError{Code: e.Code, Message: e.Error()}
		if e.ItemID != "" {
			id := e.ItemID
			re.ItemID = &id
		}
		errs = append(errs, re)
	}
	if switchErr != nil {
		errs = append(errs, api.ReloadError{Code: string(storeCode(switchErr)), Message: switchErr.Error()})
	}

	info := &api.ReloadInfo{At: api.Time(h.clock.Now()), Result: "ok", Errors: errs}
	if len(errs) > 0 {
		info.Result = "failed"
	}
	h.mu.Lock()
	h.lastReload = info
	ver := h.activeVer
	h.mu.Unlock()

	if len(errs) == 0 {
		h.log.Info("daemon: reload ok", "version", ver)
		return
	}
	for _, e := range errs {
		attrs := []any{"code", e.Code, "message", e.Message, "version", ver}
		if e.ItemID != nil {
			attrs = append(attrs, "item_id", *e.ItemID)
		}
		h.log.Warn("daemon: reload failed", attrs...)
	}
}

// observe 依一筆結果更新項目與模組統計；已移出生效設定的項目不再計入。錯誤次數不含 success、partial、unsupported、no_baseline；
// partial 與 success 同樣更新最近成功時刻，常態不支援的欄不讓項目永遠不新鮮
func (h *Health) observe(res store.Result) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st := h.items[res.ItemID]
	if st == nil {
		return
	}
	status, at := res.Status, res.ObservedAt
	st.lastStatus = &status
	if status == store.StatusSkipped {
		return
	}
	st.lastRunAt = &at
	if status == store.StatusSuccess || status == store.StatusPartial {
		st.lastSuccessAt = &at
	}

	m := h.modules[st.module]
	m.RunsTotal++
	switch status {
	case store.StatusSuccess, store.StatusPartial, store.StatusUnsupported, store.StatusNoBaseline:
	case store.StatusTimeout:
		m.ErrorsTotal++
		m.TimeoutsTotal++
	default:
		m.ErrorsTotal++
	}
	if res.DurationMS != nil {
		m.DurationMsSum += *res.DurationMS
		m.DurationMsLast = *res.DurationMS
	}
}

// Results 回傳寫入前先計入統計的 ResultStore；停機取消的寫入視同被打斷，不計入。
func (h *Health) Results(next ResultStore) ResultStore { return healthStore{next: next, h: h} }

type healthStore struct {
	next ResultStore
	h    *Health
}

func (s healthStore) Append(ctx context.Context, r store.Result) (store.Identity, error) {
	id, err := s.next.Append(ctx, r)
	var se *store.Error
	if !errors.As(err, &se) || se.Code != store.CodeCanceled {
		s.h.observe(r)
	}
	return id, err
}

// freshness 依 D01-FL09：只看最近一次成功；逾時、失敗、略過都不會讓項目變新鮮
func freshness(st *itemStats, now time.Time) string {
	switch {
	case st.lastSuccessAt != nil && now.Sub(*st.lastSuccessAt) <= st.staleAfter:
		return "fresh"
	case st.lastSuccessAt == nil && now.Sub(st.trackedSince) <= st.staleAfter:
		return "pending"
	}
	return "stale"
}

// Snapshot 產生健康快照；只讀記憶體（自身、排程器與暫存的記憶體計數），不等暫存交易。
func (h *Health) Snapshot(s *Scheduler) api.Health {
	now := h.clock.Now()
	occ := s.Occupancy()
	usage := h.usage()

	h.mu.Lock()
	defer h.mu.Unlock()
	out := api.Health{
		AgentID: h.agentID, StartedAt: api.Time(h.started), GeneratedAt: api.Time(now), Build: h.build,
		Config:    api.ConfigHealth{ActiveVersion: h.activeVer, ActiveSince: api.Time(h.activeSince), LastReload: h.lastReload},
		Scheduler: api.SchedulerHealth{MaxConcurrency: occ.Limit, Running: occ.Used, Queued: occ.QueueLen, OldestQueuedMS: durationMSPtr(occ.OldestWait)},
		Items:     make([]api.ItemHealth, 0, len(h.order)),
		Modules:   make([]api.ModuleHealth, 0, len(h.modules)),
		Storage:   api.StorageHealth{Usage: api.Usage(usage), Writable: h.writable, ProbedAt: timePtr(h.probedAt)},
	}
	for _, id := range h.order {
		st := h.items[id]
		out.Items = append(out.Items, api.ItemHealth{
			ItemID: id, Module: st.module, LastRunAt: timePtr(st.lastRunAt), LastStatus: st.lastStatus,
			LastSuccessAt: timePtr(st.lastSuccessAt), Freshness: freshness(st, now), Running: occ.Running[id],
			Queued: occ.Queued[id],
		})
	}
	for _, m := range h.modules {
		out.Modules = append(out.Modules, *m)
	}
	slices.SortFunc(out.Modules, func(a, b api.ModuleHealth) int { return cmp.Compare(a.Module, b.Module) })
	return out
}

// durationMSPtr 把等待時間無條件捨去到毫秒；nil 表示無排隊
func durationMSPtr(d *time.Duration) *int64 {
	if d == nil {
		return nil
	}
	return durationMS(*d)
}

func timePtr(t *time.Time) *api.Time {
	if t == nil {
		return nil
	}
	v := api.Time(*t)
	return &v
}

// RunProbe 在 dir 做背景可寫探測：立即一次，之後每 60 秒一次，直到 ctx 結束。
func (h *Health) RunProbe(ctx context.Context, dir string) {
	next := h.clock.Mono()
	for h.clock.SleepUntil(ctx, next) {
		h.probe(dir)
		next += probeInterval
	}
}

// probe 在 dir 建立、寫入並刪除暫時檔，且暫存最近一次寫入成功才算可寫；轉為不可寫與恢復時各記一次 log
func (h *Health) probe(dir string) {
	ok := writeProbe(filepath.Join(dir, probeFile)) == nil && h.usage().LastWriteOK
	at := h.clock.Now()

	h.mu.Lock()
	prev := h.writable
	h.writable, h.probedAt = &ok, &at
	h.mu.Unlock()
	switch {
	case !ok && (prev == nil || *prev):
		h.log.Warn("daemon: storage probe failed")
	case ok && prev != nil && !*prev:
		h.log.Warn("daemon: storage probe recovered")
	}
}

// writeProbe 寫一個位元組並 Sync，讓磁碟滿在探測時就浮現；不論成敗都嘗試刪檔
func writeProbe(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write([]byte{0})
	if werr == nil {
		werr = f.Sync()
	}
	cerr := f.Close()
	rerr := os.Remove(path)
	return errors.Join(werr, cerr, rerr)
}
