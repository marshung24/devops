#!/usr/bin/env bash
# T01-TC16：相同數值的 gauge 與 counter、兩台收集器的同 id 項目都能依語意與歸屬區分（P01-AC10；資料 T01-TDAT02）
source "$(dirname "$0")/lib.sh"
at_begin TC16 "回傳相同數值的 gauge 與 counter 項目、兩台收集器的同 id 項目都能區分"
B=$MA_ENV-agent2

# on_b <指令...>：在 B 容器執行（設定與啟動）；api_b <指令...>：從 A 的測試客戶端改打 B 的 API，輸出留在 A
on_b() { local AGENT=$B URL=https://agent2:9851; "$@"; }
api_b() { local URL=https://agent2:9851; "$@"; }

m_g="
[[item]]
id = \"m.g\"
interval_minutes = 1
script = \"$SCRIPTS/const42.sh\"
value_type = \"number\"
kind = \"gauge\"
unit = \"%\"
window = \"moving_average:60\"
target = \"svc-g\"
tags = {role = \"g\"}"
{
  echo "$m_g"
  printf '\n[[item]]\nid = "m.c"\ninterval_minutes = 1\nscript = "%s/const42.sh"\nvalue_type = "number"\nkind = "counter"\nunit = "bytes"\ntarget = "svc-c"\ntags = {role = "c"}\n' "$SCRIPTS"
  printf '\n[[item]]\nid = "m.s"\ninterval_minutes = 1\nscript = "%s/sleep_n.sh"\nargs = ["80"]\nvalue_type = "number"\nkind = "gauge"\nunit = "1"\ntimeout_seconds = 90\n' "$SCRIPTS"
} | set_config
# PRE 要 A、B 的 agent.id 不同；up.sh 兩台都裝 ctr-agent，B 改成 ctr-agent2
on_b dx sed -i 's/^id *= *"ctr-agent"$/id = "ctr-agent2"/' /etc/monitor-agent/base.toml
echo "$m_g" | on_b set_config
agent_start
on_b agent_start
note "A=$(HEALTH | jq -r .agent_id) B=$(api_b HEALTH | jq -r .agent_id)"

# 步驟 1：輪詢 A 到 m.s 出現 skipped，再各 PULL 一次（皆累積到 A 容器的 out.jsonl）
skipped_seen() { pull_sync; rq 'any(.record.item_id == "m.s" and .record.status == "skipped")' | grep -q true; }
wait_until 240 skipped_seen || note "4 分鐘內 m.s 未出現 skipped"
PULL
api_b PULL
tester cat /home/tester/out.jsonl > "$MA_OUT/out.jsonl"

aid_a=$(HEALTH | jq -r .agent_id) aid_b=$(api_b HEALTH | jq -r .agent_id)
sel() { rq --arg i "$1" --arg a "$2" "[.[] | select(.record.item_id == \$i and .record.agent_id == \$a)] | $3"; }

ok=$(jq -n --argjson g "$(sel m.g "$aid_a" 'map(.record)')" --argjson c "$(sel m.c "$aid_a" 'map(.record)')" \
  "$JQ_DEFS"'($g | length > 0 and all(.status == "success" and val == "42")) and ($c | length > 0 and all(.status == "success" and val == "42"))')
judge "EXP1 m.g、m.c 的 value 都是 42，m.c 未換算" "$ok" \
  "m.g=$(sel m.g "$aid_a" 'map(.record | "\(.status)/\(val)")') m.c=$(sel m.c "$aid_a" 'map(.record | "\(.status)/\(val)")')"

dg=$(sel m.g "$aid_a" 'map(.definition.definition | .fields.value + {tags, target} | del(.value_type)) | unique')
dc=$(sel m.c "$aid_a" 'map(.definition.definition | .fields.value + {tags, target} | del(.value_type)) | unique')
ok=$(jq -n --argjson g "$dg" --argjson c "$dc" '
  $g == [{kind: "gauge", unit: "%", window: "moving_average:60", tags: {role: "g"}, target: "svc-g"}]
  and ($c | length) == 1 and $c[0].kind == "counter" and $c[0].unit == "bytes" and $c[0].tags == {role: "c"} and $c[0].target == "svc-c"
  and ($g[0] | to_entries | all(.value != $c[0][.key]))')
judge "EXP2 定義的 kind、unit、window、tags、target 等於宣告且彼此不同" "$ok" "m.g=$dg m.c=$dc"

na=$(sel m.g "$aid_a" length) nb=$(sel m.g "$aid_b" length)
ok=$([[ -n $aid_a && -n $aid_b && $aid_a != "$aid_b" && $na -gt 0 && $nb -gt 0 ]] && echo true || echo false)
judge "EXP3 A、B 的 m.g 紀錄 agent_id 不同" "$ok" "A=$aid_a($na 筆) B=$aid_b($nb 筆) m.g agent_id=$(rq '[.[] | select(.record.item_id == "m.g") | .record.agent_id] | unique')"

ok=$(rq '(map(.record) | map(select(.status != "skipped")) | length > 0 and all(.duration_ms | type == "number" and . >= 0 and . == floor))
  and ([.[].record | select(.item_id == "m.s" and .status == "skipped")] | length > 0 and all(.duration_ms == null))')
judge "EXP4 實際執行的 duration_ms 為 ≥0 整數，m.s skipped 為 null" "$ok" \
  "$(rq '[.[].record | "\(.agent_id)/\(.item_id)=\(.status)/\(.duration_ms)"] | group_by(.) | map("\(.[0])×\(length)")')"
