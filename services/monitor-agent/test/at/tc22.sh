#!/usr/bin/env bash
# T01-TC22：缺少或錯誤 token 的取批與 ACK 都被拒且不刪資料（P01-AC13；資料 T01-TDAT01）
source "$(dirname "$0")/lib.sh"
at_begin TC22 "缺少或錯誤 token 的取批與 ACK 都被拒且不刪資料"

printf '\n[[item]]\nid = "c42"\ninterval_minutes = 1\nscript = "%s/const42.sh"\nvalue_type = "number"\nkind = "gauge"\nunit = "1"\n' "$SCRIPTS" | set_config
agent_start
has_records() { BATCH | jq -e '.records | length > 0' >/dev/null 2>&1; }
wait_until 120 has_records || note "2 分鐘內 BATCH 無紀錄"
E=$(BATCH | jq -r .stream_epoch)
note "世代 E=$E"

# req <none|wrong> <GET|POST> <路徑>：以 tester 送請求，輸出一行 {status, body}；body 不是 JSON 時以字串保留
req() {
  tester sh -c '
    auth=""; [ "$1" = wrong ] && auth="Authorization: Bearer wrong-token-tc22"
    if [ "$2" = POST ]; then
      curl -s --cacert ~/agent.crt ${auth:+-H "$auth"} -H "Content-Type: application/json" -X POST \
        -d "{\"stream_epoch\":\"$4\",\"upto_seq\":1}" -w "\n%{http_code}" "$5$3"
    else
      curl -s --cacert ~/agent.crt ${auth:+-H "$auth"} -w "\n%{http_code}" "$5$3"
    fi' _ "$1" "$2" "$3" "$E" "$URL" |
    jq -R -s -c 'split("\n") | {status: (.[-1] | tonumber), body: (.[:-1] | join("\n") | (fromjson? // .))}'
}
res=$(for a in none wrong; do for m in "GET /v1/batch" "POST /v1/ack"; do
  req $a $m | jq -c --arg c "$a $m" '{case: $c} + .'
done; done | jq -s -c .)
printf '%s\n' "$res" > "$MA_OUT/rejected.json"
judge "EXP1 四個請求都 401、error.code=unauthorized、無 records 鍵" \
  "$(jq 'length == 4 and all(.status == 401 and (.body | type) == "object" and .body.error.code == "unauthorized" and (.body | has("records") | not))' <<<"$res")" \
  "$(jq -c 'map({case, status, code: .body.error.code?, has_records: ((.body | type) == "object" and (.body | has("records")))})' <<<"$res")"

after=$(tester sh -c 'curl -s --cacert ~/agent.crt -H "Authorization: Bearer $(cat ~/api-token)" -w "\n%{http_code}" "$1/v1/batch"' _ "$URL" |
  jq -R -s -c 'split("\n") | {status: (.[-1] | tonumber), body: (.[:-1] | join("\n") | fromjson)}')
judge "EXP2 BATCH 回 200 且最小 seq 為 1" "$(jq '.status == 200 and ([.body.records[].seq] | min) == 1' <<<"$after")" \
  "$(jq -c '{status, stream_epoch: .body.stream_epoch, min_seq: ([.body.records[].seq] | min), n: (.body.records | length)}' <<<"$after")"
