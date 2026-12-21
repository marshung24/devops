package daemon

// 設定生效與版本保留（D01-FL05）：新版本先存定義再啟用；生效集合＝生效版本 ∪ 保留計數大於 0 的舊版本 ∪ 待啟用版本，
// 儲存層只刪集合外的定義，所以舊版輪次跨 reload 寫入時其定義仍在。

import (
	"context"
	"log/slog"
	"sort"

	"monitor-agent/internal/config"
	"monitor-agent/internal/plugin"
	"monitor-agent/internal/store"
)

// SwitchTo 讓 snap 生效，啟動與 reload 共用：版本與生效中不同時先存有效定義，失敗就回錯誤並維持原快照；
// 成功則世代加 1、通知註冊表、換上快照，再同步生效集合。版本相同也須呼叫（secret 內容可能已換）。
func (s *Scheduler) SwitchTo(ctx context.Context, snap *config.Snapshot) error {
	s.actMu.Lock()
	defer s.actMu.Unlock()

	s.mu.Lock()
	s.pending = snap.DefVersion
	save := s.cur == nil || s.cur.snap.DefVersion != snap.DefVersion
	s.mu.Unlock()
	if save {
		items := make([]store.DefinitionItem, len(snap.Effective.Items))
		for i, e := range snap.Effective.Items {
			items[i] = store.DefinitionItem{ItemID: e.ItemID, Body: e.Body}
		}
		if err := s.store.SaveDefinitions(ctx, snap.DefVersion, items); err != nil {
			s.mu.Lock()
			s.pending = ""
			s.mu.Unlock()
			return err
		}
	}

	// 先通知註冊表再換上快照，帶新世代的 Request 一定在 Reconcile 之後才派出
	a := &active{snap: snap, items: make(map[string]config.Item, len(snap.Items))}
	var refs []plugin.Ref
	for _, it := range snap.Items {
		a.items[it.ID] = it
		if it.Module != "" {
			refs = append(refs, plugin.Ref{ItemID: it.ID, Module: it.Module})
		}
	}
	s.mu.Lock()
	s.gen++
	a.gen = s.gen
	s.mu.Unlock()
	s.reg.Reconcile(a.gen, refs)

	s.mu.Lock()
	s.cur = a
	s.pending = ""
	s.mu.Unlock()
	s.syncActiveLocked()
	return nil
}

// unhold 釋放一份版本保留；舊版本的保留歸零時同步生效集合，讓儲存層可釋放其定義
func (s *Scheduler) unhold(ver string) {
	s.mu.Lock()
	s.holds[ver]--
	if s.holds[ver] == 0 {
		delete(s.holds, ver)
	}
	need := s.holds[ver] == 0 && s.cur != nil && ver != s.cur.snap.DefVersion
	s.mu.Unlock()
	if need {
		s.actMu.Lock()
		s.syncActiveLocked()
		s.actMu.Unlock()
	}
}

// syncActiveLocked 以目前的生效集合呼叫 SetActive；呼叫端須持有 actMu。停機後不再呼叫，失敗只記 log
func (s *Scheduler) syncActiveLocked() {
	s.mu.Lock()
	if s.stopped || s.cur == nil {
		s.mu.Unlock()
		return
	}
	set := map[string]bool{s.cur.snap.DefVersion: true}
	for v := range s.holds {
		set[v] = true
	}
	if s.pending != "" {
		set[s.pending] = true
	}
	s.mu.Unlock()

	versions := make([]string, 0, len(set))
	for v := range set {
		versions = append(versions, v)
	}
	sort.Strings(versions)
	if err := s.store.SetActive(context.Background(), versions); err != nil {
		slog.Warn("daemon: set active versions failed", "code", string(storeCode(err)), "message", err.Error())
	}
}
