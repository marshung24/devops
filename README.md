# devops
各式維運工具

## 目錄

- `docs/<主題>/`：設計規格——要了解為何這樣做、選案、風險與上線／回復程序時讀。
- `services/<服務>/`：可部署的服務（compose、映像、`.env.example`）——要部署、調參數或排查時讀其 README。README 會隨服務安裝到主機，`tools/install.sh` 安裝時自動在標題下加註作者（該檔第一次 commit 者）與最後更新（最後一次 commit 者與日期），原檔不必手寫。
- `tools/install.sh [-n] [-p <profile>] <服務> <ssh 主機>`：把 `services/<服務>/` 同步到主機 `~/<服務>/`（不啟動；刪除主機多餘檔案，設定檔依序找 `-p` 指定的 `.env.<profile>`（不存在即報錯）、`.env.<主機名>`、`.env`，本機有才覆蓋、都沒有就保留主機那份；本機設定檔的 `INSTALL_HOSTS` 須列出目標主機，否則中止，空值時補填本次主機；`-n` 只列變動）。
- `tools/run.sh [up|down|start|stop|restart|list] <服務> <ssh 主機> [compose 服務...]`：在主機 `~/<服務>/` 執行對應的 `docker compose` 指令（`up` 帶 `-d`）；省略指令或 `list` 列出該服務的容器與狀態。
- `tools/system/create-admin-user.sh [-k '<ssh 公鑰>'] [-p '<密碼雜湊>'] <帳號>`：在主機上以 sudo 執行（不經 ssh 參數），建立具管理權限的帳號（加入 sudo、docker 等附加群組，主機沒有的群組略過）；帳號已存在則只補密碼、群組與公鑰。`-p` 給 `openssl passwd -6` 產生的雜湊，未給則互動設密碼（需 tty，經 ssh 時加 `-t`）。

## 索引

| 主題 | 設計 | 服務 | 摘要 |
|---|---|---|---|
| vpn-router | [docs/vpn-router](docs/vpn-router/README.md) | [services/vpn-router](services/vpn-router/README.md) | 由 LAN 內一台轉送主機取代路由器的 VPN／靜態路由：LAN 經 DHCP Option 121、遠端經自架 NetBird，前往目標網段經轉送主機的專線；遠端另可進 LAN；依賴 traefik；說明頁 `https://<VPN_GUIDE_DOMAIN>`（限 LAN／NetBird 等內部來源） |
| traefik | [docs/traefik](docs/traefik/README.md) | [services/traefik](services/traefik/README.md) | 各主機共用 HTTPS 入口：各 project 經外部網路 `traefik-proxy` 接入，Let's Encrypt（Cloudflare DNS-01），對外 port 由 `TRAEFIK_PUBLIC_PORT` 設定；說明頁 `https://traefik.<TRAEFIK_LAN_DOMAIN>`（限 LAN／VPN） |
| docker-registry | [docs/docker-registry](docs/docker-registry/README.md) | [services/docker-registry](services/docker-registry/README.md) | 內網開發用 image 暫存區（`registry:3`）：經 traefik 提供 `https://<REGISTRY_DOMAIN>`，同網址為說明頁（image 清單與使用須知），限 LAN／NetBird 來源，寫入可選用帳密；依賴 traefik |
| portainer | [docs/portainer](docs/portainer/README.md) | [services/portainer](services/portainer/README.md) | 既有 Portainer CE 改由 compose 管理並經 traefik 提供內網 `https://portainer.<TRAEFIK_LAN_DOMAIN>`（限 LAN／NetBird），原 9443／8000 照舊，沿用 volume `portainer_data` 不動設定與帳號；依賴 traefik |
| monitor-agent | [docs/monitor-agent](docs/monitor-agent/README.md) | [services/monitor-agent](services/monitor-agent/README.md) | 受管主機收集器（純 Go 單一執行檔，非 docker compose）：依設定定時取樣 OS／程序／網路／HTTP／NiFi 或自訂 script，結果存本機暫存，經 HTTPS API（token＋來源白名單）由中央拉取；Linux（systemd）與 macOS（launchd）以專用帳號常駐，安裝改用 `build.sh` 建置後 `tools/install.sh` 同步、主機上手動放服務檔 |
| hes-proxy-watcher | [docs/hes-proxy-watcher](docs/hes-proxy-watcher/README.md) | [services/hes-proxy-watcher](services/hes-proxy-watcher/README.md) | HES proxy 監視（Python 標準函式庫單一容器）：定期檢查 NiFi、後端、前端與登入，SQLite 留紀錄，儀表板網頁 `https://hes-proxy-watcher.<TRAEFIK_LAN_DOMAIN>`（Basic Auth＋限 LAN／NetBird），故障與恢復經 Gmail API 寄信、可另送 LINE；依賴 traefik |
