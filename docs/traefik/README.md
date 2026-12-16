# 多主機 Traefik 入口

> 狀態：已上線。
> 何時讀：要調整共用入口的架構、憑證策略或接入規則時。要部署本服務讀 `services/traefik/README.md`；要把服務接上入口讀 `services/traefik/USAGE.md`（即說明頁內容）。

## 1. 目標

每台主機各跑**一個** Traefik，該主機上的 compose project 共用它當 HTTPS 入口，憑證自動簽發；想接入的人看說明頁就能自行接上。多台主機共用一個公網 IP 時，由其中一台當**外網入口主機**，其餘主機（**目標主機**）沒有 NAT，外網流量由入口主機依網域轉入；只支援內網的主機不必轉入。

範圍限 HTTP 系協定的服務；一般 TCP、UDP 服務不經本入口，邊界讀 `services/traefik/USAGE.md`〈適用範圍〉。

🚫 不接手主機既有服務（如 nginx）佔用的 port、不影響既有容器。

## 2. 選案

| 決策 | 採用 | 未採 |
|---|---|---|
| 部署單位 | **獨立 project `traefik`**，各服務以外部網路接入 | 放在 vpn-router 內：其 `down` 會斷其他服務入口 |
| 多主機 | **每台獨立 Traefik**，同一份 compose，差異放各主機 `.env` | Swarm overlay 共用單一入口：服務要改 stack、需 registry，且入口主機成單點；入口主機以 file provider 轉送：路由不能靠 label 自助接入 |
| 對外入口 | **主機 port 由 `TRAEFIK_PUBLIC_PORT` 設定**，預設 443；主機 443 被既有服務佔用時改用其他 port（如 8443），由防火牆把外部 443 轉進來。主機 443 上另有前置代理（如 nginx）依 SNI 轉入時（前置代理設定與憑證同步不屬本 repo），網址可不帶 port，由 `TRAEFIK_URL_PORT` 告知說明頁；前置代理應只放行私有網段（含主機上的容器） | 搶用主機 80/443：會影響既有服務 |
| HTTP 入口 | **`web` entrypoint（:80），主機 port 由 `TRAEFIK_HTTP_PORT` 設定，不跳轉 HTTPS**；留空時只綁 loopback，等同不開放 | 主機 80 被既有服務佔用時強用 80：影響既有服務；跳轉 HTTPS：HTTP 要能直接使用 |
| 內外網區隔 | **預設以 hostname 控制**：服務只寫內網名稱，不做來源或入口隔離；僅用於開發測試，安全與保密等級低，接受此風險。**開發測試環境建議設定：只開內網的服務要擋外網帶內網名稱連入時，router 加 `ClientIP` 只放私有網段與 VPN 網段；掛對外網域且外網只開給特定來源時，拆內外兩個 router、各以 `ClientIP` 限制**：外網 router 只放允許清單，內網 router 只放私有網段與 VPN 網段（內部來源不受允許清單限制，外網帶內網名稱連入不匹配）；前提是外網經防火牆 DNAT 直連 Traefik，連線來源即真實公網 IP。寫法讀 `services/traefik/USAGE.md`〈只開內網〉〈限制外網來源〉 | 外網專用 entrypoint：防火牆與 DNS 都無法把同一網域的內外網流量分開，且要改 entrypoint 契約、同步所有接入方；`ipAllowList` 放行本環境公網 IP：DDNS 下要自動更新，維運成本高；限來源改讀 `X-Forwarded-For`：連線來源已足以判斷，無須增加 XFF 策略；限來源的服務改用只掛對外網域的專用容器：拆 router 即可在同一容器達成 |
| 根網域 | **兩組**：`TRAEFIK_BASE_DOMAIN`（對外）、`TRAEFIK_LAN_DOMAIN`（內網，DNS 指該主機 LAN IP），皆由 `.env` 設定；每個 router 同時列兩者（外網限來源時依〈內外網區隔〉拆成兩個 router，合起來列滿；不開外網的服務只列內網網域）。只支援內網的主機 `TRAEFIK_BASE_DOMAIN` 留空，router 只列內網網域 | 只用對外網域：路由器不支援 NAT loopback 時 LAN 內連不到 |
| 憑證 | **Let's Encrypt 萬用字元憑證**，一張涵蓋兩組根網域與其 `*.`，Cloudflare DNS-01；接入方只開 TLS，不另申請 | 各 router 各自申請：每個新網域都要等簽發、消耗頻率額度 |
| 說明頁 | **`https://traefik.<TRAEFIK_LAN_DOMAIN>`，同時是內部來源的預設頁（根網域、主機 IP 與沒有對應路由的名稱都顯示它），來源只限私有網段與 VPN 網段**，渲染 `services/traefik/USAGE.md` | 對網際網路公開：內容含內部網段與 IP；另開 LAN 專用 HTTP port：多一個入口與 port；同時掛對外網域：白名單內的使用者多半走不到（LAN 不支援 NAT loopback 時連不到、支援時來源是公網 IP 被擋，遠端經當地網路出去），掛了也沒用 |

## 3. 接入契約

