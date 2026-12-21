#!/bin/sh
# T01-TH03 程序取樣器：每秒記一行符合樣式的程序數、執行帳號與父程序。於收集器容器內以 root 背景執行。
# 用法：psmon.sh <ERE 樣式> <輸出檔>；以 kill 結束
# 輸出每行：<epoch 秒> <程序數> <帳號>/<pid>/<ppid> ...（程序數 0 時只有前兩欄）
set -u
pat=$1 out=$2
while :; do
  # 比對 args 欄；排除取樣器自己（ps、awk 與本 script 的參數也含樣式）
  ps -eo pid=,ppid=,user:32=,args= | awk -v pat="$pat" -v ts="$(date +%s)" '
    { args = $0; sub(/^ *[0-9]+ +[0-9]+ +[^ ]+ +/, "", args) }
    args ~ pat && args !~ /^(ps|awk) / && args !~ /psmon\.sh/ { n++; s = s " " $3 "/" $1 "/" $2 }
    END { print ts, n + 0 s }' >> "$out"
  sleep 1
done
