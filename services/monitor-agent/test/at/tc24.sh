#!/usr/bin/env bash
# T01-TC24：健康資訊含自身狀態與版本，持續逾時項目顯示不新鮮，log、API 回應與健康資訊不含帳密（P01-AC14；資料 T01-TDAT02、TDAT04）
# 接續 TC20 的收集器與暫存（未設 MA_REUSE=1 時先跑 tc20.sh）；MA_KEEP=1 時保留環境給 TC26
source "$(dirname "$0")/lib.sh"
at_prereq tc20
at_begin TC24 "健康資訊含狀態與版本、逾時項目不新鮮、log 與回應不含帳密"
SEC=/etc/monitor-agent/secrets
S_FILE=$SEC/ok-auth

# PRE：帳密 S 寫成收集器帳號 0600 的 secret 檔；在現行設定後面加入 /hang 與 /ok 兩項並 reload
eval "$(dx cat /share/tdat04/env)"
echo "Basic $(dx openssl rand -hex 24)" | put_file "$S_FILE" monitor-agent:monitor-agent 0600
printf '\n[[item]]\nid = "hang"\ninterval_minutes = 1\nmodule = "http"\ncapability = "status_code"\ntimeout_seconds = 20\nparams = { url = "%s/hang" }\n[[item]]\nid = "ok"\ninterval_minutes = 1\nmodule = "http"\ncapability = "status_code"\nparams = { url = "%s/ok", headers = { Authorization = { secret_file = "%s" } } }\n' \
  "$WEB_URL" "$WEB_URL" "$S_FILE" |
  dxi sh -c 'cat "$1" - > "$1.new" && chmod 0644 "$1.new" && mv -f "$1.new" "$1"' _ "$CONF"
tr=$(now_ms)
HUP
reloaded() { HEALTH | jq -e --argjson tr "$tr" "$JQ_DEFS .config.last_reload.at != null and (.config.last_reload.at | ms) > \$tr and .config.last_reload.result == \"ok\"" >/dev/null; }
MA_POLL=2 wait_until 30 reloaded || note "30 秒內 reload 未成功：$(HEALTH | jq -c .config.last_reload)"

# 步驟 1：輪詢到 hang 為 stale 且 ok 有 last_run_at；接著 HEALTH、BATCH、錯誤 token 的 GET /v1/batch、version
ready() { HEALTH | jq -e '(.items | map({(.item_id): .}) | add) as $m | $m.hang.freshness == "stale" and $m.ok.last_run_at != null' >/dev/null; }
MA_POLL=10 wait_until 240 ready || note "4 分鐘內 hang 未 stale 或 ok 無 last_run_at"
HEALTH > "$MA_OUT/health.json"
BATCH > "$MA_OUT/batch.json"
tester sh -c 'curl -s --cacert ~/agent.crt -H "Authorization: Bearer wrong-token-0123456789abcdef0123456789" -w "\n%{http_code}" "$1/v1/batch"' _ "$URL" \
  > "$MA_OUT/wrong-token.txt"
ver=$(dx monitor-agent version)
note "version: $ver；錯誤 token 回應：$(tr '\n' ' ' < "$MA_OUT/wrong-token.txt")"

# 步驟 2：三個回應放進容器，以 TH06 連同收集器 log 掃 S、token、私鑰
for f in health.json batch.json wrong-token.txt; do put_file "/tmp/tc24-$f" root:root 0600 < "$MA_OUT/$f"; done
set +e
dx /opt/ma-test/tools/secretscan.sh "$S_FILE" "$SEC/api-token" "$SEC/agent.key" -- \
  /tmp/tc24-health.json /tmp/tc24-batch.json /tmp/tc24-wrong-token.txt /var/log/monitor-agent/agent.log > "$MA_OUT/secretscan.txt"
scan_rc=$?
set -e

H=$MA_OUT/health.json
judge "EXP1 HEALTH 含 started_at、generated_at、各項目 last_run_at／freshness、各模組計數、storage.usage 四欄、writable、active_version、build" \
  "$(jq '.started_at != null and .generated_at != null
    and (.items | length > 0 and all(has("last_run_at") and has("freshness")))
    and (.modules | length > 0 and all(has("duration_ms_sum") and has("errors_total") and has("timeouts_total")))
    and (.storage.usage | has("records") and has("used_bytes") and has("max_bytes") and has("dropped_total"))
    and (.storage | has("writable")) and .config.active_version != null and .build.version != null and .build.commit != null' "$H")" \
  "items=$(jq -c '[.items[] | {item_id, last_run_at: (.last_run_at != null), freshness}] | group_by(.freshness) | map({(.[0].freshness): length}) | add' "$H") modules=$(jq -c '[.modules[] | {module, timeouts_total}]' "$H") usage=$(jq -c '.storage.usage | {records, used_bytes, max_bytes, dropped_total}' "$H")"
judge "EXP2 hang 為 stale、http.timeouts_total>0、dropped_total>0、storage.writable=true" \
  "$(jq '(.items[] | select(.item_id == "hang") | .freshness == "stale") and (.modules[] | select(.module == "http") | .timeouts_total > 0)
    and .storage.usage.dropped_total > 0 and .storage.writable == true' "$H")" \
  "hang=$(jq -c '.items[] | select(.item_id == "hang") | {freshness, last_status, last_run_at}' "$H") http=$(jq -c '.modules[] | select(.module == "http")' "$H") dropped_total=$(jq .storage.usage.dropped_total "$H") writable=$(jq .storage.writable "$H")"
judge "EXP3 build.version、build.commit 等於 version 印出值" \
  "$(jq --arg v "$ver" '. as $h | $v | capture("^monitor-agent (?<v>\\S+) commit=(?<c>\\S+) ") | $h.build.version == .v and $h.build.commit == .c' "$H")" \
  "build=$(jq -c '.build | {version, commit}' "$H") version=$ver"
judge "EXP4 TH06 命中 0、批次中 ok 的定義含 secret_file 路徑" \
  "$(jq --argjson rc "$scan_rc" --arg p "$S_FILE" '$rc == 0 and ([.definitions[] | select(.item_id == "ok") | .definition | tostring | contains($p)] | length > 0 and all)' "$MA_OUT/batch.json")" \
  "scan rc=$scan_rc $(paste -sd';' "$MA_OUT/secretscan.txt") 批次 ok 定義=$(jq -c '[.definitions[] | select(.item_id == "ok") | .definition.source.params? // .definition] | first' "$MA_OUT/batch.json") 批次筆數=$(jq '.records | length' "$MA_OUT/batch.json")"
