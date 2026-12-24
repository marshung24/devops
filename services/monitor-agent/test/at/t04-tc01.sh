#!/usr/bin/env bash
# T04-TC01：依標籤原樣轉送，回應原樣回來（P04-AC01）
source "$(dirname "$0")/lib.sh"
at_begin T04-TC01 "依標籤原樣轉送，回應原樣回來"
relay_up
relay_conf "$RELAY_ALLOW" "${RELAY_A[@]}" | set_config
agent_start

# 步驟 1：帶轉送 token、上游自己的 Authorization、轉送標頭與二進位 body
tester sh -c 'head -c 4096 /dev/urandom > ~/body.bin'
sum=$(tester sha256sum /home/tester/body.bin | cut -d' ' -f1)
n0=$(up_count)
r=$(rcall '/v1/relay/a/x/y?q=1&r=%20' -X POST -H "$(PA)" -H "Authorization: Bearer up-cred" -H "X-Forwarded-For: 203.0.113.9" \
  -H "Forwarded: for=203.0.113.9" --data-binary @/home/tester/body.bin)
got=$(up_since "$n0")
judge "EXP1 up-a 收到相同方法、路徑、query、body、Authorization，Host 為上游，無 Proxy-Authorization 與 X-Forwarded-*" \
  "$(jq -s --arg sum "$sum" 'length == 1 and (.[0] | .srv == "a" and .method == "POST" and .path == "/base/x/y" and .query == "q=1&r=%20"
    and .body_sha256 == $sum and .headers.authorization == "Bearer up-cred" and .host == "up-a.test:8443"
    and (.headers | has("proxy-authorization") or has("forwarded") or (keys | any(startswith("x-forwarded-"))) | not))' <<<"$got")" \
  "relay=$r up=$(jq -c '{srv, method, path, query, host, body_len, h: (.headers | keys)}' <<<"$got" | tr '\n' ' ')"
judge "EXP1 up-b 沒有新請求" "$(jq -s 'all(.srv != "b")' <<<"$got")" "srvs=$(jq -r .srv <<<"$got" | tr '\n' ' ')"

# 步驟 2：上游回 201 自訂標頭、302 轉址；curl 與收集器走 HTTP/2 時標頭名為小寫，比對不分大小寫
r=$(rcall /v1/relay/a/created -H "$(PA)")
body=$(tester cat /tmp/rbody) xup=$(tester sh -c 'grep -i "^x-up:" /tmp/rhdr | tr -d "\r"')
judge "EXP2 201、X-Up 標頭與 body 原樣" "$([[ $r == "201 -" && $body == made && ${xup,,} == "x-up: yes" ]] && echo true || echo false)" \
  "relay=$r body=$body hdr=$xup"
r=$(rcall /v1/relay/a/moved -H "$(PA)")
loc=$(tester sh -c 'grep -i "^location:" /tmp/rhdr | tr -d "\r"')
judge "EXP2 302 原樣、Location 未改寫、未跟隨" \
  "$([[ $r == "302 -" && ${loc,,} == "location: https://elsewhere.example.com/x" ]] && echo true || echo false)" "relay=$r $loc"

# 步驟 3：未知標籤
r=$(rcall /v1/relay/zz/x -H "$(PA)")
judge "EXP3 未知標籤 404 unknown_relay_target" "$([[ $r == "404 unknown_relay_target" ]] && echo true || echo false)" "relay=$r"

# 步驟 4：照抄 README〈轉送〉的 curl 示例；只換收集器位址、標籤與上游 token 佔位，在 tester 家目錄執行
readme=$(cd "$AT_DIR/../.." && pwd)/README.md
cmd=$(awk '/^### 轉送/ {f=1} f && /^   ```sh/ {n++; next} f && n == 2 && /^   ```/ {exit} f && n == 2' "$readme" | sed 's/^   //')
cmd=${cmd//agent.lan.example.com/localhost}
cmd=${cmd//\/relay\/app\//\/relay\/a\/}
cmd=${cmd//<上游的 token>/up-cred}
note "README 示例：$(tr -d '\\\n' <<<"$cmd" | tr -s ' ')"
n0=$(up_count)
out=$(tester bash -c "cd ~ && $cmd -s -o /dev/null -w '%{http_code}'")
got=$(up_since "$n0")
judge "EXP4 README 示例成功，上游收到對應請求" \
  "$([[ $out == 200 ]] && jq -s 'length == 1 and .[0].path == "/base/v1/status" and .[0].query == "verbose=1"' <<<"$got" || echo false)" \
  "http=$out up=$(jq -c '{path, query}' <<<"$got")"
