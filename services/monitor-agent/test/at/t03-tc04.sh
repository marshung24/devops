#!/usr/bin/env bash
# T03-TC04：同格點項目數大於並行名額時全數排隊執行，同格點依 item_id 分批（P03-AC05）
source "$(dirname "$0")/lib.sh"
at_begin T03-TC04 "同格點項目數大於名額時全數執行"

# PRE：名額 2；12 個 1 分鐘 script 項目各 sleep 3 秒，id 補零讓字典序等於數字序
{
  printf '\n[exec]\nmax_concurrency = 2\n'
  for i in $(seq -w 1 12); do
    printf '\n[[item]]\nid = "q%s"\ninterval_minutes = 1\nscript = "%s/sleep_n.sh"\nargs = ["3"]\nvalue_type = "number"\nkind = "gauge"\nunit = "1"\n' "$i" "$SCRIPTS"
  done
} | set_config
agent_start

# 取完整的 3 個格點：只看啟動後第一個格點起、每格點 12 筆都到齊者
slots() { rq '[group_by(.record.slot_at)[] | select(length == 12) | .[0].record.slot_at] | length'; }
three() { pull_sync; (($(slots) >= 3)); }
wait_until 300 three || note "5 分鐘內未取到 3 個完整格點"

judge "EXP1 每個格點 12 筆皆 success，全程無 skipped" \
  "$(rq '(group_by(.record.slot_at) | map(select(length == 12)) | length >= 3) and all(.record.status == "success")')" \
  "$(rq '[group_by(.record.slot_at)[] | "\(.[0].record.slot_at[11:16]) n=\(length) " + ([.[].record.status] | unique | join(","))]')"

# 同格點依 item_id 兩兩一批：批內兩筆 observed_at 相差 < 1 秒（批內先後由兩個名額競速，不判），前一批全早於後一批
order=$(rq '[group_by(.record.slot_at)[] | select(length == 12) | sort_by(.record.item_id) | map(.record.observed_at | ms) as $t
  | [range(0; 12; 2) as $i | [$t[$i], $t[$i + 1]]] as $b
  | {slot: .[0].record.slot_at[11:16], span: ($t[-1] - $t[0]),
     pairs: ($b | all(.[1] - .[0] | . < 1000 and . > -1000)),
     sorted: ([range(1; $b | length) as $k | ($b[$k - 1] | max) < ($b[$k] | min)] | all)}]')
judge "EXP1 同格點依 item_id 兩兩分批、批次依序" \
  "$(jq 'length >= 3 and all(.sorted and .pairs and .span >= 15000)' <<<"$order")" "$order"
