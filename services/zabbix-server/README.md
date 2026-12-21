# zabbix-server：Zabbix 中央（安裝設定）

> 何時讀：要部署中央、首次設定（改密碼、告警信、註冊受管主機）、匯入範本或排查時。要知道架構、選案與契約，讀 [docs/zabbix/README.md](../../docs/zabbix/README.md)；受管端部署讀 [services/zabbix-proxy/README.md](../zabbix-proxy/README.md)。

PostgreSQL＋Zabbix Server＋網頁三個容器。網頁經主機共用 Traefik 提供 `https://<ZABBIX_DOMAIN>`（只限 LAN／NetBird 來源）；Server 只主動連出到各受管主機的 proxy 與 Google API（寄告警信），不 publish port。

## 前提

- 本主機的 traefik 已啟動（建立網路 `traefik-proxy`、提供 `*.<TRAEFIK_LAN_DOMAIN>` 憑證），見 [services/traefik/README.md](../traefik/README.md)。
- 本主機連得到各受管主機的 proxy port（受管端 README〈連通測試〉）。

## 安裝

本機建立 `.env.<主機名>`，填 `ZABBIX_DOMAIN` 與 `POSTGRES_PASSWORD`（`openssl rand -hex 24`），同步並啟動：

```bash
cp services/zabbix-server/.env.example services/zabbix-server/.env.<主機名> && vi services/zabbix-server/.env.<主機名>
tools/install.sh zabbix-server <ssh 主機>
tools/run.sh up zabbix-server <ssh 主機>
```

首次啟動 Server 會建資料庫結構，約 1～2 分鐘；`docker compose logs -f server` 出現 `server #0 started` 即完成。

## 首次設定

以下都在網頁操作，設定存在中央資料庫。

1. **改預設密碼**：以 `Admin`／`zabbix` 登入，User settings › Profile › Change password 立即改掉。改完以舊密碼登入須失敗。
2. **告警信**：
   - Alerts › Media types › Import：匯入 `templates/mediatype-gmail-api.yaml`，建立媒體類型 `Gmail API`（webhook，經 Gmail API 寄信，不需應用程式密碼）。
   - Administration › Macros：建三個 Secret text 全域巨集 `{$GMAIL.CLIENT_ID}`、`{$GMAIL.CLIENT_SECRET}`、`{$GMAIL.REFRESH_TOKEN}`，值取自寄信帳號的 OAuth 憑證（範圍需含 `gmail.compose` 或 `gmail.send`）。中央須能連 `oauth2.googleapis.com`、`gmail.googleapis.com`。
   - Users › User groups：建通知用群組（例：`Notify`），Frontend access 設 Disabled，Host permissions 對受管主機所在的主機群組（例：`Linux servers`）給 Read。Zabbix 只寄信給對該主機有讀取權限的使用者，少了這步動作照樣觸發但不會寄出。
   - Users › Users：建通知用使用者（例：`notify`），群組選上一步的群組、Role 選 User role，Media 選 `Gmail API`，每位收件人加一筆，嚴重度全勾。
   - Alerts › Actions › Trigger actions：建動作，條件「Trigger severity ≥ Warning」；Operations 以 `Gmail API` 寄給上述使用者，Recovery operations 同樣寄一次。訊息用媒體類型內建範本。
3. **匯入常用範本**：見〈常用範本〉。
4. **註冊受管主機**：每台受管主機部署 zabbix-proxy 後，見〈註冊受管主機〉。

## 註冊受管主機

前提：受管主機的 zabbix-proxy 已啟動，且本主機實測連得到其 proxy port。

1. Administration › Proxies › Create proxy：
   - Proxy name：受管端 `.env` 的 `ZBX_HOSTNAME`（大小寫一致）
   - Proxy mode：Passive；Interface：受管主機位址與 `ZBX_LISTENPORT`
   - Encryption › Connections to proxy：PSK；PSK identity／PSK 填受管端 `.env` 的 `ZBX_TLSPSKIDENTITY`／`ZBX_TLSPSK`
