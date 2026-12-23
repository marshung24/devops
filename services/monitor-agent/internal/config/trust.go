package config

// 檔案信任檢查（設計文件 D01-FL11）：設定檔、script、TLS 憑證可被他人改寫就等於讓他人以收集器身分執行，
// 載入時一律檢查最終目標（跟隨 symlink）的擁有者與寫入權。

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"syscall"
)

// 錯誤代碼：檔案信任與 secret 讀取會產出者
const (
	CodeFileUnreadable          = "file_unreadable"
	CodeFileOwnerInvalid        = "file_owner_invalid"
	CodeFileWritableByOthers    = "file_writable_by_others"
	CodeScriptNotExecutable     = "script_not_executable"
	CodeSecretRequired          = "secret_required"
	CodeSecretUnreadable        = "secret_unreadable"
	CodeSecretPermissionInvalid = "secret_permission_invalid"
	CodeSecretInvalidContent    = "secret_invalid_content"
)

// FileStat 是信任判定所需的檔案屬性，取自跟隨 symlink 後的最終目標
type FileStat struct {
	UID  uint32
	Mode fs.FileMode
}

// Trust 以收集器帳號（UID）判定檔案可否信任並讀取 secret。
// 用法：NewTrust() 取程序有效 uid；測試可替換 UID 與 Stat 模擬他人帳號擁有的檔案。
type Trust struct {
	UID  uint32
	Stat func(path string) (FileStat, error)
}

// NewTrust 回傳以程序有效 uid 判定、以 os.Stat 取屬性的 Trust
func NewTrust() *Trust {
	return &Trust{UID: uint32(os.Geteuid()), Stat: statFile}
}

// statFile 跟隨 symlink 取擁有者與權限
func statFile(path string) (FileStat, error) {
	fi, err := os.Stat(path)
	if err != nil {
		return FileStat{}, err
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return FileStat{}, errors.New("file owner unavailable")
	}
	return FileStat{UID: st.Uid, Mode: fi.Mode()}, nil
}

// CheckTrusted 檢查受信任檔案：擁有者須為 root 或收集器帳號，群組與其他人不可寫；
// isScript 時另須為一般檔且收集器帳號可執行。通過回 nil；錯誤的 File 為受檢路徑，訊息不含檔案內容。
func (t *Trust) CheckTrusted(path string, isScript bool) *Error {
	st, err := t.Stat(path)
	if err != nil {
		return &Error{Code: CodeFileUnreadable, File: path, Message: "file does not exist or cannot be read"}
	}
	if st.UID != 0 && st.UID != t.UID {
		return &Error{Code: CodeFileOwnerInvalid, File: path, Message: "file must be owned by root or the collector account"}
	}
	if st.Mode.Perm()&0o022 != 0 {
		return &Error{Code: CodeFileWritableByOthers, File: path, Message: "file must not be writable by group or others"}
	}
	// 可執行以 access(X_OK) 判定，同時涵蓋擁有者、群組與其他人的 x 位元
	if isScript && (!st.Mode.IsRegular() || syscall.Access(path, 0x1) != nil) {
		return &Error{Code: CodeScriptNotExecutable, File: path, Message: "script must be a regular file executable by the collector account"}
	}
	return nil
}

// ReadTrusted 檢查受信任檔案後讀出內容（設定檔、TLS 憑證）
func (t *Trust) ReadTrusted(path string) ([]byte, *Error) {
	if e := t.CheckTrusted(path, false); e != nil {
		return nil, e
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, &Error{Code: CodeFileUnreadable, File: path, Message: "file does not exist or cannot be read"}
	}
	return data, nil
}

// secretMaxBytes 是 secret 檔內容上限（去換行前）
const secretMaxBytes = 64 << 10

// ReadSecret 讀 secret 檔：須為收集器帳號擁有、群組與其他人無任何權限的一般檔；
// 內容至多 64 KiB，去掉一個尾端換行（\n 或 \r\n）後不得為空。內容只回給呼叫端，不進任何錯誤訊息。
func (t *Trust) ReadSecret(path string) ([]byte, *Error) {
	st, err := t.Stat(path)
	if err != nil || !st.Mode.IsRegular() {
		return nil, &Error{Code: CodeSecretUnreadable, File: path, Message: "secret file does not exist or is not a regular file"}
	}
	if st.UID != t.UID || st.Mode.Perm()&0o077 != 0 {
		return nil, &Error{Code: CodeSecretPermissionInvalid, File: path,
			Message: "secret file must be owned by the collector account with no group or other permissions (0600)"}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, &Error{Code: CodeSecretUnreadable, File: path, Message: "secret file cannot be read"}
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, secretMaxBytes+1))
	if err != nil {
		return nil, &Error{Code: CodeSecretUnreadable, File: path, Message: "secret file cannot be read"}
	}
	if len(data) > secretMaxBytes {
		return nil, &Error{Code: CodeSecretInvalidContent, File: path, Message: "secret file must be at most 64 KiB"}
	}
	data = trimOneNewline(data)
	if len(data) == 0 {
		return nil, &Error{Code: CodeSecretInvalidContent, File: path, Message: "secret file must not be empty"}
	}
	return data, nil
}

// trimOneNewline 只去掉一個尾端 \r\n 或 \n
func trimOneNewline(b []byte) []byte {
	n := len(b)
	switch {
	case n >= 2 && b[n-2] == '\r' && b[n-1] == '\n':
		return b[:n-2]
	case n >= 1 && b[n-1] == '\n':
		return b[:n-1]
	}
	return b
}
