#!/usr/bin/env php
<?php
// monitor-agent 自訂 script 範本（PHP CLI）：輸出指定目錄的項目數，value_type = "number"。
// 規約見 ../../README.md〈自訂 script 規約〉；複製後改用法檢查與 measure 即可。
declare(strict_types=1);

ini_set('display_errors', 'stderr'); // CLI 預設把警告印到 stdout，會污染輸出值

// 失敗：原因寫 stderr、exit 非 0，記為 nonzero_exit 且不記值
function fail(string $msg, int $code = 1): void
{
    fwrite(STDERR, $msg . "\n");
    exit($code);
}

// 取值：回傳要記的值；檢查不通過但要記的結果（如 bool 的 false）照常回傳
function measure(string $dir): int
{
    $entries = @scandir($dir);
    if ($entries === false) {
        fail("cannot read directory: $dir");
    }
    return count($entries) - 2; // 扣掉 . 與 ..
}

if ($argc !== 2) {
    fail("usage: {$argv[0]} <dir>", 2); // 參數錯誤屬執行失敗
}
// 外部呼叫的逾時取項目逾時的 90%：(int) getenv('MONITOR_AGENT_TIMEOUT_MS') * 0.9 / 1000（秒）
// 機密只從項目 env 讀，例：getenv('APP_TOKEN')；不要寫到任何輸出
echo measure($argv[1]), "\n"; // stdout 只印一個值
