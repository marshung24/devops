#!/usr/bin/env bash
# T04-TC05：滿載、過大與卡住被擋下，API 與採集照常（P04-AC05）
source "$(dirname "$0")/lib.sh"
at_begin T04-TC05 "滿載、過大與卡住被擋下，API 與採集照常"
relay_up
{ relay_conf "$RELAY_ALLOW" "${RELAY_A[@]}"
  printf '\n[[item]]\nid = "c42"\ninterval_minutes = 1\nscript = "%s/const42.sh"\nvalue_type = "number"\nkind = "gauge"\nunit = "1"\n' "$SCRIPTS"
} | set_config
agent_start
t_start=$(now_ms)
# tcall <路徑> [curl 參數...]：tester 呼叫收集器 API，印「耗時毫秒 HTTP 狀態 錯誤代碼」，耗時取自 curl 不含 docker exec
tcall() {
  tester sh -c 'p=$1; shift; r=$(curl -s -o /tmp/tbody -w "%{time_total} %{http_code}" --cacert ~/agent.crt "$@" "https://localhost:9851$p")
    e=$(jq -r ".error.code // \"-\"" /tmp/tbody 2>/dev/null) || e=-
    echo "$r ${e:--}" | awk "{printf \"%d %s %s\\n\", \$1 * 1000, \$2, \$3}"' _ "$@"
}

# 步驟 1：16 個轉送卡在上游，第 17 個與取批、健康同時送
tester sh -c 'rm -f /tmp/hang-*.out'
docker exec -d -u tester "$AGENT" sh -c 'for i in $(seq 16); do
  curl -s -o /tmp/hang-$i.body -w "%{http_code} %{time_total}\n" --cacert ~/agent.crt -H "Proxy-Authorization: Bearer $(cat ~/relay-token)" \
    https://localhost:9851/v1/relay/a/hang > /tmp/hang-$i.out & done; wait'
hangs() { [[ $(up_since 0 | jq -s '[.[] | select(.path == "/base/hang")] | length') == 16 ]]; }
MA_POLL=1 wait_until 20 hangs || note "20 秒內上游未收到 16 個 hang"
n1=$(up_count)
r17=$(tcall /v1/relay/a/x -H "$(PA)") rb=$(tcall /v1/batch -H "$(AA)") rh=$(tcall /v1/health -H "$(AA)")
judge "EXP1 第 17 個 1 秒內 503 relay_busy" "$(read -r ms c e <<<"$r17"; [[ $c == 503 && $e == relay_busy ]] && ((ms < 1000)) && echo true || echo false)" "17th=$r17"
judge "EXP1 滿載時取批、健康 1 秒內 200" \
  "$(read -r m1 c1 _ <<<"$rb"; read -r m2 c2 _ <<<"$rh"; [[ $c1 == 200 && $c2 == 200 ]] && ((m1 < 1000 && m2 < 1000)) && echo true || echo false)" \
  "batch=$rb health=$rh"

# 步驟 2：名額全滿時送 2 MiB body（帶 Content-Length）
tester sh -c 'head -c 2097152 /dev/zero > ~/big.bin'
# HTTP/1.1 下 curl 先送 Expect: 100-continue，收集器不讀 body 即回 413，回應不會因上傳中斷而遺失
r=$(rcall /v1/relay/a/x --http1.1 -X POST -H "$(PA)" --data-binary @/home/tester/big.bin)
posts=$(up_since "$n1" | jq -s '[.[] | select(.method == "POST")] | length')
judge "EXP2 2 MiB body 413 request_too_large，上游無新請求" \
  "$([[ $r == "413 request_too_large" && $posts == 0 ]] && echo true || echo false)" "relay=$r upstream_posts=$posts"

# 步驟 3a：等 1 的請求結束
done16() { [[ $(tester sh -c 'cat /tmp/hang-*.out 2>/dev/null | wc -l') == 16 ]]; }
MA_POLL=2 wait_until 60 done16 || note "60 秒內 16 個 hang 未全數結束"
hres=$(tester sh -c 'for i in $(seq 16); do echo "$(cat /tmp/hang-$i.out) $(jq -r .error.code /tmp/hang-$i.body 2>/dev/null)"; done')
judge "EXP3 卡住的 16 個皆 504 upstream_timeout，耗時 30～40 秒" \
  "$(awk '$1 != 504 || $3 != "upstream_timeout" || $2 < 30 || $2 > 40 {bad++} END {print (NR == 16 && !bad) ? "true" : "false"}' <<<"$hres")" \
  "$(awk '{print $1 "/" $3}' <<<"$hres" | sort | uniq -c | tr -s ' ' | tr '\n' ' ')秒數=$(awk '{print $2}' <<<"$hres" | sort -n | sed -n '1p;$p' | tr '\n' ' ')"

