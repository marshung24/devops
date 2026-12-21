#!/usr/bin/env bash
# T01-TC08：非 0 結束、型別不符、逾時與上一輪未結束各記對應狀態且不記值（P01-AC05；資料 T01-TDAT02）
source "$(dirname "$0")/lib.sh"
at_begin TC08 "非 0 結束、型別不符、逾時與上一輪未結束各記對應狀態且不記值"

# item <id> <script> <逾時秒|""> [args TOML]
item() {
  printf '\n[[item]]\nid = "%s"\ninterval_minutes = 1\nscript = "%s/%s"\nvalue_type = "number"\nkind = "gauge"\nunit = "1"\n' "$1" "$SCRIPTS" "$2"
  [[ -z $3 ]] || printf 'timeout_seconds = %s\n' "$3"
  [[ -z ${4:-} ]] || printf 'args = %s\n' "$4"
}
{ item fail fail.sh ""; item nonnum nonnum.sh ""; item sleep120 sleep_n.sh 5 '["120"]'; item sleep80 sleep_n.sh 90 '["80"]'; } | set_config
agent_start

skipped_seen() { pull_sync; rq 'any(.record.item_id == "sleep80" and .record.status == "skipped")' | grep -q true; }
wait_until 240 skipped_seen || note "4 分鐘內 sleep80 未出現 skipped"
sel() { rq --arg i "$1" "[.[] | select(.record.item_id == \$i) | .record] | $2"; }
note "紀錄：$(rq '[.[] | .record | "\(.item_id)@\(.slot_at[11:16])=\(.status)/\(.skip_reason)/\(.duration_ms)/\(.value)"]')"

judge "EXP1 fail 為 nonzero_exit 且摘要含 boom" "$(sel fail 'length > 0 and all(.status == "nonzero_exit" and (.error_summary // "" | contains("boom")))')" \
  "$(sel fail 'map({status, error_summary})')"
judge "EXP2 nonnum 為 type_mismatch" "$(sel nonnum 'length > 0 and all(.status == "type_mismatch")')" "$(sel nonnum 'map(.status)')"
judge "EXP3 sleep120 為 timeout 且 duration_ms ≥ 5000" "$(sel sleep120 'length > 0 and all(.status == "timeout" and .duration_ms >= 5000)')" \
  "$(sel sleep120 'map({status, duration_ms})')"
judge "EXP4 sleep80 至少一筆 skipped/previous_running 且 duration_ms null" \
  "$(sel sleep80 'any(.status == "skipped" and .skip_reason == "previous_running" and .duration_ms == null)')" \
  "$(sel sleep80 'map({slot_at, status, skip_reason, duration_ms})')"
ok=$(rq '[.[] | .record | select((.item_id | IN("fail", "nonnum", "sleep120")) or (.item_id == "sleep80" and .status == "skipped"))]
  | length > 0 and all(.value == null)')
judge "EXP5 EXP1～4 所列紀錄 value 都是 null" "$ok" \
  "$(rq '[.[] | .record | select((.item_id | IN("fail", "nonnum", "sleep120")) or (.item_id == "sleep80" and .status == "skipped")) | .value] | unique')"
