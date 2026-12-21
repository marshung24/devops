package plugin

import (
	"context"
	"errors"
	"strconv"
)

// process 模組（D01-FL17、D02-IF02）：依程序名判斷存活、計數程序與取上限；程序表取樣依平台實作於 process_<os>.go。

// process 模組 reason
const (
	reasonProcessVisibility = "process_visibility_restricted" // 看不到其他帳號的程序，判假會誤報
	reasonProcessUnreadable = "source_unreadable"             // 程序表讀取失敗
)

// processNameMax 是程序名上限，取 Linux comm 15 與 macOS p_comm 16 bytes 的交集
const processNameMax = 15

// errProcessHidden 表示程序表可見性受限；平台取樣以 %w 包裝並附原因
var errProcessHidden = errors.New("程序表可見性受限")

// procScan 逐一以 (程序名, 是否 zombie, 是否執行中) 呼叫 visit，visit 回 true 即停止；途中結束的程序略過。
type procScan func(visit func(comm string, zombie, running bool) bool) error

func init() {
	builtins["process"] = Registration{
		New:      func(*Baselines) Module { return &processModule{scan: defaultProcScan(), pidMax: defaultPidMax()} },
		Validate: validateProcess,
	}
}

// processModule 無狀態；scan 為程序表、pidMax 為程序數上限來源，測試可換替身
type processModule struct {
	scan   procScan
	pidMax func() (uint64, error)
}

// Collect：alive 回 bool（至少一個非 zombie 程序名等於 name）；count、running_count 回程序數（含 zombie）與其中執行中者；max 回上限
func (m *processModule) Collect(ctx context.Context, req Request) Outcome {
	switch req.Capability {
	case "max":
		v, err := m.pidMax()
		if err != nil {
			return failFrom(err)
		}
		return Value(strconv.FormatUint(v, 10))
	case "count", "running_count":
		var all, running uint64
		err := m.scan(func(_ string, _, run bool) bool {
			all++
			if run {
				running++
			}
			return false
		})
		if err != nil {
			return scanFail(err)
		}
		if req.Capability == "count" {
			return Value(strconv.FormatUint(all, 10))
		}
		return Value(strconv.FormatUint(running, 10))
	case "alive":
	default:
		return Fail(KindError, ReasonUnknownCapability, "process 無此能力")
	}
	name, _ := req.Params["name"].(string)
	found := false
	err := m.scan(func(comm string, zombie, _ bool) bool {
		found = !zombie && comm == name
		return found
	})
	if err != nil {
		return scanFail(err)
	}
	return Value(strconv.FormatBool(found))
}

// scanFail 分類程序表讀取失敗：可見性受限與其他錯誤分開
func scanFail(err error) Outcome {
	if errors.Is(err, errProcessHidden) {
		return Fail(KindError, reasonProcessVisibility, err.Error())
	}
	return Fail(KindError, reasonProcessUnreadable, err.Error())
}

func (m *processModule) Close() {}

// validateProcess 先依目錄檢查，再檢查 alive 的 name 長度 1～15 bytes；其餘能力無參數
func validateProcess(capability string, params map[string]any) []ParamError {
	errs := checkCatalogParams("process", capability, params)
	if len(errs) > 0 {
		return errs
	}
	if s, ok := params["name"].(string); ok && (len(s) < 1 || len(s) > processNameMax) {
		errs = append(errs, ParamError{Param: "name", Reason: "須為 1～15 bytes"})
	}
	return errs
}
