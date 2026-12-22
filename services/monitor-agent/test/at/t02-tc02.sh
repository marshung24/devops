#!/usr/bin/env bash
# T02-TC02：可讀檔的 sha256 等於 sha256sum，不存在與讀不到的檔記執行失敗（P02-AC03）
source "$(dirname "$0")/lib.sh"
at_begin T02-TC02 "file.sha256 等於 sha256sum，不存在與讀不到的檔記 module_error"

# PRE：f-ok 3 MiB 隨機 0644、f-link 指向它、f-deny root 0600（收集器 uid 1000 讀不到）、f-none 不建
D=/opt/ma-test
dx sh -c "head -c 3145728 /dev/urandom > $D/f-ok && chmod 0644 $D/f-ok && ln -sf $D/f-ok $D/f-link \
  && head -c 1024 /dev/urandom > $D/f-deny && chown root:root $D/f-deny && chmod 0600 $D/f-deny && rm -f $D/f-none"
for f in f-ok f-link f-deny f-none; do
  printf '\n[[item]]\nid = "%s"\ninterval_minutes = 1\nmodule = "file"\ncapability = "sha256"\nparams = { path = "%s/%s" }\n' "$f" "$D" "$f"
done | set_config
agent_start

four_seen() { pull_sync; rq '[.[].record.item_id] | unique | length == 4' | grep -q true; }
wait_until 120 four_seen || note "2 分鐘內四個項目未都有紀錄"
pull_sync
want=$(dx sha256sum "$D/f-ok" | cut -d' ' -f1)
note "容器內 sha256sum f-ok = $want"

sel() { rq --arg i "$1" "[.[] | select(.record.item_id == \$i) | .record] | $2"; }
for f in f-ok f-link; do
  judge "EXP1 $f 為 success，值等於 sha256sum 且為 64 字元小寫 hex" \
    "$(rq --arg i "$f" --arg w "$want" '[.[] | select(.record.item_id == $i) | .record] | length > 0 and all(.status == "success" and .value == $w and (.value | test("^[0-9a-f]{64}$")))')" \
    "$(sel "$f" 'map({status, value})')"
done
for pair in f-none:file_not_found f-deny:file_unreadable; do
  f=${pair%%:*} reason=${pair#*:}
  judge "EXP2 $f 為 module_error、value null、摘要含 $reason" \
    "$(rq --arg i "$f" --arg r "$reason" '[.[] | select(.record.item_id == $i) | .record] | length > 0 and all(.status == "module_error" and .value == null and ((.error_summary // "") | contains($r)))')" \
    "$(sel "$f" 'map({status, value, error_summary})')"
done

# EXP3：README〈模組〉file 表寫明每次讀完整檔、大檔要調高 timeout_seconds
row=$(grep -F '| `file.sha256` |' "$AT_DIR/../../README.md" || true)
judge "EXP3 README file 表寫明每次讀完整檔與大檔調高 timeout_seconds" \
  "$([[ $row == *每次讀完整個檔案* && $row == *timeout_seconds* ]] && echo true || echo false)" "${row:0:160}"
