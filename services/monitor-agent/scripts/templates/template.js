#!/usr/bin/env node
// monitor-agent 自訂 script 範本（Node.js）：輸出指定目錄的項目數，value_type = "number"。
// 規約見 ../../README.md〈自訂 script 規約〉；複製後改用法檢查與 measure 即可。
'use strict';
const fs = require('fs');

// 失敗：原因寫 stderr、exit 非 0，記為 nonzero_exit 且不記值
function fail(msg, code = 1) {
  process.stderr.write(msg + '\n');
  process.exit(code);
}

// 取值：回傳要記的值；檢查不通過但要記的結果（如 bool 的 false）照常回傳
function measure(dir) {
  return fs.readdirSync(dir).length;
}

const args = process.argv.slice(2);
if (args.length !== 1) fail(`usage: ${process.argv[1]} <dir>`, 2); // 參數錯誤屬執行失敗
// 外部呼叫的逾時取項目逾時的 90%：Number(process.env.MONITOR_AGENT_TIMEOUT_MS) * 0.9（毫秒）
// 機密只從項目 env 讀，例：process.env.APP_TOKEN；不要寫到任何輸出
try {
  process.stdout.write(String(measure(args[0])) + '\n'); // stdout 只印一個值
} catch (e) {
  fail(e.message);
}
