// Package daemon 是常駐程序的 Daemon 層：排程、派工閘門、設定生效（D01-FL03～FL05），以及後續的執行器與結果寫入。
//
// 時間來源一律經 Clock 注入：牆鐘只用來定錨格點與記錄時間點，等待與逾時只看單調時鐘，測試以假時鐘取代。
package daemon

import (
	"context"
	"time"
)

// Clock 是 Daemon 層的時間來源。
//   - Now：牆鐘，UTC。
//   - Mono：單調時鐘讀數，自任意原點起算，只能相減比較，不受牆鐘調整影響。
//   - SleepUntil：等到單調時鐘達到 at；ctx 先結束回 false。
type Clock interface {
	Now() time.Time
	Mono() time.Duration
	SleepUntil(ctx context.Context, at time.Duration) bool
}

// SystemClock 回傳以系統時鐘實作的 Clock；單調讀數取自建立時刻起的經過時間。
func SystemClock() Clock { return systemClock{origin: time.Now()} }

type systemClock struct{ origin time.Time }

func (c systemClock) Now() time.Time { return time.Now().UTC() }

// Mono 以 time.Since 取經過時間；Go 的 time.Time 帶單調讀數，相減時不受牆鐘調整影響
func (c systemClock) Mono() time.Duration { return time.Since(c.origin) }

func (c systemClock) SleepUntil(ctx context.Context, at time.Duration) bool {
	d := at - c.Mono()
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}
