package daemon

// log 規則（D01-FL10）的測試。

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"monitor-agent/internal/store"
)

// syncBuf 是可並行寫入的 log 緩衝
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

// FL10：白名單鍵照常輸出；白名單外的鍵與群組內屬性一律丟棄；時間以 UTC 輸出
func TestFL10_AttrWhitelist(t *testing.T) {
	buf := &syncBuf{}
	log := NewLogger(buf, slog.LevelInfo)
	log.Info("x", "item_id", "a", "module", "os", "status", "success", "code", "c", "message", "m", "version", "v1",
		"duration_ms", 5, "pid", 7, "config_path", "/etc/m.toml", "script_path", "/opt/s.sh",
		"params", "s3cret-param", "env", "s3cret-env", "args", "s3cret-arg", "stdout", "s3cret-out",
		slog.Group("item", "item_id", "s3cret-group"))
	log.WithGroup("g").Info("y", "item_id", "s3cret-withgroup")
	got := buf.String()
	if strings.Contains(got, "s3cret") {
		t.Fatalf("non-whitelisted attr leaked:\n%s", got)
	}
	for _, kv := range []string{"item_id=a", "module=os", "status=success", "code=c", "message=m", "version=v1",
		"duration_ms=5", "pid=7", "config_path=/etc/m.toml", "script_path=/opt/s.sh", "level=INFO", "msg=x", "msg=y"} {
		if !strings.Contains(got, kv) {
			t.Fatalf("missing %q:\n%s", kv, got)
		}
	}
	if !strings.Contains(got, "Z level=") {
		t.Fatalf("time not UTC:\n%s", got)
	}
}

// FL10：debug 等級記每一輪的 item id、狀態與耗時（略過沒有耗時）；info 等級不記
func TestFL10_RoundDebugLog(t *testing.T) {
	clk := NewFakeClock(t0)
	r := &Round{Item: snapOf("v1", "a", 1).Items[0], DefVersion: "v1", SlotAt: t0}
	r.Item.Params = map[string]any{"password": "s3cret-param"}
	v := "1"
	ms := int64(12)

	debug := &syncBuf{}
	ex := NewExecutor(clk, nil, &appendStore{}, NewLogger(debug, slog.LevelDebug))
	ex.write(context.Background(), r, store.Result{ObservedAt: t0, Status: store.StatusSuccess, Value: &v, DurationMS: &ms})
	ex.Skip(context.Background(), r, store.SkipConcurrencyFull, t0)
	got := debug.String()
	if !strings.Contains(got, "item_id=a status=success duration_ms=12") ||
		!strings.Contains(got, "item_id=a status=skipped\n") || strings.Contains(got, "s3cret") {
		t.Fatalf("debug log:\n%s", got)
	}

	info := &syncBuf{}
	ex = NewExecutor(clk, nil, &appendStore{}, NewLogger(info, slog.LevelInfo))
	ex.Skip(context.Background(), r, store.SkipConcurrencyFull, t0)
	if info.String() != "" {
		t.Fatalf("info log:\n%s", info.String())
	}
}
