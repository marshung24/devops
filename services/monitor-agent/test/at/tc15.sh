#!/usr/bin/env bash
# T01-TC15：只引用 OS 與 HTTP 時其他模組不執行、不產生子程序，不回應目標記逾時並略過下一輪，reload 移除 OS 後不再執行
# （P01-AC09；資料 T01-TDAT04）
source "$(dirname "$0")/lib.sh"
at_begin TC15 "按需建立、同程序執行、逾時略過下一輪、reload 移除 OS 後不再執行"

http_items='
[[item]]
id = "ok"
interval_minutes = 1
module = "http"
capability = "status_code"
params = { url = "http://web:8080/ok" }

[[item]]
id = "hang"
interval_minutes = 1
timeout_seconds = 90
module = "http"
capability = "status_code"
params = { url = "http://web:8080/hang" }'
{
  for c in cpu_usage uptime_seconds; do
    printf '\n[[item]]\nid = "%s"\ninterval_minutes = 1\nmodule = "os"\ncapability = "%s"\n' "$c" "$c"
  done
  echo "$http_items"
} | set_config
agent_start
pid=$(agent_pid)
# TH03 取樣全部程序（樣式 .），判定時只數父程序為主程序者，等同每秒 ps --ppid <PID>
psmon_start '.' all

# 步驟 1：運行 5 分鐘；再等到分鐘的 20～40 秒，避開格點附近只寫入一半的時段
sleep 300
mid_minute() { local s; s=$(dx date +%S); ((10#$s >= 20 && 10#$s <= 40)); }
MA_POLL=1 wait_until 70 mid_minute || note "未等到分鐘中段"
psmon_stop
HEALTH > "$MA_OUT/health-1.json"
pull_sync
cp "$MA_OUT/out.jsonl" "$MA_OUT/out-step1.jsonl"

# 步驟 2：移除兩個 OS 項目並 HUP，觀察 2 個週期
th=$(now_ms)
echo "$http_items" | set_config
HUP
reloaded() { HEALTH | jq -e --argjson th "$th" "$JQ_DEFS (.config.last_reload.at // empty | ms) > \$th and .config.last_reload.result == \"ok\"" >/dev/null; }
wait_until 30 reloaded || note "移除後 reload 未在 30 秒內成功"
sleep 120
HEALTH > "$MA_OUT/health-2.json"
pull_sync

mods() { jq -c '[.modules[] | {module, runs_total}]' "$1"; }
judge "EXP1 步驟 1 modules[] 無 process、network、nifi 或其 runs_total 為 0" \
  "$(jq '[.modules[] | select(.module | IN("process", "network", "nifi")) | .runs_total] | all(. == 0)' "$MA_OUT/health-1.json")" \
  "modules=$(mods "$MA_OUT/health-1.json")"

psmon_log all > "$MA_OUT/psmon-all.log"
read -r samples bad maxn < <(awk -v p="$pid" '{n = 0; for (i = 3; i <= NF; i++) {split($i, a, "/"); if (a[3] == p) n++}
  s++; if (n > 0) b++; if (n > m) m = n} END {print s + 0, b + 0, m + 0}' "$MA_OUT/psmon-all.log")
judge "EXP2 TH03 每次取樣主程序的子程序數都是 0" "$([[ $samples -gt 0 && $bad -eq 0 ]] && echo true || echo false)" \
  "pid=$pid 取樣數=$samples 有子程序的取樣=$bad 最大子程序數=$maxn"

sel() { rq --arg i "$1" "[.[] | select(.record.item_id == \$i) | .record] | $2"; }
ok=$(sel hang 'map(select(.status == "timeout" and .duration_ms >= 90000) | .slot_at | ms) as $t
  | (map(select(.status == "skipped" and .skip_reason == "previous_running") | .slot_at | ms)) as $s
  | ($t | length) > 0 and all($t[]; . as $x | any($s[]; . == $x + 60000))')
judge "EXP3 /hang 有 timeout 且 duration_ms ≥ 90000，其下一格點為 skipped/previous_running" "$ok" \
  "hang=$(sel hang 'map("\(.slot_at[11:16])=\(.status)\(if .skip_reason then "/" + .skip_reason else "" end)/\(.duration_ms)")')"

# EXP4 以步驟 1 的取值判定：三項的格點聯集須連續，且每項在每個格點恰一筆
ok=$(jq -c -s "$JQ_DEFS [.[] | select(.kind == \"record\") | .record | select(.item_id | IN(\"ok\", \"cpu_usage\", \"uptime_seconds\"))]
  | (map(.slot_at | ms) | unique) as \$u
  | (\$u | length) >= 4 and ([range(1; \$u | length) as \$i | \$u[\$i] - \$u[\$i - 1]] | all(. == 60000))
  and (group_by(.item_id) | length == 3 and all(map(.slot_at | ms) | sort == \$u))" "$MA_OUT/out-step1.jsonl")
judge "EXP4 /ok 與兩個 OS 項目在步驟 1 每個格點各一筆" "$ok" \
  "$(jq -c -s '[.[] | select(.kind == "record") | .record | select(.item_id | IN("ok", "cpu_usage", "uptime_seconds"))]
  | group_by(.item_id) | map({(.[0].item_id): map(.slot_at[11:16])}) | add' "$MA_OUT/out-step1.jsonl")"

since=$(jq -r .config.active_since "$MA_OUT/health-2.json")
late=$(rq --arg a "$since" '($a | ms) as $a | [.[] | .record | select((.item_id | IN("cpu_usage", "uptime_seconds")) and (.slot_at | ms) > $a)] | length')
os1=$(jq '[.modules[] | select(.module == "os") | .runs_total][0]' "$MA_OUT/health-1.json")
os2=$(jq '[.modules[] | select(.module == "os") | .runs_total][0]' "$MA_OUT/health-2.json")
judge "EXP5 無 slot_at 晚於 active_since 的 OS 紀錄；前後 os runs_total 相同" \
  "$([[ $late == 0 && $os1 != null && $os1 == "$os2" ]] && echo true || echo false)" "active_since=$since 晚於者=$late os runs_total $os1→$os2"
