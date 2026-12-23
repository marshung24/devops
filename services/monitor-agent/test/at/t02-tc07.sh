#!/usr/bin/env bash
# T02-TC07：暫時建立的虛擬網卡、loop 裝置、疊掛與被遮蔽掛載都不進清單（P02-AC06）
# 需 --privileged（建網卡、loop 與掛載）；虛擬對象都建在收集器容器內，loop 裝置屬 docker 主機核心，TDN 一律釋放
source "$(dirname "$0")/lib.sh"
export MA_PRIVILEGED=1
at_begin T02-TC07 "虛擬網卡、loop 裝置、疊掛與被遮蔽掛載都不進清單"

D=/opt/ma-test
# tdn：依 TDN 卸掛、釋放 loop、刪網卡；中止時也會執行，各步失敗不中斷
tdn() {
  set +e
  dx sh -c "umount /run/ma-c; umount /mnt/ma-a; umount /mnt/ma-a; umount /mnt/ma-b; umount /mnt/ma-b
    for l in \$(losetup -j $D/ma-a.img -O NAME -n) \$(losetup -j $D/ma-b.img -O NAME -n); do losetup -d \$l; done
    rm -f $D/ma-a.img $D/ma-b.img
    ip link del ma-veth0; ip link del ma-br0; ip link del ma-dum0; ip tuntap del ma-tun0 mode tun" 2>/dev/null
  left=$(dx sh -c "losetup -a | grep -c 'ma-[ab].img' || true")
  note "TDN 後 losetup -a 中 ma- 映像數：$left"
}
trap 'rc=$?; tdn; at_end $rc' EXIT

# PRE：虛擬網卡四種
dx sh -c 'ip link add ma-veth0 type veth peer name ma-veth0p && ip link add ma-br0 type bridge \
  && ip tuntap add ma-tun0 mode tun && ip link add ma-dum0 type dummy'
# PRE：兩個 16 MiB ext4 以 loop 掛；/mnt/ma-a 先 ext4 再疊 tmpfs，/mnt/ma-b 先 tmpfs 再疊 ext4 並 bind 到 /run/ma-c
dx sh -c "set -e; for x in a b; do truncate -s 16M $D/ma-\$x.img; mkfs.ext4 -q -F $D/ma-\$x.img; mkdir -p /mnt/ma-\$x; done
  la=\$(losetup -f --show $D/ma-a.img); lb=\$(losetup -f --show $D/ma-b.img)
  mount -t ext4 \$la /mnt/ma-a && mount -t tmpfs tmpfs /mnt/ma-a
  mount -t tmpfs tmpfs /mnt/ma-b && mount -t ext4 \$lb /mnt/ma-b
  mkdir -p /run/ma-c && mount --bind /mnt/ma-b /run/ma-c"
note "loop：$(dx sh -c "losetup -a | grep 'ma-[ab].img' | cut -d: -f1 | tr '\n' ' '")；網卡：$(dx sh -c "ip -o link | grep -o 'ma-[a-z0-9]*' | sort -u | tr '\n' ' '")"

for c in discover_mounts discover_interfaces discover_block_devices; do
  printf '\n[[item]]\nid = "%s"\ninterval_minutes = 1\nmodule = "os"\ncapability = "%s"\n' "$c" "$c"
done | set_config
agent_start
three_seen() { pull_sync; rq '[.[] | select(.record.status == "success") | .record.item_id] | unique | length == 3' | grep -q true; }
wait_until 120 three_seen || note "2 分鐘內三項未都有 success 紀錄"

# 預期集合：以收集器帳號依 TC06 步驟 1 獨立算出（findmnt 判遮蔽、/sys 判網卡與裝置），再套 FL03
exp_mounts=$(docker exec -u monitor-agent "$AGENT" sh -c '
  findmnt -rn -o ID,TARGET,FSTYPE | while read -r id target fstype; do
    case $fstype in ext2|ext3|ext4|xfs|btrfs|zfs|jfs|reiserfs) ;; *) continue ;; esac
    case $target in /dev|/dev/*|/proc|/proc/*|/sys|/sys/*|/run|/run/*|/var/lib/docker|/var/lib/docker/*|/var/lib/containers|/var/lib/containers/*|/var/lib/kubelet|/var/lib/kubelet/*) continue ;; esac
    top=$(findmnt -no ID -T "$target" 2>/dev/null | tail -n 1) || continue  # 同一路徑疊掛時列出多筆，最後一筆為可見的頂層
    [ "$top" != "$id" ] || printf "%s\t%s\n" "$target" "$fstype"
  done' | jq -R -s -c 'split("\n") | map(select(length > 0) | split("\t") | {path: .[0], fstype: .[1]}) | sort_by(.path)')
exp_ifaces=$(dx sh -c 'for n in $(sed -n "s/^ *\([^:]*\):.*/\1/p" /proc/net/dev); do [ ! -e /sys/class/net/$n/device ] || echo $n; done' |
  jq -R -s -c 'split("\n") | map(select(length > 0)) | sort | map({interface: .})')
exp_devs=$(dx sh -c 'ls /sys/block | grep -Ev "^(loop|ram|zram|dm-|md|nbd|sr|fd)" || true' |
  jq -R -s -c 'split("\n") | map(select(length > 0)) | sort | map({device: .})')

# got <capability>：該項目最後一筆 success 的清單
got() { rq --arg i "$1" '[.[] | select(.record.item_id == $i and .record.status == "success") | (.record | val)] | last | fromjson'; }
gm=$(got discover_mounts) gi=$(got discover_interfaces) gd=$(got discover_block_devices)
declare -A G=([mounts]=$gm [interfaces]=$gi [block_devices]=$gd) E=([mounts]=$exp_mounts [interfaces]=$exp_ifaces [block_devices]=$exp_devs)
for name in mounts interfaces block_devices; do
  judge "EXP1 discover_$name 等於預期集合且依第一欄排序" "$(jq -n --argjson g "${G[$name]}" --argjson e "${E[$name]}" '$g == $e')" \
    "得 ${G[$name]} 預期 ${E[$name]}"
done
judge "EXP2 掛載點含 /mnt/ma-b ext4，不含 /mnt/ma-a、/run/ma-c 與 overlay 的 /" \
  "$(jq -c 'any(. == {path: "/mnt/ma-b", fstype: "ext4"}) and all(.path != "/mnt/ma-a" and .path != "/run/ma-c" and .fstype != "overlay")' <<<"$gm")" "$gm"
judge "EXP2 網卡不含 ma-* 與 eth0" "$(jq -c 'all(.interface | (startswith("ma-") or . == "eth0") | not)' <<<"$gi")" "$gi"
judge "EXP2 裝置不含 loop*" "$(jq -c 'all(.device | startswith("loop") | not)' <<<"$gd")" "$gd"
