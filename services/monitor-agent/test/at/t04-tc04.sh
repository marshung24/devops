#!/usr/bin/env bash
# T04-TC04：上游 http／https 皆可，https 須通過憑證驗證（P04-AC04）
source "$(dirname "$0")/lib.sh"
at_begin T04-TC04 "上游 http／https 皆可，https 須通過憑證驗證"
relay_up
# step <a 的 url> [a 的 ca_file]：換設定後重啟（首次只啟動）
step() {
  if dx test -f /run/monitor-agent/main.pid && dx kill -0 "$(agent_pid)" 2>/dev/null; then agent_stop; fi
  relay_conf "$RELAY_ALLOW" "$@" | set_config
  agent_start
}
# relay_a：轉送一次到標籤 a，印「HTTP 狀態 錯誤代碼 上游新增請求數」
relay_a() { local n0; n0=$(up_count); echo "$(rcall /v1/relay/a/x -H "$(PA)") $(($(up_count) - n0))"; }

# 步驟 1：http 上游、無 ca_file
step http://up-a.test:8080
r=$(relay_a)
judge "EXP1 http 上游轉送成功、上游收到請求" "$([[ $r == "200 - 1" ]] && echo true || echo false)" "relay=$r"

# 步驟 2：https 上游拿掉 ca_file → 系統 CA 不信任自簽憑證
step https://up-a.test:8443/base
r=$(relay_a)
judge "EXP2 不受信任的 https 上游 502 upstream_unreachable，上游無新請求" \
  "$([[ $r == "502 upstream_unreachable 0" ]] && echo true || echo false)" "relay=$r"

# 步驟 3：其他 scheme 載入被拒
agent_stop
relay_conf "$RELAY_ALLOW" ftp://up-a.test | set_config
set +e
docker exec -u monitor-agent "$AGENT" timeout 30 monitor-agent run --config "$CONF" > /dev/null 2>"$MA_OUT/run-stderr.log"
rc=$?
set -e
judge "EXP3 ftp 上游啟動 exit 1，invalid_value 指向 relay.target.url" \
  "$([[ $rc == 1 ]] && grep 'relay.target.url' "$MA_OUT/run-stderr.log" | grep -q invalid_value && echo true || echo false)" \
  "exit=$rc stderr=$(grep -m1 relay "$MA_OUT/run-stderr.log")"

# 步驟 4：恢復 ca_file，以不在憑證 SAN 的別名連同一上游
step https://alias-a.test:8443/base tls/up-a.pem
r=$(relay_a)
judge "EXP4 主機名不符 502 upstream_unreachable，上游無新請求" \
  "$([[ $r == "502 upstream_unreachable 0" ]] && echo true || echo false)" "relay=$r"
