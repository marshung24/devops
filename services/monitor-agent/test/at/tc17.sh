#!/usr/bin/env bash
# T01-TC17：中央停止取值期間改版，恢復後每筆保留觀測時間與當時定義（P01-AC11；資料 T01-TDAT02）
source "$(dirname "$0")/lib.sh"
at_begin TC17 "停止取值期間改版，恢復後每筆保留觀測時間與當時定義"

# items <n 的 kind> <n 的 unit> <n 的週期>：v1／v2 只差 n
items() {
  sc() { printf '\n[[item]]\nid = "%s"\ninterval_minutes = %s\nscript = "%s/%s"\nvalue_type = "%s"\n' "$1" "$2" "$SCRIPTS" "$3" "$4"; }
  sc n "$3" const42.sh number; printf 'kind = "%s"\nunit = "%s"\n' "$1" "$2"
  sc t 1 true.sh bool
  sc f 1 false.sh bool
  sc x 1 fail.sh number; printf 'kind = "gauge"\nunit = "1"\n'
  sc s 1 sleep_n.sh number; printf 'args = ["80"]\nkind = "gauge"\nunit = "1"\ntimeout_seconds = 90\n'
}
items gauge % 1 | set_config
agent_start
v1=$(HEALTH | jq -r .config.active_version)
# PRE：先 PULL 清空，判定只看步驟 2 的輸出
PULL
tester sh -c ': > ~/out.jsonl'

# 步驟 1：不取值 3 分鐘；換 v2 並 HUP，等 reload 完成取 te；再運行 5 分鐘
note "v1=$v1 不取值運行 3 分鐘"
sleep 180
items counter bytes 2 | set_config
tr=$(now_ms)
HUP
reloaded() { HEALTH > "$MA_OUT/health-reload.json"; jq -e --argjson tr "$tr" "$JQ_DEFS .config.last_reload.at != null and (.config.last_reload.at | ms) > \$tr" "$MA_OUT/health-reload.json" >/dev/null; }
MA_POLL=2 wait_until 30 reloaded || note "30 秒內 last_reload.at 未晚於 tr"
v2=$(jq -r .config.active_version "$MA_OUT/health-reload.json")
te=$(jq -r "$JQ_DEFS .config.active_since | ms" "$MA_OUT/health-reload.json")
note "tr=$tr te=$te v2=$v2 reload=$(jq -c '.config.last_reload | {result, errors}' "$MA_OUT/health-reload.json")；再運行 5 分鐘"
sleep 300

# 步驟 2
tf=$(now_ms)
pull_sync

# rows：每筆 {i, v 版本, s slot_at 毫秒, o observed_at 毫秒, st 狀態, val, p 所附定義週期毫秒, k kind, u unit}
rows=$(rq '[.[] | {i: .record.item_id, v: .record.def_version, s: (.record.slot_at | ms), o: (.record.observed_at | ms),
  st: .record.status, val: (.record | val), p: (.definition.definition.interval_minutes * 60000),
  k: .definition.definition.fields.value.kind, u: .definition.definition.fields.value.unit}]')
printf '%s\n' "$rows" > "$MA_OUT/rows.json"
jr() { jq -c --argjson tr "$tr" --argjson te "$te" --argjson tf "$tf" --arg v1 "$v1" --arg v2 "$v2" \
  "def n: map(select(.i == \"n\")); def v1ok: .v == \$v1 and .k == \"gauge\" and .u == \"%\" and .p == 60000;
   def v2ok: .v == \$v2 and .k == \"counter\" and .u == \"bytes\" and .p == 120000; $1" <<<"$rows"; }
note "筆數：$(jr 'group_by(.i) | map({(.[0].i): (group_by(.v) | map({(.[0].v): length}) | add)}) | add')"

judge "EXP1 每筆 observed_at < tf 且 slot_at − 1 秒（測試容差）≤ observed_at < slot_at＋該版週期" \
  "$(jr 'length > 0 and all(.o < $tf and .s - 1000 <= .o and .o < .s + .p)')" \
  "tf=$tf 不符=$(jr '[.[] | select((.o < $tf and .s - 1000 <= .o and .o < .s + .p) | not)]')"
judge "EXP2 n：slot<tr 為 v1（gauge、%、1 分）、slot>te 為 v2（counter、bytes、2 分）、其間各對所引版本；兩版定義都在" \
  "$(jr '(n | map(select(.s < $tr)) | length > 0 and all(v1ok)) and (n | map(select(.s > $te)) | length >= 2 and all(v2ok))
    and (n | all(v1ok or v2ok)) and ([n[].v] | unique | sort == ([$v1, $v2] | sort)) and $v1 != $v2')" \
  "n 版本與定義=$(jr 'n | group_by(.v) | map({v: .[0].v, k: .[0].k, u: .[0].u, p: .[0].p, slots: [.[].s] | [min, max], count: length})') v1=$v1 v2=$v2"
judge "EXP3 t 為 success/true、f 為 success/false、x 為 nonzero_exit、s 含 skipped" \
  "$(jr '(map(select(.i == "t")) | length > 0 and all(.st == "success" and .val == "true"))
    and (map(select(.i == "f")) | length > 0 and all(.st == "success" and .val == "false"))
    and (map(select(.i == "x")) | length > 0 and all(.st == "nonzero_exit"))
    and (map(select(.i == "s")) | any(.st == "skipped"))')" \
  "狀態=$(jr 'group_by(.i) | map({(.[0].i): (map("\(.st):\(.val)") | unique)}) | add')"
# 相鄰間隔只看 tf 前 90 秒（最長逾時）以前的格點：s 在 tf 時可能仍在執行，該輪尚未寫入
judge "EXP4 每項目 slot_at 不重複、同版相鄰間隔等於該版週期、n 的 success 值都是 42" \
  "$(jr '(group_by([.i, .s]) | all(length == 1))
    and (map(select(.s + 90000 < $tf)) | group_by([.i, .v]) | all(sort_by(.s) as $r | [range(1; $r | length) | $r[.].s - $r[. - 1].s == $r[0].p] | all))
    and (n | map(select(.st == "success")) | length > 0 and all(.val == "42"))')" \
  "相鄰差=$(jr 'map(select(.s + 90000 < $tf)) | group_by([.i, .v]) | map({("\(.[0].i)@\(.[0].v)"): (sort_by(.s) | [range(1; length) as $k | .[$k].s - .[$k - 1].s] | unique)}) | add') n 值=$(jr '[n[] | select(.st == "success") | .val] | unique')"
