#!/usr/bin/env bash
# T01-TC13：程序、TCP、HTTP 與 NiFi 各能力的結果與同時段手動查詢一致（P01-AC08；資料 T01-TDAT04，需 MA_NIFI=1）
source "$(dirname "$0")/lib.sh"
export MA_NIFI=1
at_begin TC13 "程序、TCP、HTTP、NiFi 結果與同時段手動查詢一致"

eval "$(dx cat /share/tdat04/env /share/tdat04/nifi.env)"
note "NiFi $NIFI_VERSION PG=$NIFI_PG_ID"
repos=(flowfile content provenance)
nifi_params="base_url = \"$NIFI_URL\", username = \"$NIFI_USER\", password = { secret_file = \"/share/tdat04/nifi-password\" }, tls_skip_verify = true"
pgcaps=(pg_running_count pg_stopped_count pg_invalid_count pg_disabled_count pg_queued_count pg_queued_bytes)

# 項目：<id> <module> <capability> <params>；同一格點全數到期，並行上限放寬到 64
item() { printf '\n[[item]]\nid = "%s"\ninterval_minutes = 1\nmodule = "%s"\ncapability = "%s"\nparams = { %s }\n' "$@"; }
{
  printf '\n[exec]\nmax_concurrency = 64\n'
  item p_sleep process alive 'name = "sleep"'
  item p_none process alive 'name = "no-such-proc"'
  for t in open:"$TCP_OPEN" closed:"$TCP_CLOSED"; do
    hp=${t#*:}
    item "tcp_${t%%:*}" network tcp_connect "host = \"${hp%:*}\", port = ${hp#*:}, connect_timeout_ms = 3000"
    printf 'timeout_seconds = 10\n'
  done
  item st_ok http status_code "url = \"$WEB_URL/ok\""
  item st_missing http status_code "url = \"$WEB_URL/missing\""
  item bc_yes http body_contains "url = \"$WEB_URL/ok\", keyword = \"MA-OK-KEYWORD\""
  item bc_no http body_contains "url = \"$WEB_URL/ok\", keyword = \"MA-NO-SUCH-KEYWORD\""
  item json_ab http json_value "url = \"$WEB_URL/json\", json_pointer = \"/a/b\""
  printf 'value_type = "number"\nkind = "gauge"\nunit = "1"\nwindow = "instant"\n'
  for c in "${pgcaps[@]}"; do item "$c" nifi "$c" "$nifi_params, pg_id = \"$NIFI_PG_ID\""; done
  for c in repo_used_bytes repo_free_bytes repo_total_bytes; do
    for r in "${repos[@]}"; do item "${c}_$r" nifi "$c" "$nifi_params, repository = \"$r\""; done
  done
} > "$MA_OUT/items.toml"
set_config < "$MA_OUT/items.toml"
ids=$(grep -c '^\[\[item\]\]' "$MA_OUT/items.toml")

# manual：依 D01-IF08〈比對基準〉在收集器容器內手動查詢，輸出一個 JSON 物件
manual() {
  dx bash -c '
    set -u; . /share/tdat04/env; . /share/tdat04/nifi.env
    rc() { "$@" >/dev/null 2>&1; echo $?; }
    tok=$(curl -skf -X POST "$NIFI_URL/nifi-api/access/token" --data-urlencode "username=$NIFI_USER" \
      --data-urlencode "password=$(cat /share/tdat04/nifi-password)")
    nget() { curl -skf -H "Authorization: Bearer $tok" "$NIFI_URL/nifi-api/$1"; }
    jq -n --argjson ps "$(rc pgrep -x sleep)" --argjson pn "$(rc pgrep -x no-such-proc)" \
      --argjson to "$(rc nc -z -w 3 ${TCP_OPEN%:*} ${TCP_OPEN#*:})" --argjson tc "$(rc nc -z -w 3 ${TCP_CLOSED%:*} ${TCP_CLOSED#*:})" \
      --arg so "$(curl -s -o /dev/null -w "%{http_code}" "$WEB_URL/ok")" --arg sm "$(curl -s -o /dev/null -w "%{http_code}" "$WEB_URL/missing")" \
      --argjson by "$(curl -s "$WEB_URL/ok" | grep -F -q MA-OK-KEYWORD; echo $?)" \
      --argjson bn "$(curl -s "$WEB_URL/ok" | grep -F -q MA-NO-SUCH-KEYWORD; echo $?)" \
      --arg js "$(curl -s "$WEB_URL/json" | jq -c ".a.b")" \
      --argjson pg "$(nget "process-groups/$NIFI_PG_ID")" --argjson sd "$(nget system-diagnostics)" \
      "{at: (now * 1000 | floor), p_sleep: \$ps, p_none: \$pn, tcp_open: \$to, tcp_closed: \$tc, st_ok: \$so, st_missing: \$sm,
        bc_yes: \$by, bc_no: \$bn, json_ab: \$js,
        pg: {pg_running_count: \$pg.runningCount, pg_stopped_count: \$pg.stoppedCount, pg_invalid_count: \$pg.invalidCount,
          pg_disabled_count: \$pg.disabledCount, pg_queued_count: \$pg.status.aggregateSnapshot.flowFilesQueued,
          pg_queued_bytes: \$pg.status.aggregateSnapshot.bytesQueued},
        repo: (\$sd.systemDiagnostics.aggregateSnapshot | {flowfile: .flowFileRepositoryStorageUsage,
          content: .contentRepositoryStorageUsage, provenance: .provenanceRepositoryStorageUsage})}"'
}

