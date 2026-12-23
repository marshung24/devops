#!/usr/bin/env bash
# 建置三平台執行檔到 dist/<os>-<arch>/；需 docker（BuildKit），宿主不需 Go。
# 用法：services/monitor-agent/build.sh（可在任意目錄執行）
set -euo pipefail
cd "$(dirname "$0")"

# 版本取自 VERSION；commit 取本目錄所在 repo，本目錄有未提交變更時加 -dirty
version=$(cat VERSION)
commit=$(git rev-parse --short HEAD)
[[ -z "$(git status --porcelain -- .)" ]] || commit+="-dirty"

docker build --build-arg VERSION="$version" --build-arg COMMIT="$commit" \
  --target artifact --output type=local,dest=dist .
