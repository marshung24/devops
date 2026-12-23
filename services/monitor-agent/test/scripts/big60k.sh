#!/bin/sh
# 輸出約 60 KiB 的 text（低於 64 KiB 上限），用於大筆結果與容量測項
head -c 61440 /dev/zero | tr '\0' 'x'
echo
