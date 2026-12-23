#!/usr/bin/env bash
# T01-TC19：換成暫存格式 v3 的測試執行檔後，升級前未 ACK 的資料仍可取回且身分不變（P01-AC12；資料 T01-TDAT01；D01-FL26）
source "$(dirname "$0")/lib.sh"
at_begin TC19 "換成暫存格式 v3 的測試執行檔後，未 ACK 資料仍可取回且身分不變"
ST=/var/lib/monitor-agent V3=$MA_OUT/v3bin

# PRE（E-BLD）：以 -tags storetest_v3 建 linux/amd64 測試用執行檔，匯出到 MA_OUT（不進 dist/）
rm -rf "$V3"
docker build -q --output "type=local,dest=$V3" -f - "$AT_DIR/../.." >/dev/null <<'DOCKERFILE'
FROM golang:1.27.4 AS build
WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -tags storetest_v3 -o /out/monitor-agent ./cmd/monitor-agent
FROM scratch
COPY --from=build /out/monitor-agent /
DOCKERFILE

printf '\n[[item]]\nid = "uptime"\ninterval_minutes = 1\nmodule = "os"\ncapability = "uptime_seconds"\n' | set_config
agent_start

# PRE：正式執行檔運行 5 分鐘不取值，BATCH 存 before.json
note "正式執行檔運行 5 分鐘不取值"
sleep 300
BATCH > "$MA_OUT/before.json"
N=$(jq '.records | length' "$MA_OUT/before.json")
note "N=$N user_version(正式)=$(dx sqlite3 $ST/store.db 'PRAGMA user_version')"

# 步驟 1：停止、換成測試用執行檔、啟動，BATCH 存 after.json
agent_stop
docker cp "$V3/monitor-agent" "$AGENT:/usr/local/bin/monitor-agent"
dx chmod 0755 /usr/local/bin/monitor-agent
agent_start
BATCH > "$MA_OUT/after.json"

# 步驟 2：停止，讀 user_version
agent_stop
uv=$(dx sqlite3 $ST/store.db 'PRAGMA user_version')
rm -rf "$V3"

key='[.records[] | {agent_id, stream_epoch, seq, observed_at, values}]'
ok=$(jq -s --argjson n "$N" "map($key) as [\$a, \$b] | \$n > 0 and (\$b | length) >= \$n and \$a == \$b[:\$n]" \
  "$MA_OUT/before.json" "$MA_OUT/after.json")
judge "EXP1 after 前 N 筆身分、observed_at、values 與 before 相同" "$ok" \
  "N=$N after=$(jq '.records | length' "$MA_OUT/after.json") epoch=$(jq -s -c 'map(.stream_epoch)' "$MA_OUT/before.json" "$MA_OUT/after.json")"
judge "EXP2 user_version 為 3" "$([[ $uv == 3 ]] && echo true || echo false)" "user_version=$uv"
