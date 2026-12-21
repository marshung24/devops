package plugin

import (
	"context"
	"net"
	"strconv"
	"time"
)

// network 模組（D01-FL18）：TCP 連線可達性；解析失敗與取消記錯誤，其餘連不上記假。

// reasonResolveFailed 是 host 解析失敗的 reason
const reasonResolveFailed = "resolve_failed"

// tcpConnectTimeoutDefault 是 connect_timeout_ms 的預設值（毫秒），與能力目錄一致
const tcpConnectTimeoutDefault = 3000

func init() {
	builtins["network"] = Registration{
		New: func(*Baselines) Module {
			return &networkModule{lookup: net.DefaultResolver.LookupHost, dial: (&net.Dialer{}).DialContext}
		},
		Validate: validateNetwork,
	}
}

// networkModule 無狀態；lookup、dial 為解析與連線來源，測試可換替身
type networkModule struct {
	lookup func(ctx context.Context, host string) ([]string, error)
	dial   func(ctx context.Context, network, address string) (net.Conn, error)
}

// Collect 回 bool：任一解析位址完成三向交握為 true；連上即關閉，不送資料
func (m *networkModule) Collect(ctx context.Context, req Request) Outcome {
	if req.Capability != "tcp_connect" {
		return Fail(KindError, ReasonUnknownCapability, "network 無此能力")
	}
	host, _ := req.Params["host"].(string)
	port, _ := paramInt(req.Params["port"])
	timeoutMS, ok := paramInt(req.Params["connect_timeout_ms"])
	if !ok {
		timeoutMS = tcpConnectTimeoutDefault
	}

	addrs, err := m.lookup(ctx, host)
	if ctx.Err() != nil {
		return Fail(KindError, ReasonCanceled, ctx.Err().Error())
	}
	if err != nil {
		return Fail(KindError, reasonResolveFailed, err.Error())
	}

	// 所有位址共用一個期限：connect_timeout 與項目期限取先到者
	dctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMS)*time.Millisecond)
	defer cancel()
	for _, a := range addrs {
		conn, err := m.dial(dctx, "tcp", net.JoinHostPort(a, strconv.FormatInt(port, 10)))
		if err == nil {
			conn.Close()
			return Value("true")
		}
		if dctx.Err() != nil {
			break
		}
	}
	if ctx.Err() != nil {
		return Fail(KindError, ReasonCanceled, ctx.Err().Error())
	}
	return Value("false")
}

func (m *networkModule) Close() {}

// validateNetwork 先依目錄檢查，再檢查 tcp_connect 的限制：host 非空、port 1～65535、connect_timeout_ms ≥ 1
func validateNetwork(capability string, params map[string]any) []ParamError {
	errs := checkCatalogParams("network", capability, params)
	if len(errs) > 0 {
		return errs
	}
	if params["host"] == "" {
		errs = append(errs, ParamError{Param: "host", Reason: "不得為空"})
	}
	if n, _ := paramInt(params["port"]); n < 1 || n > 65535 {
		errs = append(errs, ParamError{Param: "port", Reason: "須為 1～65535"})
	}
	if v, ok := params["connect_timeout_ms"]; ok {
		if n, _ := paramInt(v); n < 1 {
			errs = append(errs, ParamError{Param: "connect_timeout_ms", Reason: "須 ≥ 1"})
		}
	}
	return errs
}
