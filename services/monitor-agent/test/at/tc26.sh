#!/usr/bin/env bash
# T01-TC26：工具輸出寫不出時不 ACK 且資料保留，正常時整批輸出後 ACK 並涵蓋缺口終點（P01-AC15）
# 接續 TC20、TC24 的收集器與暫存（未設 MA_REUSE=1 時先跑 tc24.sh，它再先跑 tc20.sh）；結束時 down
source "$(dirname "$0")/lib.sh"
at_prereq tc24
at_begin TC26 "輸出寫不出時不 ACK 且資料保留，正常時整批輸出後 ACK 並涵蓋缺口終點"
proxy_start

# 收集器仍以每分鐘約 2.4 MB 寫入並在格點丟舊；PRE 到步驟 2 都排在分鐘第 25 秒後（/hang 逾時寫入在第 20 秒）做完，期間暫存不變
align_sec 25
t_begin=$(dx date +%T)

# PRE：BATCH 記 s0 與 g
BATCH > "$MA_OUT/batch0.json"
s0=$(jq '[.records[].seq] | min' "$MA_OUT/batch0.json")
g=$(jq '.pending_gap.to_seq' "$MA_OUT/batch0.json")

# 步驟 1：經 TH05 PULL，stdout 為 /dev/full；接著 BATCH
n0=$(proxy_lines)
r1=$(PULL_PROXY /dev/full)
BATCH > "$MA_OUT/batch1.json"
proxy_since "$n0" > "$MA_OUT/proxy-step1.jsonl"

# 步驟 2：經 TH05 PULL，stdout 為 out.jsonl；接著 BATCH
tester sh -c ': > ~/out.jsonl'
n1=$(proxy_lines)
r2=$(PULL_PROXY /home/tester/out.jsonl)
BATCH > "$MA_OUT/batch2.json"
proxy_since "$n1" > "$MA_OUT/proxy-step2.jsonl"
tester cat /home/tester/out.jsonl > "$MA_OUT/out.jsonl"
note "時段 $t_begin～$(dx date +%T)；s0=$s0 g=$g；步驟 1：$r1；步驟 2：$r2"

judge "EXP1 步驟 1 exit 1、POST /v1/ack 0 次；之後 BATCH 最小 seq 仍為 s0、pending_gap.to_seq 仍為 g" \
  "$(jq -n --arg r "${r1%% *}" --argjson s0 "$s0" --argjson g "$g" --slurpfile p "$MA_OUT/proxy-step1.jsonl" --slurpfile b "$MA_OUT/batch1.json" \
    '$r == "1" and ([$p[] | select(.method == "POST" and (.path | startswith("/v1/ack")))] | length == 0)
     and ($b[0] | ([.records[].seq] | min) == $s0 and .pending_gap.to_seq == $g)')" \
  "exit=${r1%% *} 代理請求=$(jq -s -c 'map("\(.method) \(.path) \(.status)")' "$MA_OUT/proxy-step1.jsonl") BATCH min seq=$(jq '[.records[].seq] | min' "$MA_OUT/batch1.json") to_seq=$(jq .pending_gap.to_seq "$MA_OUT/batch1.json")"

# 第一批＝第一個缺口行之後、第二個缺口行之前（每批 dropped_total>0 都帶缺口行）
judge "EXP2 步驟 2 exit 0；第一批含 gap 行，紀錄行含 observed_at 與原樣 values，且含 s0 起的身分" \
  "$(jq -s --arg r "${r2%% *}" --argjson s0 "$s0" --slurpfile b0 "$MA_OUT/batch0.json" '
    ($b0[0] | {agent_id, stream_epoch, v: (.records | map({(.seq | tostring): .values}) | add)}) as $b
    | (.[0].kind == "gap") as $gap
    | (.[1:] | (map(.kind) | index("gap")) as $e | if $e == null then . else .[:$e] end | map(.record)) as $recs
    | $r == "0" and $gap and ($recs | length > 0 and all(.observed_at != null and (.values == $b.v[.seq | tostring] or $b.v[.seq | tostring] == null)))
      and ($recs | any(.seq == $s0 and .agent_id == $b.agent_id and .stream_epoch == $b.stream_epoch))
      and ([$recs[] | select($b.v[.seq | tostring] != null)] | length > 0)' "$MA_OUT/out.jsonl")" \
  "exit=${r2%% *} 首行=$(head -1 "$MA_OUT/out.jsonl" | jq -c .) 行數=$(wc -l < "$MA_OUT/out.jsonl") 缺口行數=$(jq -s '[.[] | select(.kind == "gap")] | length' "$MA_OUT/out.jsonl") 紀錄 seq=$(jq -s -c '[.[] | select(.kind == "record") | .record.seq] | [min, max, length]' "$MA_OUT/out.jsonl")"

judge "EXP3 第一個 ACK 的 upto_seq ≥ g；之後 BATCH pending_gap=null 且無 seq ≤ 最後 ACK upto_seq 的紀錄" \
  "$(jq -n --argjson g "$g" --slurpfile p "$MA_OUT/proxy-step2.jsonl" --slurpfile b "$MA_OUT/batch2.json" '
    [$p[] | select(.method == "POST" and (.path | startswith("/v1/ack"))) | .body | fromjson | .upto_seq] as $u
    | ($u | length > 0) and $u[0] >= $g and ($b[0] | .pending_gap == null and all(.records[]; .seq > $u[-1]))')" \
  "ACK upto=$(jq -s -c '[.[] | select(.method == "POST") | (.body | fromjson | .upto_seq)]' "$MA_OUT/proxy-step2.jsonl") g=$g 之後 BATCH pending_gap=$(jq -c .pending_gap "$MA_OUT/batch2.json") min seq=$(jq '[.records[].seq] | min' "$MA_OUT/batch2.json")"
