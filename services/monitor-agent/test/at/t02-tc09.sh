#!/usr/bin/env bash
# T02-TC09：只設探索、只設逐一指定、兩者並用都通過驗證並照週期產出（P02-AC07）
source "$(dirname "$0")/lib.sh"
at_begin T02-TC09 "只設探索、只設逐一指定、兩者並用都通過驗證並照週期產出"

item() { # <id> <capability> [params]
  printf '\n[[item]]\nid = "%s"\ninterval_minutes = 1\nmodule = "os"\ncapability = "%s"\n' "$1" "$2"
  [[ -z ${3:-} ]] || printf 'params = %s\n' "$3"
}
dev=$(dx sh -c 'ls /sys/block | head -1')
note "B 組 blk_reads 的 device：$dev"
A() { item d_mounts discover_mounts; item d_ifaces discover_interfaces; item d_blk discover_block_devices; }
B() { item inodes disk_inodes_free '{ path = "/share" }'; item rxdrop net_rx_dropped '{ interface = "eth0" }'
  item blk blk_reads "{ device = \"$dev\" }"; }
C() { A; B; }
declare -A ids=([A]="d_mounts d_ifaces d_blk" [B]="inodes rxdrop blk" [C]="d_mounts d_ifaces d_blk inodes rxdrop blk")

reloaded_after() { HEALTH | jq -e --argjson th "$1" "$JQ_DEFS (.config.last_reload.at // empty | ms) > \$th" >/dev/null; }
# enough <t> <ids>：每個項目 slot_at ≥ t 的紀錄都 ≥ 2 筆
enough() {
  pull_sync
  rq --argjson t "$1" --arg ids "$2" '($ids | split(" ")) as $w | [.[] | .record | select((.slot_at | ms) >= $t)] as $r
    | all($w[]; . as $i | [$r[] | select(.item_id == $i)] | length >= 2)' | grep -q true
}

prev_versions=()
for g in A B C; do
  $g | set_config
  th=$(now_ms)
  if [[ $g == A ]]; then
    agent_start
    load_ok=$(HEALTH | jq '.config.active_version != null')
  else
    HUP
    wait_until 30 reloaded_after "$th" || note "$g reload 未在 30 秒內觀測到"
    load_ok=$(HEALTH | jq '.config.last_reload.result == "ok"')
  fi
  HEALTH > "$MA_OUT/health-$g.json"
  ver=$(HEALTH | jq -r .config.active_version)
  MA_POLL=10 wait_until 180 enough "$th" "${ids[$g]}" || note "$g 3 分鐘內未每項 ≥ 2 筆"

  # 本組紀錄：slot_at ≥ th 且屬本組項目
  rows=$(rq --argjson t "$th" --arg ids "${ids[$g]}" '($ids | split(" ")) as $w | [.[] | select((.record.slot_at | ms) >= $t
    and (.record.item_id as $i | $w | index($i))) | {i: .record.item_id, s: (.record.slot_at | ms), v: .definition.def_version, st: .record.status}]')
  printf '%s\n' "$rows" > "$MA_OUT/rows-$g.json"
  new_ver=true
  for p in "${prev_versions[@]}"; do [[ $p != "$ver" ]] || new_ver=false; done
  judge "EXP1 $g 載入無驗證錯誤，本組紀錄都帶新 def_version" \
    "$(jq -c --arg v "$ver" --argjson ok "$load_ok" --argjson nv "$new_ver" '$ok and $nv and length > 0 and all(.v == $v)' <<<"$rows")" \
    "load_ok=$load_ok version=$ver 先前=${prev_versions[*]:-無} 紀錄版本=$(jq -c '[.[].v] | unique' <<<"$rows")"
  judge "EXP2 $g 每項 ≥ 2 筆，相鄰 slot_at 差 60 秒" \
    "$(jq -c --arg ids "${ids[$g]}" '($ids | split(" ")) as $w | group_by(.i) as $by | ($by | length) == ($w | length)
      and all($by[]; length >= 2 and (sort_by(.s) as $r | all(range(1; $r | length); $r[.].s - $r[. - 1].s == 60000)))' <<<"$rows")" \
    "$(jq -c 'group_by(.i) | map({(.[0].i): {n: length, st: ([.[].st] | unique)}}) | add' <<<"$rows")"
  prev_versions+=("$ver")
done
failed=$(dx sh -c 'grep -c "reload failed\|level=ERROR" /var/log/monitor-agent/agent.log || true')
judge "EXP1 log 無 reload 失敗與 ERROR" "$( ((failed == 0)) && echo true || echo false)" "reload failed／ERROR 行數=$failed"
