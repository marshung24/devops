# Zabbix 主機監控（中央＋受管端 passive proxy）

> 狀態：測試環境已部署，正式環境尚未上線；尚未驗證的項目見〈6. 驗收〉。
> 何時讀：要調整監控架構、中央與受管端的連線方式、存取邊界、本地保存或自定義項目規則時。要部署讀 `services/zabbix-server/README.md`（中央）與 `services/zabbix-proxy/README.md`（受管端）。

## 1. 目標

在受管主機部署採集端，收集主機 OS 指標、本機基本資料與自定義目標；中央集中判定、告警與檢視。

- **採集端只採集**：觸發條件、事故與告警都在中央計算；受管端不做判定。
- **中央拉取，連線頻率固定**：中央依固定週期向受管端整批取回資料，連線頻率不隨監控項目數與採集頻率增加。
- **離線不遺失**：中央連不到時，受管端在本地保存資料，恢復後補齊。
- **自定義目標**：API、SQL、Shell、Python 四種方式，各自設定頻率。

邊界：🚫 不得影響主機既有服務——受管端只新開 proxy 一個 port，不掛 docker socket、主機路徑唯讀；中央不 publish port。

## 2. 架構

```text
中央主機（services/zabbix-server）                 受管主機（services/zabbix-proxy，每台一份，主機網路）
  web ◀─ traefik（只限內網＋NetBird）                 passive proxy ─▶ SQLite（保存 168 小時）
  Server ─── TCP 10051、PSK、每 60 秒取資料 ───▶       │  執行 HTTP、SQL 項目
  PostgreSQL                                          └─ 127.0.0.1:10050 ─▶ agent2（OS、Shell、Python 項目）
                                                                              └─ 主機 /、/proc（唯讀、借主機 PID／UTS）
```

監控設定只存在中央資料庫，由 Server 定期下發給 proxy；受管端沒有自己的監控設定，只有連線參數與主機專屬的 UserParameter。

## 3. 選案

| 決策 | 採用 | 未採 |
|---|---|---|
| 平台 | **Zabbix 8.0 LTS**（8.0.0，支援至 2031-11） | 自建（Telegraf＋SQLite＋REST API）：判定、告警、網頁都要自己做；7.0 LTS：新建系統避開兩年內大版本升級。8.0.0 出現影響本案的缺陷時改釘 7.0 |
| 受管端 | **每台一個 passive proxy＋agent2**；proxy 本地 SQLite 暫存 | 只裝 agent 由中央直連：每個項目一次連線、無本地暫存；active proxy：受管端主動連中央，中央要開入口 |
| 拉取週期 | **取資料 60 秒、下發設定 300 秒**（Server 的 `ZBX_PROXYDATAFREQUENCY`／`ZBX_PROXYCONFIGFREQUENCY`，全部 proxy 共用） | 預設 1／10 秒：取資料與設定也接近每秒一次 |
| 中央入口 | **只有網頁與 API 走 traefik**；Server 不開 port | traefik TCP router 轉 10051：passive 模式 Server 只連出，不需入口；加密由 PSK 負責 |
| 網頁存取 | **Host 只列內網網域，`ClientIP` 限私有網段與 NetBird（100.64.0.0/10）**；登入由 Zabbix 帳號負責 | 開外網：監控資料與主機清冊屬內部資訊 |
| agent2 執行方式 | **容器，借主機網路、PID、UTS，主機 `/` 唯讀掛在 `/hostfs`、主機 `/dev` 唯讀掛入** | 主機直接安裝：不走 Compose 與 `install.sh`。容器內取不到主機值的項目由自訂範本補正（見〈5. 風險〉），補不了時改主機安裝 |
| 自定義腳本放置 | **主機專屬目錄（服務目錄外）唯讀掛入 agent2** | 放服務目錄：`install.sh` 的 `rsync --delete` 會刪掉；進版控會帶入實際位址 |

## 4. 契約

### 中央連受管端

| 項目 | 契約 |
|---|---|
| 方向與協定 | Server 主動連 proxy，Zabbix 協定，TCP `ZBX_LISTENPORT`（預設 10051） |
| 加密 | PSK；proxy 只接受 PSK 連線，中央 proxy 設定填同一組身分與金鑰 |
| 允許來源 | proxy 只接受 `ZBX_SERVER_HOST` 列出的位址；填受管主機實際看到的中央來源位址（可能是 NAT 後的位址） |
| 週期 | 每 60 秒取資料、每 300 秒下發設定，中央設定變更最慢 300 秒生效 |
| 連線樣態 | 取資料、下發設定各自一條短連線；另有 Zabbix 寫死的 task 詢問，上一輪結束後隔 1 秒再問，無法調整。task 詢問的實際間隔含連線與 TLS 握手時間，會隨網路延遲浮動，所以每 300 秒的連線數不是定值，但不隨項目數增加。單次取回達批量上限時立即再連取下一批，可由 `zabbix[proxy_history]`（proxy 待送筆數）觀察；兩份範本都沒有這個項目，要看時在受管主機另建 Zabbix internal 項目（未實測） |
| 本地保存 | proxy 以 disk 模式保存未取走資料 168 小時（`ZBX_PROXYOFFLINEBUFFER`，上限 720），proxy 重啟不遺失；超過即刪最舊資料，中央歷史出現缺口 |
| 補齊 | 中央停擺、連線中斷或 PSK 不一致期間，資料留在 proxy；恢復後下一次取資料補齊，報表允許延遲 1 小時 |

