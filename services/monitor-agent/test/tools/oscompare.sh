#!/bin/sh
# T01-TH09 OS 比對腳本（T01-TC11）：在受測主機的整分鐘格點執行 D01-IF08〈比對基準〉指令並記讀取時刻，
# 再只挑窗口對齊的樣本與 PULL 結果比對容差。Linux 與 macOS 共用；只用 POSIX sh、awk 與兩平台內建指令（不需 jq、GNU 工具）。
#
# 用法：
#   oscompare.sh items <介面>                       印出 TC11 的 [[item]]：os 每項能力各一，週期 1 分，id 為 tc11.<能力>
#   oscompare.sh sample <輸出目錄> <介面> [-- <重啟指令...>]
#                                                   在秒數 5～45 間執行重啟指令（可省略），之後取 ROUNDS（預設 4）個格點
#   oscompare.sh compare <輸出目錄> <out.jsonl>     只看 observed_at ≥ 重啟前時刻的 tc11.* 紀錄，逐筆比對並判 EXP1～EXP4
#
# sample 的輸出目錄：
#   t0          重啟前一刻的 epoch 毫秒
#   samples.txt 每次讀取一行：<類別> <讀取時刻 ms> <解析值...>（類別與欄位見 parse_* 註解）
#   raw/        每次讀取的指令原始輸出，檔名 <讀取時刻 ms>-<類別>.txt，供報告佐證
# 格點時序：G−1 s 讀 net 前值；G 讀瞬時類並在背景啟動 N＝60 的 cpu 兩次取樣（窗口 G～G+60 s，對下一輪紀錄）；G+3 s 讀 net 後值。
# compare 的 exit：0 全數 PASS；1 有 FAIL；2 無 FAIL 但有能力沒有任何對齊樣本（未比對，依 TC11 EXP1 重跑 sample）；3 用法或輸入錯誤。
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

# ---- 讀取與解析：每個 parse_* 讀 stdin 的指令輸出，印出 samples.txt 該類別的值欄 ----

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

cmd_sample() {
  [ $# -ge 2 ] || die "用法：sample <輸出目錄> <介面> [-- <重啟指令...>]"
  OUT=$1 IFACE=$2; shift 2
  [ "${1:-}" != -- ] || shift
  mkdir -p "$OUT/raw"; : > "$OUT/samples.txt"
  case $OS in Linux | Darwin) ;; *) die "不支援的平台：$OS" ;; esac

  # 重啟避開格點前後，確保第一個格點前收集器已起來、net 前值讀得到
  while :; do s=$(($(date +%s) % 60)); [ "$s" -lt 5 ] || [ "$s" -gt 45 ] || break; sleep 1; done
  now_ms > "$OUT/t0"
  if [ $# -gt 0 ]; then echo "restart: $*"; "$@"; fi

  g=$(( ($(now_ms) / 60000 + 1) * 60000 ))
  [ $((g - $(now_ms))) -gt 2000 ] || g=$((g + 60000))
  # 讀取函式共用全域暫存變數（sh 無 local），輪次另用 round
  round=1
  while [ "$round" -le "$ROUNDS" ]; do
    sleep_until $((g - 1000)); read_net netb
    sleep_until "$g"; [ "$round" -ge "$ROUNDS" ] || cpu_window &
    read_instant
    sleep_until $((g + 3000)); read_net neta
    echo "round $round grid=$g done"
    g=$((g + 60000)) round=$((round + 1))
  done
  wait
  echo "samples: $OUT/samples.txt"
}

cmd_items() {
  [ $# -eq 1 ] || die "用法：items <介面>"
  for c in cpu_usage mem_total_bytes mem_available_bytes mem_used_percent disk_total_bytes disk_free_bytes disk_used_percent \
    load_1m load_5m load_15m uptime_seconds net_rx_bytes net_tx_bytes net_rx_packets net_tx_packets net_rx_errors net_tx_errors; do
    printf '\n[[item]]\nid = "tc11.%s"\ninterval_minutes = 1\nmodule = "os"\ncapability = "%s"\n' "$c" "$c"
    case $c in
      disk_*) echo 'params = { path = "/" }' ;;
      net_*) printf 'params = { interface = "%s" }\n' "$1" ;;
    esac
  done
}

