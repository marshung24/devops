#!/usr/bin/env bash
# T04-TC02：預設關閉，啟用也不開新埠（P04-AC02）
source "$(dirname "$0")/lib.sh"
at_begin T04-TC02 "預設關閉，啟用也不開新埠"
relay_up
# listening：收集器容器內 LISTEN 的 TCP 埠（排除 docker 內建 DNS 的 127.0.0.11）
listening() { dx ss -Hltn | awk '$4 !~ /^127\.0\.0\.11:/ {n = split($4, a, ":"); print a[n]}' | sort -u | tr '\n' ' '; }

# 步驟 1：無 [relay]
printf '' | set_config
agent_start
r1=$(rcall /v1/relay/a/x -H "$(AA)") r0=$(rcall /v1/nope -H "$(AA)")
judge "EXP1 未啟用時轉送路徑 404 not_found，與不存在的路徑相同" \
  "$([[ $r1 == "404 not_found" && $r1 == "$r0" ]] && echo true || echo false)" "relay=$r1 nope=$r0"
p1=$(listening)
judge "EXP1 只監聽 9851" "$([[ $p1 == "9851 " ]] && echo true || echo false)" "ports=$p1"

# 步驟 2：啟用後重啟
agent_stop
relay_conf "$RELAY_ALLOW" "${RELAY_A[@]}" | set_config
agent_start
r=$(rcall /v1/relay/a/x -H "$(PA)")
p2=$(listening)
judge "EXP2 啟用後仍只監聽 9851（轉送可用）" "$([[ $p2 == "9851 " && $r == "200 -" ]] && echo true || echo false)" "ports=$p2 relay=$r"
