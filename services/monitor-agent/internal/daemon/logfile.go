package daemon

import (
	"os"
	"sync"
)

// logFileMax 是 --log-file 單檔上限；超過即改名為 <path>.1 再開新檔，磁碟占用至多約兩倍（測試可調小）
var logFileMax int64 = 10 << 20

// rotatingFile 是 --log-file 的寫入端：slog 每筆紀錄一次 Write，寫入前檢查是否需輪替
type rotatingFile struct {
	mu   sync.Mutex
	path string
	f    *os.File
	size int64
}

// openLogFile 以附加模式開啟（不存在就建立，0640），續用既有大小
func openLogFile(path string) (*rotatingFile, error) {
	r := &rotatingFile{path: path}
	if err := r.open(os.O_APPEND); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *rotatingFile) open(flag int) error {
	f, err := os.OpenFile(r.path, os.O_WRONLY|os.O_CREATE|flag, 0o640)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return err
	}
	r.f, r.size = f, st.Size()
	return nil
}

// Write 這筆會讓檔案超過上限時先輪替；改名失敗則清空原檔，占用仍有界
func (r *rotatingFile) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.size > 0 && r.size+int64(len(p)) > logFileMax {
		r.f.Close()
		flag := os.O_APPEND
		if os.Rename(r.path, r.path+".1") != nil {
			flag = os.O_TRUNC
		}
		if err := r.open(flag); err != nil {
			return 0, err
		}
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}