cmd_compare() {
  [ $# -eq 2 ] || die "用法：compare <輸出目錄> <out.jsonl>"
  [ -s "$1/samples.txt" ] && [ -s "$1/t0" ] || die "缺 $1/samples.txt 或 $1/t0，先跑 sample"
  [ -r "$2" ] || die "讀不到 $2"
  # Linux 沒有 MemAvailable 時 mem_available／mem_used_percent 依 D01-IF08 允許 unsupported
  noavail=0
  [ "$OS" != Linux ] || grep -q '^MemAvailable:' /proc/meminfo || noavail=1
  awk -v t0="$(cat "$1/t0")" -v noavail="$noavail" -f /dev/stdin "$1/samples.txt" "$2" <<'AWK'
# 時間字面 YYYY-MM-DDTHH:MM:SS.mmmZ → epoch 毫秒（civil-from-days 反算，不依賴 mktime）
function ms(s,   y, m, d, era, yoe, doy, doe) {
  y = substr(s, 1, 4) + 0; m = substr(s, 6, 2) + 0; d = substr(s, 9, 2) + 0
  if (m <= 2) y--
  era = int(y / 400); yoe = y - era * 400
  doy = int((153 * (m > 2 ? m - 3 : m + 9) + 2) / 5) + d - 1
  doe = yoe * 365 + int(yoe / 4) - int(yoe / 100) + doy
  return ((era * 146097 + doe - 719468) * 86400 + substr(s, 12, 2) * 3600 + substr(s, 15, 2) * 60 + substr(s, 18, 2)) * 1000 + substr(s, 21, 3)
}
# str(src, key)：JSON 片段中 "key":"…" 的字串值；值為 null 或缺鍵回 "null"
function str(src, key,   p, rest) {
  p = index(src, "\"" key "\":")
  if (!p) return "null"
  rest = substr(src, p + length(key) + 3)
  if (substr(rest, 1, 1) != "\"") { sub(/[,}].*/, "", rest); return rest }
  rest = substr(rest, 2); sub(/".*/, "", rest); return rest
}
function abs(x) { return x < 0 ? -x : x }
# num：參考值輸出用，整數不轉科學記號
function num(x) { return x == int(x) ? sprintf("%.0f", x) : sprintf("%.4f", x) }
function max(a, b) { return a > b ? a : b }
# nearest(類別, 時刻)：該類別讀取時刻最接近者的索引，差值存 NEAR_D
function nearest(c, t,   i, best, bd) {
  best = 0; bd = -1
  for (i = 1; i <= ns[c]; i++) if (bd < 0 || abs(st[c, i] - t) < bd) { bd = abs(st[c, i] - t); best = i }
  NEAR_D = bd; return best
}
function out(res, msg) {
  print res, item, obs, "value=" val, msg
  if (res == "FAIL") { fails++; expfail[1]++ } else if (res == "PASS") { cmp[cap]++ } else skips[cap]++
}
function check(ok, ref, tol) { out(ok ? "PASS" : "FAIL", "ref=" (ref ~ /^\[/ ? ref : num(ref)) " tol=" tol) }

# samples.txt：<類別> <時刻> 值…；cpu 為 <起> <訖> <忙碌%>
FNR == NR {
  c = $1; n = ++ns[c]; st[c, n] = $2
  for (i = 3; i <= NF; i++) sv[c, n, i - 2] = $i
  next
}
# out.jsonl：只取紀錄行；資料身分去重（PULL 為至少一次交付）
index($0, "\"kind\":\"record\"") == 0 { next }
{
  p = index($0, "\"record\":{"); q = index($0, "\"definition\":")
  if (!p || !q) next
  rec = substr($0, p, q - p); def = substr($0, q)
  item = str(rec, "item_id"); if (substr(item, 1, 5) != "tc11.") next
  obs = str(rec, "observed_at"); if (ms(obs) < t0 + 0) next
  key = str(rec, "stream_epoch") ":" str(rec, "seq"); if (key in seen) next
  seen[key] = 1
  cap = substr(item, 6); val = str(rec, "value"); status = str(rec, "status"); t = ms(obs)
  nrec[cap]++; caps[cap] = 1

  # EXP4（紀錄面）：net_* 所附定義為 counter、since_counter_reset
  if (cap ~ /^net_/ && !(index(def, "\"kind\":\"counter\"") && index(def, "\"window\":\"since_counter_reset\""))) exp4bad = exp4bad " " item

  # EXP2：cpu_usage 啟動後首筆 no_baseline 且 value null，下一筆 success
  if (cap == "cpu_usage") {
    cpun++
    if (cpun == 1 && !(status == "no_baseline" && val == "null")) exp2bad = exp2bad " 首筆=" status "/" val
    if (cpun == 2 && status != "success") exp2bad = exp2bad " 次筆=" status
    prev = cpuprev; cpuprev = t
    if (cpun == 1) next
  }

  # EXP3：✔ 能力都為 success；unsupported 只允許 Linux 缺 MemAvailable 的兩項，且 value 須為 null
  if (status != "success") {
    if (status == "unsupported" && val == "null" && noavail && (cap == "mem_available_bytes" || cap == "mem_used_percent")) next
    exp3bad = exp3bad " " item "=" status "/" val
    next
  }

  # EXP1：只比對窗口對齊者，對不齊記「未比對」
  v = val + 0
  if (cap == "cpu_usage") {
    i = 0
    for (k = 1; k <= ns["cpu"]; k++) if (abs(st["cpu", k] - prev) <= 1000 && abs(sv["cpu", k, 1] - t) <= 1000) i = k
    if (!i) { out("SKIP", "未比對：無與 [" prev "," t "] 對齊的 cpu 窗口"); next }
    check(abs(v - sv["cpu", i, 2]) <= 5, sv["cpu", i, 2], "±5")
    next
  }
  if (cap ~ /^net_/) {
    dur = str(rec, "duration_ms") + 0
    b = nearest("netb", t - 1000); a = nearest("neta", t + 3000)
    if (!b || !a || st["netb", b] >= t || st["neta", a] <= t + dur || st["neta", a] - st["netb", b] > 10000) {
      out("SKIP", "未比對：無包住呼叫的前後讀值"); next
    }
    f = (cap ~ /^net_rx/ ? 0 : 3) + (cap ~ /bytes$/ ? 1 : cap ~ /packets$/ ? 2 : 3)
    lo = sv["netb", b, f]; hi = sv["neta", a, f]
    check(lo != "" && hi != "" && v >= lo + 0 && v <= hi + 0, "[" lo "," hi "]", "含端點")
    next
  }
  grp = cap ~ /^mem_/ ? "mem" : cap ~ /^disk_/ ? "disk" : cap ~ /^load_/ ? "load" : "uptime"
  i = nearest(grp, t)
  if (!i || NEAR_D > 1000) { out("SKIP", "未比對：最近的 " grp " 讀取差 " NEAR_D " ms"); next }
  if (cap == "mem_total_bytes") check(v == sv["mem", i, 1] + 0, sv["mem", i, 1], "相等")
  else if (cap == "mem_available_bytes") check(abs(v - sv["mem", i, 2]) <= 0.02 * sv["mem", i, 1], sv["mem", i, 2], "±2% 總量")
  else if (cap == "mem_used_percent") {
    r = (sv["mem", i, 1] - sv["mem", i, 2]) * 100 / sv["mem", i, 1]; check(abs(v - r) <= 2, r, "±2")
  }
  else if (cap == "disk_total_bytes") check(abs(v - sv["disk", i, 1] * 1024) <= 1024, sv["disk", i, 1] * 1024, "≤1KiB")
  else if (cap == "disk_free_bytes") check(abs(v - sv["disk", i, 2] * 1024) <= 0.01 * sv["disk", i, 1] * 1024, sv["disk", i, 2] * 1024, "±1% 總量")
  else if (cap == "disk_used_percent") check(abs(v - sv["disk", i, 3]) <= 1, sv["disk", i, 3], "±1")
  else if (cap ~ /^load_/) {
    r = sv["load", i, cap == "load_1m" ? 1 : cap == "load_5m" ? 2 : 3]; check(abs(v - r) <= max(0.1, 0.1 * r), r, "max(0.1,10%)")
  }
  else check(abs(v - sv["uptime", i, 1]) <= 2, sv["uptime", i, 1], "±2s")
}
function verdict(n, ok, msg) {
  print (ok ? "PASS" : "FAIL"), "EXP" n, msg
  if (!ok) fails++
}
END {
  print "----"
  ncap = split("cpu_usage mem_total_bytes mem_available_bytes mem_used_percent disk_total_bytes disk_free_bytes disk_used_percent load_1m load_5m load_15m uptime_seconds net_rx_bytes net_tx_bytes net_rx_packets net_tx_packets net_rx_errors net_tx_errors", all, " ")
  missing = ""; rerun = ""
  for (k = 1; k <= ncap; k++) {
    c = all[k]
    if (nrec[c] < 3) missing = missing " " c "(" nrec[c] + 0 ")"
    if (!cmp[c] && !(noavail && (c == "mem_available_bytes" || c == "mem_used_percent"))) rerun = rerun " " c
  }
  if (missing != "") print "NOTE 未滿 3 輪紀錄（先再 PULL）：" missing
  verdict(1, !expfail[1], "比對值在容差內（逐筆見上；FAIL " expfail[1] + 0 " 筆）")
  verdict(2, exp2bad == "" && cpun >= 2, "cpu_usage 首筆 no_baseline/null、次筆 success（共 " cpun + 0 " 筆）" exp2bad)
  verdict(3, exp3bad == "", "✔ 能力皆 success，unsupported 皆 value null" exp3bad)
  verdict(4, exp4bad == "", "net_* 定義為 counter、since_counter_reset（README〈模組〉重設來源另人工核對）" exp4bad)
  if (fails) { print "RESULT FAIL"; exit 1 }
  if (rerun != "") { print "RESULT RERUN 未比對的能力：" rerun; exit 2 }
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
