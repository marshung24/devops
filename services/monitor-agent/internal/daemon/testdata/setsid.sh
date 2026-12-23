#!/bin/sh
# 用法：setsid.sh <pid 檔>；以 setsid 衍生抓住 stdout 的 sleep 30，把其 PID 寫入 pid 檔後 exit 0
setsid sleep 30 &
echo $! > "$1"
exit 0
