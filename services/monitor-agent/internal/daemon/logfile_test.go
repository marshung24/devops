package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRotatingFile：超過上限時改名為 .1 再開新檔，兩檔都不超過上限
func TestRotatingFile(t *testing.T) {
	old := logFileMax
	logFileMax = 100
	defer func() { logFileMax = old }()
	path := filepath.Join(t.TempDir(), "agent.log")
	r, err := openLogFile(path)
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Repeat("x", 39) + "\n"
	for range 7 {
		if _, err := r.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	cur, _ := os.ReadFile(path)
	prev, _ := os.ReadFile(path + ".1")
	if len(cur) != 40 || len(prev) != 80 {
		t.Fatalf("sizes: cur=%d prev=%d", len(cur), len(prev))
	}
}
