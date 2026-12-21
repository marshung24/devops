# hes-proxy-watcher：HES proxy 監視（安裝設定與排障）

> 何時讀：要安裝、調參數或排查本服務時。要知道為何這樣設計、判定規則依據與風險，讀 [docs/hes-proxy-watcher/README.md](../../docs/hes-proxy-watcher/README.md)；變數定義見同目錄 `.env.example`。

單一容器、單一 Python 程序（標準函式庫）：定期檢查 HES proxy 的 NiFi、後端、前端與登入，結果存 SQLite（named volume `hes-proxy-watcher_data`），經本主機 traefik 提供儀表板網頁（現況、區間統計與趨勢、檢查記錄、事故下鑽；Basic Auth＋只限私有網段與 NetBird），確認故障與恢復時以 Gmail API 寄信。不 publish port、不掛 docker socket。

| 對象 | 預設週期 | 檢查 |
|---|---|---|
| NiFi | 120 秒 | `GET {NIFI_API}/process-groups/{NIFI_PG_ID}` 停止／無效數；`GET {NIFI_API}/system-diagnostics` repository 用量 |
| 後端 | 120 秒 | `GET {BACKEND_URL}/api/app-version`，記版本 |
| 前端 | 120 秒 | `GET {FRONTEND_URL}/` 含 `FRONTEND_MARKER` |
| 登入 | 600 秒 | `POST {LOGIN_URL}/api/login` 後 `GET /api/account-authorization/{帳號}`；User-Agent `hes-proxy-watcher` |

逾時 10 秒；預設連續 5 次失敗開事故並寄故障信，故障中連續 2 次成功結束事故並寄恢復信；週期與次數可在 `.env` 調整；寄信失敗每 60 秒重送到成功。

## 前提

- 本主機的 traefik 已啟動（建立網路 `traefik-proxy`），見 [services/traefik/README.md](../traefik/README.md)。
- 主機連得到受測主機的 443 與 9010（受測主機在另一網段時，由主機路由或 [vpn-router](../vpn-router/README.md) 轉送）。
- 已備 Google OAuth 用戶端與 refresh token（範圍至少 `gmail.send`），寄件者為授權帳號。

## 安裝與啟動

```bash
# 本機以範本建立主機 myhost 的設定檔並填值（不進版控）；Basic Auth 雜湊用 htpasswd -nbB <帳號> <密碼> 產生
cp services/hes-proxy-watcher/.env.example services/hes-proxy-watcher/.env.myhost && vi services/hes-proxy-watcher/.env.myhost
# 同步部署檔到主機 ~/hes-proxy-watcher/，設定檔存成主機的 .env（只同步、不啟動）
tools/install.sh hes-proxy-watcher myhost
# 在主機建置並啟動
tools/run.sh up hes-proxy-watcher myhost
```

主機已有舊 image 時 `tools/run.sh up` 不會重建，程式有改要在主機 `~/hes-proxy-watcher/` 執行 `docker compose up -d --build`。

驗證：
- `docker compose logs watcher` 開頭印出遮蔽後的設定；缺必填變數時容器退出並列出變數名。
- LAN 內 `curl -u <帳號> https://hes-proxy-watcher.lan.example.com/api/overview` 回 200 的 JSON，不帶帳密回 401；外網來源帶相同 Host 回 404。瀏覽器開首頁會看到四張現況卡，首次開啟自動播放導覽。
- 容器內連得到受測主機：`docker compose exec watcher python -c "import socket; [socket.create_connection(('<HES_TARGET_HOST>', p), 5) for p in (443, 9010)]"` 無錯誤。

## 常用操作

在主機 `~/hes-proxy-watcher/` 執行；啟停與狀態用 `tools/run.sh [up|down|start|stop|restart|list] hes-proxy-watcher myhost`。

| 目的 | 指令 |
|---|---|
| 改 `.env` 後套用 | 本機改 `.env.<主機名>` 後 `tools/install.sh` 同步，再於主機 `docker compose up -d`（帳密與網域在 label，restart 不會更新） |
| 看 log | `docker compose logs -f watcher`（json-file，10 MB×3 輪替） |
| 查最新結果 | `docker compose exec watcher python -c "import sqlite3; c=sqlite3.connect('/data/watcher.db'); [print(r) for r in c.execute('select target,started_at,ok,stage,error_code,summary from probe_result order by id desc limit 8')]"` |
| 查未寄出的信 | 同上，SQL 改 `select * from notification where status='pending'` |
| 清空紀錄 | `docker compose down && docker volume rm hes-proxy-watcher_data && docker compose up -d` |
| 改儀表板頁面 | 頁面在 `watcher/static/index.html`（單檔、無建置步驟），API 在 `watcher/web.py`，規格見 docs §4；靜態檔在啟動時載入，改完要重建容器。導覽錨點是 `data-tour-id`，改版面時一併檢查導覽步驟，流程實質改變才升 `TOUR_VERSION` |
| 驗證故障信與恢復信 | 依「改 `.env` 後套用」把 `FRONTEND_MARKER` 改成不存在的字串，預設約 10 分鐘內收到前端故障信；還原後約 4 分鐘內收到恢復信。🚫 不用錯誤密碼製造登入失敗（原因見 docs §6「登入副作用」） |
| 跑單元測試（本機） | `cd services/hes-proxy-watcher && python3 -m unittest discover -s tests -v` |

## 排障

| 現象 | 原因與處理 |
|---|---|
| NiFi `pg:COUNT_EXCEEDED` | PG 內有停止或無效元件，到 NiFi 畫面查；確認為常態時調 `NIFI_MAX_STOPPED`／`NIFI_MAX_INVALID` |
| NiFi `pg:FIELD_MISSING:*` 或 `HTTP_404` | `NIFI_PG_ID` 錯誤或 NiFi 版本回應格式不同 |
| NiFi 原因「磁碟門檻超標（背壓風險）」 | content／flowfile repository 所在磁碟用量超過門檻，清理磁碟或 archive |
| `TIMEOUT`／`CONNECT` | 容器連不到受測主機：查主機路由、vpn-router 與受測主機服務。所有對象幾乎同時逾時、之後一起恢復時，多半是 watcher 到受測主機的網路路徑中斷而非服務故障，可比對同時段走其他 port 的監控；路徑恢復後各對象自動結束事故並寄恢復信 |
| `TLS_VERIFY` | `TLS_VERIFY=true` 但受測入口是自簽憑證；改回 `false` |
| 登入 `login:ERROR_PASSWD_WRONG` | 帳號改了密碼：更新 `.env` 並重建容器；錯誤密碼會被受測系統存進 login history，先手動確認新密碼 |
| 儀表板某區塊顯示「載入失敗」 | 該區塊的 API 失敗，其他區塊照常（失敗不連坐）；看 `docker compose logs watcher` 的 `[web]` 行 |
| 頁面多項同時失敗並提示「疑似共用入口或路徑故障」 | 後端、前端、登入走同一入口，先查入口 nginx 或網路 |
| 信未寄出、最後錯誤「token 換發失敗 HTTP 400 invalid_grant」 | refresh token 失效（OAuth 用戶端停在「測試」狀態時數天即失效）：重新授權、更新 `GMAIL_REFRESH_TOKEN` 後重建容器，積壓的信 60 秒內依序補寄 |