# 步驟 1：啟動後取下一個距今至少 20 秒的格點 G；G 前 8 秒與 G 後 5 秒各手動查詢一次
agent_start
now=$(dx date +%s)
g=$(((now + 20) / 60 * 60 + 60))
sleep $((g - 8 - now))
manual > "$MA_OUT/manual-before.json"
sleep $((g + 5 - $(dx date +%s)))
manual > "$MA_OUT/manual-after.json"
gslot=$(date -u -d "@$g" +%Y-%m-%dT%H:%M:%S.000Z)
note "格點 G=$gslot；手動查詢 $(jq -c '.at' "$MA_OUT"/manual-*.json | paste -sd' ')"
all_at_g() { pull_sync; rq --arg g "$gslot" --argjson n "$ids" '[.[] | select(.record.slot_at == $g) | .record.item_id] | unique | length == $n' | grep -q true; }
wait_until 180 all_at_g || note "3 分鐘內 G 格點未每項都有紀錄"

B=$MA_OUT/manual-before.json A=$MA_OUT/manual-after.json
# at <id>：G 格點該項目的紀錄（status:value）
at() { rq -r --arg g "$gslot" --arg i "$1" '[.[] | .record | select(.slot_at == $g and .item_id == $i) | "\(.status):\(.value)"] | first // "missing"'; }
# m <jq 路徑>：前後兩次手動查詢的值，兩次相同時只印一次
m() { jq -rs "map($1 | tostring) | unique | join(\"|\")" "$B" "$A"; }
# exitbool <exit code>：0 為 true
eb() { [[ $1 == 0 ]] && echo true || echo false; }
pair() { # <EXP 標號> <項目 id> <預期 value> <依據>
  local got; got=$(at "$2")
  judge "$1 $2=$3" "$([[ $got == "success:$3" ]] && echo true || echo false)" "紀錄=$got 手動=$4"
}

pair EXP1 p_sleep "$(eb "$(m .p_sleep)")" "pgrep -x sleep rc=$(m .p_sleep)"
pair EXP1 p_none "$(eb "$(m .p_none)")" "pgrep -x no-such-proc rc=$(m .p_none)"
pair EXP2 tcp_open "$(eb "$(m .tcp_open)")" "nc -z rc=$(m .tcp_open)"
pair EXP2 tcp_closed "$(eb "$(m .tcp_closed)")" "nc -z rc=$(m .tcp_closed)"
pair EXP3 st_ok "$(m .st_ok)" "curl=$(m .st_ok)"
pair EXP3 st_missing "$(m .st_missing)" "curl=$(m .st_missing)"
pair EXP3 bc_yes "$(eb "$(m .bc_yes)")" "grep rc=$(m .bc_yes)"
pair EXP3 bc_no "$(eb "$(m .bc_no)")" "grep rc=$(m .bc_no)"
pair EXP3 json_ab "$(m .json_ab)" "jq=$(m .json_ab)"
judge "EXP1～3 預期值本身：sleep 在、no-such-proc 不在、開放/關閉 port、200/404、關鍵字有/無" \
  "$([[ "$(m '[.p_sleep, .p_none, .tcp_open, .tcp_closed, .st_ok, .st_missing, .bc_yes, .bc_no] | map(tostring) | join(",")')" == '0,1,0,1,200,404,0,1' ]] && echo true || echo false)" \
  "$(m '[.p_sleep, .p_none, .tcp_open, .tcp_closed, .st_ok, .st_missing, .bc_yes, .bc_no]')"

for c in "${pgcaps[@]}"; do pair EXP4 "$c" "$(m ".pg.$c")" "PG API=$(m ".pg.$c")"; done
note "PG 狀態（處理器全停）：$(m '.pg | {pg_running_count, pg_stopped_count}')"
# repo_*：紀錄值落在前後兩次 system-diagnostics 讀值之間（含端點）；content、provenance 集合須恰一筆
for c in used free total; do
  for r in "${repos[@]}"; do
    got=$(at "repo_${c}_bytes_$r")
    rng=$(jq -cs --arg r "$r" --arg f "${c}SpaceBytes" 'map(.repo[$r] | if type == "array" then (if length == 1 then .[0] else null end) else . end | .[$f]? )' "$B" "$A")
    ok=$(jq -n --arg got "$got" --argjson rng "$rng" '($got | startswith("success:")) and ($rng | all(. != null))
      and (($got | ltrimstr("success:") | tonumber) as $v | $v >= ($rng | min) and $v <= ($rng | max))')
    judge "EXP4 repo_${c}_bytes_$r 落在前後讀值之間" "$ok" "紀錄=$got 前後讀值=$rng"
  done
done
