#!/usr/bin/env bash
# T01-TC12：Linux 缺 MemAvailable 時 os.memory 的可用量與使用率欄記為不支援、其餘欄有值（P01-AC07、P03-AC02；資料 T01-TDAT05 meminfo-no-available）
# 假 meminfo 由 repo 檔經 docker exec 寫進容器，再於容器內 mount --bind 蓋到 /proc/meminfo；不掛載宿主路徑
source "$(dirname "$0")/lib.sh"
export MA_PRIVILEGED=1
at_begin TC12 "缺 MemAvailable 時可用量與使用率記為不支援"

# 假 meminfo：無 MemAvailable 列，MemTotal 2048000 kB；舊核心仍有 swap 列，補上
{ cat "$AT_DIR/../../internal/plugin/testdata/meminfo-no-available"; printf 'SwapTotal:        2048 kB\nSwapFree:         1024 kB\n'; } |
  put_file /opt/ma-test/meminfo-no-available root:root 0644
dx mount --bind /opt/ma-test/meminfo-no-available /proc/meminfo
umount_meminfo() { dx umount /proc/meminfo; }
has_avail=$(dx grep -c MemAvailable /proc/meminfo || true)
note "bind 後 /proc/meminfo：$(dx head -1 /proc/meminfo)，MemAvailable 列數=$has_avail"

printf '\n[[item]]\nid = "mem"\ninterval_minutes = 1\nmodule = "os"\ncapability = "memory"\n' | set_config
agent_start

seen() { pull_sync; rq '[.[].record.item_id] | unique == ["mem"]' | grep -q true; }
wait_until 120 seen || note "2 分鐘內 mem 未有紀錄"
umount_meminfo || note "umount /proc/meminfo 失敗"

sel() { rq "[.[] | select(.record.item_id == \"mem\") | .record] | $1"; }
judge "EXP1 紀錄為 partial；available_bytes、used_percent 為 unsupported、無值、摘要非空" \
  "$(sel 'length > 0 and all(.status == "partial" and .error_summary == null and all(.values.available_bytes, .values.used_percent;
    .status == "unsupported" and .value == null and ((.summary // "") | length > 0)))')" "$(sel 'map({status, values})')"
judge "EXP2 total_bytes 為 success、值 2097152000，swap 兩欄有值" \
  "$(sel 'length > 0 and all(fv("total_bytes") == "2097152000" and fv("swap_total_bytes") == "2097152" and fv("swap_free_bytes") == "1048576")')" \
  "$(sel 'map(.values | map_values(.value))')"
