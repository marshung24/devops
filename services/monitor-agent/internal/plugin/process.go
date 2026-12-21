package plugin

import (
	"context"
	"errors"
	"strconv"
)

// process 模組（D01-FL17）：依程序名判斷存活；程序表取樣依平台實作於 process_<os>.go。

// process 模組 reason
const (
	reasonProcessVisibility = "process_visibility_restricted" // 看不到其他帳號的程序，判假會誤報
	reasonProcessUnreadable = "source_unreadable"             // 程序表讀取失敗
)

// processNameMax 是程序名上限，取 Linux comm 15 與 macOS p_comm 16 bytes 的交集
const processNameMax = 15

// errProcessHidden 表示程序表可見性受限；平台取樣以 %w 包裝並附原因
var errProcessHidden = errors.New("程序表可見性受限")

// procScan 逐一以 (程序名, 是否 zombie) 呼叫 visit，visit 回 true 即停止；途中結束的程序略過。
type procScan func(visit func(comm string, zombie bool) bool) error

func init() {
	builtins["process"] = Registration{
		New:      func(*Baselines) Module { return &processModule{scan: defaultProcScan()} },
		Validate: validateProcess,
	}
}

// processModule 無狀態；scan 為取樣來源，測試可換替身
type processModule struct {
	scan procScan
}

// Collect 回 bool：至少一個非 zombie 程序名等於 name 為 true
func (m *processModule) Collect(ctx context.Context, req Request) Outcome {
	if req.Capability != "alive" {
		return Fail(KindError, ReasonUnknownCapability, "process 無此能力")
	}
	name, _ := req.Params["name"].(string)
	found := false
	err := m.scan(func(comm string, zombie bool) bool {
		found = !zombie && comm == name
		return found
	})
	switch {
	case errors.Is(err, errProcessHidden):
		return Fail(KindError, reasonProcessVisibility, err.Error())
	case err != nil:
		return Fail(KindError, reasonProcessUnreadable, err.Error())
	}
	return Value(strconv.FormatBool(found))
}

func (m *processModule) Close() {}

// validateProcess 先依目錄檢查，再檢查 alive 的 name 長度 1～15 bytes
func validateProcess(capability string, params map[string]any) []ParamError {
	errs := checkCatalogParams("process", capability, params)
	if len(errs) > 0 {
		return errs
	}
	if s := params["name"].(string); len(s) < 1 || len(s) > processNameMax {
		errs = append(errs, ParamError{Param: "name", Reason: "須為 1～15 bytes"})
	}
	return errs
}
