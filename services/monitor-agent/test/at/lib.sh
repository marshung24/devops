#!/usr/bin/env bash
# E-CTR 驗收腳本共用函式庫（由 test/at/tcNN.sh source）：環境起降、設定寫入、T01-TEN01 共用指令、輪詢與判定輸出。
# 環境變數：
#   MA_ENV   E-CTR 資源前綴，預設 ma-<腳本名>；並行跑多支 TC 時各自不同即可
#   MA_OUT   產出目錄（out.jsonl、收集器 log、HEALTH 快照、取樣紀錄），預設 ${TMPDIR:-/tmp}/ma-at/<MA_ENV>
#   MA_BUILD 傳給 up.sh；MA_KEEP=1 結束時不執行 down（除錯用，或交給接續的 TC）
#   MA_REUSE 1 表示接續前一支 TC 留下的環境與收集器：不執行 up，要求收集器已在回應
# 判定：每個 EXP 以 judge 輸出一行 PASS／FAIL 與依據；有任一 FAIL 或中途中止，腳本 exit 1。
set -euo pipefail

AT_DIR=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
ENV_DIR=$(cd "$AT_DIR/../env" && pwd)
export MA_ENV=${MA_ENV:-ma-$(basename "$0" .sh)}
MA_OUT=${MA_OUT:-${TMPDIR:-/tmp}/ma-at/$MA_ENV}
AGENT=$MA_ENV-agent
CONF=/etc/monitor-agent/agent.toml
SCRIPTS=/opt/ma-test/scripts
URL=https://agent:9851
# jq 共用定義：ms 把 API 的時間字面（YYYY-MM-DDTHH:MM:SS.mmmZ）轉成 epoch 毫秒；
# val 取紀錄單欄 value 的值、fv(欄) 取指定欄的值，欄位未成功或 values 為 null 時為 null
JQ_DEFS='def ms: (.[0:19] + "Z" | fromdateiso8601) * 1000 + (.[20:23] | tonumber); def fv($f): .values[$f].value; def val: fv("value");'

AT_TC="" AT_FAILS=0 AT_PASSES=0

# ---- 環境起降 ----

# at_begin <TC ID> <標題>：起 E-CTR，結束時（含中止）收集產出並 down
at_begin() {
  AT_TC=$1
  mkdir -p "$MA_OUT"
  echo "== $1 — $2 (env=$MA_ENV, out=$MA_OUT)"
  trap 'at_end $?' EXIT
  if [[ ${MA_REUSE:-0} == 1 ]]; then
    health_ok || { echo "MA_REUSE=1 但 $AGENT 的收集器未回應" >&2; return 1; }
  else
    "$ENV_DIR/up.sh"
  fi
  AT_CLK0=$(clock_pair)
}

# at_prereq <tcNN>：接續鏈的前一支 TC 尚未跑過時（MA_REUSE≠1）先跑它並保留環境，產出放 MA_OUT/<tcNN>；其 FAIL 不中止本支
at_prereq() {
  [[ ${MA_REUSE:-0} == 1 ]] && return 0
  MA_KEEP=1 MA_OUT=$MA_OUT/$1 "$AT_DIR/$1.sh" || echo "  -- 前置 $1 rc=$?，接續執行"
  export MA_REUSE=1
}

# clock_pair：容器內「牆鐘秒 開機以來秒」；兩次差值不一致表示 docker VM 被凍結後校時，格點時序判定不可採
clock_pair() { dx sh -c 'echo "$(date +%s) $(cut -d" " -f1 /proc/uptime)"'; }
clock_drift() { awk -v a="$AT_CLK0" -v b="$(clock_pair)" 'BEGIN {split(a, x, " "); split(b, y, " "); d = (y[1] - x[1]) - (y[2] - x[2]); printf "%d", d < 0 ? -d : d}'; }

