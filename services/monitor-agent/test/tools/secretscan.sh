#!/bin/sh
# T01-TH06 機密掃描：以 grep -F 在目標檔中找各 secret 檔的內容，回報命中次數。
# 用法：secretscan.sh <secret 檔>... -- <目標檔>...
# 比對字串：secret 檔的每個非空行（PEM 的 BEGIN／END 標頭行除外，那不是機密內容）。
# 輸出每行：<secret 檔> <目標檔> <命中次數>；最後一行 total=<總數>。總數 0 時 exit 0，否則 exit 1。
set -eu
secrets=""
while [ $# -gt 0 ] && [ "$1" != "--" ]; do secrets="$secrets $1"; shift; done
[ "${1:-}" = "--" ] && [ $# -ge 2 ] || { echo "usage: secretscan.sh <secret>... -- <target>..." >&2; exit 2; }
shift
pat=$(mktemp); trap 'rm -f "$pat"' EXIT
total=0
for s in $secrets; do
  grep -v -e '^-----BEGIN ' -e '^-----END ' "$s" | sed 's/\r$//' | grep -v '^$' > "$pat" || true
  for t in "$@"; do
    n=0
    [ -s "$pat" ] && n=$(grep -F -o -f "$pat" "$t" | wc -l)
    echo "$s $t $n"
    total=$((total + n))
  done
done
echo "total=$total"
[ "$total" -eq 0 ]