- **組成**：共用網路與網段、Traefik 固定 IP、entrypoint、certresolver、啟用 label、命名前綴；各項的值與寫法讀 `services/traefik/USAGE.md`（說明頁要讓接入者一頁看完，故值只寫在該處）。
- **設計理由**：固定 IP 供接入方設 trusted proxy；`exposedbydefault=false` 防止既有容器被誤路由；命名前綴因 router／service 名稱整台共用。
- **穩定性**：變更任一項即為破壞性變更，須同步所有接入方。

## 4. 設定

- **DNS**：對外根網域跟著 DDNS 指公網 IP；LAN 根網域各自直接指該主機 LAN IP，LAN 內不經路由器、不依賴 NAT loopback；皆不走 Cloudflare proxy，以免攔下非標準 port 與 gRPC。兩組都含 `*.`，接入方用根網域下一層的名稱即可，不必再設 DNS。具體記錄讀 `services/traefik/README.md`〈1. Cloudflare DNS〉。
- **換內網網域（並行期）**：`TRAEFIK_LAN_DOMAIN` 直接換成新網域，說明頁隨之顯示新網域；舊網域填 `TRAEFIK_LEGACY_LAN_DOMAIN`，與新網域簽在同一張憑證（含 `*.`），已列舊網域的接入路由照常可用。接入方在並行期把 Host 改為新舊並列（HTTP router 一併改），新舊網址命中同一服務且保留原 Path、middleware、priority 與來源限制才算完成；新網址回說明頁表示該接入方尚未改。並行結束：接入方先移除 HTTPS、HTTP router 的舊 Host 並重新部署（本 repo 的 vpn-router 清空 `VPN_GUIDE_LEGACY_DOMAIN` 並重建），再清空 `TRAEFIK_LEGACY_LAN_DOMAIN` 並重建；變數只管憑證與說明頁，未移除的舊 Host 經 HTTP 仍可用。Cloudflare token 須涵蓋新舊網域所在的所有 zone。對外網域同理：`TRAEFIK_BASE_DOMAIN` 換新、舊網域填 `TRAEFIK_LEGACY_BASE_DOMAIN`，`TRAEFIK_EXTRA_DOMAIN` 換新時舊網域填 `TRAEFIK_LEGACY_EXTRA_DOMAIN`，一併簽入同張憑證。
- **只支援內網的主機**：`TRAEFIK_BASE_DOMAIN` 留空，憑證只簽內網網域與其 `*.`，說明頁不顯示外網示例。
- **TLS**：對外網域有 `*.` CNAME 時也會命中 `_acme-challenge`，追到 DDNS 網域就無法建 TXT，故設 `LEGO_DISABLE_CNAME_SUPPORT`，TXT 一律建在 Cloudflare。萬用字元只能用 DNS-01；DNS-01 只需 Cloudflare API 建 TXT，申請與續期不需對外開 80/443；生效檢查查公共 DNS，不受主機（含 VPN 推送）解析器影響。萬用字元憑證掛在 TLS default store（掛在 router 上無法正確簽出，traefik/traefik#12109），接入方 router 只設 `tls=true` 即以 SNI 取用；根網域外的名稱仍可用 certresolver `le` 單獨申請。
- **HTTP**：`tls=true` 的 router 只聽 TLS，走 HTTP 要另設 `entrypoints=web`、不設 tls 的 router，接入方自行決定是否提供。HTTP 為明文，只在沒有對外轉送的主機開放。
- **信任代理標頭**：`TRAEFIK_FORWARDED_TRUSTED_IPS` 列出的來源送來的 `X-Forwarded-*` 會被採用（Traefik 仍在 `X-Forwarded-For` 後追加連線來源），其他來源送來的由 Traefik 以連線來源覆寫；留空即不信任任何來源。只影響後端收到的標頭：`ClientIP` 規則只看連線來源、不讀 `X-Forwarded-For`，前置代理要讓真實來源參與判斷須改用 PROXY protocol（`TRAEFIK_PROXY_TRUSTED_IPS`）。主機上的程式經發布的 port（含 127.0.0.1）連入時，因 docker-proxy 轉送，Traefik 看到的來源是 `traefik-proxy` 閘道 `172.30.0.1` 而非 127.0.0.1，清單填 `172.30.0.1/32`。經 docker-proxy 轉送的連線來源都是這個閘道，故信任它即信任主機上的程式與經 IPv6 連入 HTTPS 入口的用戶端（主機有公網 IPv6 時須另評估），容器本身拿不到閘道 IP。🚫 不填整段 docker 網段，網段內的容器都能偽造標頭。
- **gRPC／長連線**：entrypoint 與後端逾時皆關閉，供 gRPC 等長連線服務（例：VPN 控制面）使用。
- **預設頁**：說明頁 router 用 `HostRegexp` 全匹配加 `ClientIP`、優先序 -1，接入方即使設優先序 1 也優先；內部來源打錯名稱或接入方未啟動時會看到說明頁而非 404，查路由看 log。以 IP 連線時憑證不含 IP，瀏覽器會警告。
- **說明頁**：網域只擋得住解析，擋不住外網直接帶 Host 連 HTTPS 入口，故在規則內以 `ClientIP` 限來源為三段私有網段（涵蓋 LAN 與使用私有網段的 VPN）及 VPN 網段（例：CGNAT 的 `100.64.0.0/10`），各主機共用同一規則、不必依網段調整；其餘來源不匹配，名稱正確的接入路由照常、錯誤回 Traefik 預設 404；VPN 遠端經 VPN 轉送的 LAN 網段連入。內容即 `services/traefik/USAGE.md`，接入規則因此只維護一份；文件在 git 中以 `wan.example.com`／`lan.example.com` 與預設 443（網址不帶 port）為通用示例，建置說明頁時代入 `.env` 的實際根網域，port 非 443 時網址補上 `:<port>`。
- 要部署、查變數、port 或維運指令時讀 `services/traefik/README.md`。