at_end() {
  local rc=$1
  set +e
  local drift="" tag=""
  [[ -z ${AT_CLK0:-} ]] || drift=$(clock_drift)
  # 牆鐘與開機時間差超過 5 秒即標記；判定照常輸出，但結果不可採、需重跑
  if [[ -n $drift ]] && ((drift > 5)); then tag=" [clock_jump=${drift}s：牆鐘跳動，時序判定不可採]"; fi
  tester cat /home/tester/out.jsonl > "$MA_OUT/out.jsonl" 2>/dev/null
  dx cat /var/log/monitor-agent/agent.log > "$MA_OUT/agent.log" 2>/dev/null
  dx sh -c 'cat /tmp/psmon*.log' > "$MA_OUT/psmon.log" 2>/dev/null
  HEALTH > "$MA_OUT/health-final.json" 2>/dev/null
  [[ ${MA_KEEP:-0} == 1 ]] || "$ENV_DIR/down.sh"
  if ((rc != 0 && AT_FAILS == 0)); then
    echo "RESULT $AT_TC ABORT (rc=$rc, 判定 $AT_PASSES PASS 後中止)$tag"
    exit 1
  fi
  if ((AT_FAILS > 0)); then
    echo "RESULT $AT_TC FAIL ($AT_PASSES PASS, $AT_FAILS FAIL)$tag"
    exit 1
  fi
  echo "RESULT $AT_TC PASS ($AT_PASSES PASS)$tag"
  exit 0
}

# ---- 容器操作 ----

dx() { docker exec "$AGENT" "$@"; }
dxi() { docker exec -i "$AGENT" "$@"; }
# 非 root 測試客戶端（uid 2000），持有 agent.crt、api-token、fingerprint
tester() { docker exec -u tester "$AGENT" "$@"; }

# put_file <容器路徑> <擁有者> <權限>：stdin 寫成檔案
put_file() { dxi sh -c 'cat > "$1" && chown "$2" "$1" && chmod "$3" "$1"' _ "$@"; }

# set_config [容器內項目檔]：base.toml＋項目（檔案或 stdin）原子換成主設定，root 0644
set_config() {
  local src=${1:--}
  dxi sh -c 'cat /etc/monitor-agent/base.toml "$1" > "$2.new" && chown root:root "$2.new" && chmod 0644 "$2.new" && mv -f "$2.new" "$2"' \
    _ "$src" "$CONF"
}

# agent_start [run 旗標...]：以收集器帳號前景執行 run（docker exec -d），PID 記在 /run/monitor-agent/main.pid；等 API 可回應
agent_start() {
  docker exec -d -u monitor-agent "$AGENT" sh -c \
    'echo $$ > /run/monitor-agent/main.pid; exec monitor-agent run --config /etc/monitor-agent/agent.toml "$@" 2>>/var/log/monitor-agent/agent.log' \
    _ "$@"
  wait_until 60 health_ok || { echo "collector did not start" >&2; dx tail -20 /var/log/monitor-agent/agent.log >&2; return 1; }
}
agent_pid() { dx cat /run/monitor-agent/main.pid; }
# agent_stop：對主程序送 SIGTERM，等它結束（期限 30 秒）
agent_stop() {
  local pid; pid=$(agent_pid)
  dx kill -TERM "$pid"
  gone() { ! dx kill -0 "$pid" 2>/dev/null; }
  wait_until 30 gone || { echo "collector $pid did not exit" >&2; return 1; }
}
health_ok() { HEALTH | jq -e .agent_id >/dev/null 2>&1; }
now_ms() { dx date +%s%3N; }

# psmon_start <ERE> <名稱>：容器內背景跑 T01-TH03，輸出 /tmp/psmon-<名稱>.log
psmon_start() { docker exec -d "$AGENT" /opt/ma-test/tools/psmon.sh "$1" "/tmp/psmon-$2.log"; }
psmon_stop() { dx pkill -f /opt/ma-test/tools/psmon.sh || true; }
psmon_log() { dx cat "/tmp/psmon-$1.log"; }

# ---- T01-TEN01 共用指令 ----

