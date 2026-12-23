#!/usr/bin/env bash
# T01-TC07：被信號終止的 script 記為失敗並註明信號，定義不含帳密（P01-AC04；資料 T01-TDAT02 selfkill.sh、hashenv.sh）
source "$(dirname "$0")/lib.sh"
at_begin TC07 "被信號終止的 script 記為失敗並註明信號，定義不含帳密"

SECRET=/etc/monitor-agent/secrets/tc07-cred
openssl rand -hex 24 | put_file "$SECRET" monitor-agent:monitor-agent 0600
set_config <<TOML

[[item]]
id = "selfkill"
interval_minutes = 1
script = "$SCRIPTS/selfkill.sh"
value_type = "number"
kind = "gauge"
unit = "1"

[[item]]
id = "cred"
interval_minutes = 1
script = "$SCRIPTS/hashenv.sh"
args = ["SECRET"]
env = { SECRET = { secret_file = "$SECRET" } }
value_type = "text"
TOML
agent_start

both_seen() { pull_sync; rq '[.[].record.item_id] | unique == ["cred", "selfkill"]' | grep -q true; }
wait_until 180 both_seen || note "3 分鐘內兩個項目未都出現"

ok=$(rq '[.[] | select(.record.item_id == "selfkill") | .record] | length > 0
  and all(.status == "nonzero_exit" and .values == null and (.error_summary // "" | contains("SIGTERM")))')
judge "EXP1 selfkill 為 nonzero_exit、value null、摘要含 SIGTERM" "$ok" \
  "$(rq '[.[] | select(.record.item_id == "selfkill") | .record | {status, values, error_summary}]')"

ok=$(rq '[.[] | select(.record.item_id == "cred") | .definition.definition.source.env] | length > 0
  and all(type == "object" and length > 0 and all(.[]; type == "object" and keys == ["secret_file"] and (.secret_file | startswith("/"))))')
judge "EXP2 帳密項目 definition.source.env 每個值只有 {secret_file: 絕對路徑}" "$ok" \
  "$(rq '[.[] | select(.record.item_id == "cred") | .definition.definition.source.env] | unique')"
