package api

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// TestLimitHandler：一分鐘內超過上限的丟棄，下一分鐘首筆前補記丟棄數
func TestLimitHandler(t *testing.T) {
	var buf bytes.Buffer
	now := time.Unix(1000, 0)
	lg := slog.New(newLimitHandler(slog.NewTextHandler(&buf, nil), func() time.Time { return now }))
	for range logPerMinute + 5 {
		lg.Warn("api: request rejected")
	}
	if n := strings.Count(buf.String(), "request rejected"); n != logPerMinute {
		t.Fatalf("first minute logged %d, want %d", n, logPerMinute)
	}
	now = now.Add(time.Minute)
	for range logPerMinute {
		lg.Warn("api: request rejected")
	}
	out := buf.String()
	if !strings.Contains(out, "api: 5 log records suppressed") || strings.Count(out, "request rejected") != 2*logPerMinute-1 {
		t.Fatalf("second minute: %d lines", strings.Count(out, "\n"))
	}
}
