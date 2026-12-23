#!/bin/sh
# 用法：group.sh <pid 檔>；衍生兩個同群組的 sleep，把自己與子程序的 PID 寫入 pid 檔後等待
echo $$ > "$1"
sleep 60 &
echo $! >> "$1"
sleep 60 &
echo $! >> "$1"
wait
