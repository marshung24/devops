#!/usr/bin/env python3
"""monitor-agent 自訂 script 範本（Python）：輸出指定目錄的項目數，value_type = "number"。

規約見 ../../README.md〈自訂 script 規約〉；複製後改用法檢查與 measure 即可。
"""
import os
import sys


def fail(msg, code=1):
    """失敗：原因寫 stderr、exit 非 0，記為 nonzero_exit 且不記值。"""
    print(msg, file=sys.stderr)
    sys.exit(code)


def measure(path):
    """取值：回傳要記的值；檢查不通過但要記的結果（如 bool 的 false）照常回傳。"""
    return len(os.listdir(path))


def main():
    if len(sys.argv) != 2:
        fail(f"usage: {sys.argv[0]} <dir>", 2)  # 參數錯誤屬執行失敗
    # 外部呼叫的逾時取項目逾時的 90%：int(os.environ["MONITOR_AGENT_TIMEOUT_MS"]) * 0.9 / 1000（秒）
    # 機密只從項目 env 讀，例：os.environ["APP_TOKEN"]；不要寫到任何輸出
    try:
        value = measure(sys.argv[1])
    except OSError as e:
        fail(str(e))
    print(value)  # stdout 只印一個值


if __name__ == "__main__":
    main()
