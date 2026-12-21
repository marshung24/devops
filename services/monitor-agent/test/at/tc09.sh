#!/usr/bin/env bash
# T01-TC09：卡住並衍生子程序的 script 逾時後連同子程序被終止，無限輸出不記成功，收集器照常運作（P01-AC06；資料 T01-TDAT02）
source "$(dirname "$0")/lib.sh"
at_begin TC09 "失控 script 連同子程序終止、無限輸出不記成功、收集器照常運作"

uptime_item='
[[item]]
id = "uptime"
interval_minutes = 1
module = "os"
capability = "uptime_seconds"'
{
  echo "$uptime_item"
  printf '\n[[item]]\nid = "hang"\ninterval_minutes = 1\nscript = "%s/hang_fork.sh"\nvalue_type = "text"\ntimeout_seconds = 10\n' "$SCRIPTS"
  printf '\n[[item]]\nid = "flood"\ninterval_minutes = 1\nscript = "%s/flood.sh"\nvalue_type = "text"\ntimeout_seconds = 30\n' "$SCRIPTS"
} | set_config
agent_start
pid0=$(agent_pid)
psmon_start 'hang_fork\.sh|flood\.sh|MA-TAG' scripts

# 步驟 1：hang 與 flood 各兩筆
two_each() { pull_sync; rq '([.[] | select(.record.item_id == "hang")] | length >= 2) and ([.[] | select(.record.item_id == "flood")] | length >= 2)' | grep -q true; }
wait_until 240 two_each || note "4 分鐘內 hang、flood 未各達兩筆"

# 步驟 2：移除兩項並 HUP，等占用名額歸 0，再數 MA-TAG 程序
th=$(now_ms)
echo "$uptime_item" | set_config
HUP
reloaded() { HEALTH | jq -e --argjson th "$th" "$JQ_DEFS (.config.last_reload.at // empty | ms) > \$th and .config.last_reload.result == \"ok\"" >/dev/null; }
wait_until 30 reloaded || note "移除後 reload 未在 30 秒內成功"
idle() { HEALTH | jq -e '.scheduler.running == 0' >/dev/null; }
wait_until 60 idle || note "60 秒內 scheduler.running 未歸 0"
# 先停取樣器：它的參數含 MA-TAG，會被 pgrep 算進去
psmon_stop
tag_n=$(dx pgrep -fc MA-TAG || true)
psmon_log scripts > "$MA_OUT/psmon-scripts.log"
pull_sync
sel() { rq --arg i "$1" "[.[] | select(.record.item_id == \$i) | .record] | $2"; }

judge "EXP1 hang 每筆 timeout 且步驟 2 的 MA-TAG 程序數為 0" \
  "$(sel hang "length >= 2 and all(.status == \"timeout\") and $tag_n == 0")" "hang=$(sel hang 'map(.status)') MA-TAG=$tag_n"
judge "EXP2 flood 每筆 output_too_large" "$(sel flood 'length >= 2 and all(.status == "output_too_large")')" "flood=$(sel flood 'map(.status)')"

# EXP3：取樣到的程序帳號；至少要取到一筆，否則判定無依據
users=$(awk '{for (i = 3; i <= NF; i++) {split($i, a, "/"); print a[1]}}' "$MA_OUT/psmon-scripts.log" | sort | uniq -c | tr -s ' ' | paste -sd, -)
nproc=$(awk '{for (i = 3; i <= NF; i++) n++} END {print n + 0}' "$MA_OUT/psmon-scripts.log")
bad=$(awk '{for (i = 3; i <= NF; i++) {split($i, a, "/"); if (a[1] != "monitor-agent") n++}} END {print n + 0}' "$MA_OUT/psmon-scripts.log")
judge "EXP3 TH03 記到的 script 程序帳號都是 monitor-agent" "$([[ $nproc -gt 0 && $bad -eq 0 ]] && echo true || echo false)" \
  "樣本程序數=$nproc 帳號分布=[$users]"

pid1=$(agent_pid)
alive=$(dx kill -0 "$pid1" && echo yes || echo no)
ok=$(sel uptime '(map(.slot_at | ms) | sort) as $s | length >= 2 and all(.status == "success")
  and ($s | unique | length) == ($s | length) and ([range(1; $s | length) as $i | $s[$i] - $s[$i - 1]] | all(. == 60000))')
judge "EXP4 主程序 PID 不變；對照項每格點一筆 success" "$([[ $pid0 == "$pid1" && $alive == yes && $ok == true ]] && echo true || echo false)" \
  "pid $pid0→$pid1 alive=$alive uptime=$(sel uptime 'map("\(.slot_at[11:16])=\(.status)")')"
