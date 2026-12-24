package api

// 請求閘門（D01-FL27）：依序檢查來源白名單與 bearer token，通過才分派端點；被拒的請求不會走到暫存。

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"net/netip"
	"slices"
	"strings"
)

// ServeHTTP 是閘門：轉送啟用時 /v1/relay/ 前綴改走轉送閘門（D04-FL01）；
// 其餘依來源 → token → 路由，403、401 在路由之前，所以不存在的路徑也先要求身分
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if s.relay != nil && strings.HasPrefix(r.URL.EscapedPath(), relayPrefix) {
		s.serveRelay(w, r)
		return
	}
	if len(s.allow) > 0 && !s.allowed(r) {
		s.fail(w, r, CodeForbiddenSource)
		return
	}
	if !s.authorized(r) {
		s.fail(w, r, CodeUnauthorized)
		return
	}
	m, ok := s.routes[r.URL.Path]
	if !ok {
		s.fail(w, r, CodeNotFound)
		return
	}
	h, ok := m[r.Method]
	if !ok {
		allow := make([]string, 0, len(m))
		for k := range m {
			allow = append(allow, k)
		}
		slices.Sort(allow)
		w.Header().Set("Allow", strings.Join(allow, ", "))
		s.fail(w, r, CodeMethodNotAllowed)
		return
	}
	h(w, r)
}

// allowed 判定對端位址是否落在任一白名單 CIDR；位址無法解析視為不通過
func (s *Server) allowed(r *http.Request) bool {
	ip, ok := peerAddr(r)
	return ok && containsAddr(s.allow, ip)
}

// peerAddr 取 TCP 連線的對端 IP（不採信 X-Forwarded-For 等標頭）；IPv4 映射的 IPv6 還原成 IPv4，並去掉 zone
func peerAddr(r *http.Request) (netip.Addr, bool) {
	ap, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return netip.Addr{}, false
	}
	return ap.Addr().Unmap().WithZone(""), true
}

// authorized 比對 Authorization: Bearer <token>；缺少、格式不符與錯誤一律不通過
func (s *Server) authorized(r *http.Request) bool {
	return bearerMatches(r.Header.Get("Authorization"), s.tokenSum)
}

// containsAddr 判定位址是否落在任一前綴
func containsAddr(ps []netip.Prefix, ip netip.Addr) bool {
	for _, p := range ps {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}

// bearerMatches 比對 "Bearer <token>"（scheme 不分大小寫）與 token 摘要；API 與轉送閘門共用。
// 兩邊先取 SHA-256 摘要再常數時間比較；未採直接比原文，因長度不同會提早返回洩漏長度。
func bearerMatches(header string, sum [sha256.Size]byte) bool {
	scheme, token, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return false
	}
	got := sha256.Sum256([]byte(token))
	return subtle.ConstantTimeCompare(got[:], sum[:]) == 1
}