PULL() {
  tester sh -c 'monitor-agent-pull --url "$1" --token-file ~/api-token --fingerprint "$(cat ~/fingerprint)" >> ~/out.jsonl' _ "$URL" \
    2>>"$MA_OUT/pull.log"
}
HEALTH() { tester sh -c 'curl -s --cacert ~/agent.crt -H "Authorization: Bearer $(cat ~/api-token)" "$1/v1/health"' _ "$URL"; }
BATCH() { tester sh -c 'curl -s --cacert ~/agent.crt -H "Authorization: Bearer $(cat ~/api-token)" "$1/v1/batch"' _ "$URL"; }
ACK() {
  tester sh -c 'curl -s --cacert ~/agent.crt -H "Authorization: Bearer $(cat ~/api-token)" -H "Content-Type: application/json" \
    -X POST -d "{\"stream_epoch\":\"$2\",\"upto_seq\":$3}" "$1/v1/ack"' _ "$URL" "$1" "$2"
}
HUP() { dx kill -HUP "$(agent_pid)"; }

# ---- T01-TH05 計數代理 ----

PROXY_URL=https://agent:9852
# proxy_start：在收集器容器內以測試憑證起 TH05 於 9852，轉發到收集器 API；請求紀錄寫 /tmp/countproxy.log
proxy_start() {
  docker exec -d "$AGENT" python3 /opt/ma-test/tools/countproxy/countproxy.py 9852 /share/tdat01/agent.crt /share/tdat01/agent.key \
    "$URL" /share/tdat01/agent.crt /tmp/countproxy.log
  local URL=$PROXY_URL; wait_until 30 health_ok
}
proxy_lines() { dx sh -c 'wc -l < /tmp/countproxy.log 2>/dev/null || echo 0'; }
# proxy_since <行數>：代理紀錄第 n 行之後的請求（JSON Lines）
proxy_since() { dx sh -c 'tail -n +$(($1 + 1)) /tmp/countproxy.log' _ "$1"; }
# PULL_PROXY <stdout 目標>：經 TH05 跑一輪 PULL，stdout 附加到容器內目標檔；印「exit code 與 stderr 末行（摘要或錯誤）」
PULL_PROXY() {
  tester sh -c 'monitor-agent-pull --url "$1" --token-file ~/api-token --fingerprint "$(cat ~/fingerprint)" >> "$2" 2>/tmp/pull.err; echo "$? $(tail -1 /tmp/pull.err)"' \
    _ "$PROXY_URL" "$1"
}

# ---- 輪詢與判定 ----

# mono：本機開機以來秒數；docker VM 凍結時不前進，期限不會因牆鐘跳動一次耗盡
mono() { cut -d. -f1 /proc/uptime; }

# wait_until <期限秒> <指令...>：每 MA_POLL（預設 5）秒重試到成立；期限以 mono 計，到期回 1
wait_until() {
  local end=$(($(mono) + $1)); shift
  until "$@"; do
    (($(mono) < end)) || return 1
    sleep "${MA_POLL:-5}"
  done
}

# align_sec <s>：睡到容器牆鐘下一個「分鐘內第 s 秒」；已在 [s, s+10) 內則不睡。用來避開格點前後的寫入
align_sec() {
  local d=$((($1 - $(dx date +%s) % 60 + 60) % 60))
  ((d > 50)) && d=0
  sleep "$d"
}

# pull_sync：執行一次 PULL 並把累積的 out.jsonl 複製到 MA_OUT 供判定
pull_sync() { PULL; tester cat /home/tester/out.jsonl > "$MA_OUT/out.jsonl"; }

# rq [jq 參數...] <filter>：對 out.jsonl 全部紀錄行套 filter；每列 {kind, record, definition:{def_version, item_id, definition}}
rq() {
  local filter=${*: -1}
  jq -c -s "${@:1:$#-1}" "$JQ_DEFS [.[] | select(.kind == \"record\")] | $filter" "$MA_OUT/out.jsonl"
}

# judge <EXP 標號與描述> <true|false> <依據>
judge() {
  if [[ $2 == true ]]; then
    AT_PASSES=$((AT_PASSES + 1)); echo "PASS $AT_TC $1 | $3"
  else
    AT_FAILS=$((AT_FAILS + 1)); echo "FAIL $AT_TC $1 | $3"
  fi
}
note() { echo "  -- $*"; }

# ---- T04-TH01 轉送上游 ----

