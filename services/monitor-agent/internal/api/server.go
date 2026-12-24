// Package api 是收集器唯一的對外監聽：受 TLS、來源白名單與 bearer token 保護的 HTTPS API（D01-IF15）。
//
// 唯一呼叫端是 Daemon 層：New 組裝（不開 port）→ Start 同步 bind 後背景服務 → Err 通知非預期停止 → Shutdown。
// 設定只在 New 時取用一次，reload 不經此套件；線上型別（錯誤封套等）只在本套件定義一份。
package api

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"time"

	"monitor-agent/internal/config"
	"monitor-agent/internal/store"
)

// 伺服器限制（D01-FL27）：寫出逾時以滿載批次估算，300 筆 × 64 KiB 約 19 MiB，約 0.55 Mbps 仍可在期限內寫完
const (
	readHeaderTimeout = 10 * time.Second
	readTimeout       = 30 * time.Second
	writeTimeout      = 5 * time.Minute
	idleTimeout       = 2 * time.Minute
	maxHeaderBytes    = 16 << 10
	storeCallTimeout  = 30 * time.Second // 每次暫存呼叫的期限，逾期回 store_unavailable
)

// Store 是 API 層消費的暫存操作（D01-IF10 的子集），簽名與 store.Store 相同；呼叫時傳入請求的 context
type Store interface {
	FetchBatch(ctx context.Context, limit int) (store.Batch, error)
	Ack(ctx context.Context, epoch string, upto int64) (store.AckResult, error)
}

// HealthFunc 回傳健康快照（D01-IF02）；只讀記憶體、不阻塞
type HealthFunc func() Health

// methods 是單一路徑的方法 → 處理器
type methods map[string]http.HandlerFunc

// Server 是 API 伺服器；由 New 建立，Start 前不占用任何 port
type Server struct {
	listen   string
	allow    []netip.Prefix
	tokenSum [sha256.Size]byte // 只留 token 摘要，記憶體中不保存 token 原文
	agentID  string
	store    Store
	health   HealthFunc
	log      *slog.Logger
	routes   map[string]methods // 路徑 → 方法 → 處理器；閘門通過後才查表
	relay    *relay             // 轉送閘門與轉送表；轉送關閉時為 nil
	http     *http.Server
	errc     chan error
}

// New 依快照的收集器層級設定組裝伺服器：解析 TLS 憑證與私鑰、檢查白名單，不開 port。
// 憑證或私鑰不合法、白名單有無效 CIDR、token 為空時回錯誤，訊息不含材料內容。
func New(cfg config.Collector, st Store, health HealthFunc, logger *slog.Logger) (*Server, error) {
	cert, err := tls.X509KeyPair(cfg.TLSCert, cfg.TLSKey.Bytes())
	if err != nil {
		return nil, errors.New("api: TLS certificate or private key is invalid")
	}
	for _, p := range cfg.AllowCIDRs {
		if !p.IsValid() {
			return nil, errors.New("api: allow_cidrs contains an invalid prefix")
		}
	}
	token := cfg.Token.Bytes()
	if len(token) == 0 {
		return nil, errors.New("api: token is empty")
	}
	if logger == nil {
		logger = slog.Default()
	}
	logger = slog.New(newLimitHandler(logger.Handler(), time.Now))
	s := &Server{
		listen:   cfg.Listen,
		allow:    cfg.AllowCIDRs,
		tokenSum: sha256.Sum256(token),
		agentID:  cfg.AgentID,
		store:    st,
		health:   health,
		log:      logger,
		errc:     make(chan error, 1),
	}
	s.routes = s.endpoints()
	if s.relay, err = newRelay(cfg, defaultRelayLimits, logger); err != nil {
		return nil, err
	}
	s.http = &http.Server{
		Handler: s,
		// 只開 HTTPS；未採只收 TLS 1.3，因中央端用戶端支援度未知
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}},
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    maxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelWarn),
	}
	return s, nil
}

// endpoints 回傳閘門後的端點表；取批（GET /v1/batch）、ACK（POST /v1/ack）、健康（GET /v1/health）在此登記
func (s *Server) endpoints() map[string]methods {
	return map[string]methods{
		"/v1/health": {http.MethodGet: s.handleHealth},
		"/v1/batch":  {http.MethodGet: s.handleBatch},
		"/v1/ack":    {"POST": s.handleAck},
	}
}

// Start 同步完成 bind，失敗（含 port 被占）立即回錯、不重試；成功後才在背景服務。
// ctx 是所有請求的基底 context，Daemon 層取消它時進行中的暫存呼叫跟著取消。
func (s *Server) Start(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.listen)
	if err != nil {
		return fmt.Errorf("api: listen %s: %w", s.listen, err)
	}
	s.http.BaseContext = func(net.Listener) context.Context { return ctx }
	go func() {
		// 正常 Shutdown 回 ErrServerClosed，不送出；其餘為運行期非預期停止
		if err := s.http.ServeTLS(ln, "", ""); !errors.Is(err, http.ErrServerClosed) {
			s.errc <- fmt.Errorf("api: server stopped: %w", err)
		}
	}()
	return nil
}

// Err 在服務運行期非預期停止時送出一個錯誤；Shutdown 造成的停止不送
func (s *Server) Err() <-chan error { return s.errc }

// Shutdown 停止接受新連線並等進行中請求到 ctx 期限；逾期就強制關閉，回傳期限錯誤
func (s *Server) Shutdown(ctx context.Context) error {
	err := s.http.Shutdown(ctx)
	if err != nil {
		_ = s.http.Close()
	}
	return err
}

// storeContext 為一次暫存呼叫加上期限，基底為請求 context
func storeContext(r *http.Request) (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.Context(), storeCallTimeout)
}