故障從發生到中央判定的最長延遲＝採集間隔＋取資料週期（60 秒）＋觸發條件時間窗。

### 自定義項目

| 方式 | Zabbix 項目類型 | 執行位置 | 設定位置 |
|---|---|---|---|
| API | HTTP agent | proxy | 中央網頁 |
| SQL | Database monitor（ODBC；驅動 PostgreSQL、MariaDB） | proxy | 中央網頁；密碼用 Secret 巨集 |
| Shell | Zabbix agent（UserParameter） | agent2 | 主機專屬目錄的 `*.conf`＋腳本 |
| Python | 同 Shell，指令為 `python3 <腳本>` | agent2 | 同上 |

- 頻率：各項目的 Update interval；逾時預設 3 秒。
- 鍵名：`custom.<目標>.<量測>`。
- 輸出：agent2 不看 UserParameter 的結束碼，Shell／Python 腳本一律在 stdout 輸出一行 JSON——成功 `{"value": <值>}`、失敗 `{"error": "<原因>"}`；項目加前處理「Check for error in JSON」（`$.error`）→ JSONPath（`$.value`），失敗即顯示為不支援並帶原因。
- 任意指令：`system.run` 停用、`UnsafeUserParameters=0`；只能執行受管主機上已宣告的 UserParameter。

### 告警信

中央匯入 `Gmail API` webhook 媒體類型（經 Gmail API OAuth 寄信，免應用程式密碼；中央需能連 Google API）與一個觸發動作：問題嚴重度 ≥ 警告時，問題開始與結束各寄一封；寄送失敗在 Reports › Action log 可見。OAuth 憑證放中央的 Secret 全域巨集，不進版控。

## 5. 風險與回復

- **容器視角**：官方 Linux 範本有幾項在容器內會取到容器的值（檔案系統掛載表、`/etc/passwd`、登入人數、套件數）。自訂範本「Linux by Zabbix agent2 container」以官方範本完整複製後補正，項目見 `services/zabbix-server/README.md`〈常用範本〉。上線時逐項與主機實際值比對，比不上的改主機安裝 agent2。
- **中央到受管端不通**：受管主機或公司防火牆未放行 proxy port 時，中央拉不到資料；部署前先做連通測試。
- **NAT 下來源限制失效**：中央經 VPN 等 NAT 路徑連入時，同一路徑上的其他來源在受管端也顯示為同一位址，`ZBX_SERVER_HOST` 擋不住它們。這時來源管控實際只靠 PSK，PSK 金鑰外流等同開放 proxy。
- **網路路徑間歇中斷**：曾觀測到中央連 proxy 時 TCP 連得上，但 TLS 握手被重置或逾時，proxy 在中央離線數分鐘後自行恢復。同時段另一套 HTTP 外部探測也全部逾時，因此研判是網路路徑中斷，不是受管端故障。資料留在 proxy，恢復後補齊；排查見 `services/zabbix-server/README.md`〈排障〉。
- **離線超過保存時數**：最舊資料被刪；長時間停中央前先評估是否調高 `ZBX_PROXYOFFLINEBUFFER`。
- **回復**：受管端 `docker compose down` 即停止採集（保留 volume 中未取走的資料）；中央 `docker compose down` 不影響受管端採集，恢復後補齊。中央資料全在 volume `db`，升級前先備份。

## 6. 驗收

- 中央網頁從內網可登入、預設密碼已失效；外網來源得到 404。
- 受管主機的 OS 指標、主機名、OS 名稱與主機實際值一致；四種自定義方式各有一個項目正常取值，腳本失敗時顯示原因。
- 加監控項目後，每 300 秒中央連 proxy 的連線數不超過加項目前的上限；受管主機沒有連往中央的連線。
- 中央停擺 72 小時後恢復，1 小時內停擺期間的資料都查得到，同一項目相鄰兩筆的時間差不超過兩個採集間隔。
- 非中央來源與錯誤 PSK 連 proxy 都被拒絕。
- 問題開始與結束各收到一封信，信中有主機、問題名稱、嚴重度與開始時間，恢復信另有結束時間；寄信失敗時 Action log 顯示原因。
- 受管主機只多一個 proxy port，既有服務照常。

尚未驗證的項目：

- 72 小時停擺：只驗過中央停擺約 15 分鐘、期間重啟 proxy，恢復後無缺口。
- 外網來源得到 404、NetBird 來源登入：未測。
- 非中央來源被拒：測試環境中央經 NAT 連入，無法區分來源（見〈5. 風險與回復〉）；錯誤 PSK 被拒已驗證。
- 恢復信列出開始時間：媒體類型已加這一行，未重新收信確認。
