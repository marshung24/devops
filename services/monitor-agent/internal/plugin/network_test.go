package plugin

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"
)

// tcpReq 組一個 tcp_connect 請求；timeoutMS 為 0 時不帶 connect_timeout_ms
func tcpReq(host string, port int, timeoutMS int) Request {
	p := map[string]any{"host": host, "port": int64(port)}
	if timeoutMS > 0 {
		p["connect_timeout_ms"] = int64(timeoutMS)
	}
	return Request{Module: "network", Capability: "tcp_connect", Params: p}
}

// TestTCPConnect：被拒與超過連線逾時記假，解析失敗與取消記錯誤（T01-TC51）
func TestTCPConnect(t *testing.T) {
	m := Builtins()["network"].New(nil)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	open := ln.Addr().(*net.TCPAddr).Port
	// 關閉的 port：取一個空 port 後立即釋放
	tmp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := tmp.Addr().(*net.TCPAddr).Port
	tmp.Close()

	bg := context.Background()
	if out := m.Collect(bg, tcpReq("127.0.0.1", open, 0)); out.Kind != KindValue || out.Value != "true" {
		t.Errorf("監聽 port: %+v，期望 true", out)
	}
	if out := m.Collect(bg, tcpReq("127.0.0.1", closed, 0)); out.Kind != KindValue || out.Value != "false" {
		t.Errorf("關閉 port: %+v，期望 false", out)
	}
	if out := m.Collect(bg, tcpReq("no-such.invalid", 80, 0)); out.Kind != KindError ||
		!strings.HasPrefix(out.Summary, reasonResolveFailed+": ") {
		t.Errorf("解析失敗: %+v，期望 error/%s", out, reasonResolveFailed)
	}

	// 不可達位址：須由 200 ms 連線逾時結束，而非 10 秒項目期限
	ctx, cancel := context.WithTimeout(bg, 10*time.Second)
	defer cancel()
	start := time.Now()
	if out := m.Collect(ctx, tcpReq("192.0.2.1", 80, 200)); out.Kind != KindValue || out.Value != "false" {
		t.Errorf("不可達: %+v，期望 false", out)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("不可達耗時 %v，未由連線逾時結束", d)
	}

	canceled, stop := context.WithCancel(bg)
	stop()
	if out := m.Collect(canceled, tcpReq("127.0.0.1", open, 0)); out.Kind != KindError ||
		!strings.HasPrefix(out.Summary, ReasonCanceled+": ") {
		t.Errorf("已取消: %+v，期望 error/%s", out, ReasonCanceled)
	}
}

// TestTCPConnectFallback 以替身確認依序嘗試位址、預設逾時 3000 ms
func TestTCPConnectFallback(t *testing.T) {
	var tried []string
	var budget time.Duration
	m := &networkModule{
		lookup: func(context.Context, string) ([]string, error) { return []string{"::1", "127.0.0.1"}, nil },
		dial: func(ctx context.Context, _, addr string) (net.Conn, error) {
			tried = append(tried, addr)
			dl, _ := ctx.Deadline()
			budget = time.Until(dl)
			if addr == "[::1]:8080" {
				return nil, &net.OpError{Op: "dial", Err: net.UnknownNetworkError("refused")}
			}
			c1, c2 := net.Pipe()
			c2.Close()
			return c1, nil
		},
	}
	out := m.Collect(context.Background(), tcpReq("svc", 8080, 0))
	if out.Value != "true" || len(tried) != 2 || tried[1] != "127.0.0.1:8080" {
		t.Errorf("得 %+v，嘗試 %v", out, tried)
	}
	if budget <= 2*time.Second || budget > 3*time.Second {
		t.Errorf("連線期限 %v，期望約 3 秒", budget)
	}
}

// TestValidateNetwork 檢查 host、port、connect_timeout_ms 的必填、型別、範圍與未知參數
func TestValidateNetwork(t *testing.T) {
	cases := []struct {
		capability string
		params     map[string]any
		want       []string
	}{
		{"tcp_connect", map[string]any{"host": "db", "port": int64(5432)}, nil},
		{"tcp_connect", map[string]any{"host": "db", "port": int64(1), "connect_timeout_ms": int64(1)}, nil},
		{"tcp_connect", map[string]any{"host": "db", "port": int64(65535)}, nil},
		{"tcp_connect", map[string]any{"host": "db", "port": int64(0)}, []string{"port"}},
		{"tcp_connect", map[string]any{"host": "db", "port": int64(65536)}, []string{"port"}},
		{"tcp_connect", map[string]any{"host": "db", "port": 1.5}, []string{"port"}},
		{"tcp_connect", map[string]any{"host": "db"}, []string{"port"}},
		{"tcp_connect", map[string]any{"port": int64(80)}, []string{"host"}},
		{"tcp_connect", map[string]any{"host": "", "port": int64(80)}, []string{"host"}},
		{"tcp_connect", map[string]any{"host": int64(1), "port": int64(80)}, []string{"host"}},
		{"tcp_connect", map[string]any{"host": "db", "port": int64(80), "connect_timeout_ms": int64(0)}, []string{"connect_timeout_ms"}},
		{"tcp_connect", map[string]any{"host": "db", "port": int64(80), "connect_timeout_ms": "3000"}, []string{"connect_timeout_ms"}},
		{"tcp_connect", map[string]any{"host": "db", "port": int64(80), "tls": true}, []string{"tls"}},
		{"udp", map[string]any{"host": "db", "port": int64(80)}, []string{""}},
	}
	for _, c := range cases {
		assertParamErrors(t, "network."+c.capability, validateNetwork(c.capability, c.params), c.want)
	}
}
