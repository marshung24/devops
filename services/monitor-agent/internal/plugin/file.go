package plugin

// file 模組（D02-FL02）：串流計算一般檔的 sha256；純 Go、無平台分支。

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// file 模組 reason
const (
	ReasonFileNotFound   = "file_not_found"
	ReasonFileUnreadable = "file_unreadable"
)

// fileChunk 是每次讀取量；每讀一塊檢查一次 ctx
const fileChunk = 1 << 20

func init() {
	builtins["file"] = Registration{
		New:      func(*Baselines) Module { return fileModule{} },
		Validate: validateFile,
	}
}

// validateFile 先依目錄檢查，再檢查 path 為絕對路徑
func validateFile(capability string, params map[string]any) []ParamError {
	errs := checkCatalogParams("file", capability, params)
	if len(errs) > 0 {
		return errs
	}
	if s := params["path"].(string); !filepath.IsAbs(s) {
		errs = append(errs, ParamError{Param: "path", Reason: "須為絕對路徑"})
	}
	return errs
}

// fileModule 無狀態
type fileModule struct{}

func (fileModule) Close() {}

// Collect 回 64 字元小寫 hex；失敗摘要只帶錯誤原因，不帶路徑
func (fileModule) Collect(ctx context.Context, req Request) Outcome {
	if req.Capability != "sha256" {
		return Fail(KindError, ReasonUnknownCapability, "file 模組無此能力")
	}
	path, _ := req.Params["path"].(string)

	// 先 stat（跟隨 symlink）擋下非一般檔：FIFO、裝置檔可能永遠讀不完或開啟即有副作用
	st, err := os.Stat(path)
	if err != nil {
		return fileFail(err)
	}
	if !st.Mode().IsRegular() {
		return Fail(KindError, ReasonFileUnreadable, "非一般檔")
	}
	// 非阻塞開啟並以 fstat 再確認，防 stat 後被換成 FIFO 而卡在 open 或 read
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return fileFail(err)
	}
	defer f.Close()
	if st, err := f.Stat(); err != nil || !st.Mode().IsRegular() {
		return Fail(KindError, ReasonFileUnreadable, "非一般檔")
	}

	h := sha256.New()
	buf := make([]byte, fileChunk)
	for {
		if ctx.Err() != nil {
			return Fail(KindError, ReasonCanceled, ctx.Err().Error())
		}
		n, err := f.Read(buf)
		h.Write(buf[:n])
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fileFail(err)
		}
	}
	return Value(hex.EncodeToString(h.Sum(nil)))
}

// fileFail 分類 stat、open、read 失敗：不存在（含路徑中段非目錄）為 file_not_found，其餘為 file_unreadable
func fileFail(err error) Outcome {
	msg := err.Error()
	var pe *fs.PathError
	if errors.As(err, &pe) {
		msg = pe.Op + ": " + pe.Err.Error()
	}
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return Fail(KindError, ReasonFileNotFound, msg)
	}
	return Fail(KindError, ReasonFileUnreadable, msg)
}
