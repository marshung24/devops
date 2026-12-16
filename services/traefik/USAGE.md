# 讓其他服務使用本主機共用 Traefik（接入者）

> 何時讀：要讓自己的 compose project 經本入口對外提供 HTTPS 時。本文即說明頁 `https://traefik.lan.example.com`（`traefik.<TRAEFIK_LAN_DOMAIN>`，只限私有網段與 VPN 來源）的內容。
> 前提：Traefik 已由維運者安裝並運作（安裝設定見同目錄 `README.md`）。你只需照下列方式修改**你自己的** `compose.yaml`，不必動 Traefik 的任何檔案。

## 適用範圍

本入口給走 HTTP 系協定的服務用：網站、REST API、gRPC、WebSocket。

MySQL、Redis、MQTT 等一般 TCP 服務與 UDP 服務不經本入口：明文連線裡沒有網域，無法依名稱分流，只能一個 port 對一個服務。要讓外部連入時：

- **直接連線**：在服務的 compose 做主機 port mapping，建議只綁主機內網 IP（例：`<主機內網 IP>:3306:3306`），供 LAN 與 VPN 使用。
- **網頁管理**：另架 Web 管理容器（例：phpMyAdmin、RedisInsight），網頁經本入口提供，管理容器再以容器內網路連到 DB。

**後端程式連 DB、Redis 這類要求低延遲的服務**：用容器內網路（容器名、compose 服務名或容器 IP），不要繞主機 port 或外部網域，路徑較長也較慢。

## 網址

每個服務取一個名稱，本主機的根網域各用一次；DNS 與萬用字元憑證都已涵蓋，不必再設。只涵蓋下一層，`a.b.wan.example.com` 不行。

| 用途 | 網址 |
|---|---|
| 外網 | `https://<名稱>.wan.example.com` |
| LAN 內 | `https://<名稱>.lan.example.com` |

> **換網域並行期**：內網網域已換成上表網域，舊網域 `legacy.example.com` 暫時仍可用。已接入者請把 Host 改為新舊並列，例 `` Host(`myapp.lan.example.com`) || Host(`myapp.legacy.example.com`) ``（HTTP router 一併改），並確認新網址開到的是自己的服務、不是本說明頁；舊網域停用日另行通知。

> **建議只用 LAN 內網址**：在公司 LAN 或連上 VPN 時使用；這個名稱解析到內網 IP，外網用網址連不到。但名稱不是安全邊界：Traefik 只看請求帶的 Host，不管 DNS 怎麼解析，有人改 hosts 或帶這個 Host 連外網入口就進得來；要擋外網依〈只開內網〉加來源限制，機敏服務不要接本入口。
>
> 外網網址會對所有人開放（只開給特定外部來源時見〈限制外網來源〉），要開之前請先評估必要性與安全性：是否真的需要從 LAN 與 VPN 以外連入、服務本身有沒有登入保護、資料是否敏感。

## compose 範例

以下以 project `myproj` 的服務 `myapp`（容器內聽 8080）為例。要點：接上外部網路 `traefik-proxy`、加 `traefik.enable=true`；router 列出本主機所有根網域、走 `websecure`、開 TLS；主機不必 publish port。

```yaml
services:
  myapp:
    image: ...
    networks: [proxy]
    labels:
      - traefik.enable=true
      - traefik.http.routers.myproj-web.rule=Host(`myapp.lan.example.com`)
      # 評估後確定要開外網時，改為：Host(`myapp.wan.example.com`) || Host(`myapp.lan.example.com`)
      - traefik.http.routers.myproj-web.entrypoints=websecure
      - traefik.http.routers.myproj-web.tls=true
      - traefik.http.services.myproj-web.loadbalancer.server.port=8080

networks:
  proxy:
    name: traefik-proxy
    external: true
```

改完在你的 project 目錄執行 `docker compose up -d`，再依下節確認憑證。

### 同時提供 HTTP

主機有開放 HTTP 時（`http://<名稱>.lan.example.com` 不是連線被拒；HTTP port 非 80 時網址要帶 port，請洽維運者），可再加一個 router，走 `web`、不設 tls，不會跳轉 HTTPS。HTTP 為明文，只用於內網：

```yaml
      - traefik.http.routers.myproj-web-http.rule=Host(`myapp.lan.example.com`)
      - traefik.http.routers.myproj-web-http.entrypoints=web
```

