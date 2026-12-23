package plugin

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func fileCollect(ctx context.Context, path string) Outcome {
	return Builtins()["file"].New(nil).Collect(ctx, Request{ItemID: "f", Module: "file", Capability: "sha256",
		Params: map[string]any{"path": path}})
}

// T02-TC13：一般檔得正確雜湊，非一般檔與不存在分類正確，FIFO 不卡住
func TestTC13FileSHA256(t *testing.T) {
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")
	random := filepath.Join(dir, "random")
	fifo := filepath.Join(dir, "fifo")
	link := filepath.Join(dir, "link")
	data := make([]byte, 3<<20)
	if _, err := rand.Read(data); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(random, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(random, link); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	want := hex.EncodeToString(sum[:])
	ctx := context.Background()

	// 1. 空檔為空字串的 sha256 常數；隨機檔與 symlink 等於獨立算出的雜湊
	if got := fileCollect(ctx, empty); !sameOutcome(got, Value("e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855")) {
		t.Errorf("空檔 = %+v", got)
	}
	for _, p := range []string{random, link} {
		if got := fileCollect(ctx, p); !sameOutcome(got, Value(want)) {
			t.Errorf("%s = %+v, want %s", filepath.Base(p), got, want)
		}
	}

	// 2. 不存在回 file_not_found；目錄與 FIFO 回 file_unreadable，FIFO 在 1 秒內返回；摘要不帶路徑
	cases := map[string]string{
		filepath.Join(dir, "none"):          ReasonFileNotFound,
		filepath.Join(dir, "empty", "none"): ReasonFileNotFound,
		dir:                                 ReasonFileUnreadable,
		fifo:                                ReasonFileUnreadable,
	}
	for p, reason := range cases {
		start := time.Now()
		got := fileCollect(ctx, p)
		if got.Kind != KindError || !strings.HasPrefix(got.Summary, reason+": ") || strings.Contains(got.Summary, dir) {
			t.Errorf("%s = %+v, want %s", p, got, reason)
		}
		if d := time.Since(start); d > time.Second {
			t.Errorf("%s 耗時 %v", p, d)
		}
	}

	// 3. 已取消的 ctx 回 canceled
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if got := fileCollect(canceled, random); got.Kind != KindError || !strings.HasPrefix(got.Summary, ReasonCanceled+": ") {
		t.Errorf("已取消 = %+v", got)
	}
}

// 無讀取權限回 file_unreadable；root 讀得到所有檔，故 root 執行時略過
func TestFileSHA256Permission(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root 不受檔案權限限制")
	}
	p := filepath.Join(t.TempDir(), "deny")
	if err := os.WriteFile(p, []byte("x"), 0o000); err != nil {
		t.Fatal(err)
	}
	if got := fileCollect(context.Background(), p); got.Kind != KindError || !strings.HasPrefix(got.Summary, ReasonFileUnreadable+": ") {
		t.Errorf("無權限 = %+v", got)
	}
}

func TestValidateFile(t *testing.T) {
	v := Builtins()["file"].Validate
	assertParamErrors(t, "相對路徑", v("sha256", map[string]any{"path": "etc/passwd"}), []string{"path"})
	assertParamErrors(t, "缺 path", v("sha256", map[string]any{}), []string{"path"})
	assertParamErrors(t, "合格", v("sha256", map[string]any{"path": "/etc/passwd"}), nil)
	if errs := v("md5", nil); len(errs) != 1 || errs[0].Reason != ReasonUnknownCapability {
		t.Errorf("未知能力 = %v", errs)
	}
}
