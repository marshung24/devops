#!/usr/bin/env bash
# T01-TC27：無積壓時每輪請求 ≤ 2，積壓後同一輪取到清空且請求數在上限內，全期無缺漏（P01-AC16；資料 T01-TDAT02）
# 積壓階段依 T01-TSTR01 取最少格點：不取值輪詢到 records > 300（跨兩批，上限 20 分）代替固定 16 分鐘
source "$(dirname "$0")/lib.sh"
at_begin TC27 "無積壓時每輪請求 ≤ 2，積壓後同一輪取到清空，全期無缺漏"
ST=/var/lib/monitor-agent

for i in $(seq -w 1 20); do printf '\n[[item]]\nid = "c%s"\ninterval_minutes = 1\nscript = "%s/const42.sh"\nvalue_type = "number"\nkind = "gauge"\nunit = "1"\n' "$i" "$SCRIPTS"; done |
  set_config
t0=$(now_ms)
agent_start
proxy_start

# round <名稱>：經 TH05 跑一輪 PULL（累積到 out.jsonl），輸出 {name, exit, summary, proxied 該輪代理記到的 batch＋ack 請求數}
round() {
  local n r; n=$(proxy_lines)
  r=$(PULL_PROXY /home/tester/out.jsonl)
  proxy_since "$n" | jq -s -c --arg name "$1" --arg r "$r" '{name: $name, exit: ($r | split(" ")[0] | tonumber),
    summary: ($r | sub("^[0-9]+ "; "") | fromjson? // .),
    proxied: [.[] | select((.method == "GET" and (.path | startswith("/v1/batch"))) or (.method == "POST" and (.path | startswith("/v1/ack"))))] | length}' \
    >> "$MA_OUT/rounds.jsonl"
}

# 步驟 1：每 2 分鐘一輪，共 3 輪
for k in 1 2 3; do sleep 120; round "r$k"; done
# 步驟 2：不取值到積壓 > 300 筆，讀 B 後一輪，隨即 HEALTH
backlog() { HEALTH > "$MA_OUT/health-backlog.json"; jq -e '.storage.usage.records > 300' "$MA_OUT/health-backlog.json" >/dev/null; }
MA_POLL=30 wait_until 1200 backlog || note "20 分鐘內積壓未超過 300 筆"
B=$(jq .storage.usage.records "$MA_OUT/health-backlog.json")
round backlog
HEALTH > "$MA_OUT/health-after.json"

# 步驟 3：停止收集器，讀暫存的 stream 與剩餘 seq；G＝20×(t0, ts) 內整分鐘時刻數
ts=$(now_ms)
agent_stop
read -r epoch next_seq dropped < <(dx sqlite3 -separator ' ' "$ST/store.db" 'SELECT stream_epoch, next_seq, dropped_total FROM stream')
dx sqlite3 "$ST/store.db" 'SELECT seq FROM results ORDER BY seq' | jq -s -c . > "$MA_OUT/remaining.json"
G=$((20 * ((ts - 1) / 60000 - t0 / 60000)))
tester cat /home/tester/out.jsonl > "$MA_OUT/out.jsonl"
note "t0=$t0 ts=$ts G=$G B=$B stream: epoch=$epoch next_seq=$next_seq dropped_total=$dropped 剩餘=$(jq -c '[length, min, max]' "$MA_OUT/remaining.json")"
note "各輪：$(jq -s -c 'map({name, exit, proxied, requests: .summary.requests?, batches: .summary.batches?, records: .summary.records?})' "$MA_OUT/rounds.jsonl")"

judge "EXP1 步驟 1 每輪代理計數 ≤ 2 且等於摘要 requests" \
  "$(jq -s '[.[] | select(.name | test("^r[0-9]$"))] | length == 3 and all(.exit == 0 and .proxied <= 2 and .proxied == .summary.requests)' "$MA_OUT/rounds.jsonl")" \
  "$(jq -s -c '[.[] | select(.name | test("^r[0-9]$")) | {name, exit, proxied, requests: .summary.requests?}]' "$MA_OUT/rounds.jsonl")"
judge "EXP2 積壓輪代理計數 ≤ 2×(⌈B/300⌉+1) 且等於摘要 requests；之後 records ≤ 20" \
  "$(jq -s --argjson b "$B" --slurpfile h "$MA_OUT/health-after.json" '[.[] | select(.name == "backlog")][0] as $r
    | $b > 300 and $r.exit == 0 and $r.proxied <= 2 * ((($b + 299) / 300 | floor) + 1) and $r.proxied == $r.summary.requests
      and $h[0].storage.usage.records <= 20' "$MA_OUT/rounds.jsonl")" \
  "B=$B 上限=$((2 * ((B + 299) / 300 + 1))) 該輪=$(jq -s -c '[.[] | select(.name == "backlog")][0] | {exit, proxied, summary}' "$MA_OUT/rounds.jsonl") 之後 records=$(jq .storage.usage.records "$MA_OUT/health-after.json")"
judge "EXP3 輸出 seq 與剩餘 seq 不重疊、聯集恰為 1～next_seq−1；dropped_total=0；無缺口行" \
  "$(jq -s --argjson n "$next_seq" --argjson d "$dropped" --slurpfile rem "$MA_OUT/remaining.json" '
    [.[] | select(.kind == "record") | .record.seq] as $o
    | ($o - ($o - $rem[0]) | length == 0) and (($o + $rem[0]) | unique == [range(1; $n)]) and $d == 0 and all(.kind != "gap")' "$MA_OUT/out.jsonl")" \
  "輸出 seq=$(jq -s -c '[.[] | select(.kind == "record") | .record.seq] | [length, (unique | length), min, max]' "$MA_OUT/out.jsonl") 剩餘=$(jq -c '[length, min, max]' "$MA_OUT/remaining.json") next_seq=$next_seq dropped_total=$dropped 缺口行=$(jq -s '[.[] | select(.kind == "gap")] | length' "$MA_OUT/out.jsonl")"
judge "EXP4 |next_seq−1 − G| ≤ 20" \
  "$( ((next_seq - 1 - G <= 20 && G - next_seq + 1 <= 20)) && echo true || echo false)" "next_seq−1=$((next_seq - 1)) G=$G"
