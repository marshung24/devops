#!/usr/bin/env bash
# T01-TC04：七種不合法設定 reload 都續用 v1，合法 v2 reload 後新結果帶 v2（P01-AC03；資料 T01-TDAT03）
source "$(dirname "$0")/lib.sh"
at_begin TC04 "七種不合法設定 reload 都續用 v1，合法 v2 reload 後新結果帶 v2"
D=/opt/ma-test/data/ac03 S=$SCRIPTS/const42.sh

set_config $D/v1.toml
agent_start
v1=$(HEALTH | jq -r .config.active_version)
note "v1 def_version=$v1"

reloaded_after() { HEALTH | jq -e --argjson th "$1" "$JQ_DEFS (.config.last_reload.at // empty | ms) > \$th" >/dev/null; }
# reload <名稱>：記 th 後 HUP，輪詢到 last_reload.at 晚於 th（期限 30 秒），快照存 health-<名稱>.json
reload() {
  local th; th=$(now_ms)
  HUP
  wait_until 30 reloaded_after "$th" || { echo "reload $1 not observed in 30s" >&2; return 1; }
  HEALTH > "$MA_OUT/health-$1.json"
}
restore() { dx chown root:root "$S"; dx chmod 0755 "$S"; set_config $D/v1.toml; }

# 步驟 1：變體與預期代碼依 EXP 1 的順序
declare -A want=([A]=invalid_type [B]=invalid_type [C]=missing_field [D1]=file_owner_invalid
  [D2]=file_owner_invalid [E1]=file_writable_by_others [E2]=file_writable_by_others)
for v in A B C D1 D2 E1 E2; do
  restore
  case $v in
    A) set_config $D/a.toml ;;
    B) set_config $D/b.toml ;;
    C) set_config $D/c.toml ;;
    D1) dx chown 2000:2000 "$CONF"; dx chmod 0444 "$CONF" ;;
    D2) dx chown 2000:2000 "$S" ;;
    E1) dx chmod 0646 "$CONF" ;;
    E2) dx chmod 0757 "$S" ;;
  esac
  reload "$v"
  # 依據：生效版本、reload 結果、錯誤代碼與位置（message 的位置前綴或 item_id）
  ok=$(jq --arg v1 "$v1" --arg c "${want[$v]}" '
    .config.active_version == $v1 and .config.last_reload.result == "failed"
    and any(.config.last_reload.errors[]; .code == $c)
    and all(.config.last_reload.errors[]; .item_id != null or ((.code as $k | .message | index(": " + $k + ":")) // 0) > 0)' \
    "$MA_OUT/health-$v.json")
  ev=$(jq -c '{active_version: .config.active_version, result: .config.last_reload.result,
    errors: [.config.last_reload.errors[] | {code, item_id, message}]}' "$MA_OUT/health-$v.json")
  judge "EXP1 變體 $v 續用 v1、failed、含 ${want[$v]} 且指出位置" "$ok" "$ev"
done
restore

# 步驟 2：換 v2，生效時刻 te 取 config.active_since
set_config $D/v2.toml
reload v2
v2=$(jq -r .config.active_version "$MA_OUT/health-v2.json")
te=$(jq -r "$JQ_DEFS .config.active_since | ms" "$MA_OUT/health-v2.json")
ok=$(jq --arg v1 "$v1" '.config.active_version != $v1 and .config.last_reload.result == "ok"' "$MA_OUT/health-v2.json")
judge "EXP2 v2 生效且 result ok" "$ok" "v1=$v1 v2=$v2 result=$(jq -r .config.last_reload.result "$MA_OUT/health-v2.json") active_since=$(jq -r .config.active_since "$MA_OUT/health-v2.json")"

b_after() { pull_sync; rq --argjson te "$te" '[.[] | select(.record.item_id == "item_b" and (.record.slot_at | ms) > $te)] | length >= 2' | grep -q true; }
wait_until 360 b_after || note "6 分鐘內 item_b 未達兩筆 slot_at > te"

ok=$(rq -r --argjson te "$te" --arg v2 "$v2" '[.[] | select((.record.slot_at | ms) > $te)] | length > 0 and all(.record.def_version == $v2)')
ev=$(rq --argjson te "$te" '[.[] | select((.record.slot_at | ms) > $te) | .record | "\(.item_id)@\(.slot_at)=\(.def_version)"]')
judge "EXP3 slot_at > te 的紀錄 def_version 都是 v2" "$ok" "$ev"

slots=$(rq --argjson te "$te" '[.[] | select(.record.item_id == "item_b" and (.record.slot_at | ms) > $te) | .record.slot_at | ms] | sort')
ok=$(jq 'length >= 2 and ([range(1; length) as $i | .[$i] - .[$i - 1]] | all(. == 120000))' <<<"$slots")
judge "EXP4 te 後 item_b 相鄰兩筆相差 120000 ms" "$ok" "item_b slot_at(ms)=$slots"
