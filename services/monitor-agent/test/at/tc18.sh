#!/usr/bin/env bash
# T01-TC18：未 ACK 時重取與重啟後取得同一批，ACK 只刪已確認前綴且重送不多刪，重建暫存換新世代（P01-AC12；資料 T01-TDAT01）
source "$(dirname "$0")/lib.sh"
at_begin TC18 "未 ACK 時重取與重啟後同批、ACK 冪等、重建暫存換新世代"
ST=/var/lib/monitor-agent

for i in 1 2 3 4 5; do printf '\n[[item]]\nid = "up%s"\ninterval_minutes = 1\nmodule = "os"\ncapability = "uptime_seconds"\n' "$i"; done | set_config
agent_start

restart() { agent_stop; agent_start; }
# ack_s <E> <k> <名稱>：ACK 並把 HTTP 狀態加進回應存成 ack-<名稱>.json
ack_s() {
  tester sh -c 'curl -s -o /tmp/ack.json -w "%{http_code}" --cacert ~/agent.crt -H "Authorization: Bearer $(cat ~/api-token)" \
    -H "Content-Type: application/json" -X POST -d "{\"stream_epoch\":\"$2\",\"upto_seq\":$3}" "$1/v1/ack" > /tmp/ack.code' _ "$URL" "$1" "$2"
  tester sh -c 'jq -c --argjson c "$(cat /tmp/ack.code)" ". + {http: \$c}" /tmp/ack.json' > "$MA_OUT/ack-$3.json"
}

# PRE：運行 5 分鐘不取值
note "運行 5 分鐘不取值"
sleep 300

# 步驟 1：BATCH 兩次、重啟、再 BATCH
BATCH > "$MA_OUT/batch1.json"
BATCH > "$MA_OUT/batch2.json"
restart
BATCH > "$MA_OUT/batch3.json"
N=$(jq '.records | length' "$MA_OUT/batch1.json")
E=$(jq -r .stream_epoch "$MA_OUT/batch1.json")
k=$(jq '.records[-1].seq' "$MA_OUT/batch1.json")
aid=$(jq -r .agent_id "$MA_OUT/batch1.json")
note "N=$N E=$E k=$k agent_id=$aid"

key='[.records[] | {agent_id, stream_epoch, seq, values}]'
ok=$(jq -s --argjson n "$N" "map($key) as [\$a, \$b, \$c] | \$n > 0
  and (\$b | length) >= \$n and (\$c | length) >= \$n and \$a[:\$n] == \$b[:\$n] and \$a[:\$n] == \$c[:\$n]" \
  "$MA_OUT/batch1.json" "$MA_OUT/batch2.json" "$MA_OUT/batch3.json")
judge "EXP1 三次取批前 N 筆身分與值相同、筆數不少於 N" "$ok" \
  "筆數=$(jq -s -c 'map(.records | length)' "$MA_OUT"/batch[123].json) seq 範圍=$(jq -s -c 'map([.records[0].seq, .records[-1].seq])' "$MA_OUT"/batch[123].json)"

# 步驟 2：ACK(E,k)、重送、重啟後再送
ack_s "$E" "$k" 1
ack_s "$E" "$k" 2
restart
ack_s "$E" "$k" 3
ok=$(jq -s --argjson n "$N" --argjson k "$k" '
  (.[0] | .http == 200 and .deleted == $n and .acked_upto == $k) and (.[1:] | all(.http == 200 and .deleted == 0))' \
  "$MA_OUT"/ack-[123].json)
judge "EXP2 第一次 ACK 刪 N 筆、acked_upto=k，後兩次 deleted=0" "$ok" "$(jq -s -c . "$MA_OUT"/ack-[123].json)"

# 步驟 3：BATCH；重啟後可能尚無新紀錄，輪詢到有紀錄（期限 2 分鐘）
has_records() { BATCH > "$MA_OUT/$1.json"; jq -e '.records | length > 0' "$MA_OUT/$1.json" >/dev/null; }
wait_until 120 has_records batch4 || note "2 分鐘內步驟 3 的 BATCH 無紀錄"
min=$(jq '[.records[].seq] | min' "$MA_OUT/batch4.json")
judge "EXP3 步驟 3 的最小 seq 為 k+1" "$([[ $min == $((k + 1)) ]] && echo true || echo false)" "min seq=$min k=$k"

# 步驟 4：停止、刪暫存三檔、啟動，輪詢到有紀錄（期限 2 分鐘）
agent_stop
dx rm -f $ST/store.db $ST/store.db-wal $ST/store.db-shm
agent_start
wait_until 120 has_records batch5 || note "2 分鐘內步驟 4 的 BATCH 無紀錄"
E2=$(jq -r .stream_epoch "$MA_OUT/batch5.json") aid2=$(jq -r .agent_id "$MA_OUT/batch5.json")
ok=$([[ -n $E2 && $E2 != null && $E2 != "$E" && $aid2 == "$aid" ]] && echo true || echo false)
judge "EXP4 重建後 stream_epoch 換新、agent_id 不變" "$ok" "epoch $E→$E2 agent_id $aid→$aid2 records=$(jq '.records | length' "$MA_OUT/batch5.json")"
