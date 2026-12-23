#!/bin/sh
# 用法：hashenv.sh [變數名，預設 SECRET]；輸出該環境變數值的 SHA-256（text），不輸出值本身
name=${1:-SECRET}
eval "v=\${$name-}"
[ -n "$v" ] || { echo "env $name not set" >&2; exit 3; }
printf '%s' "$v" | sha256sum | cut -d' ' -f1