# 上游容器 <前綴>-up 以網路別名 up-a.test、up-b.test、alias-a.test 提供：up-a.test:8443（HTTPS，憑證 SAN 只有 up-a.test）、
# up-b.test:8444（HTTPS）、up-a.test:8080（HTTP，與 8443 同屬上游 a）；請求紀錄 /share/relay/requests.jsonl
RELAY_URL=https://localhost:9851
UP_LOG=/share/relay/requests.jsonl
# relay_up：產上游憑證與轉送 token（收集器 secrets/relay-token、tester ~/relay-token），起上游容器並等它可連
relay_up() {
  dx sh -c 'set -e; d=/share/relay; install -d -m 0755 $d; : > $d/requests.jsonl; chmod 0666 $d/requests.jsonl
    for n in a b; do
      openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 30 -subj "/CN=up-$n.test" \
        -addext "subjectAltName=DNS:up-$n.test" -keyout $d/up-$n.key -out $d/up-$n.crt 2>/dev/null
      install -m 0644 -o root -g root $d/up-$n.crt /etc/monitor-agent/tls/up-$n.pem
    done
    openssl rand -hex 32 > /etc/monitor-agent/secrets/relay-token
    chown monitor-agent:monitor-agent /etc/monitor-agent/secrets/relay-token && chmod 0600 /etc/monitor-agent/secrets/relay-token
    install -m 0600 -o tester -g tester /etc/monitor-agent/secrets/relay-token /home/tester/relay-token'
  docker run -d --label "ma.env=$MA_ENV" --name "$MA_ENV-up" --hostname up --network "$MA_ENV-net" \
    --network-alias up-a.test --network-alias up-b.test --network-alias alias-a.test -v "$MA_ENV-share:/share" "$MA_ENV-img" \
    python3 /opt/ma-test/env/relayup.py "$UP_LOG" a:8443:/share/relay/up-a.crt:/share/relay/up-a.key \
    b:8444:/share/relay/up-b.crt:/share/relay/up-b.key a:8080 >/dev/null
  up_ready() { dx sh -c 'curl -s -o /dev/null --cacert /etc/monitor-agent/tls/up-b.pem https://up-b.test:8444/ready'; }
  wait_until 30 up_ready || { echo "relay upstream did not start" >&2; return 1; }
  dx sh -c ": > $UP_LOG"
  RT=$(tester cat /home/tester/relay-token) AT=$(tester cat /home/tester/api-token)
}

# relay_conf <allow_cidrs TOML> <a 的 url> [a 的 ca_file]：轉送區段，b → https://up-b.test:8444（ca_file 給齊）
relay_conf() {
  printf '\n[relay]\nenabled = true\nallow_cidrs = %s\ntoken_file = "secrets/relay-token"\n' "$1"
  printf '\n[[relay.target]]\ntag = "a"\nurl = "%s"\n' "$2"
  [[ -z ${3:-} ]] || printf 'ca_file = "%s"\n' "$3"
  printf '\n[[relay.target]]\ntag = "b"\nurl = "https://up-b.test:8444"\nca_file = "tls/up-b.pem"\n'
}
RELAY_ALLOW='["127.0.0.1/32", "::1/128"]'
RELAY_A=(https://up-a.test:8443/base tls/up-a.pem)

# rcall <路徑> [curl 參數...]：tester 經收集器 API 呼叫，印「HTTP 狀態 錯誤代碼」（非封套為 -）；body 留在容器 /tmp/rbody
rcall() {
  tester sh -c 'p=$1; shift; c=$(curl -s -o /tmp/rbody -D /tmp/rhdr -w "%{http_code}" --cacert ~/agent.crt "$@" "https://localhost:9851$p")
    e=$(jq -r ".error.code // \"-\"" /tmp/rbody 2>/dev/null) || e=-; echo "$c ${e:--}"' _ "$@"
}
# 轉送 token 與 API token 的 curl 標頭參數
PA() { echo "Proxy-Authorization: Bearer $RT"; }
AA() { echo "Authorization: Bearer $AT"; }
up_count() { dx sh -c "wc -l < $UP_LOG"; }
# up_since <行數>：上游紀錄第 n 行之後的請求（JSON Lines）
up_since() { dx sh -c 'tail -n +$(($1 + 1)) "$2"' _ "$1" "$UP_LOG"; }
