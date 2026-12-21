# zabbix-proxy：Zabbix 受管端（安裝設定）

> 何時讀：要在受管主機部署採集端、加自定義監控項目或排查時。要知道架構、選案與契約，讀 [docs/zabbix/README.md](../../docs/zabbix/README.md)；中央部署與註冊讀 [services/zabbix-server/README.md](../zabbix-server/README.md)。

每台受管主機一份，兩個容器都用主機網路：

- **proxy**（passive）：由中央每 60 秒連入取資料，中央連不到時資料存在本地 SQLite（預設保存 168 小時）；執行 API（HTTP）與 SQL（ODBC）項目。對中央開放 `ZBX_LISTENPORT`，只接受 `ZBX_SERVER_HOST` 來源與 PSK。
- **agent2**：只聽 `127.0.0.1:10050` 給 proxy 取值；借主機 PID、UTS 命名空間，主機 `/` 唯讀掛在 `/hostfs`、主機 `/dev` 唯讀掛入（磁碟 I/O 用），採集主機 OS 指標與 Shell／Python 項目。不掛 docker socket、不用 privileged。

映像在主機上建置：proxy 加 PostgreSQL、MariaDB ODBC 驅動，agent2 加 python3。

## 前提

- 主機的 `ZBX_LISTENPORT`（預設 10051）與 agent2 的 10050 未被佔用（例：主機已裝 Zabbix agent）：`ss -ltn | grep -E ':1005[01]\b'` 無輸出。
- 中央主機連得到本主機這個 port（見〈連通測試〉）；公司或主機防火牆要放行。

## 安裝

1. 本機建立 `.env.<主機名>`，填 `ZBX_HOSTNAME`、`ZBX_SERVER_HOST`、`ZBX_TLSPSKIDENTITY` 與 `ZBX_TLSPSK`（`openssl rand -hex 32`）：

   ```bash
   cp services/zabbix-proxy/.env.example services/zabbix-proxy/.env.<主機名> && vi services/zabbix-proxy/.env.<主機名>
   tools/install.sh zabbix-proxy <ssh 主機>
   ```

2. 在主機建立主機專屬目錄（`ZBX_LOCAL_DIR`，預設 `~/zabbix-proxy-local`），沒有自定義項目也要建，否則 docker 會以 root 建空目錄：

   ```bash
   mkdir -p ~/zabbix-proxy-local
   ```

3. 先做〈連通測試〉，通過後啟動：`tools/run.sh up zabbix-proxy <ssh 主機>`（首次會建置映像）。
4. 到中央註冊 proxy 與主機（中央 README〈註冊受管主機〉），PSK 填同一組。

## 連通測試

確認中央連得到本主機 proxy port，並取得本主機看到的中央來源位址（填 `ZBX_SERVER_HOST`）。在啟動 proxy 前、中央已啟動後做；`ZBX_LISTENPORT` 不是 10051 時兩邊的 port 一起改：

```bash
# 受管主機：暫時聽 proxy port，收到一次連線即印出來源並結束
docker run --rm --network host alpine nc -lv -p 10051
# 中央主機：從 Server 容器所在網路連過去（與 Server 實際路徑相同）
docker run --rm --network zabbix-server_backend alpine nc -zv -w 5 <受管主機位址> 10051
```

受管端印出的 `from ...` 位址就是要填進 `ZBX_SERVER_HOST` 的值。中央顯示逾時或拒絕，表示防火牆未放行。

經 VPN 等 NAT 路徑時，印出的可能是路由器的位址，同一路徑的其他來源也會是它；這時來源限制擋不住它們，只靠 PSK（設計文件〈5. 風險與回復〉）。

## 自定義項目

四種方式，頻率都在中央項目的 Update interval 設定，逾時預設 3 秒。鍵名用 `custom.<目標>.<量測>`。

### API 與 SQL：只在中央設定

由 proxy 執行，受管主機不用動。在中央主機（或範本）建項目：

