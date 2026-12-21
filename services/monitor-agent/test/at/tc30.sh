#!/usr/bin/env bash
# T01-TC30：API 監聽 port 已被占用時 run 以 exit 1 結束、從未派工且不搶占（D01-WI01／D01-IF15；資料 T01-TDAT01）
# 容器無 sudo 與 ss：以 docker exec -u monitor-agent 代 sudo；以 /proc/net/tcp*＋/proc/<pid>/fd 代 ss -ltnp，另以連線讀占用者標語交叉印證
source "$(dirname "$0")/lib.sh"
at_begin TC30 "API 監聽 port 已被占用時 run 以 exit 1 結束、從未派工且不搶占"

PORT=9851 BANNER=tc30-occupier
printf '\n[[item]]\nid = "c42"\ninterval_minutes = 1\nscript = "%s/const42.sh"\nvalue_type = "number"\nkind = "gauge"\nunit = "1"\n' "$SCRIPTS" | set_config

# 占用者：root 監聽所有位址的 api.listen port，每個連線回一行標語
docker exec -d "$AGENT" sh -c 'echo $$ > /tmp/occ.pid; exec python3 -c "
import socket, sys
s = socket.socket(); s.bind((\"0.0.0.0\", int(sys.argv[1]))); s.listen()
while True:
    c, _ = s.accept(); c.sendall(sys.argv[2].encode() + b\"\n\"); c.close()
" '"$PORT $BANNER"
banner() { dx bash -c "exec 3<>/dev/tcp/127.0.0.1/$PORT && head -1 <&3" 2>/dev/null; }
occ_up() { [[ $(banner) == "$BANNER" ]]; }
wait_until 30 occ_up || note "占用者 30 秒內未監聽"
occ=$(dx cat /tmp/occ.pid)
trap 'dx kill "$occ" 2>/dev/null; at_end $?' EXIT

set +e
s0=$(mono)
docker exec -u monitor-agent "$AGENT" timeout 30 monitor-agent run --config "$CONF" > /dev/null 2>"$MA_OUT/run-stderr.log"
rc=$?
el=$(($(mono) - s0))
set -e
judge "EXP1 run 30 秒內 exit 1 且 stderr 含監聽失敗原因" \
  "$([[ $rc == 1 ]] && grep -q 'api start failed' "$MA_OUT/run-stderr.log" && grep -qi 'address already in use' "$MA_OUT/run-stderr.log" && echo true || echo false)" \
  "exit=$rc（124 為逾時）耗時≈${el}s stderr=$(grep -i 'api\|listen' "$MA_OUT/run-stderr.log" | tail -2 | tr '\n' ' ')"

n=$(dx sh -c 'test -f /var/lib/monitor-agent/store.db && sqlite3 /var/lib/monitor-agent/store.db "SELECT count(*) FROM results" || echo "no-store.db"')
judge "EXP2 results 筆數為 0" "$([[ $n == 0 ]] && echo true || echo false)" "count=$n"

# 方法一：LISTEN 狀態（0A）且本地 port 相符的 socket inode → 持有它的 pid；方法二：連線讀到占用者標語
hex=$(printf '%04X' "$PORT")
holders=$(dx sh -c 'for i in $(awk -v p=":$1" '"'"'$4 == "0A" && toupper($2) ~ p"$" {print $10}'"'"' /proc/net/tcp /proc/net/tcp6 2>/dev/null); do
  for f in /proc/[0-9]*/fd/*; do [ "$(readlink "$f" 2>/dev/null)" = "socket:[$i]" ] && echo "${f#/proc/}" | cut -d/ -f1; done
done | sort -u | tr "\n" " "' _ "$hex")
b=$(banner || true)
judge "EXP3 port 仍由原程序監聽" "$([[ ${holders% } == "$occ" && $b == "$BANNER" ]] && echo true || echo false)" \
  "占用者 pid=$occ；LISTEN :$PORT 持有者=[${holders% }]；連線標語=$b"
