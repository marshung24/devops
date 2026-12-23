package api

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// API log 限速：被拒請求與 TLS 握手錯誤不需認證即可觸發，每分鐘至多 logPerMinute 筆（含上一分鐘的丟棄摘要），
// 超過的丟棄；logFieldMax 限住被拒紀錄中方法與路徑的長度
const (
	logPerMinute = 60
	logFieldMax  = 256
)

// limitHandler 包住 API 層的 slog.Handler，所有衍生 handler 共用同一個計數窗口
type limitHandler struct {
	next slog.Handler
	w    *logWindow
	now  func() time.Time
}

type logWindow struct {
	mu      sync.Mutex
	start   time.Time
	n       int // 本窗口已記筆數
	dropped int // 本窗口丟棄筆數
}

func newLimitHandler(next slog.Handler, now func() time.Time) *limitHandler {
	return &limitHandler{next: next, w: &logWindow{}, now: now}
}

func (h *limitHandler) Enabled(ctx context.Context, l slog.Level) bool { return h.next.Enabled(ctx, l) }

// Handle 窗口內未滿額照記；滿額丟棄並計數；換窗口時先補一筆上一窗口的丟棄數，摘要占本窗口一個名額
func (h *limitHandler) Handle(ctx context.Context, r slog.Record) error {
	now := h.now()
	h.w.mu.Lock()
	var dropped int
	if now.Sub(h.w.start) >= time.Minute {
		dropped, h.w.start, h.w.n, h.w.dropped = h.w.dropped, now, 0, 0
		if dropped > 0 {
			h.w.n = 1
		}
	}
	ok := h.w.n < logPerMinute
	if ok {
		h.w.n++
	} else {
		h.w.dropped++
	}
	h.w.mu.Unlock()
	if dropped > 0 {
		s := slog.NewRecord(now, slog.LevelWarn, fmt.Sprintf("api: %d log records suppressed in the previous minute", dropped), 0)
		_ = h.next.Handle(ctx, s)
	}
	if !ok {
		return nil
	}
	return h.next.Handle(ctx, r)
}

func (h *limitHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return &limitHandler{next: h.next.WithAttrs(as), w: h.w, now: h.now}
}

func (h *limitHandler) WithGroup(name string) slog.Handler {
	return &limitHandler{next: h.next.WithGroup(name), w: h.w, now: h.now}
}
