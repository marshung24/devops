#!/usr/bin/env bash
# T01-TH02 E-CTR 拆除：只刪 label ma.env=<前綴> 的容器、網路、volume 與映像，不碰其他資源。
# 用法：MA_ENV=<前綴> test/env/down.sh
set -uo pipefail
MA_ENV=${MA_ENV:-ma-at}
f=(--filter "label=ma.env=$MA_ENV")
c=$(docker ps -aq "${f[@]}"); [[ -z $c ]] || docker rm -f $c >/dev/null
n=$(docker network ls -q "${f[@]}"); [[ -z $n ]] || docker network rm $n >/dev/null
v=$(docker volume ls -q "${f[@]}"); [[ -z $v ]] || docker volume rm $v >/dev/null
i=$(docker images -q "${f[@]}" | sort -u); [[ -z $i ]] || docker rmi -f $i >/dev/null
echo "E-CTR $MA_ENV down"
