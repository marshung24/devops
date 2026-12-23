#!/usr/bin/env bash
# T01-TC03：運行時每格點一筆、相鄰間隔恰為週期，停機超過一個週期後不補跑且格點不變（P01-AC02；資料 T01-TDAT01、TDAT02）
# 時長依 T01-TSTR01 取最少格點：運行 R 改為輪詢到 item_b 有兩格（上限 12 分）；停機 S＝6 分（大於 item_b 週期）
source "$(dirname "$0")/lib.sh"
at_begin TC03 "每格點一筆、間隔恰為週期，停機不補跑且格點不變"

item() { printf '\n[[item]]\nid = "%s"\ninterval_minutes = %s\nscript = "%s/const42.sh"\nvalue_type = "number"\nkind = "gauge"\nunit = "1"\n' "$1" "$2" "$SCRIPTS"; }
{ item item_a 1; item item_b 5; } | set_config
agent_start

# nb [t]：PULL 後 item_b 中 slot_at ≥ t（epoch 毫秒）的紀錄數
nb() { pull_sync; rq --argjson t "${1:-0}" '[.[] | .record | select(.item_id == "item_b" and (.slot_at | ms) >= $t)] | length'; }
b_two() { (($(nb) >= 2)); }
MA_POLL=20 wait_until 720 b_two || note "12 分鐘內 item_b 未滿兩格"

# 步驟 1：在分鐘中段停機（避開格點），記 [ts, tu)
align_sec 30
ts=$(now_ms)
agent_stop
note "停機 ts=$ts，停 6 分鐘"
sleep 360
tu=$(now_ms)
agent_start

# 步驟 2：輪詢到 item_b 有 slot_at ≥ tu 的紀錄
b_after() { (($(nb "$tu") >= 1)); }
MA_POLL=20 wait_until 360 b_after || note "6 分鐘內 item_b 無 slot_at ≥ tu 的紀錄"
pull_sync

# rows：每筆 {i 項目, s slot_at 毫秒, o observed_at 字面, p 週期毫秒}；pre／post 為停機前後兩段
rows=$(rq '[.[] | {i: .record.item_id, s: (.record.slot_at | ms), o: .record.observed_at, p: (.definition.definition.interval_minutes * 60000)}]')
printf '%s\n' "$rows" > "$MA_OUT/rows.json"
jr() { jq -c --argjson ts "$ts" --argjson tu "$tu" "$JQ_DEFS def pre: map(select(.s < \$ts)); def post: map(select(.s >= \$tu));
  def adj: group_by(.i) | all(sort_by(.s) as \$r | [range(1; \$r | length) | \$r[.].s - \$r[. - 1].s == \$r[0].p] | all); $1" <<<"$rows"; }
note "筆數（停機前/後）：$(jr '[pre, post] | map(group_by(.i) | map({(.[0].i): length}) | add)')"

judge "EXP1 每項目每 slot_at 恰一筆、同段相鄰間隔恰為週期（停機前 item_b ≥ 2 筆、停機後各項目皆有紀錄）" \
  "$(jr '(group_by([.i, .s]) | all(length == 1)) and (pre | adj) and (post | adj)
    and ([pre[] | select(.i == "item_b")] | length >= 2) and ([post[].i] | unique == ["item_a", "item_b"])')" \
  "重複=$(jr '[group_by([.i, .s])[] | select(length > 1) | .[0]]') 相鄰差（停機前/後）=$(jr '[pre, post] | map(group_by(.i) | map({(.[0].i): (sort_by(.s) | [range(1; length) as $k | .[$k].s - .[$k - 1].s] | unique)}) | add)')"
judge "EXP2 每筆 slot_at 為週期整數倍（重啟前後）" "$(jr 'all(.s % .p == 0)')" "不符=$(jr '[.[] | select(.s % .p != 0)]')"
judge "EXP3 observed_at 為 RFC 3339 UTC 毫秒 Z，且 slot_at − 1 秒（測試容差）≤ observed_at < slot_at＋週期" \
  "$(jr 'all((.o | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\\.[0-9]{3}Z$")) and .s - 1000 <= (.o | ms) and (.o | ms) < .s + .p)')" \
  "不符=$(jr '[.[] | select(((.o | test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}\\.[0-9]{3}Z$")) and .s - 1000 <= (.o | ms) and (.o | ms) < .s + .p) | not)]')"
judge "EXP4 沒有 slot_at 落在 [ts, tu)" "$(jr 'all(.s < $ts or .s >= $tu)')" \
  "ts=$ts tu=$tu 落在區間=$(jr '[.[] | select(.s >= $ts and .s < $tu)]')"
