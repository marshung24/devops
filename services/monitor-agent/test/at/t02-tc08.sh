#!/usr/bin/env bash
# T02-TC08：首期設定以本期版本執行，def_version 與定義位元組不變，首期測試全過（P02-AC07、P02-AC01；資料 T02-TDAT02）
# 步驟 1 以 git archive <MA_P01_REF> 建首期執行檔，與本期執行檔先後載入同一設定、各用新狀態目錄
# 步驟 2 另跑：MA_T01=1 時在步驟 1 之後以本期版本並行重跑 T01 的 test/at/tc*.sh（MA_PAR 組並行，預設 4），go test -race 由 E-BLD 執行
#   MA_P01_REF 首期基準，預設 dd70740
source "$(dirname "$0")/lib.sh"
REF=${MA_P01_REF:-dd70740}
SVC=$(cd "$AT_DIR/../.." && pwd)
P01=$MA_OUT/p01-dist
mkdir -p "$MA_OUT"

# 首期執行檔：git archive 解到 MA_OUT 當 build context，不掛載宿主路徑
rm -rf "$P01" "$MA_OUT/p01-src"
mkdir -p "$MA_OUT/p01-src"
(cd "$SVC" && git archive "$REF" .) | tar x -C "$MA_OUT/p01-src"
docker build -q --build-arg VERSION=p01 --build-arg COMMIT="$REF" --target artifact --output "type=local,dest=$P01" "$MA_OUT/p01-src" >/dev/null
[[ -x $P01/linux-amd64/monitor-agent ]] || { echo "首期執行檔建置失敗" >&2; exit 1; }

at_begin T02-TC08 "首期設定以本期版本執行，def_version 與定義位元組不變"
BIN=/usr/local/bin/monitor-agent
docker cp -q "$P01/linux-amd64/monitor-agent" "$AGENT:$BIN.p01"
dx cp "$BIN" "$BIN.p02"
printf 'test-token\n' | put_file /etc/monitor-agent/secrets/web-auth monitor-agent:monitor-agent 0600
set_config /opt/ma-test/data/p01/items.toml

# 1 分項目各 ≥ 2 筆、5 分項目各 ≥ 1 筆
enough() {
  pull_sync
  rq '(group_by(.record.item_id) | map({i: .[0].record.item_id, n: length, p: .[0].definition.definition.interval_minutes})) as $g
    | ($g | length) == 20 and all($g[]; .n >= (if .p == 1 then 2 else 1 end))' | grep -q true
}
# run_with <p01|p02>：換上該版執行檔，以新狀態目錄啟動、跑到 enough、停機並存 PULL 結果
run_with() {
  dx sh -c "cp $BIN.$1 $BIN && rm -rf /var/lib/monitor-agent/* /var/log/monitor-agent/agent.log"
  tester sh -c ': > ~/out.jsonl'
  agent_start
  note "$1 版本：$(dx $BIN version 2>&1 | head -1)"
  MA_POLL=15 wait_until 600 enough || note "$1 10 分鐘內未達筆數"
  pull_sync
  agent_stop
  cp "$MA_OUT/out.jsonl" "$MA_OUT/out-$1.jsonl"
  dx cat /var/log/monitor-agent/agent.log > "$MA_OUT/agent-$1.log"
}
run_with p01
run_with p02
dx cp "$BIN.p02" "$BIN"

# defs <檔>：item_id → {v: def_version, d: 定義序列化, st: 出現過的 status}
defs() {
  jq -c -s '[.[] | select(.kind == "record")] | group_by(.definition.item_id) | map({key: .[0].definition.item_id,
    value: {v: ([.[].definition.def_version] | unique), d: ([.[].definition.definition | tojson] | unique), st: ([.[].record.status] | unique)}}) | from_entries' "$1"
}
d1=$(defs "$MA_OUT/out-p01.jsonl") d2=$(defs "$MA_OUT/out-p02.jsonl")
printf '%s\n%s\n' "$d1" "$d2" > "$MA_OUT/defs.json"
judge "EXP1 兩份定義以 item_id 對齊，def_version 與定義位元組逐項相等" \
  "$(jq -n --argjson a "$d1" --argjson b "$d2" '($a | keys) == ($b | keys) and ($a | length) == 20
    and all($a | keys[]; $a[.].v == $b[.].v and ($a[.].v | length) == 1 and $a[.].d == $b[.].d)')" \
  "項目數 $(jq length <<<"$d1")／$(jq length <<<"$d2")；不符 $(jq -n -c --argjson a "$d1" --argjson b "$d2" '[$a | keys[] | select($a[.].v != $b[.].v or $a[.].d != $b[.].d)]')"
judge "EXP1 同一項目的 status 相同" \
  "$(jq -n --argjson a "$d1" --argjson b "$d2" 'all($a | keys[]; $a[.].st == $b[.].st)')" \
  "不同 $(jq -n -c --argjson a "$d1" --argjson b "$d2" '[$a | keys[] as $k | select($a[$k].st != $b[$k].st) | {($k): [$a[$k].st, $b[$k].st]}]')"

# 步驟 2：T01 驗收腳本（tc20、tc24 由 tc26 的接續鏈帶跑，不另起）
if [[ ${MA_T01:-0} == 1 ]]; then
  ls "$AT_DIR"/tc*.sh | grep -Ev '/tc(20|24)\.sh$' |
    env -u MA_ENV -u MA_OUT -u MA_REUSE -u MA_KEEP -u MA_PRIVILEGED MA_BUILD=0 xargs -P "${MA_PAR:-4}" -I{} sh -c 'n=$(basename {} .sh); MA_OUT='"$MA_OUT"'/t01/$n {} > '"$MA_OUT"'/t01-$n.log 2>&1; echo "$n rc=$?"' \
    > "$MA_OUT/t01-rc.txt"
  results=$(cat "$MA_OUT"/t01-*.log | grep '^RESULT ' | sort)
  printf '%s\n' "$results" > "$MA_OUT/t01-results.txt"
  judge "EXP2 T01 驗收腳本全數 PASS" "$(grep -qv ' PASS ' <<<"$results" && echo false || echo true)" \
    "$(grep -c ' PASS ' <<<"$results") PASS／$(wc -l <<<"$results") 支；非 PASS：$(grep -v ' PASS ' <<<"$results" | tr '\n' ';')"
fi
