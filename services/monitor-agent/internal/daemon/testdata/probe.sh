#!/bin/sh
# 用法：probe.sh <模式> [參數...]；依模式產生 D01-IF07 執行情境
case "$1" in
  env)    # 印出環境、工作目錄、stdin 與參數
    env | sort
    echo "PWD_IS=$(pwd)"
    echo "STDIN=$(cat)"
    shift; echo "ARGS=$*" ;;
  big)    # stdout 超過 64 KiB 後卡住，應被超限終止而非等到逾時
    head -c 70000 /dev/zero
    sleep 30 ;;
  exact)  # stdout 恰為 64 KiB，不算超限
    head -c 65536 /dev/zero ;;
  fail)   # 寫 stderr 並以 3 結束
    echo "boom" >&2
    exit 3 ;;
  signal) # 被 SIGTERM 終止
    kill -TERM $$
    sleep 5 ;;
esac
