#!/bin/sh
# OS 比對腳本：在受測主機的整分鐘格點執行能力目錄〈比對基準〉的系統指令並記讀取時刻，
# 再只挑窗口對齊的樣本與 PULL 結果逐欄比對容差。Linux 與 macOS 共用；只用 POSIX sh、awk 與兩平台內建指令（不需 jq、GNU 工具）。
#
# 用法：
#   oscompare.sh items <介面> [<裝置>]          印出比對用的 [[item]]，週期 1 分，id 為 osc.<能力>。兩平台都有 cpu_usage、memory、
#                                               filesystem（/）、load、uptime_seconds、net_stats；Linux 須給 <裝置>，另加 cpu_stats、
#                                               file_handles、cpu_count、os_release、uname、net_info、block_stats、process.counts、
#                                               process.max 與 /etc/passwd 的 file.sha256
#   oscompare.sh sample <輸出目錄> <介面> [<裝置>] [-- <重啟指令...>]
#                                               在秒數 5～45 間執行重啟指令（可省略），之後取 ROUNDS（預設 4）個格點；Linux 須給 <裝置>
#   oscompare.sh compare <輸出目錄> <out.jsonl>  只看 observed_at ≥ 重啟前時刻的 osc.* 紀錄，逐欄比對並判 EXP1～EXP5
#
# sample 的輸出目錄：
#   t0          重啟前一刻的 epoch 毫秒
#   samples.txt 每次讀取一行：<類別> <讀取時刻 ms> <值...>（類別與欄位見 parse_*、read_edge、read_inst2 註解）
#   raw/        每次讀取的指令原始輸出，檔名 <讀取時刻 ms>-<類別>.txt，供報告佐證
# 格點時序：G−1 s 讀 net 前值（Linux 另讀 counter 與動態值前值）；G 讀瞬時類並在背景啟動 N＝60 的 cpu 兩次取樣
# （窗口 G～G+60 s，對下一輪紀錄）；G+3 s 讀 net 後值（Linux 另讀後值）。
# compare 的 exit：0 全數 PASS；1 有 FAIL（含本平台應有的能力完全沒有紀錄）；2 無 FAIL 但有欄位沒有任何對齊樣本或能力未滿 3 輪（重跑 sample 或再 PULL）；3 用法或輸入錯誤。
set -eu

ROUNDS=${ROUNDS:-4}
CPU_N=60
OS=$(uname -s)

die() { echo "oscompare: $*" >&2; exit 3; }

# now_ms：epoch 毫秒；GNU date 支援 %N，macOS 改用內建 perl，都沒有時退回秒精度
now_ms() {
  t=$(date +%s%3N 2>/dev/null || true)
  case $t in
    *[!0-9]* | '') t=$(perl -MTime::HiRes=time -e 'printf("%d\n", time * 1000)' 2>/dev/null || echo "$(date +%s)000") ;;
  esac
  echo "$t"
}

# sleep_until <epoch ms>：睡到該時刻；兩平台的 sleep 都接受小數秒
sleep_until() {
  d=$(($1 - $(now_ms)))
  [ "$d" -le 0 ] || sleep "$(awk -v d="$d" 'BEGIN { printf "%.3f", d / 1000 }')"
}

# ---- 主機量讀取與解析：每個 parse_* 讀 stdin 的指令輸出，印出 samples.txt 該類別的值欄 ----

# mem：<總量 bytes> <可用 bytes>。Linux free -b 的 total、available；macOS 總量另取 sysctl hw.memsize（見 read_instant）
parse_mem_linux() { awk '$1 == "Mem:" { print $2, $7 }'; }
# macOS vm_stat：(free＋speculative＋inactive) 頁 × page size
parse_vmstat_mac() {
  awk '/page size of/ { for (i = 1; i <= NF; i++) if ($i == "of") ps = $(i + 1) }
    /^Pages (free|speculative|inactive):/ { v = $NF; sub(/\.$/, "", v); n += v }
    END { printf "%.0f\n", n * ps }'
}
# disk：<總量 KiB> <可用 KiB> <Use%>；df -kP 兩平台同欄位（1024-blocks Used Available Capacity）
parse_disk() { awk 'NR == 2 { sub(/%/, "", $5); print $2, $4, $5 }'; }
# load：<1m> <5m> <15m>；Linux /proc/loadavg，macOS sysctl vm.loadavg 外有大括號
parse_load() { tr -d '{}' | awk '{ print $1, $2, $3 }'; }
# net：<rx_bytes> <rx_packets> <rx_errors> <tx_bytes> <tx_packets> <tx_errors>
parse_net_linux() {
  awk -v ifc="$1" '{ sub(/:/, " ") } $1 == ifc { print $2, $3, $4, $10, $11, $12; exit }'
}
# macOS netstat -ibn 取 <Link#> 列；Address 欄可能為空，計數欄由行尾往回數（… Ipkts Ierrs Ibytes Opkts Oerrs Obytes Coll）
parse_net_mac() {
  awk -v ifc="$1" '$1 == ifc && $3 ~ /^<Link#/ { print $(NF-4), $(NF-6), $(NF-5), $(NF-1), $(NF-3), $(NF-2); exit }'
}
# cpu：<忙碌 %>。Linux vmstat 次列 100−id−wa（依表頭找欄）；macOS top 次份 user＋sys
parse_cpu_linux() {
  awk '$0 ~ / id / && $0 ~ / us / { for (i = 1; i <= NF; i++) { if ($i == "id") id = i; if ($i == "wa") wa = i }; next }
    id && $1 ~ /^[0-9]+$/ { last = 100 - $id - (wa ? $wa : 0) }
    END { print last }'
}
parse_cpu_mac() {
  awk '/^CPU usage:/ { u = $3; s = $5; sub(/%/, "", u); sub(/%/, "", s); last = u + s } END { print last }'
}

