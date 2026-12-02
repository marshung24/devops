# portainer：Docker 管理介面（安裝設定）

> 何時讀：要安裝、把既有 `docker run` 的 portainer 轉成本 compose、或排查時。要知道為何這樣接、存取邊界與風險，讀 [docs/portainer/README.md](../../docs/portainer/README.md)。

Portainer CE 經主機共用 Traefik 提供 `https://<PORTAINER_DOMAIN>`（只限 LAN／NetBird 來源）；原 `https://<主機 IP>:9443`（自簽憑證）與 8000 照舊。設定與帳號存在既有 named volume `portainer_data`，本 compose 以 external 沿用，不建新的。

## 前提

- 本主機的 traefik 已啟動（建立網路 `traefik-proxy`、提供 `*.<TRAEFIK_LAN_DOMAIN>` 憑證），見 [services/traefik/README.md](../traefik/README.md)。
- 主機已有 volume `portainer_data`（`docker volume inspect portainer_data`）；全新安裝先 `docker volume create portainer_data`。
- 既有 Portainer 未啟用 Settings 的「Force HTTPS only」：Traefik 轉送到 HTTP 9000，啟用時該設定存在 volume，轉換後內網網址回 502（9443 不受影響）。

## 安裝與轉換

本機建立 `.env.<主機名>` 填 `PORTAINER_DOMAIN`，同步到主機 `~/portainer/`：

```bash
cp services/portainer/.env.example services/portainer/.env.<主機名> && vi services/portainer/.env.<主機名>
tools/install.sh portainer <ssh 主機>
```

主機上既有容器由 `docker run` 建立、同名 `portainer`，要先移除才能由 compose 接手；資料在 volume，不受影響。在主機 `~/portainer/` 執行：

```bash
# 核對版本：須與 compose.yaml 的 image tag 相同，不符即中止（舊於 tag 先依 Portainer 升級程序升到同版；新於 tag 改 compose 的 tag）
# 顯示 latest 等浮動 tag 時，改看 Web 介面左下角的版本號
docker inspect portainer --format '{{.Config.Image}}'
# 備份 volume（設定與帳密）；還原：停容器後把 tar 解回 volume
docker run --rm -v portainer_data:/data -v "$PWD":/backup alpine tar czf /backup/portainer_data-$(date +%F).tgz -C /data .
# 停用並移除舊容器（不加 -v，volume 保留），由 compose 重建
docker stop portainer && docker rm portainer
docker compose up -d
```

`~/portainer/` 內的備份檔會在下次 `tools/install.sh` 同步時被刪除，要保留就移到服務目錄外。

驗證（在 LAN 內）：`https://<PORTAINER_DOMAIN>` 與 `https://<主機 IP>:9443` 都開到登入頁，原帳號可登入、既有環境設定還在；憑證簽發者為 Let's Encrypt（驗證方式見 `services/traefik/USAGE.md`〈驗證憑證〉）。

## 常用操作

啟停與狀態用 `tools/run.sh [up|down|start|stop|restart|list] portainer <主機>`；其餘在主機 `~/portainer/` 執行。

| 目的 | 指令 |
|---|---|
| 升級 | 先依上節備份 volume，改 `compose.yaml` 的 image 版本，同步後 `docker compose up -d`；Portainer 不支援降版，回復只能還原備份 |
| 看 log | `docker compose logs -f portainer` |