| 方式 | 項目設定 |
|---|---|
| API | Type：HTTP agent；URL 例 `http://127.0.0.1:8080/health`（proxy 用主機網路，可連本機服務）；要取 JSON 欄位就加 JSONPath 前處理 |
| SQL | Type：Database monitor；Key 例 `db.odbc.select[custom.app.orders,,"Driver=PostgreSQL;Server=127.0.0.1;Port=5432;Database=app"]`；User name／Password 用主機的 Secret 巨集（例 `{$APP.DB.USER}`／`{$APP.DB.PASSWORD}`）；SQL query 例 `select count(*) from orders where created_at > now() - interval '1 hour'`。MariaDB／MySQL 的 `Driver=MariaDB` |

SQL 用的資料庫帳號只給唯讀權限。

### Shell 與 Python：放主機專屬目錄

由 agent2 執行。在主機專屬目錄放 `*.conf`（宣告鍵與指令）與腳本，容器內路徑為 `/etc/zabbix/zabbix_agentd.d/`。範例在 `examples/`：

| 檔案 | 鍵 | 說明 |
|---|---|---|
| `custom.conf` | — | 兩個範例的 UserParameter 宣告 |
| `host_uptime.sh` | `custom.host.uptime` | Shell：主機開機秒數 |
| `file_age.py` | `custom.file.age[<主機路徑>]` | Python：主機上某檔案距今未更新秒數 |

腳本規則：

- 一律在 stdout 輸出一行 JSON：成功 `{"value": <值>}`，失敗 `{"error": "<原因>"}`。agent2 不看結束碼，只能靠 JSON 回報失敗。
- 讀主機檔案用 `/hostfs` 開頭的路徑；`/proc` 已是主機視角。
- 以 uid 1997 執行，只能讀其他人可讀的主機檔案。

套用：

```bash
# 本機複製範例到主機專屬目錄（或自己寫），再重啟 agent2
scp services/zabbix-proxy/examples/* <ssh 主機>:zabbix-proxy-local/
tools/run.sh restart zabbix-proxy <ssh 主機> agent2
# 主機上試跑
docker exec zabbix-agent2 zabbix_agent2 -t custom.host.uptime
```

中央建項目：Type：Zabbix agent；Key 同上；前處理兩步：Check for error in JSON（`$.error`）→ JSONPath（`$.value`）。

## 常用操作

啟停與狀態用 `tools/run.sh [up|down|start|stop|restart|list] zabbix-proxy <主機> [proxy|agent2]`；其餘在主機 `~/zabbix-proxy/` 執行。

| 目的 | 指令 |
|---|---|
| 看 log | `docker compose logs -f proxy`（`agent2` 同） |
| 試取 agent2 的值 | `docker exec zabbix-agent2 zabbix_agent2 -t <鍵>`；少數鍵（例：`system.cpu.num`）測試模式回 `ZBX_NODATA`，改看中央 Latest data |
| 升級 | 改 `proxy/Dockerfile`、`agent2/Dockerfile` 的版本（須與中央同一大版），同步後 `docker compose up -d --build` |
| 換 PSK | 改 `.env` 的 `ZBX_TLSPSK`，同步後 `docker compose up -d proxy`，再到中央改同一組 |

`docker compose down -v` 會刪除尚未被中央取走的資料。

## 排障

| 現象 | 檢查 |
|---|---|
| 中央 Last seen 不更新 | `docker compose logs proxy`：有 `connection from "<位址>" rejected` 表示 `ZBX_SERVER_HOST` 沒列該位址；有 `TLS handshake ... binder does not verify` 表示兩邊 PSK 不一致，改回一致後資料會補齊；`Message from <位址> is missing header` 是未加密或非 Zabbix 協定的連線，已被忽略；沒有任何連入紀錄表示中央連不到（〈連通測試〉） |
| 主機 Availability 紅 | agent2 未啟動；中央主機介面不是 `127.0.0.1:10050`；`docker exec zabbix-agent2 zabbix_agent2 -t agent.ping` |
| 自定義項目不支援 | 中央項目顯示的原因：`Unsupported item key` 為鍵未在 `*.conf` 宣告（`system.run` 也是這個）；`Timeout occurred while gathering data` 為腳本超過逾時（預設 3 秒）。`docker exec zabbix-agent2 zabbix_agent2 -t <鍵>` 試跑；改了 `*.conf` 要重啟 agent2 |
| SQL 項目失敗 | `Driver=` 名稱要是 `PostgreSQL` 或 `MariaDB`；`docker exec zabbix-proxy odbcinst -q -d` 列出可用驅動 |