# record <類別> <讀取時刻> <原始輸出檔> <值>：寫一行 samples.txt
record() { echo "$1 $2 $4" >> "$OUT/samples.txt"; }

# run_raw <類別> <指令...>：記讀取時刻、存原始輸出；印出「時刻 原始檔」
run_raw() {
  c=$1; shift
  t=$(now_ms); f="$OUT/raw/$t-$c.txt"
  "$@" > "$f" 2>&1 || true
  echo "$t $f"
}

read_net() { # <類別 netb|neta>
  if [ "$OS" = Linux ]; then set -- "$1" "$(run_raw "$1" cat /proc/net/dev)"; p=parse_net_linux
  else set -- "$1" "$(run_raw "$1" netstat -ibn)"; p=parse_net_mac; fi
  record "$1" "${2%% *}" "${2#* }" "$($p "$IFACE" < "${2#* }")"
}

read_instant() {
  if [ "$OS" = Linux ]; then
    r=$(run_raw mem free -b); record mem "${r%% *}" "${r#* }" "$(parse_mem_linux < "${r#* }")"
  else
    r=$(run_raw mem sh -c 'sysctl -n hw.memsize; vm_stat')
    record mem "${r%% *}" "${r#* }" "$(head -1 "${r#* }") $(sed 1d "${r#* }" | parse_vmstat_mac)"
  fi
  r=$(run_raw disk df -kP /); record disk "${r%% *}" "${r#* }" "$(parse_disk < "${r#* }")"
  if [ "$OS" = Linux ]; then
    r=$(run_raw load cat /proc/loadavg); record load "${r%% *}" "${r#* }" "$(parse_load < "${r#* }")"
    r=$(run_raw uptime cat /proc/uptime); record uptime "${r%% *}" "${r#* }" "$(awk '{ print $1 }' "${r#* }")"
  else
    r=$(run_raw load sysctl -n vm.loadavg); record load "${r%% *}" "${r#* }" "$(parse_load < "${r#* }")"
    # 同源：現在時刻 − kern.boottime（{ sec = S, usec = U } …），以讀取時刻為現在
    r=$(run_raw uptime sysctl -n kern.boottime)
    record uptime "${r%% *}" "${r#* }" "$(tr -d ',' < "${r#* }" | awk -v t="${r%% *}" '{ printf "%.3f\n", t / 1000 - $4 - $7 / 1e6 }')"
  fi
}

# cpu_window：背景執行；記窗口起訖時刻（指令啟動前與結束後）與忙碌百分比
cpu_window() {
  t=$(now_ms); f="$OUT/raw/$t-cpu.txt"
  if [ "$OS" = Linux ]; then vmstat "$CPU_N" 2 > "$f" 2>&1 || true; v=$(parse_cpu_linux < "$f")
  else top -l 2 -s "$CPU_N" -n 0 > "$f" 2>&1 || true; v=$(parse_cpu_mac < "$f"); fi
  echo "cpu $t $(now_ms) $v" >> "$OUT/samples.txt"
}

# ---- Linux 細項讀取：kv（pre／post／inst 類，一行 key=value…）與 txt（每個文字值一行，key 與值以 tab 分隔）----

# read_edge <pre|post>：counter 與動態值，一行「類別 起 訖 key=value…」；counter 判定用 pre 的訖、post 的起
read_edge() {
  t=$(now_ms); f="$OUT/raw/$t-$1.txt"
  {
    echo "## stat"; awk '$1 == "cpu" || $1 == "ctxt"; $1 == "intr" { print $1, $2 }' /proc/stat
    echo "## blk"; cat "/sys/block/$DEV/stat"
    echo "## netdev"; grep -F "$IFACE:" /proc/net/dev
    echo "## filenr"; cat /proc/sys/fs/file-nr
    echo "## free"; free -b
    echo "## pcount"; ls -d /proc/[0-9]* 2>/dev/null | wc -l
    echo "## prun"; ps -eo stat= | grep -c "^R" || true
    echo "## dfi"; df -iP /
  } > "$f" 2>&1
  e=$(now_ms)
  echo "$1 $t $e $(awk -v ifc="$IFACE" -v modes="$CPU_MODES" '
    /^## / { s = $2; next }
    s == "stat" && $1 == "cpu" { n = split(modes, m, " "); for (i = 1; i < n; i++) { printf "ticks.%s=%s ", m[i], $(i + 1); if (i <= 8) tot += $(i + 1) }; printf "ticks.total=%.0f ", tot }
    s == "stat" && $1 == "intr" { printf "intr=%s ", $2 }
    s == "stat" && $1 == "ctxt" { printf "ctxt=%s ", $2 }
    s == "blk" { for (i = 1; i <= 11; i++) printf "blk%d=%s ", i, $i }
    s == "netdev" { sub(/:/, " "); if ($1 == ifc) printf "drop.rx=%s drop.tx=%s ", $5, $13 }
    s == "filenr" { printf "fdopen=%s ", $1 }
    s == "free" && $1 == "Swap:" { printf "swapfree=%s ", $4 }
    s == "pcount" { printf "pcount=%s ", $1 }
    s == "prun" { printf "prun=%s ", $1 }
    s == "dfi" && $1 != "Filesystem" { printf "ifree=%s ", $4 }
  ' "$f")" >> "$OUT/samples.txt"
}

# read_inst2：格點時刻的相等類與 ±1% 類；kv 一行 inst，文字值每個一行 txt
read_inst2() {
  t=$(now_ms); f="$OUT/raw/$t-inst.txt"
  {
    echo "## df"; df -B1 -P /
    echo "## dfi"; df -iP /
    echo "## filemax"; cat /proc/sys/fs/file-max
    echo "## free"; free -b
    echo "## ncpu"; getconf _NPROCESSORS_ONLN
    echo "## pidmax"; cat /proc/sys/kernel/pid_max
    echo "## ro"; findmnt -T / -no OPTIONS | tail -n 1
    echo "## speed"; cat "/sys/class/net/$IFACE/speed" 2>/dev/null || echo unsupported
    echo "## type"; cat "/sys/class/net/$IFACE/type"
  } > "$f" 2>&1
  echo "inst $t $(awk '
    /^## / { s = $2; next }
    s == "df" && $1 != "Filesystem" { printf "total=%s used=%s ", $2, $3 }
    s == "dfi" && $1 != "Filesystem" { printf "itotal=%s ", $2 }
    s == "filemax" { printf "fdmax=%s ", $1 }
    s == "free" && $1 == "Swap:" { printf "swaptotal=%s ", $2 }
    s == "ncpu" { printf "ncpu=%s ", $1 }
    s == "pidmax" { printf "pidmax=%s ", $1 }
    s == "ro" { split($1, o, ","); printf "ro=%s ", (o[1] == "ro" ? "true" : "false") }
    s == "speed" { printf "speed=%s ", ($1 ~ /^[0-9]+$/ ? $1 : "unsupported") }
    s == "type" { printf "type=%s ", $1 }
  ' "$f")" >> "$OUT/samples.txt"
  # 文字值：讀取時刻沿用 t，原始輸出也存進同一檔
  {
    printf 'txt %s operstate\t%s\n' "$t" "$(cat "/sys/class/net/$IFACE/operstate")"
    printf 'txt %s os_release\t%s\n' "$t" "$(. /etc/os-release && echo "$PRETTY_NAME")"
    printf 'txt %s uname\t%s\n' "$t" "$(uname -snrvm)"
    printf 'txt %s arch\t%s\n' "$t" "$(uname -m)"
    printf 'txt %s hostname\t%s\n' "$t" "$(uname -n)"
    printf 'txt %s sha\t%s\n' "$t" "$(sha256sum /etc/passwd | awk '{ print $1 }')"
  } | tee -a "$f" >> "$OUT/samples.txt"
}


CPU_MODES="user nice system idle iowait irq softirq steal guest guest_nice total"

# caps：<能力（module.capability，os 省略模組）> <參數種類 -|path|iface|device|file> <只限 Linux 0|1>
caps() {
  cat <<'EOF'
cpu_usage - 0
memory - 0
filesystem path 0
load - 0
uptime_seconds - 0
net_stats iface 0
cpu_stats - 1
file_handles - 1
cpu_count - 1
os_release - 1
uname - 1
net_info iface 1
block_stats device 1
process.counts - 1
process.max - 1
file.sha256 file 1
EOF
}

cmd_items() {
  [ $# -ge 1 ] && [ $# -le 2 ] || die "用法：items <介面> [<裝置>]"
  [ "$OS" != Linux ] || [ $# -eq 2 ] || die "Linux 須給 <裝置>"
  caps | while read -r cap kind lx; do
    [ "$lx" = 0 ] || [ "$OS" = Linux ] || continue
    case $cap in *.*) mod=${cap%%.*} c=${cap#*.} ;; *) mod=os c=$cap ;; esac
    printf '\n[[item]]\nid = "osc.%s"\ninterval_minutes = 1\nmodule = "%s"\ncapability = "%s"\n' "$cap" "$mod" "$c"
    case $kind in
      path) echo 'params = { path = "/" }' ;;
      iface) printf 'params = { interface = "%s" }\n' "$1" ;;
      device) printf 'params = { device = "%s" }\n' "$2" ;;
      file) echo 'params = { path = "/etc/passwd" }' ;;
    esac
  done
}

cmd_sample() {
  [ $# -ge 2 ] || die "用法：sample <輸出目錄> <介面> [<裝置>] [-- <重啟指令...>]"
  OUT=$1 IFACE=$2 DEV=; shift 2
  if [ $# -gt 0 ] && [ "$1" != -- ]; then DEV=$1; shift; fi
  [ "${1:-}" != -- ] || shift
  case $OS in
    Linux) [ -n "$DEV" ] || die "Linux 須給 <裝置>"; [ -r "/sys/block/$DEV/stat" ] || die "讀不到 /sys/block/$DEV/stat" ;;
    Darwin) [ -z "$DEV" ] || die "macOS 不給 <裝置>" ;;
    *) die "不支援的平台：$OS" ;;
  esac
  mkdir -p "$OUT/raw"; : > "$OUT/samples.txt"

  # 重啟避開格點前後，確保第一個格點前收集器已起來、前值讀得到
  while :; do s=$(($(date +%s) % 60)); [ "$s" -lt 5 ] || [ "$s" -gt 45 ] || break; sleep 1; done
  now_ms > "$OUT/t0"
  if [ $# -gt 0 ]; then echo "restart: $*"; "$@"; fi

  g=$(( ($(now_ms) / 60000 + 1) * 60000 ))
  [ $((g - $(now_ms))) -gt 2000 ] || g=$((g + 60000))
  # 讀取函式共用全域暫存變數（sh 無 local），輪次另用 round
  round=1
  while [ "$round" -le "$ROUNDS" ]; do
    sleep_until $((g - 1000)); read_net netb; [ -z "$DEV" ] || read_edge pre
    sleep_until "$g"; [ "$round" -ge "$ROUNDS" ] || cpu_window &
    read_instant; [ -z "$DEV" ] || read_inst2
    sleep_until $((g + 3000)); read_net neta; [ -z "$DEV" ] || read_edge post
    echo "round $round grid=$g done"
    g=$((g + 60000)) round=$((round + 1))
  done
  wait
  echo "samples: $OUT/samples.txt"
}

cmd_compare() {
  [ $# -eq 2 ] || die "用法：compare <輸出目錄> <out.jsonl>"
  [ -s "$1/samples.txt" ] && [ -s "$1/t0" ] || die "缺 $1/samples.txt 或 $1/t0，先跑 sample"
  [ -r "$2" ] || die "讀不到 $2"
  # Linux 沒有 MemAvailable 時 memory.available_bytes、used_percent 依目錄記 unsupported
  noavail=0
  [ "$OS" != Linux ] || grep -q '^MemAvailable:' /proc/meminfo || noavail=1
  # 本平台應出現的能力集合，同 items 產出的項目
  expect=$(caps | while read -r cap kind lx; do [ "$lx" = 0 ] || [ "$OS" = Linux ] || continue; printf '%s ' "$cap"; done)
  awk -v t0="$(cat "$1/t0")" -v noavail="$noavail" -v os="$OS" -v expect="$expect" -f /dev/stdin "$1/samples.txt" "$2" <<'AWK'
BEGIN {
  # 各能力的欄位與比對鍵；比對鍵決定 compareField 用哪個讀值與容差
  map("cpu_usage", "value:cpu_usage")
  map("uptime_seconds", "value:uptime_seconds")
  map("cpu_count", "value:cpu_count")
  map("os_release", "value:os_release")
  map("process.max", "value:process.max")
  map("file.sha256", "value:file.sha256")
  map("memory", "total_bytes:mem_total_bytes available_bytes:mem_available_bytes used_percent:mem_used_percent swap_total_bytes:swap_total_bytes swap_free_bytes:swap_free_bytes")
  map("filesystem", "total_bytes:disk_total_bytes free_bytes:disk_free_bytes used_bytes:disk_used_bytes used_percent:disk_used_percent inodes_total:disk_inodes_total inodes_free:disk_inodes_free readonly:disk_readonly")
  map("load", "load_1m:load_1m load_5m:load_5m load_15m:load_15m")
  map("net_stats", "rx_bytes:net_rx_bytes tx_bytes:net_tx_bytes rx_packets:net_rx_packets tx_packets:net_tx_packets rx_errors:net_rx_errors tx_errors:net_tx_errors rx_dropped:net_rx_dropped tx_dropped:net_tx_dropped")
  map("net_info", "operstate:net_operstate speed_mbps:net_speed_mbps type:net_type")
  map("block_stats", "reads:blk_reads writes:blk_writes read_bytes:blk_read_bytes write_bytes:blk_write_bytes read_time_ms:blk_read_time_ms write_time_ms:blk_write_time_ms io_time_ms:blk_io_time_ms weighted_io_time_ms:blk_weighted_io_time_ms")
  map("cpu_stats", "user:cpu_ticks.user nice:cpu_ticks.nice system:cpu_ticks.system idle:cpu_ticks.idle iowait:cpu_ticks.iowait irq:cpu_ticks.irq softirq:cpu_ticks.softirq steal:cpu_ticks.steal guest:cpu_ticks.guest guest_nice:cpu_ticks.guest_nice total:cpu_ticks.total interrupts:interrupts context_switches:context_switches")
  map("uname", "uname:uname arch:arch hostname:hostname")
  map("file_handles", "open:fd_open max:fd_max")
  map("process.counts", "count:proc_count running_count:proc_running_count")
  # 兩平台都比對的欄（首期比對基準）；macOS 上其餘欄為 ✘，只接受 unsupported
  split("cpu_usage mem_total_bytes mem_available_bytes mem_used_percent disk_total_bytes disk_free_bytes disk_used_percent load_1m load_5m load_15m uptime_seconds net_rx_bytes net_tx_bytes net_rx_packets net_tx_packets net_rx_errors net_tx_errors", bk, " ")
  for (k in bk) both[bk[k]] = 1
}
# map(能力, "欄:比對鍵 …")：登記欄位清單（F）與比對鍵（K）
function map(cap, spec,   n, a, i, kv) {
  n = split(spec, a, " "); F[cap] = ""
  for (i = 1; i <= n; i++) { split(a[i], kv, ":"); F[cap] = F[cap] (i > 1 ? " " : "") kv[1]; K[cap, kv[1]] = kv[2] }
}
# 時間字面 YYYY-MM-DDTHH:MM:SS.mmmZ → epoch 毫秒（civil-from-days 反算，不依賴 mktime）
function ms(s,   y, m, d, era, yoe, doy, doe) {
  y = substr(s, 1, 4) + 0; m = substr(s, 6, 2) + 0; d = substr(s, 9, 2) + 0
  if (m <= 2) y--
  era = int(y / 400); yoe = y - era * 400
  doy = int((153 * (m > 2 ? m - 3 : m + 9) + 2) / 5) + d - 1
  doe = yoe * 365 + int(yoe / 4) - int(yoe / 100) + doy
  return ((era * 146097 + doe - 719468) * 86400 + substr(s, 12, 2) * 3600 + substr(s, 15, 2) * 60 + substr(s, 18, 2)) * 1000 + substr(s, 21, 3)
}
# jstr(s, i)：s 第 i 字元為 " 時讀出 JSON 字串（\n、\t 還原，其餘跳脫取後一字元），JEND 設為結尾引號後一格
function jstr(s, i,   out, c) {
  out = ""
  for (i++; i <= length(s); i++) {
    c = substr(s, i, 1)
    if (c == "\\") { i++; c = substr(s, i, 1); out = out (c == "n" ? "\n" : c == "t" ? "\t" : c); continue }
    if (c == "\"") break
    out = out c
  }
  JEND = i + 1; return out
}
# str(src, key)：JSON 片段中 "key" 的字串值；值為 null 或非字串回原字面，缺鍵回 "null"
function str(src, key,   p, rest) {
  p = index(src, "\"" key "\":")
  if (!p) return "null"
  rest = substr(src, p + length(key) + 3)
  if (substr(rest, 1, 1) != "\"") { sub(/[,}].*/, "", rest); return rest }
  return jstr(rest, 1)
}
# values(rec)：把紀錄 values 物件 {"欄":{"status":…,"value":…,"summary":…}} 拆進 FS_、FV_；values 為 null 時兩者皆空
function values(rec,   p, s, i, name, k, v) {
  split("", FS_); split("", FV_)
  p = index(rec, "\"values\":{"); if (!p) return
  s = substr(rec, p + 10); i = 1
  while (substr(s, i, 1) == "\"") {
    name = jstr(s, i); i = JEND + 2
    while (substr(s, i, 1) == "\"") {
      k = jstr(s, i); i = JEND + 1
      if (substr(s, i, 4) == "null") { v = "null"; i += 4 } else { v = jstr(s, i); i = JEND }  # value、summary 可為 null，記成 "null" 同缺鍵
      if (k == "status") FS_[name] = v; else if (k == "value") FV_[name] = v
      if (substr(s, i, 1) == ",") i++
    }
    i++
    if (substr(s, i, 1) == ",") i++
  }
}
# deffields(def)：有效定義 fields 的第一層鍵，以空白串接
function deffields(def,   p, s, out, i, depth, c) {
  p = index(def, "\"fields\":{"); if (!p) return ""
  s = substr(def, p + 10); out = ""; i = 1; depth = 0
  while (i <= length(s)) {
    c = substr(s, i, 1)
    if (c == "\"") { if (depth == 0) out = out (out == "" ? "" : " ") jstr(s, i); else jstr(s, i); i = JEND; continue }
    if (c == "{") depth++; else if (c == "}") { if (depth == 0) break; depth-- }
    i++
  }
  return out
}
# isCounter(def, 欄)：該欄定義為 counter、since_counter_reset
function isCounter(def, f,   p, s) {
  p = index(def, "\"" f "\":{\"value_type\""); if (!p) return 0
  s = substr(def, p); sub(/}.*/, "", s)
  return index(s, "\"kind\":\"counter\"") && index(s, "\"window\":\"since_counter_reset\"")
}
function abs(x) { return x < 0 ? -x : x }
function max(a, b) { return a > b ? a : b }
function min(a, b) { return a < b ? a : b }
# num：參考值輸出用，整數不轉科學記號
function num(x) { return x == int(x) ? sprintf("%.0f", x) : sprintf("%.4f", x) }
function out(res, msg) {
  print res, item "." f, obs, "value=" val, msg
  if (res == "FAIL") { fails++; exp1fail++ } else if (res == "PASS") cmp[cap, f]++
}
function check(ok, ref, tol) { out(ok ? "PASS" : "FAIL", "ref=" (ref ~ /^\[/ ? ref : num(ref)) " tol=" tol) }
# nearest(類別, 時刻, 上限 ms)：該類別讀取時刻最接近者的索引，差值存 NEAR_D；超過上限回 0
function nearest(c, t, lim,   i, best, bd) {
  best = 0; bd = -1
  for (i = 1; i <= ns[c]; i++) if (bd < 0 || abs(st[c, i] - t) < bd) { bd = abs(st[c, i] - t); best = i }
  NEAR_D = bd; return bd < 0 || bd > lim ? 0 : best
}
# edge(類別, 時刻, 上限)：包住該時刻的最近 pre（訖 < t）或 post（起 > 上限）索引，找不到回 0
function edge(c, t, lim,   i, best, bd, ref) {
  best = 0; bd = -1
  for (i = 1; i <= ns[c]; i++) {
    ref = c == "pre" ? se[c, i] : st[c, i]
    if (c == "pre" ? ref >= t : ref <= lim) continue
    if (bd < 0 || abs(ref - t) < bd) { bd = abs(ref - t); best = i }
  }
  return bd > 10000 ? 0 : best
}

# samples.txt：主機量 <類別> <時刻> 值…（cpu 為 <起> <訖> <忙碌%>）；Linux 細項 pre／post <起> <訖> k=v…、inst <起> k=v…、txt <起> <key>\t<值>
FNR == NR {
  c = $1
  if (c == "txt") { split($0, tp, "\t"); k = $3; sub(/\t.*/, "", k); n = ++nt[k]; tt[k, n] = $2; tv[k, n] = tp[2]; next }
  n = ++ns[c]; st[c, n] = $2
  if (c == "pre" || c == "post" || c == "inst") {
    first = 3; if (c != "inst") { se[c, n] = $3; first = 4 }
    for (i = first; i <= NF; i++) { split($i, kv, "="); sv[c, n, kv[1]] = kv[2] }
    next
  }
  for (i = 3; i <= NF; i++) sv[c, n, i - 2] = $i
  next
}
# out.jsonl：只取紀錄行；資料身分去重（PULL 為至少一次交付）
index($0, "\"kind\":\"record\"") == 0 { next }
{
  p = index($0, "\"record\":{"); q = index($0, "\"definition\":")
  if (!p || !q) next
  rec = substr($0, p, q - p); def = substr($0, q)
  item = str(rec, "item_id"); if (substr(item, 1, 4) != "osc.") next
  obs = str(rec, "observed_at"); if (ms(obs) < t0 + 0) next
  key = str(rec, "stream_epoch") ":" str(rec, "seq"); if (key in seen) next
  seen[key] = 1
  cap = substr(item, 5); status = str(rec, "status"); t = ms(obs); dur = str(rec, "duration_ms") + 0
  if (!(cap in F)) next
  nrec[cap]++; caps[cap] = 1
  nw = split(F[cap], wa, " ")

  # EXP5：有效定義 fields 與該能力的欄位集合一致
  got = deffields(def); ng = split(got, ga, " "); same = ng == nw
  for (i = 1; i <= nw && same; i++) { hit = 0; for (j = 1; j <= ng; j++) if (ga[j] == wa[i]) hit = 1; same = hit }
  if (!same && !(cap in exp5seen)) { exp5bad = exp5bad " " item "(" got ")"; exp5seen[cap] = 1 }

  # EXP2：cpu_usage 啟動後首筆 no_baseline 且 values 為 null，下一筆 success
  if (cap == "cpu_usage") {
    cpun++
    if (cpun == 1 && !(status == "no_baseline" && index(rec, "\"values\":null"))) exp2bad = exp2bad " 首筆=" status
    if (cpun == 2 && status != "success") exp2bad = exp2bad " 次筆=" status
    prev = cpuprev; cpuprev = t
    if (cpun == 1) next
  }

  # EXP3：紀錄為 success 或 partial（全程無 skipped）
  if (status != "success" && status != "partial") { exp3bad = exp3bad " " item "=" status; next }
  values(rec)
  for (wi = 1; wi <= nw; wi++) {
    f = wa[wi]; ck = K[cap, f]; fs = FS_[f]; val = (f in FV_) ? FV_[f] : "null"
    # 欄位未成功：只接受 macOS ✘ 欄、Linux 缺 MemAvailable 的兩欄與速率檔不可讀的 speed_mbps，且值為 null
    if (fs != "success") {
      ok = fs == "unsupported" && val == "null" && (os == "Darwin" && !(ck in both) || noavail && (ck == "mem_available_bytes" || ck == "mem_used_percent"))
      if (!ok && fs == "unsupported" && val == "null" && ck == "net_speed_mbps") {
        i = nearest("inst", t, 2000); ok = i && sv["inst", i, "speed"] == "unsupported"
      }
      if (ok) allowed[cap, f] = 1; else exp3bad = exp3bad " " item "." f "=" fs
      continue
    }
    # EXP4：counter 欄定義為 counter、since_counter_reset，相鄰成功值不下降
    if (ck ~ /^(cpu_ticks\.|interrupts$|context_switches$|blk_|net_(rx|tx)_)/) {
      if (!isCounter(def, f) && !((cap, f) in exp4def)) { exp4bad = exp4bad " " item "." f "(定義)"; exp4def[cap, f] = 1 }
      if (((cap, f) in last) && val + 0 < last[cap, f]) exp4bad = exp4bad " " item "." f "(下降)"
      last[cap, f] = val + 0
    }
    compareField()
  }
}
# compareField：依比對鍵 ck 取同時段讀值比對 val；主機量用首期判法，Linux 細項用 counter 區間、動態外擴、±1% 總量或相等
function compareField(   v, i, k, b, a, fi, lo, hi, r, m, mul, j, bm, b2, ek, dk, xk, tk, grp) {
  v = val + 0
  if (ck == "cpu_usage") {
    i = 0
    for (k = 1; k <= ns["cpu"]; k++) if (abs(st["cpu", k] - prev) <= 1000 && abs(sv["cpu", k, 1] - t) <= 1000) i = k
    if (!i) { out("SKIP", "未比對：無與 [" prev "," t "] 對齊的 cpu 窗口"); return }
    check(abs(v - sv["cpu", i, 2]) <= 5, sv["cpu", i, 2], "±5"); return
  }
  if (ck ~ /^net_(rx|tx)_(bytes|packets|errors)$/) {
    b = nearest("netb", t - 1000, 10000); a = nearest("neta", t + 3000, 10000)
    if (!b || !a || st["netb", b] >= t || st["neta", a] <= t + dur) { out("SKIP", "未比對：無包住呼叫的前後讀值"); return }
    fi = (ck ~ /^net_rx/ ? 0 : 3) + (ck ~ /bytes$/ ? 1 : ck ~ /packets$/ ? 2 : 3)
    lo = sv["netb", b, fi]; hi = sv["neta", a, fi]
    check(lo != "" && hi != "" && v >= lo + 0 && v <= hi + 0, "[" lo "," hi "]", "含端點"); return
  }
  if (ck ~ /^(mem_|load_|uptime_seconds$|disk_(total_bytes|free_bytes|used_percent)$)/) {
    grp = ck ~ /^mem_/ ? "mem" : ck ~ /^disk_/ ? "disk" : ck ~ /^load_/ ? "load" : "uptime"
    i = nearest(grp, t, 1000)
    if (!i) { out("SKIP", "未比對：最近的 " grp " 讀取差 " NEAR_D " ms"); return }
    if (ck == "mem_total_bytes") check(v == sv["mem", i, 1] + 0, sv["mem", i, 1], "相等")
    else if (ck == "mem_available_bytes") check(abs(v - sv["mem", i, 2]) <= 0.02 * sv["mem", i, 1], sv["mem", i, 2], "±2% 總量")
    else if (ck == "mem_used_percent") { r = (sv["mem", i, 1] - sv["mem", i, 2]) * 100 / sv["mem", i, 1]; check(abs(v - r) <= 2, r, "±2") }
    else if (ck == "disk_total_bytes") check(abs(v - sv["disk", i, 1] * 1024) <= 1024, sv["disk", i, 1] * 1024, "≤1KiB")
    else if (ck == "disk_free_bytes") check(abs(v - sv["disk", i, 2] * 1024) <= 0.01 * sv["disk", i, 1] * 1024, sv["disk", i, 2] * 1024, "±1% 總量")
    else if (ck == "disk_used_percent") check(abs(v - sv["disk", i, 3]) <= 1, sv["disk", i, 3], "±1")
    else if (ck ~ /^load_/) { r = sv["load", i, ck == "load_1m" ? 1 : ck == "load_5m" ? 2 : 3]; check(abs(v - r) <= max(0.1, 0.1 * r), r, "max(0.1,10%)") }
    else check(abs(v - sv["uptime", i, 1]) <= 2, sv["uptime", i, 1], "±2s")
    return
  }
  tk = ""; dk = ""; ek = ""; xk = ""; mul = 1
  if (ck ~ /^cpu_ticks\./) tk = "ticks." substr(ck, 11)
  else if (ck == "interrupts") tk = "intr"; else if (ck == "context_switches") tk = "ctxt"
  else if (ck ~ /^blk_/) {
    split("blk_reads:1 blk_read_bytes:3 blk_read_time_ms:4 blk_writes:5 blk_write_bytes:7 blk_write_time_ms:8 blk_io_time_ms:10 blk_weighted_io_time_ms:11", bm, " ")
    for (j in bm) { split(bm[j], b2, ":"); if (b2[1] == ck) tk = "blk" b2[2] }
    if (ck ~ /_bytes$/) mul = 512
  }
  else if (ck == "net_rx_dropped") tk = "drop.rx"; else if (ck == "net_tx_dropped") tk = "drop.tx"
  else if (ck == "fd_open") dk = "fdopen"; else if (ck == "swap_free_bytes") dk = "swapfree"
  else if (ck == "proc_count") dk = "pcount"; else if (ck == "proc_running_count") dk = "prun"
  else if (ck == "disk_inodes_free") dk = "ifree"
  else if (ck == "fd_max") ek = "fdmax"; else if (ck == "swap_total_bytes") ek = "swaptotal"
  else if (ck == "cpu_count") ek = "ncpu"; else if (ck == "process.max") ek = "pidmax"
  else if (ck == "disk_inodes_total") ek = "itotal"; else if (ck == "disk_readonly") ek = "ro"
  else if (ck == "net_speed_mbps") ek = "speed"; else if (ck == "net_type") ek = "type"
  else if (ck == "net_operstate") xk = "operstate"; else if (ck == "file.sha256") xk = "sha"
  else if (ck ~ /^(os_release|uname|arch|hostname)$/) xk = ck
  if (tk != "") {
    b = edge("pre", t, 0); a = edge("post", t, t + dur)
    if (!b || !a) { out("SKIP", "未比對：無包住呼叫的前後讀值"); return }
    lo = sv["pre", b, tk] * mul; hi = sv["post", a, tk] * mul
    out(sv["pre", b, tk] != "" && v >= lo && v <= hi ? "PASS" : "FAIL", "ref=[" sprintf("%.0f", lo) "," sprintf("%.0f", hi) "] tol=含端點"); return
  }
  if (dk != "") {
    b = edge("pre", t, 0); a = edge("post", t, t + dur)
    if (!b || !a) { out("SKIP", "未比對：無前後指令值"); return }
    lo = min(sv["pre", b, dk], sv["post", a, dk]); hi = max(sv["pre", b, dk], sv["post", a, dk]); m = max(3, 0.05 * hi)
    out(v >= lo - m && v <= hi + m ? "PASS" : "FAIL", "ref=[" lo "," hi "] tol=±" sprintf("%.0f", m)); return
  }
  i = nearest("inst", t, 2000)
  if (!i) { out("SKIP", "未比對：格點讀值差超過 2 s"); return }
  if (ck == "disk_used_bytes") { r = sv["inst", i, "used"]; out(abs(v - r) <= 0.01 * sv["inst", i, "total"] ? "PASS" : "FAIL", "ref=" r " tol=±1% 總量"); return }
  if (ek != "") { r = sv["inst", i, ek]; out(val == r ? "PASS" : "FAIL", "ref=" r " tol=相等"); return }
  if (xk != "") {
    j = 0; for (k = 1; k <= nt[xk]; k++) if (abs(tt[xk, k] - t) <= 2000) j = k
    if (!j) { out("SKIP", "未比對：無同格點文字讀值"); return }
    out(val == tv[xk, j] ? "PASS" : "FAIL", "ref=" tv[xk, j] " tol=相等"); return
  }
  out("FAIL", "未知欄位")
}
function verdict(n, ok, msg) {
  print (ok ? "PASS" : "FAIL"), "EXP" n, msg
  if (!ok) fails++
}
END {
  print "----"
  missing = ""; rerun = ""; absent = ""
  ne = split(expect, ea, " ")
  for (i = 1; i <= ne; i++) if (!(ea[i] in caps)) absent = absent " " ea[i]
  for (c in caps) {
    if (nrec[c] < 3) missing = missing " " c "(" nrec[c] + 0 ")"
    nw = split(F[c], wa, " ")
    for (i = 1; i <= nw; i++) if (!((c, wa[i]) in cmp) && !((c, wa[i]) in allowed)) rerun = rerun " " c "." wa[i]
  }
  if (missing != "") print "NOTE 未滿 3 輪紀錄（先再 PULL）：" missing
  verdict(1, !exp1fail && absent == "", "比對值在容差內（逐欄見上；FAIL " exp1fail + 0 " 筆），本平台應有的能力都有紀錄" (absent == "" ? "" : "；缺：" absent))
  verdict(2, exp2bad == "" && cpun >= 2, "cpu_usage 首筆 no_baseline、values 為 null，次筆 success（共 " cpun + 0 " 筆）" exp2bad)
  verdict(3, exp3bad == "", "紀錄皆 success／partial、無 skipped；未成功的欄只限 macOS ✘、缺 MemAvailable 與速率未知" exp3bad)
  verdict(4, exp4bad == "", "counter 欄定義為 counter、since_counter_reset 且相鄰筆不下降（README 重設來源另人工核對）" exp4bad)
  verdict(5, exp5bad == "", "有效定義 fields 與能力欄位一致" exp5bad)
  if (fails) { print "RESULT FAIL"; exit 1 }
  if (rerun != "" || missing != "") { print "RESULT RERUN 未比對的欄位：" rerun (missing == "" ? "" : "；未滿 3 輪：" missing); exit 2 }
  print "RESULT PASS"
}
AWK
}

case ${1:-} in
  items) shift; cmd_items "$@" ;;
  sample) shift; cmd_sample "$@" ;;
  compare) shift; cmd_compare "$@" ;;
  *) die "用法：oscompare.sh items|sample|compare …（見檔頭）" ;;
esac
