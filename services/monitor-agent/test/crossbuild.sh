#!/usr/bin/env bash
# T01-TH08 跨平台測試執行檔：在 E-BLD 以 docker（golang:1.27.4）對各目標跑 go test -c，匯出到 dist/test/<os>-<arch>/。
# 用法：services/monitor-agent/test/crossbuild.sh [<os>/<arch> ...]（預設 linux/arm64 darwin/arm64；可在任意目錄執行）
# 產出：dist/test/<os>-<arch>/<套件相對路徑>/<套件名>.test，該套件有 testdata/ 時一併複製；
#   模組根另放測試以相對路徑讀的 README.md 與 config-example/。整個 <os>-<arch>/ 複製到實機後，
#   須 cd 進該套件目錄再執行，例：cd internal/plugin && ./plugin.test -test.v
# 不掛載宿主路徑：原始碼以 build context 傳入，產物以 --output 匯出。
set -euo pipefail
cd "$(dirname "$0")/.."

targets=${*:-linux/arm64 darwin/arm64}
rm -rf dist/test

# 只編有測試檔的套件（依目標平台判定）；實機沒有 cgo 工具鏈，一律 CGO_ENABLED=0，因此不含 -race
docker build --build-arg TARGETS="$targets" --output type=local,dest=dist/test -f - . <<'EOF'
FROM golang:1.27.4 AS build
WORKDIR /src
COPY . .
ARG TARGETS
RUN set -eu; \
    for t in $TARGETS; do \
      os=${t%/*}; arch=${t#*/}; \
      for dir in $(GOOS=$os GOARCH=$arch go list -f '{{if or .TestGoFiles .XTestGoFiles}}{{.Dir}}{{end}}' ./...); do \
        rel=${dir#/src/}; out=/out/$os-$arch/$rel; mkdir -p "$out"; \
        CGO_ENABLED=0 GOOS=$os GOARCH=$arch go test -c -o "$out/$(basename "$rel").test" "./$rel"; \
        if [ -d "$dir/testdata" ]; then cp -R "$dir/testdata" "$out/"; fi; \
      done; \
      cp -R README.md config-example "/out/$os-$arch/"; \
    done

FROM scratch
COPY --from=build /out/ /
EOF
find dist/test -name '*.test' | sort