### 只開內網

開發測試環境建議設定：只寫內網名稱擋不住外網帶這個 Host 連入。服務不開外網時，在 rule 後加來源限制，只放行私有網段與 VPN 網段（下例 `100.64.0.0/10`）：

```yaml
      - traefik.http.routers.myproj-web.rule=Host(`myapp.lan.example.com`) && (ClientIP(`10.0.0.0/8`) || ClientIP(`172.16.0.0/12`) || ClientIP(`192.168.0.0/16`) || ClientIP(`100.64.0.0/10`))
```

- **原 rule 含 `||` 時整個加括號**：例 `` (Host(`a.lan.example.com`) || Host(`b.lan.example.com`)) && (ClientIP(...) || ...) ``；不加括號時 `&&` 先結合，前面的條件不受限制。
- **每個 router 都要加**：同一服務另有 `PathPrefix` 等路徑 router 或 HTTP router 時逐一加上，漏一個就從那個 router 進得來。
- **外部來源帶內網名稱連入**：不匹配，連不到服務。前提是外部連線到 Traefik 時保留真實公網 IP，且外部無法經 IPv6 或前置代理以私有來源進入；不確定主機是否符合時請洽維運者（限制見 `docs/traefik/README.md`〈上線、風險與回復〉）。
- **改在你的 compose 或其部署設定**：直接改執行中容器的 label，下次部署會被蓋掉。

### 限制外網來源

開發測試環境建議設定：外網只開給特定來源（例：合作廠商的固定出口 IP）時，把同列兩個網域的 router 拆成內外兩個：原 router 改為〈只開內網〉的內網 router（rule 只留內網網域，不改會照樣放行外網），再加外網 router，兩者指定同一 service：

```yaml
      # 內網：rule 依〈只開內網〉
      - traefik.http.routers.myproj-web.service=myproj-web
      # 外網：只列允許的外部公網 IP（CIDR）；多個來源寫成 (ClientIP(`A`) || ClientIP(`B`))
      - traefik.http.routers.myproj-web-wan.rule=Host(`myapp.wan.example.com`) && ClientIP(`203.0.113.10/32`)
      - traefik.http.routers.myproj-web-wan.entrypoints=websecure
      - traefik.http.routers.myproj-web-wan.tls=true
      - traefik.http.routers.myproj-web-wan.service=myproj-web
      - traefik.http.services.myproj-web.loadbalancer.server.port=8080
```

- **內部使用者**：LAN 與 VPN 一律用內網網址，不受外網允許清單限制；用外網網址會被擋（可能看到本說明頁）。
- **允許清單**：由你的服務自行決定與維護；對方 IP 會變動時不適用本做法。

## 驗證憑證

在 LAN 內用下列指令直連本主機查看憑證，`<網域>` 換成要查的名稱（如 `myapp.lan.example.com`）：

```bash
openssl s_client -connect lan.example.com:443 -servername <網域> </dev/null 2>/dev/null | openssl x509 -noout -issuer -ext subjectAltName
```

簽發者為 Let's Encrypt、SAN 含本主機根網域與其 `*.` 即成功；顯示 `TRAEFIK DEFAULT CERT` 表示憑證尚未簽好或網域不在涵蓋範圍，請洽維運者。

## 規則（接入契約，變更須同步所有接入方）

| 項目 | 規定 |
|---|---|
| 網路 | 接 `traefik-proxy`（172.30.0.0/24）；🚫 不得佔用 `172.30.0.10`（Traefik） |
| entrypoint | 一律寫 `entrypoints=websecure` |
| 網域 | rule 列出本主機所有根網域，漏列的網域連不到；不開外網的服務只列內網網域。限制外網來源時依〈限制外網來源〉拆成兩個 router，合起來列滿。只寫內網名稱不是安全邊界，外網仍可帶該 Host 連入；要擋外網依〈只開內網〉，機敏服務不要接本入口 |
| 憑證 | `tls=true`，自動取用萬用字元憑證；根網域外的名稱改用 `tls.certresolver=le` 單獨申請（該網域須在 token 可管理的 zone 內並自行設 DNS） |
| 命名 | router／service／middleware 以 `<project>-` 開頭；名稱整台共用，重名會被略過 |
| 信任代理標頭 | 後端要讀 `X-Forwarded-*` 時，trusted proxy 設 `172.30.0.10/32` |
