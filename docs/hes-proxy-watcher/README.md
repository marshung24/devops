# HES proxy 監視服務

> 狀態：設計完成，未上線。
> 何時讀：要調整檢查判定、事故與通知規則、存取邊界或寄信管道時。要部署與排障讀 `services/hes-proxy-watcher/README.md`；變數定義見 `services/hes-proxy-watcher/.env.example`。

## 1. 目標

HES proxy 的 NiFi、後端、前端與登入原本沒有任何監視，故障只能靠人工發現。本服務在受測系統之外，從使用者會走的入口定期檢查這四項，留紀錄、以網頁呈現，確認故障或恢復時寄信。

- 不改受測系統、不產生業務資料：只用 GET 與登入（每次登入在受測系統寫一筆 login history）。
- 位址、帳密、寄信授權、檢查週期、確認次數與門檻只放主機 `.env`；逾時為固定值。
- 部署在連得到受測入口的主機，經本主機 traefik 提供網頁；🚫 不 publish port、不掛 docker socket，不影響主機既有服務、連線與業務容器。
- 不涵蓋：可用率／SLA、監視 watcher 自身存活、送業務請求做合成探測、瀏覽器端畫面登入。

## 2. 選案

| 決策 | 採用 | 未採 |
|---|---|---|
| 執行環境 | **Python 3 標準函式庫單一程序**：四條排程執行緒＋寄信、清理執行緒＋`http.server` 網頁，彼此只經 SQLite 交換資料；零第三方依賴、映像小 | Node.js＋Playwright 瀏覽器：映像大、結果不穩定；登入改走 API 後不需瀏覽器。代價是驗證不到前端 JS 執行，需驗證畫面登入時重評 |
| NiFi 判定 | **以固定 `NIFI_PG_ID` 讀 PG 彙總的 `stoppedCount`／`invalidCount`**，另讀 `system-diagnostics` 的 repository 用量 | 依名稱搜尋 PG 再逐一查 processor：stage 與 prod 的 PG 名稱不同；彙總已足以判斷。代價是分不出哪個 processor，需逐 processor 告警時重評 |
| 寄信重送 | **固定每 60 秒重送，事故結束也不取消** | 遞增退避：邏輯較繁；事故結束即取消：寄信晚恢復時會永久漏掉故障信 |
| 寄信管道 | **Gmail API（OAuth refresh token），以 `urllib` 呼叫** | SMTP relay：需求方指定比照既有 Gmail API 做法 |
| 憑證驗證 | **`TLS_VERIFY` 預設 `false`**：受測入口為自簽憑證；`true` 時以系統 CA 驗證 | CA 驗證：需求方決定略過，目標為自簽憑證 |
| 網頁保護 | **traefik router 以 `ClientIP` 限私有網段與 NetBird，並掛必填 Basic Auth** | 只限來源或只寫內網 Host：Host 名稱不是安全邊界，頁面又會露出受測主機位址、版本與錯誤 |

## 3. 判定規則

**共通**：逾時 10 秒，逾時、連線失敗、（`TLS_VERIFY=true` 時）憑證錯誤都判失敗，錯誤碼 `TIMEOUT`／`CONNECT`／`TLS_VERIFY`。同一對象上一輪沒跑完不開下一輪，停機或落後時從現在重排、不補跑。例外一律轉成失敗結果，執行緒不中斷。

