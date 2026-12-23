#!/usr/bin/env bash
# T01-TC06：四種型別以兩種語言輸出時依宣告型別原樣記錄（P01-AC04；資料 T01-TDAT02 型別組）
source "$(dirname "$0")/lib.sh"
at_begin TC06 "四種型別以兩種語言輸出時依宣告型別原樣記錄"

# 型別組：<script 名> <宣告型別> <預期 value>；sh 與 python 各一項
cases=(type_bool_false:bool:false type_bool_one:bool:true type_number:number:-1.50e3
  'type_text:text:  hi  ' 'type_json:json:{"b":1,"a":[2]}')
# 十個項目同一格點到期，超過預設並行上限 8 會被略過，故放寬為 16（非本 TC 判準）
{
  printf '\n[exec]\nmax_concurrency = 16\n'
  for c in "${cases[@]}"; do
    IFS=: read -r s t _ <<<"$c"
    for lang in sh py; do
      printf '\n[[item]]\nid = "%s_%s"\ninterval_minutes = 1\nscript = "%s/%s.%s"\nvalue_type = "%s"\n' \
        "$s" "$lang" "$SCRIPTS" "$s" "$lang" "$t"
      [[ $t != number ]] || printf 'kind = "gauge"\nunit = "1"\n'
    done
  done
} | set_config
agent_start

all_seen() { pull_sync; rq '[.[].record.item_id] | unique | length == 10' | grep -q true; }
wait_until 180 all_seen || note "3 分鐘內未達每項至少一筆"

note "紀錄：$(rq '[.[] | .record | "\(.item_id)=\(.status):\(val | tojson)"]')"
ok=$(rq 'length > 0 and ([.[].record.item_id] | unique | length == 10) and all(.record.status == "success")')
judge "EXP1 十個項目都有紀錄且 status 都是 success" "$ok" "$(rq '[.[] | .record | {item_id, status}] | group_by(.status) | map({(.[0].status): length}) | add')"

for c in "${cases[@]}"; do
  IFS=: read -r s t v <<<"$c"
  ok=$(rq --arg s "$s" --arg v "$v" '[.[] | select(.record.item_id | startswith($s + "_"))] | length > 0 and all((.record | val) == $v)')
  judge "EXP2 $s 的 value 逐字元等於 $(jq -Rc . <<<"$v")" "$ok" "$(rq --arg s "$s" '[.[] | select(.record.item_id | startswith($s + "_")) | (.record | val)] | unique')"
  ok=$(rq --arg s "$s" '[.[] | select(.record.item_id | startswith($s + "_")) | .record] | (map(select(.item_id | endswith("_sh")) | val) | unique) as $a
    | (map(select(.item_id | endswith("_py")) | val) | unique) as $b | ($a | length) == 1 and $a == $b')
  judge "EXP3 $s 的 sh 與 python value 相同" "$ok" "$(rq --arg s "$s" '[.[] | select(.record.item_id | startswith($s + "_")) | "\(.record.item_id)=\((.record | val) | tojson)"] | unique')"
  ok=$(rq --arg s "$s" --arg t "$t" '[.[] | select(.record.item_id | startswith($s + "_"))] | length > 0 and all(.definition.definition.fields.value.value_type == $t)')
  judge "EXP4 $s 所附 definition.value_type 等於 $t" "$ok" "$(rq --arg s "$s" '[.[] | select(.record.item_id | startswith($s + "_")) | .definition.definition.fields.value.value_type] | unique')"
done
