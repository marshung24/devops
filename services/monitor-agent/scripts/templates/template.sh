#!/usr/bin/env bash
# monitor-agent 自訂 script 範本（bash）：輸出指定目錄的項目數，value_type = "number"。
# 規約見 ../../README.md〈自訂 script 規約〉；複製後改用法檢查與 measure 即可。
set -euo pipefail

# 失敗：原因寫 stderr、exit 非 0，記為 nonzero_exit 且不記值
fail() { echo "$1" >&2; exit "${2:-1}"; }

# 取值：stdout 只印一個值；檢查不通過但要記的結果（如 bool 的 false）照常輸出、exit 0
measure() {
  [ -d "$1" ] || fail "not a directory: $1"
  find "$1" -mindepth 1 -maxdepth 1 -exec printf '.%.0s' {} + | wc -c   # 每項印一個點再計數，檔名含換行也不多算
}

[ $# -eq 1 ] || fail "usage: $0 <dir>" 2      # 參數錯誤屬執行失敗
# 外部呼叫的逾時取項目逾時的 90%，例：curl --max-time $(( MONITOR_AGENT_TIMEOUT_MS * 9 / 10000 ))
# 機密只從項目 env 讀，例：token="${APP_TOKEN:?missing APP_TOKEN}"；不要寫到任何輸出
measure "$1"