| 對象（預設週期） | 成功條件 | 失敗段與錯誤碼 |
|---|---|---|
| NiFi（120 秒） | `stoppedCount`、`invalidCount` 存在且為非負整數、不大於容許值；content（每個 repository 取最大）與 flowfile 用量不大於各自門檻 | `pg`：`HTTP_<status>`、`BAD_JSON`、`FIELD_MISSING:<欄位>`（缺欄位不當 0）、`COUNT_EXCEEDED`；`disk`：`DISK_DATA_MISSING`、`DISK_THRESHOLD`（顯示「磁碟門檻超標（背壓風險）」） |
| 後端（120 秒） | `/api/app-version` 回 200、JSON、`returnCode=SUCCESS`、`data.appVersion` 非空字串 | `HTTP_<status>`、`BAD_JSON`、`RC_<returnCode>`、`NO_VERSION` |
| 前端（120 秒） | `/` 回 200 且含 `FRONTEND_MARKER` | `HTTP_<status>`、`NO_MARKER` |
| 登入（600 秒） | 登入 `returnCode=SUCCESS` 且 `accessToken` 非空；再以 token 查本人權限回 200、`returnCode=SUCCESS`、`data` 為物件 | `login`：`HTTP_<status>`、`BAD_JSON`、受測系統回的 `returnCode`、`NO_TOKEN`；`authz`：`HTTP_<status>`、`BAD_JSON`、`RC_<returnCode>`、`BAD_DATA` |

- 用量以 `usedSpaceBytes / totalSpaceBytes` 自算（%，小數 1 位），不解析 NiFi 的百分比字串；門檻比較用「大於」。
- 登入 token 只在記憶體、用完即丟。

**事故**：與寫入檢查結果同一交易。連續失敗達確認次數（`FAIL_CONFIRM`，預設 5）開事故、排一封故障信；事故持續期間再失敗只更新最後錯誤。故障中連續成功達確認次數（`OK_CONFIRM`，預設 2）結束事故、排一封恢復信。連續計數與進行中事故存在資料庫，重啟後延續同一筆。

**網頁卡片**：最新結果超過 2 個週期 → 未知（優先）；有進行中事故 → 故障；最新失敗 → 待確認；其餘正常。後端、前端、登入中有 2 項以上同一 scheme＋host＋port 且最新失敗時，提示「疑似共用入口或路徑故障」。

**寄信**：每 60 秒一輪（排入新通知時立即喚醒），依序寄待寄通知；同事故故障信未寄出前不寄恢復信。失敗時累計次數、記錯誤類別與 HTTP 狀態（不含任何 secret 或 token），下一輪重送。信件含對象、觀測位置（該對象設定的 URL）、首次失敗與確認時間、錯誤摘要、事故 ID、網頁連結；恢復信另加恢復時間與持續時間（恢復－首次失敗）。

## 4. 資料與保留

SQLite（WAL）放專用 named volume，表：`probe_result`（每次檢查）、`target_state`（每對象連續計數與進行中事故）、`incident`、`notification`（每事故 down、up 各最多一筆）。時間以 UTC 存、以台北時間顯示。紀錄只放錯誤碼、版本、計數與用量，不放回應本文、token、cookie 或密碼。

每日清理（啟動後先跑一次）：刪除超過 `RETENTION_DAYS` 的檢查結果，以及結束超過保留期、且無待寄通知的事故與其通知；未結束事故與有待寄通知的事故保留。

## 5. 上線、風險與回復

**上線驗收**：四張卡在一個週期內轉為正常、最新結果摘要有計數、用量與後端版本；容器內連得到受測主機 443 與 9010；主機既有服務、連線照常；不帶帳密 401、帶帳密 200、外網來源看不到內容；以改設定製造前端失敗，收到一封故障信、還原後收到一封恢復信。

| 風險 | 後果與對策 |
|---|---|
| 登入副作用 | 每次登入檢查寫一筆 login history；密碼錯誤時受測系統存下嘗試的密碼。改密碼時先手動確認、再同步 `.env` |
| 登入帳號非專用 | 帳號改密碼即登入檢查失敗；日後換專用低權限帳號只需改 `.env` |
| 寄信授權失效 | OAuth 用戶端停在「測試」狀態時 refresh token 可能數天後失效，期間所有信寄不出；網頁顯示未寄出與最後錯誤，更新 token 後積壓的信依序補寄 |
| 確認延遲 | 預設值下 HTTP 類約 8～10 分鐘才確認故障，登入約 40～50 分鐘；逾時類另加最多約 20 秒。期間網頁顯示「待確認」 |
| watcher 自身停機 | 不會有任何通知；不在本服務範圍 |

**回復**：`docker compose down` 即停止監視，受測系統不受影響；`down -v` 一併刪除紀錄。
