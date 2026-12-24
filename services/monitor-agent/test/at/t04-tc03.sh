#!/usr/bin/env bash
# T04-TC03：只有白名單來源帶轉送 token 才能轉送，兩組 token 互不相通（P04-AC03）
source "$(dirname "$0")/lib.sh"
at_begin T04-TC03 "只有白名單來源帶轉送 token 才能轉送，兩組 token 互不相通"
relay_up
MARK=tc03-body-marker-7f3a
conf() { relay_conf "$1" "${RELAY_A[@]}" | set_config; }

# 步驟 1：allow_cidrs = [] 啟動被拒；以合法設定起動後改空白名單 HUP 被拒
conf '[]'
set +e
docker exec -u monitor-agent "$AGENT" timeout 30 monitor-agent run --config "$CONF" > /dev/null 2>"$MA_OUT/run-stderr.log"
rc=$?
set -e
judge "EXP1 白名單為空時啟動 exit 1，錯誤指向 relay.allow_cidrs" \
  "$([[ $rc == 1 ]] && grep -q 'relay.allow_cidrs' "$MA_OUT/run-stderr.log" && echo true || echo false)" \
  "exit=$rc stderr=$(grep -m1 relay "$MA_OUT/run-stderr.log")"
conf "$RELAY_ALLOW"
agent_start
th=$(now_ms)
conf '[]'
HUP
reloaded() { HEALTH | jq -e --argjson th "$th" "$JQ_DEFS (.config.last_reload.at // empty | ms) > \$th" >/dev/null; }
wait_until 30 reloaded || note "reload 未在 30 秒內觀測到"
lr=$(HEALTH | jq -c .config.last_reload)
judge "EXP1 HUP 後 last_reload 為 failed，錯誤指向 relay.allow_cidrs" \
  "$(jq '.result == "failed" and (.errors | length > 0 and all(.message | contains("relay.allow_cidrs")))' <<<"$lr")" "$lr"

# 步驟 2：白名單不含本機來源，即使帶 X-Forwarded-For: 127.0.0.1
agent_stop
conf '["192.0.2.1/32"]'
agent_start
r=$(rcall /v1/relay/a/x -H "$(PA)" -H "X-Forwarded-For: 127.0.0.1")
judge "EXP2 來源不在白名單 403 forbidden_source" "$([[ $r == "403 forbidden_source" ]] && echo true || echo false)" "relay=$r"

# 步驟 3：恢復白名單；不帶、錯 token、API token 放 Proxy-Authorization、轉送 token 放 Authorization
agent_stop
conf "$RELAY_ALLOW"
agent_start
res=()
res+=("$(rcall /v1/relay/a/x -d "$MARK")")
res+=("$(rcall /v1/relay/a/x -H "Proxy-Authorization: Bearer wrong-$RT" -d "$MARK")")
res+=("$(rcall /v1/relay/a/x -H "Proxy-Authorization: Bearer $AT" -d "$MARK")")
res+=("$(rcall /v1/relay/a/x -H "Authorization: Bearer $RT" -d "$MARK")")
judge "EXP3 四種皆 401 relay_unauthorized" \
  "$(printf '%s\n' "${res[@]}" | jq -R -s 'split("\n") | map(select(. != "")) | length == 4 and all(. == "401 relay_unauthorized")')" \
  "${res[*]}"

# 步驟 4：轉送 token 當 Bearer 呼叫取批、健康、ACK
res=("$(rcall /v1/batch -H "Authorization: Bearer $RT")" "$(rcall /v1/health -H "Authorization: Bearer $RT")"
  "$(rcall /v1/ack -X POST -H "Authorization: Bearer $RT" -H 'Content-Type: application/json' -d '{"stream_epoch":"e","upto_seq":1}')")
judge "EXP4 取批、健康、ACK 皆 401 unauthorized" \
  "$(printf '%s\n' "${res[@]}" | jq -R -s 'split("\n") | map(select(. != "")) | length == 3 and all(. == "401 unauthorized")')" "${res[*]}"

# 步驟 5：換轉送 token 檔後重啟，舊、新各轉送一次
old=$RT
agent_stop
dx sh -c 'openssl rand -hex 32 > /etc/monitor-agent/secrets/relay-token && install -m 0600 -o tester -g tester /etc/monitor-agent/secrets/relay-token /home/tester/relay-token'
RT=$(tester cat /home/tester/relay-token)
agent_start
ro=$(rcall /v1/relay/a/x -H "Proxy-Authorization: Bearer $old" -d "$MARK") rn=$(rcall /v1/relay/a/x -H "$(PA)" -d "$MARK")
judge "EXP5 舊 token 401、新 token 成功" "$([[ $ro == "401 relay_unauthorized" && $rn == "200 -" ]] && echo true || echo false)" "old=$ro new=$rn"

# 步驟 6：log 不含兩個 token 與 body 標記；全程上游只有步驟 5 新 token 那一筆
dx cat /var/log/monitor-agent/agent.log > "$MA_OUT/agent.log"
hits=$(grep -c -e "$old" -e "$RT" -e "$AT" -e "$MARK" "$MA_OUT/agent.log" || true)
judge "EXP6 log 不含轉送 token（新舊）、API token 與 body 標記" "$([[ $hits == 0 ]] && echo true || echo false)" \
  "hits=$hits relay_lines=$(grep -c 'api: relay' "$MA_OUT/agent.log")"
up=$(up_since 0)
judge "EXP6 上游只收到一筆請求" "$(jq -s 'length == 1 and .[0].path == "/base/x"' <<<"$up")" "up=$(jq -c '{srv, path}' <<<"$up" | tr '\n' ' ')"
