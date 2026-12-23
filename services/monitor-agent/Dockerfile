# 三平台純 Go 靜態建置；由 build.sh 以 --target artifact --output 匯出到 dist/
FROM golang:1.27.4 AS build
WORKDIR /src
COPY . .
ARG VERSION
ARG COMMIT
# 平台清冊只此三種；./cmd/... 一次產出兩支執行檔到 /out/<os>-<arch>/
RUN set -eu; \
    for target in linux/amd64 linux/arm64 darwin/arm64; do \
      os=${target%/*}; arch=${target#*/}; \
      CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath \
        -ldflags "-s -w -X main.version=${VERSION} -X main.commit=${COMMIT}" \
        -o /out/$os-$arch/ ./cmd/...; \
    done

# 只放產物，匯出後即 dist/<os>-<arch>/<執行檔>
FROM scratch AS artifact
COPY --from=build /out/ /
