#!/usr/bin/env bash
# T03-TC05：持續過載時排隊逾期可見於紀錄與健康 API，reload 與停機依排隊規則處理（P03-AC06）
source "$(dirname "$0")/lib.sh"
at_begin T03-TC05 "持續過載時逾期可見，reload 與停機依規則處理"

# PRE：名額 1；a.slow 每輪 90 秒（逾時 120 秒）占住名額，b.fast 只能排隊
items() {
  printf '\n[exec]\nmax_concurrency = 1\n'
  printf '\n[[item]]\nid = "a.slow"\ninterval_minutes = 1\ntimeout_seconds = 120\nscript = "%s/sleep_n.sh"\nargs = ["90"]\nvalue_type = "number"\nkind = "gauge"\nunit = "1"\n' "$SCRIPTS"
  printf '\n[[item]]\nid = "b.fast"\ninterval_minutes = 1\nscript = "%s/sleep_n.sh"\nargs = ["1"]\nvalue_type = "number"\nkind = "gauge"\nunit = "1"\ntags = { rev = "%s" }\n' "$SCRIPTS" "$1"
}
items 1 | set_config
agent_start
v1=$(HEALTH | jq -r .config.active_version)
b_queued() { HEALTH | jq -e '.items[] | select(.item_id == "b.fast") | .queued' >/dev/null; }

# 步驟 1：跑 3 個格點，每 5 秒存一次健康快照
end=$(($(mono) + 200))
while (($(mono) < end)); do HEALTH | jq -c . >> "$MA_OUT/health-step1.jsonl"; sleep 5; done
pull_sync
judge "EXP1 b.fast 有 skipped（queue_expired），且 values、duration_ms 為 null" \
  "$(rq '[.[].record | select(.item_id == "b.fast" and .status == "skipped")] | any(.skip_reason == "queue_expired")
    and all(.skip_reason | IN("queue_expired", "previous_running")) and all(.values == null and .duration_ms == null)')" \
  "$(rq '[.[].record | select(.item_id == "b.fast") | "\(.slot_at[11:16])=\(.status)\(if .skip_reason then "/" + .skip_reason else "" end)"]')"
judge "EXP1 排隊期間健康 API scheduler.queued ≥ 1、oldest_queued_ms 非 null、b.fast queued 為 true" \
  "$(jq -s 'any(.scheduler.queued >= 1 and .scheduler.oldest_queued_ms != null and any(.items[]; .item_id == "b.fast" and .queued))
    and all(if .scheduler.queued == 0 then .scheduler.oldest_queued_ms == null else true end)' "$MA_OUT/health-step1.jsonl")" \
  "$(jq -s -c 'map({q: .scheduler.queued, o: .scheduler.oldest_queued_ms, r: .scheduler.running}) | unique' "$MA_OUT/health-step1.jsonl")"

# 步驟 2：b.fast 排隊中時改其 tags 並 HUP；之前入列的輪次以舊版完成，之後的格點用新版
wait_until 70 b_queued || note "70 秒內未觀測到 b.fast 排隊"
th=$(now_ms)
items 2 | set_config
HUP
reloaded() { HEALTH | jq -e --argjson th "$th" "$JQ_DEFS (.config.last_reload.at // empty | ms) > \$th and .config.last_reload.result == \"ok\"" >/dev/null; }
wait_until 30 reloaded || note "reload 未在 30 秒內成功"
v2=$(HEALTH | jq -r .config.active_version)
sleep 150
pull_sync
judge "EXP2 reload 前已排隊的 b.fast 輪次帶舊版 $v1 寫入（執行或逾期），之後的格點帶新版 $v2" \
  "$(rq --argjson th "$th" --arg v1 "$v1" --arg v2 "$v2" '[.[] | select(.record.item_id == "b.fast")] as $b | $v1 != $v2
    and ($b | any((.record.slot_at | ms) < $th and (.record.observed_at | ms) > $th and .definition.def_version == $v1))
    and ($b | map(select((.record.slot_at | ms) > $th)) | length > 0 and all(.definition.def_version == $v2))')" \
  "$(rq --argjson th "$th" '[.[] | select(.record.item_id == "b.fast") | "\(.record.slot_at[11:16])@\(.record.observed_at[11:19])=\(.record.status)/\(.definition.def_version[:6])"]') th=$th"

# 步驟 3：分鐘中段 b.fast 排隊時停機，該輪不留紀錄；重啟後格點仍是整分鐘
align_sec 20
wait_until 40 b_queued || note "停機前未觀測到 b.fast 排隊"
stop_s=$(dx date +%s)
qslot=$(date -u -d "@$((stop_s / 60 * 60))" +%Y-%m-%dT%H:%M:%S.000Z)
agent_stop
agent_start
restart=$(now_ms)
sleep 130
pull_sync
judge "EXP3 停機時排隊中的 b.fast@${qslot:11:5} 沒有紀錄" \
  "$(rq --arg q "$qslot" '[.[].record | select(.item_id == "b.fast" and .slot_at == $q)] | length == 0')" \
  "$(rq --arg q "$qslot" '[.[].record | select(.item_id == "b.fast" and .slot_at == $q) | .status]')"
judge "EXP3 重啟後的格點都在整分鐘且晚於重啟" \
  "$(rq --argjson r "$restart" '[.[].record | select((.observed_at | ms) > $r) | .slot_at | ms] | length > 0 and all(. % 60000 == 0 and . > $r)')" \
  "$(rq --argjson r "$restart" '[.[].record | select((.observed_at | ms) > $r) | "\(.item_id)@\(.slot_at[11:16])=\(.status)"]')"
