package daemon

// 內建模組呼叫（D01-FL06）：經註冊表 Collect 呼叫模組，期限到就先交出逾時結果；
// 名額與執行資格（Round.ReleaseSlot）等 Collect 真正返回才收回，期限後才返回的 Outcome 直接丟棄。

import (
	"context"
	"time"

	"monitor-agent/internal/config"
	"monitor-agent/internal/plugin"
)

// Collector 是執行器呼叫內建模組的操作（D01-IF06 Collect）；*plugin.Registry 滿足此介面。
type Collector interface {
	Collect(ctx context.Context, req plugin.Request) plugin.Outcome
}

// ModuleResult 是一次模組呼叫的原始結果，供結果判定（D01-FL08、DAT02）使用。
//   - ObservedAt：開始呼叫 Collect 前一刻的牆鐘。
//   - Elapsed：單調時鐘量的耗時，到取得結果為止；逾時者量到判定逾時。
//   - TimedOut：期限到仍未返回；此時 Outcome 為零值。
//   - Outcome：期限前返回的模組結果，原樣保留；停機取消時為 error（reason canceled）。
type ModuleResult struct {
	ObservedAt time.Time
	Elapsed    time.Duration
	TimedOut   bool
	Outcome    plugin.Outcome
}

// CallModule 以 r 的項目呼叫內建模組，期限為項目逾時；在期限、Collect 返回或 ctx 取消三者先到時返回。
// 不等卡住的呼叫：r.ReleaseSlot 由背景 goroutine 在 Collect 真正返回後呼叫。
func CallModule(ctx context.Context, clk Clock, reg Collector, r *Round) ModuleResult {
	req := moduleRequest(r.Item, r.Generation)
	callCtx, cancel := context.WithCancel(ctx)

	res := ModuleResult{ObservedAt: clk.Now()}
	start := clk.Mono()
	deadline := start + time.Duration(r.Item.TimeoutSeconds)*time.Second

	// 呼叫：返回才收回名額；done 有緩衝，逾時後才返回也不會卡住
	done := make(chan plugin.Outcome, 1)
	go func() {
		defer r.ReleaseSlot()
		defer cancel()
		done <- reg.Collect(callCtx, req)
	}()

	// 期限：以單調時鐘計時，呼叫返回或取消時隨 callCtx 結束
	expired := make(chan struct{})
	go func() {
		if clk.SleepUntil(callCtx, deadline) {
			close(expired)
		}
	}()

	select {
	case res.Outcome = <-done:
	case <-expired:
		res.TimedOut = true
		cancel() // 合作式取消；模組忽略 ctx 時照樣占著名額直到返回
	case <-ctx.Done():
		res.Outcome = plugin.Fail(plugin.KindError, plugin.ReasonCanceled, ctx.Err().Error())
	}
	res.Elapsed = clk.Mono() - start
	return res
}

// moduleRequest 組出 D01-IF06 Request：params 經 PluginParams 換出 secret 內容；能力目錄語意欄為 item 時才帶 Declared
func moduleRequest(it config.Item, gen uint64) plugin.Request {
	req := plugin.Request{
		ItemID: it.ID, Generation: gen, Module: it.Module, Capability: it.Capability, Params: it.PluginParams(),
	}
	if c, ok := plugin.CatalogLookup(it.Module, it.Capability); ok && c.ValueType == plugin.ItemDeclared {
		req.Declared = &plugin.Declared{ValueType: it.ValueType, Kind: it.Kind, Unit: it.Unit, Window: it.Window}
	}
	return req
}
