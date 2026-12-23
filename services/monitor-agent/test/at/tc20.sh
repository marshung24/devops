#!/usr/bin/env bash
# T01-TC20：暫存超過容量時不超上限、最舊先丟，以缺口回報且新結果照常寫入（P01-AC12；資料 T01-TDAT02）
# 接續鏈 TC20→TC24→TC26 的起點：收集器以 --log-level debug 啟動（TC24 PRE）；MA_KEEP=1 時保留環境給 TC24
source "$(dirname "$0")/lib.sh"
at_begin TC20 "暫存超過容量時不超上限、最舊先丟，以缺口回報且新結果照常寫入"
MAX=16777216

{
  printf '\n[store]\nmax_mb = 16\n\n[exec]\nmax_concurrency = 64\n'
  for i in $(seq -w 1 40); do
    printf '\n[[item]]\nid = "big%s"\ninterval_minutes = 1\nscript = "%s/big60k.sh"\nvalue_type = "text"\n' "$i" "$SCRIPTS"
  done
  printf '\n[[item]]\nid = "uptime"\ninterval_minutes = 1\nmodule = "os"\ncapability = "uptime_seconds"\n'
} | set_config
agent_start --log-level debug

# 步驟 1：每 15 秒 HEALTH（存 health-NNN.json）到 dropped_total > 0，記 td；再運行 1 分鐘並輪詢到 uptime 在 td 後執行過
# snap：HEALTH 存成下一個 health-NNN.json，路徑記在 last（不可放進管線，否則計數留在子 shell）
hn=0
snap() { hn=$((hn + 1)); last=$MA_OUT/$(printf 'health-%03d.json' "$hn"); HEALTH > "$last"; }
dropped() { snap; jq -e '.storage.usage.dropped_total > 0' "$last" >/dev/null; }
MA_POLL=15 wait_until 720 dropped || note "12 分鐘內 dropped_total 未 > 0"
td=$(jq -r .generated_at "$last")
note "td=$td usage=$(jq -c '.storage.usage | {records, used_bytes, dropped_total}' "$last")"
sleep 60
ran_after() { snap; jq -e --arg td "$td" "$JQ_DEFS .items[] | select(.item_id == \"uptime\") | .last_run_at != null and (.last_run_at | ms) > (\$td | ms)" "$last" >/dev/null; }
MA_POLL=15 wait_until 120 ran_after || note "uptime 未在 td 後執行"

# 步驟 2：BATCH 一次，不 ACK
BATCH > "$MA_OUT/batch.json"

judge "EXP1 每次 HEALTH 的 used_bytes ≤ $MAX" \
  "$(jq -s --argjson m "$MAX" 'length > 0 and all(.storage.usage.used_bytes <= $m)' "$MA_OUT"/health-[0-9]*.json)" \
  "$hn 次，used_bytes 最大=$(jq -s 'map(.storage.usage.used_bytes) | max' "$MA_OUT"/health-[0-9]*.json)"
judge "EXP2 最後一次 HEALTH：uptime last_status=success、last_run_at 晚於 td、last_write_ok=true" \
  "$(jq --arg td "$td" "$JQ_DEFS (.items[] | select(.item_id == \"uptime\") | .last_status == \"success\" and (.last_run_at | ms) > (\$td | ms))
    and .storage.usage.last_write_ok == true" "$last")" \
  "td=$td uptime=$(jq -c '.items[] | select(.item_id == "uptime") | {last_status, last_run_at}' "$last") last_write_ok=$(jq .storage.usage.last_write_ok "$last")"
judge "EXP3 pending_gap.from_seq=1、count=dropped_total>0、批次最小 seq=to_seq+1" \
  "$(jq '.pending_gap.from_seq == 1 and .pending_gap.count == .dropped_total and .dropped_total > 0
    and ([.records[].seq] | min) == .pending_gap.to_seq + 1' "$MA_OUT/batch.json")" \
  "pending_gap=$(jq -c .pending_gap "$MA_OUT/batch.json") dropped_total=$(jq .dropped_total "$MA_OUT/batch.json") min seq=$(jq '[.records[].seq] | min' "$MA_OUT/batch.json")"
judge "EXP4 批次 seq 連續、status 都是 success" \
  "$(jq '[.records[].seq] as $s | ($s | length) > 0 and $s == [range($s[0]; $s[0] + ($s | length))] and all(.records[]; .status == "success")' "$MA_OUT/batch.json")" \
  "筆數=$(jq '.records | length' "$MA_OUT/batch.json") seq=$(jq -c '[.records[0].seq, .records[-1].seq]' "$MA_OUT/batch.json") more=$(jq .more "$MA_OUT/batch.json") status=$(jq -c '[.records[].status] | unique' "$MA_OUT/batch.json")"