2. Data collection › Hosts › Create host：
   - Host name：受管主機名；Monitored by：Proxy，選上一步的 proxy
   - Interfaces：Agent，IP `127.0.0.1`、port `10050`（proxy 在受管主機本機取 agent2）
   - Templates：`Linux by Zabbix agent2 container`
   - Inventory：Automatic
3. 確認：Administration › Proxies 的 Last seen 在 60 秒內更新；主機的 Availability 轉綠；Monitoring › Latest data 有值。

中央設定變更（加項目、改範本）最慢 300 秒後下發到 proxy；要立即生效在 proxy 清單選該 proxy 按 Refresh configuration。

## 常用範本

| 範本 | 用途 | 檔案 |
|---|---|---|
| Linux by Zabbix agent（官方內建） | CPU、記憶體、負載、磁碟、網卡、行程、開機時間等 OS 指標與觸發條件 | — |
| Linux by Zabbix agent2 container | 上列官方範本的完整複製，補正 agent2 跑在容器內的差異：檔案系統只收 `/hostfs` 下的主機掛載、新增主機發行版名稱（讀 `/hostfs/etc/os-release`）、`/etc/passwd` 校驗改讀主機檔、停用容器內取不到的登入人數與套件數，網路與磁碟 I/O 改為每分鐘；受管主機套這個 | `templates/linux-agent2-container.yaml` |

匯入：Data collection › Templates › Import，選檔案，勾 Create new 與 Update existing。改了範本就從網頁 Export 成 YAML 覆蓋 `templates/` 的檔案並提交。

自訂範本是複製不是連結：連結時對繼承項目改的間隔與停用不會隨 YAML 匯出。代價是官方範本更新不會自動帶入，升級大版時要以新版官方範本重做一次相同修改。

## 常用操作

啟停與狀態用 `tools/run.sh [up|down|start|stop|restart|list] zabbix-server <主機>`；其餘在主機 `~/zabbix-server/` 執行。

| 目的 | 指令 |
|---|---|
| 看 log | `docker compose logs -f server`（`web`、`postgres` 同） |
| 備份資料庫 | `docker compose exec -T postgres pg_dump -U zabbix -Fc zabbix > ~/zabbix-db-$(date +%F).dump`（放服務目錄外，避免同步時被刪） |
| 還原 | 停 `server`、`web` 後 `docker compose exec -T postgres pg_restore -U zabbix -d zabbix --clean < <備份檔>` |
| 升級 | 先備份，改 `compose.yaml` 的 Zabbix image 版本（server 與 web 同版），同步後 `docker compose up -d`；Server 啟動時自動升級資料庫結構，不支援降版 |

## 排障

| 現象 | 檢查 |
|---|---|
| 網頁 404 | 來源不在私有網段或 NetBird；`ZABBIX_DOMAIN` 與瀏覽器網址不同；traefik 未啟動 |
| proxy 的 Last seen 不更新 | 本主機連不到受管主機 proxy port（受管端 README〈連通測試〉）；PSK 身分或金鑰兩邊不一致；受管端 `ZBX_SERVER_HOST` 沒列本主機的來源位址（受管端 log 有 `connection from ... rejected`） |
| proxy 間歇離線數分鐘後自行恢復 | `docker compose logs server` 有連 proxy 失敗（TLS 握手被重置或逾時），但受管端 README〈連通測試〉的 `nc -zv` TCP 連得上：查同時段走同一路徑的其他服務或探測是否也逾時，是的話屬網路路徑中斷，找網路維運，受管端不用處理。資料留在 proxy，恢復後補齊 |
| 信沒寄出 | Reports › Action log 看失敗原因（媒體類型重試 3 次、間隔 10 秒後才記失敗）：`oauth2.googleapis.com ... HTTP 400: invalid_grant` 為 refresh token 失效或被撤銷，需重新授權後更新 `{$GMAIL.REFRESH_TOKEN}`；`invalid_client` 為 client ID 或 secret 錯誤；`gmail.googleapis.com ... HTTP 403` 為授權範圍不足 |
