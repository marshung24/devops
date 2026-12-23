#!/bin/sh
# 執行失敗：stderr 印 boom 後 exit 2，預期 nonzero_exit 且摘要含 boom
echo boom >&2
exit 2