### 跨主機轉送

每台主機有一組對外網域（DNS 都指向同一個公網 IP），流量全部進入口主機的 Traefik，再依網域分流：

```mermaid
flowchart LR
    u([使用者]) -->|443| fw[防火牆] --> t1[入口主機 Traefik]
    t1 -->|入口主機的網域| s1[入口主機的服務]
    t1 -->|目標主機 A 的網域，TLS 直通| f2t2[目標主機 A Traefik] --> s2[目標主機 A 的服務]
    t1 -->|目標主機 B 的網域，TLS 直通| f3t3[目標主機 B Traefik] --> s3[目標主機 B 的服務]
```

- **直通**：入口主機只看 SNI，不解 TLS；憑證由目標主機以 DNS-01 自簽，`TRAEFIK_BASE_DOMAIN` 填該主機的對外網域。
- **設定**：路由寫在 `configs.tls` 的 `tcp` 區段，由 file provider 載入，目標在 `.env` 的 `FORWARD_*`；未設定的主機使用不會命中的佔位名稱。改動要重建該主機 Traefik。
- **開放範圍**：由目標主機的服務 `rule` 是否列對外網域決定，依〈內外網區隔〉只靠 hostname。
- **來源 IP**：以 PROXY protocol v2 把真實來源帶到目標主機，目標主機 `TRAEFIK_PROXY_TRUSTED_IPS` 只信任入口主機，外網開不存在的名稱回 404。內網經防火牆 hairpin 時來源是公網 IP，同樣視為外部。
- **單點**：入口主機停機時外網路徑全斷，內網網域不受影響。
- **入口主機自己的對外網域**：以 `TRAEFIK_EXTRA_DOMAIN` 加進 default store 的 SAN，與 `TRAEFIK_BASE_DOMAIN` 共用一張憑證；重建後到新憑證簽好前，約一兩分鐘會用 Traefik 預設憑證。

## 5. 上線、風險與回復

**上線驗收**：接入網域的憑證簽發者為 Let's Encrypt（驗證方式見 `services/traefik/USAGE.md`〈驗證憑證〉）；說明頁在 LAN 與 VPN 遠端可開（VPN 來源 IP 例：100.x，規則放行）；根網域、主機 IP 與不存在的名稱在內部來源顯示說明頁，在外網回 404；既有接入路由不受影響。目標主機與只支援內網的主機：憑證簽發者為 Let's Encrypt，內部來源經根網域、`traefik.`、不存在的名稱與主機 IP 都顯示說明頁。只開內網的服務：外網帶內網名稱連不到。外網限來源的服務：允許清單內的外部來源可開、清單外與外網帶內網名稱者連不到該服務；LAN 與 VPN 經內網網址可開。

| 風險 | 後果與對策 |
|---|---|
| 接入方重名 | 該路由失效；依 §3 命名規則 |
| 本 project 停機 | 該主機所有接入方入口中斷，其他主機不受影響；`restart: unless-stopped`，維運前通知接入方 |
| 網路名稱或 IP 變動 | 接入方連不到或不信任代理標頭；依 §3 視為破壞性變更 |
| hostname 不是安全邊界 | Host、SNI 都由用戶端填寫，Traefik 不管 DNS 怎麼解析，外網帶內網名稱（改 hosts、`curl --resolve`）就能連到未限來源的服務；內網根網域與其 LAN IP 在公共 DNS 查得到，只剩子名稱要猜。適用於開發測試環境；要提高安全或保密等級時，改採來源限制（〈內外網區隔〉）或獨立入口 |
| 內網 router 放行經 docker-proxy 的來源 | 前置代理、主機上的程式與經 IPv6 連入者，Traefik 看到的來源都是 `traefik-proxy` 閘道（落在 172.16.0.0/12），內網 router 一律放行；故依賴前置代理只放行私有網段。主機取得公網 IPv6 且防火牆放行時，外部可經 IPv6 帶內網名稱繞過來源限制，屆時改為 Traefik 只發布 IPv4 或另行評估 |
| Let's Encrypt 頻率限制 | 同網域約每週 5 次；測試先用 staging |
| Cloudflare token 分散多台 | token 範圍是整個 zone，任一台被入侵都能改所有 DNS 記錄；權限無法再縮，外洩時立即撤銷並重發 |

**回復**：`docker compose down`（保留 volume 即保留憑證）；接入方入口同時中斷。
