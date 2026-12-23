#!/bin/sh
# 對自身送 SIGTERM，預期 nonzero_exit 且摘要註明 SIGTERM
kill -TERM $$
sleep 5
echo 1
