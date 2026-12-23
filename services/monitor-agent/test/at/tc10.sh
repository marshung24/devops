#!/usr/bin/env bash
# T01-TC10：同時到點的項目超過並行上限時同時執行數不超上限，超出者排隊；名額長期不足時記略過（P01-AC06、P01-AC05、P03-AC05；資料 T01-TDAT02）
source "$(dirname "$0")/lib.sh"
at_begin TC10 "超過並行上限時同時執行數不超上限，超出者排隊、逾期或上一輪未結束才略過"

{
  printf '\n[exec]\nmax_concurrency = 2\n'
  for i in 1 2 3 4; do
    printf '\n[[item]]\nid = "s%s"\ninterval_minutes = 1\nscript = "%s/sleep_n.sh"\nargs = ["50"]\ntimeout_seconds = 55\nvalue_type = "number"\nkind = "gauge"\nunit = "1"\n' "$i" "$SCRIPTS"
  done
} | set_config
agent_start
psmon_start 'sleep_n\.sh' sleep

# 排隊輪次在執行結束才寫入：以最後一個至少四筆的格點為邊界，邊界以前的格點全數判定（full），尾端未寫完的不納入
full='([group_by(.record.slot_at)[] | select(length >= 4) | .[0].record.slot_at] | max) as $b | [.[] | select($b != null and .record.slot_at <= $b)]'
three_slots() { pull_sync; rq "$full"' | group_by(.record.slot_at) | length >= 3' | grep -q true; }
wait_until 300 three_slots || note "5 分鐘內未有三個四項都寫入的格點"
psmon_stop
psmon_log sleep > "$MA_OUT/psmon-sleep.log"

# EXP1：方法一取樣、方法二以實際執行紀錄區間掃描重疊數（端點相接不算重疊）
max_ps=$(awk '$2 > m {m = $2} END {print m + 0}' "$MA_OUT/psmon-sleep.log")
n_samples=$(wc -l < "$MA_OUT/psmon-sleep.log")
max_iv=$(rq '[.[] | .record | select(.status != "skipped") | (.observed_at | ms) as $s | [$s, 1], [$s + .duration_ms, -1]]
  | sort_by(.[0], .[1]) | reduce .[] as $e ({c: 0, m: 0}; .c += $e[1] | .m = ([.m, .c] | max)) | .m')
judge "EXP1 取樣程序數 ≤ 2 且紀錄區間重疊數 ≤ 2" "$([[ $n_samples -gt 0 && $max_ps -le 2 && $max_iv -le 2 && $max_iv -ge 1 ]] && echo true || echo false)" \
  "取樣 $n_samples 次、最大程序數=$max_ps；紀錄區間最大重疊=$max_iv"

ok=$(rq "$full"' | (group_by(.record.slot_at) | all(length == 4)) and (group_by(.record.item_id) | length == 4 and all((map(.record.slot_at | ms) | sort) as $s
    | ($s | unique | length) == ($s | length) and ([range(1; $s | length) as $i | $s[$i] - $s[$i - 1]] | all(. == 60000))))
  and any(.record.status == "skipped")
  and all(select(.record.status == "skipped") | (.record.skip_reason | IN("previous_running", "queue_expired")) and .record.values == null and .record.duration_ms == null)')
judge "EXP2 每項每格點一筆；略過只有 previous_running、queue_expired，且其 values、duration_ms 為 null" "$ok" \
  "$(rq "$full"' | [group_by(.record.slot_at)[] | "\(.[0].record.slot_at[11:16]): " + ([.[] | .record | "\(.item_id)=\(.status)\(if .skip_reason then "/" + .skip_reason else "" end)"] | sort | join(" "))]')"
