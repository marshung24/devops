#!/usr/bin/env bash
# T01-TC12：Linux 缺 MemAvailable 時記憶體可用量與使用率記為不支援（P01-AC07；資料 T01-TDAT05 meminfo-no-available）
# 假 meminfo 由 repo 檔經 docker exec 寫進容器，再於容器內 mount --bind 蓋到 /proc/meminfo；不掛載宿主路徑
source "$(dirname "$0")/lib.sh"
export MA_PRIVILEGED=1
at_begin TC12 "缺 MemAvailable 時可用量與使用率記為不支援"

# 假 meminfo：無 MemAvailable 列，MemTotal 2048000 kB
put_file /opt/ma-test/meminfo-no-available root:root 0644 < "$AT_DIR/../../internal/plugin/testdata/meminfo-no-available"
dx mount --bind /opt/ma-test/meminfo-no-available /proc/meminfo
umount_meminfo() { dx umount /proc/meminfo; }
has_avail=$(dx grep -c MemAvailable /proc/meminfo || true)
note "bind 後 /proc/meminfo：$(dx head -1 /proc/meminfo)，MemAvailable 列數=$has_avail"

for c in mem_total_bytes mem_available_bytes mem_used_percent; do
  printf '\n[[item]]\nid = "%s"\ninterval_minutes = 1\nmodule = "os"\ncapability = "%s"\n' "$c" "$c"
done | set_config
agent_start

three_seen() { pull_sync; rq '[.[].record.item_id] | unique | length == 3' | grep -q true; }
wait_until 120 three_seen || note "2 分鐘內三個項目未都有紀錄"
umount_meminfo || note "umount /proc/meminfo 失敗"

sel() { rq --arg i "$1" "[.[] | select(.record.item_id == \$i) | .record] | $2"; }
for c in mem_available_bytes mem_used_percent; do
  judge "EXP1 $c 為 unsupported、value null、error_summary 非空" \
    "$(sel "$c" 'length > 0 and all(.status == "unsupported" and .value == null and ((.error_summary // "") | length > 0))')" \
    "$(sel "$c" 'map({status, value, error_summary})')"
done
judge "EXP2 mem_total_bytes 為 success、value 2097152000" "$(sel mem_total_bytes 'length > 0 and all(.status == "success" and .value == "2097152000")')" \
  "$(sel mem_total_bytes 'map({status, value})')"
