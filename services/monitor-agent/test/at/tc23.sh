#!/usr/bin/env bash
# T01-TC23：伺服器憑證不符釘選指紋或指定 CA 時工具中止且不送 token，驗證通過才取得資料（P01-AC13；資料 T01-TDAT01；T01-TH04）
source "$(dirname "$0")/lib.sh"
at_begin TC23 "伺服器憑證不符時工具中止且不送 token，驗證通過才取得資料"

CAP_PORT=9852 CAP_LOG=/tmp/capture.log
printf '\n[[item]]\nid = "c42"\ninterval_minutes = 1\nscript = "%s/const42.sh"\nvalue_type = "number"\nkind = "gauge"\nunit = "1"\n' "$SCRIPTS" | set_config
agent_start

# T01-TH04：另一張自簽憑證（主機名同收集器，只差在不是收集器憑證）
dx sh -c 'install -d -m 0700 /tmp/capture && openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 1 \
  -subj "/CN=agent" -addext "subjectAltName=DNS:agent,DNS:localhost" -keyout /tmp/capture/key.pem -out /tmp/capture/cert.pem 2>/dev/null'
docker exec -d "$AGENT" python3 /opt/ma-test/tools/capture/capture.py "$CAP_PORT" /tmp/capture/cert.pem /tmp/capture/key.pem "$CAP_LOG"
# 就緒只測 TCP 連線：未完成 TLS 握手不會成為請求，不污染紀錄
cap_up() { dx bash -c ": </dev/tcp/127.0.0.1/$1" 2>/dev/null; }
wait_until 30 cap_up "$CAP_PORT" || note "擷取伺服器 30 秒內未監聽"

has_records() { BATCH | jq -e '.records | length > 0' >/dev/null 2>&1; }
wait_until 120 has_records || note "2 分鐘內 BATCH 無紀錄"

# pull_to <URL> <驗證旗標...>：以 tester 跑一次工具，stderr 存檔，回 exit code
pull_to() {
  local url=$1 tag=$2; shift 2
  set +e
  tester sh -c 'u=$1; shift; monitor-agent-pull --url "$u" --token-file ~/api-token "$@" > /dev/null' _ "$url" "$@" 2>"$MA_OUT/pull-$tag.err"
  local rc=$?
  set -e
  echo $rc
}
rc1=$(pull_to "https://agent:$CAP_PORT" fp --fingerprint "$(tester cat /home/tester/fingerprint)")
rc2=$(pull_to "https://agent:$CAP_PORT" ca --ca-file /home/tester/agent.crt)
# 無請求時擷取伺服器不建紀錄檔
dx sh -c "cat $CAP_LOG 2>/dev/null || true" > "$MA_OUT/capture.log"
n_req=$(wc -l < "$MA_OUT/capture.log")
# 方法二：紀錄中找 token 字串（不可能有請求以外的來源）
n_tok=$(grep -cF "$(tester cat /home/tester/api-token)" "$MA_OUT/capture.log" || true)
judge "EXP1 步驟 1、2 都 exit 2；擷取伺服器請求數 0" "$([[ $rc1 == 2 && $rc2 == 2 && $n_req == 0 && $n_tok == 0 ]] && echo true || echo false)" \
  "fingerprint exit=$rc1 ($(head -c 200 "$MA_OUT/pull-fp.err")); ca-file exit=$rc2 ($(head -c 200 "$MA_OUT/pull-ca.err")); 請求數=$n_req、token 命中=$n_tok"

# 對照：判定後送一個不驗憑證的請求，確認擷取伺服器確實會記錄，請求數 0 不是工具失效
dx curl -sk -o /dev/null "https://127.0.0.1:$CAP_PORT/control" || true
note "對照請求後擷取紀錄行數=$(dx sh -c "cat $CAP_LOG 2>/dev/null || true" | wc -l)（應為 1）"

set +e
PULL; rc3=$?
set -e
tester cat /home/tester/out.jsonl > "$MA_OUT/out.jsonl"
sum=$(tail -1 "$MA_OUT/pull.log")
judge "EXP2 PULL exit 0 且摘要 records > 0" "$([[ $rc3 == 0 ]] && jq -e '.records > 0' <<<"$sum" >/dev/null 2>&1 && echo true || echo false)" \
  "exit=$rc3 摘要=$sum"