# 步驟 3b：16 個轉送向回大量資料的上游，中央端讀完標頭就不再讀；期間第 17 個 503，期限後名額釋放
dxi sh -c 'cat > /tmp/noread.py' <<'PY'
import socket, ssl, sys, time
ctx = ssl.create_default_context(cafile="/home/tester/agent.crt")
s = ctx.wrap_socket(socket.create_connection(("127.0.0.1", 9851)), server_hostname="localhost")
s.sendall(("GET /v1/relay/a/big HTTP/1.1\r\nHost: localhost\r\nProxy-Authorization: Bearer %s\r\n\r\n" % open("/home/tester/relay-token").read().strip()).encode())
s.recv(1024)
time.sleep(int(sys.argv[1]))
PY
lines0=$(dx sh -c 'wc -l < /var/log/monitor-agent/agent.log')
docker exec -d -u tester "$AGENT" sh -c 'for i in $(seq 16); do python3 /tmp/noread.py 100 & done; wait'
bigs() { [[ $(up_since "$n1" | jq -s '[.[] | select(.path == "/base/big")] | length') == 16 ]]; }
MA_POLL=1 wait_until 20 bigs || note "20 秒內上游未收到 16 個 big"
tb=$(mono)
rbusy=$(rcall /v1/relay/a/x -H "$(PA)")
sleep $((76 - ($(mono) - tb)))
rfree=$(rcall /v1/relay/a/x -H "$(PA)")
dx sh -c "tail -n +$((lines0 + 1)) /var/log/monitor-agent/agent.log" > "$MA_OUT/log-step3.log"
durs=$(grep 'msg="api: relay"' "$MA_OUT/log-step3.log" | grep 'status=200' | sed -n 's/.*duration_ms=\([0-9]*\).*/\1/p' | sort -n)
judge "EXP3 不讀回應的轉送在 60～75 秒內被中斷" \
  "$(awk '$1 >= 60000 && $1 <= 75000 {ok++} END {print (ok == 16) ? "true" : "false"}' <<<"$durs")" \
  "busy=$rbusy n=$(wc -l <<<"$durs" | tr -d ' ') ms=$(sed -n '1p;$p' <<<"$durs" | tr '\n' ' ')"
judge "EXP3 期間名額占滿（503），期限後名額釋放（新轉送 200）" \
  "$([[ $rbusy == "503 relay_busy" && $rfree == "200 -" ]] && echo true || echo false)" "busy=$rbusy after=$rfree"

# 步驟 4：64 KiB 標頭
r=$(tester sh -c 'curl -s -o /dev/null -w "%{http_code}" --http1.1 --cacert ~/agent.crt -H "Proxy-Authorization: Bearer $(cat ~/relay-token)" \
  -H "X-Big: $(head -c 65536 /dev/zero | tr "\0" a)" https://localhost:9851/v1/relay/a/x')
judge "EXP4 64 KiB 標頭 431" "$([[ $r == 431 ]] && echo true || echo false)" "http=$r"

# 步驟 5：等一個完整窗口後，一分鐘內送 100 個錯 token；下一分鐘再送一個
sleep 62
l0=$(dx sh -c 'wc -l < /var/log/monitor-agent/agent.log')
tb=$(mono)
tester sh -c 'for i in $(seq 100); do curl -s -o /dev/null --cacert ~/agent.crt -H "Proxy-Authorization: Bearer wrong" https://localhost:9851/v1/relay/a/x; done'
l1=$(dx sh -c 'wc -l < /var/log/monitor-agent/agent.log')
sleep $((62 - ($(mono) - tb)))
rcall /v1/relay/a/x -H "Proxy-Authorization: Bearer wrong" > /dev/null
l2=$(dx sh -c 'wc -l < /var/log/monitor-agent/agent.log')
dx sh -c "tail -n +$((l0 + 1)) /var/log/monitor-agent/agent.log" > "$MA_OUT/log-step5.log"
burst=$(head -n $((l1 - l0)) "$MA_OUT/log-step5.log" | grep -c 'msg="api: ' || true)
next=$(tail -n $((l2 - l1)) "$MA_OUT/log-step5.log" | grep 'msg="api: ')
judge "EXP5 該分鐘 API log 至多 60 筆" "$([[ $burst -le 60 && $burst -ge 59 ]] && echo true || echo false)" "burst_lines=$burst"
judge "EXP5 下一分鐘那一筆之前有丟棄摘要" \
  "$(awk 'NR == 1 && /suppressed/ {s = 1} END {print (s && NR == 2) ? "true" : "false"}' <<<"$next")" "$(cut -c1-160 <<<"$next" | tr '\n' '|')"

# 步驟 6：全程每個格點都有一筆紀錄（啟動後第一個格點起連續、到 PULL 前兩分鐘內），無 skipped
pull_sync
t_end=$(now_ms)
judge "EXP6 c42 每個格點都有一筆紀錄、無 skipped" \
  "$(rq --argjson a "$t_start" --argjson b "$t_end" '[.[].record | select(.item_id == "c42")] as $r
    | ($r | map(.slot_at | ms) | sort) as $s | ($s | length) >= 3 and all($r[]; .status == "success")
    and ([range(1; $s | length) as $i | $s[$i] - $s[$i - 1]] | all(. == 60000)) and $s[0] <= $a + 60000 and $s[-1] >= $b - 120000')" \
  "$(rq '[.[].record | select(.item_id == "c42") | "\(.slot_at[11:16])=\(.status)"]')"
