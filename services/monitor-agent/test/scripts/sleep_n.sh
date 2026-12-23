#!/bin/sh
# 用法：sleep_n.sh <秒>；睡滿後輸出 number 1，用於逾時、上一輪未結束與並行上限
sleep "${1:?usage: sleep_n.sh <seconds>}"
echo 1
