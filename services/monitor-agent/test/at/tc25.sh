#!/usr/bin/env bash
# T01-TC25：暫存位置變成不可寫後健康 API 仍回應並顯示不可寫（P01-AC14；資料 T01-TDAT01）
source "$(dirname "$0")/lib.sh"
at_begin TC25 "暫存位置變成不可寫後健康 API 仍回應並顯示不可寫"

STATE_DIR=/var/lib/monitor-agent
printf '\n[[item]]\nid = "c42"\ninterval_minutes = 1\nscript = "%s/const42.sh"\nvalue_type = "number"\nkind = "gauge"\nunit = "1"\n' "$SCRIPTS" | set_config
agent_start
writable() { HEALTH | jq -e '.storage.writable == true' >/dev/null 2>&1; }
wait_until 120 writable || note "2 分鐘內 storage.writable 未成為 true"

# TDN 的 chmod 0700 在 down 前還原
trap 'dx chmod 0700 "$STATE_DIR" 2>/dev/null; at_end $?' EXIT
dx chmod 0500 "$STATE_DIR"
tc=$(now_ms)
note "chmod 0500 於 tc=$tc"
probed_after() { HEALTH | jq -e --argjson tc "$tc" "$JQ_DEFS .storage.probed_at != null and (.storage.probed_at | ms) > \$tc" >/dev/null 2>&1; }
wait_until 90 probed_after || note "90 秒內 probed_at 未晚於 tc"

set +e
resp=$(tester sh -c 'curl -s --cacert ~/agent.crt -H "Authorization: Bearer $(cat ~/api-token)" -w "\n%{http_code}" "$1/v1/health"' _ "$URL")
rc=$?
set -e
code=$(tail -1 <<<"$resp")
body=$(sed '$d' <<<"$resp")
printf '%s\n' "$body" > "$MA_OUT/health-after.json"
judge "EXP1 HEALTH 回 200（工具 exit 0）" "$([[ $rc == 0 && $code == 200 ]] && echo true || echo false)" "curl exit=$rc HTTP=$code"
judge "EXP2 storage.writable=false 且 probed_at 晚於 tc" \
  "$(jq --argjson tc "$tc" "$JQ_DEFS .storage.writable == false and .storage.probed_at != null and (.storage.probed_at | ms) > \$tc" <<<"$body" 2>/dev/null || echo false)" \
  "tc=$tc storage=$(jq -c .storage <<<"$body" 2>/dev/null)"
