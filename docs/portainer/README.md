# Portainer 經 Traefik 內網接入

> 狀態：已上線。
> 何時讀：要調整 Portainer 的入口、存取邊界或資料保存方式時。要部署讀 `services/portainer/README.md`。

## 1. 目標

各主機既有的 Portainer CE（以 `docker run` 建立、資料在 volume `portainer_data`）改由 repo 的 compose 管理，並經主機共用 Traefik 提供內網網址 `https://portainer.<TRAEFIK_LAN_DOMAIN>`，免看自簽憑證警告。

邊界：只限內網（LAN／NetBird），不開外網；原 9443、8000 入口照舊；🚫 不得影響既有設定與帳號密碼。

## 2. 選案

| 決策 | 採用 | 未採 |
|---|---|---|
| 管理方式 | **compose 重建同名容器，volume 以 external 沿用 `portainer_data`**，轉換前先備份 | 保留 `docker run` 只接網路：label 無法加在既有容器上，Traefik 讀不到路由 |
| 版本 | **釘住版本（compose 的 image tag），與轉換前容器同版** | `latest`：重建時可能拉到新版並遷移資料庫，Portainer 不支援降版 |
| 後端 | **Traefik 轉容器內 HTTP 9000** | 轉 9443：自簽憑證須另設 `insecureSkipVerify` 的 serversTransport |
| 存取控制 | **Host 只列內網網域，並以 `ClientIP` 限私有網段與 NetBird（100.64.0.0/10）**，與 docker-registry 同一組網段 | 只寫內網名稱：hostname 不是安全邊界；Portainer 可操控整台 docker |
| 原入口 | **9443、8000 照舊 publish** | 拿掉：既有使用者以 9443 直連；8000 是 Edge agent 通道，未確認無人使用 |

## 3. 風險與回復

- **資料**：重建只換容器，volume 不動；`docker compose down -v` 也因 external 不會刪除。回復：還原轉換前的 tar 備份，或以原 `docker run` 參數重建容器掛回同一 volume。
- **轉換空窗**：移除舊容器到 compose 起來前（數秒）Portainer 無法使用。

## 4. 驗收

LAN 內 `https://portainer.<TRAEFIK_LAN_DOMAIN>` 憑證為 Let's Encrypt、原帳號可登入且既有環境設定還在；`https://<主機 IP>:9443` 照常可用。
