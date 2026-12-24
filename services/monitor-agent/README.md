# monitor-agent：受管主機收集器（安裝設定）

> 何時讀：要在受管主機安裝、設定、撰寫自訂 script 或排查收集器時。要知道為何這樣設計、各層契約與風險，讀 [docs/monitor-agent/README.md](../../docs/monitor-agent/README.md)。

## 安裝與平台清冊

**平台清冊**（只支援以下三種）

| 平台 | 架構（`uname -m`） | 產物目錄 | 最低版本 |
|------|-------------------|----------|----------|
| Linux | `x86_64` | `dist/linux-amd64/` | 核心 3.10 以上，且以 systemd 管理服務 |
| Linux | `aarch64` | `dist/linux-arm64/` | 同上 |
| macOS | `arm64` | `dist/darwin-arm64/` | macOS 13 以上 |

Linux `aarch64` 與 macOS `arm64` 只驗過建置與不依賴平台的單元測試，未經實機驗證；首次使用前先自行確認安裝、常駐與 OS 取值。只支援 Linux 的能力在 macOS 記 `unsupported`，這條路徑只在 Linux 上以注入平台的單元測試驗過（見〈模組〉讀表方式）。

**建置**

在 repo 內執行 `services/monitor-agent/build.sh`，只需 docker（BuildKit，Docker 23 起預設），宿主不需安裝 Go。

- Go 版本：`go.mod` 宣告 `go 1.27`，建置映像固定 `golang:1.27.4`。
- 產物：`dist/<os>-<arch>/monitor-agent` 與 `monitor-agent-pull`，目標只有平台清冊三種；一律 `CGO_ENABLED=0`。`dist/` 不進版控，由 `tools/install.sh` 隨服務目錄同步到主機。
- 版本：取自 `VERSION`；commit 取 repo 的短 hash，本目錄有未提交變更時加 `-dirty`。`monitor-agent version` 可查。

**安裝佈局**

| 項目 | Linux | macOS |
|------|-------|-------|
| 執行檔 | `/usr/local/bin/monitor-agent` | `/usr/local/bin/monitor-agent` |
| 設定目錄（主設定檔 `agent.toml`） | `/etc/monitor-agent/` | `/usr/local/etc/monitor-agent/` |
| 狀態目錄（預設；收集器帳號擁有，0700） | `/var/lib/monitor-agent/` | `/usr/local/var/monitor-agent/` |
| 鎖目錄（收集器帳號擁有） | `/run/monitor-agent/`，由 unit 的 `RuntimeDirectory=` 每次啟動建立 | `/usr/local/var/run/monitor-agent/`，安裝時建立，0700 |
| 收集器帳號 | `monitor-agent`（系統帳號，shell 為 nologin） | `_monitoragent`（UID 小於 500，shell 為 `/usr/bin/false`） |
| 服務檔（範本在 `deploy/`） | `/etc/systemd/system/monitor-agent.service` | `/Library/LaunchDaemons/monitor-agent.plist` |
| log | journald（`journalctl -u monitor-agent`） | `/usr/local/var/log/monitor-agent/monitor-agent.log`（滿 10 MiB 輪替為 `.1`）；啟動前錯誤與 panic 在同目錄 `stderr.log` |
| reload | `sudo systemctl reload monitor-agent` | `sudo launchctl kill HUP system/monitor-agent` |

服務範本讓收集器開機自動啟動，異常或被強制結束後自動重啟（Linux 間隔 5 秒，macOS 由 launchd 決定）；Linux 停止時限 20 秒，長於收集器的停止時限。重開機後的實際啟動未經實機驗證，首次部署時另約時段確認。

**安裝**

1. 開發機建置並同步：`services/monitor-agent/build.sh`，再 `tools/install.sh monitor-agent <ssh 主機>`，整個目錄（含 `dist/`、`deploy/`、`config-example/`）同步到主機 `~/monitor-agent/`。
   - 本服務不用 `.env`：本機沒有 `.env*` 時 `install.sh` 不做 `INSTALL_HOSTS` 檢查、照常同步，結尾的「`.env` 尚未建立」提醒可忽略。
   - 同步會刪除主機 `~/monitor-agent/` 的多餘檔案，正式設定與 secret 一律放設定目錄，不放這裡。
   - 主機需有 rsync 與 sudo 權限；以下步驟在主機 `~/monitor-agent/` 下執行。
2. 建帳號與目錄（`sudo`）。

   Linux：

   ```sh
   sudo useradd --system --user-group --no-create-home --home-dir /nonexistent --shell /usr/sbin/nologin monitor-agent
   sudo install -d -m 0755 /etc/monitor-agent /etc/monitor-agent/tls /etc/monitor-agent/secrets
   sudo install -d -o monitor-agent -g monitor-agent -m 0700 /var/lib/monitor-agent
   ```

   macOS：先挑一個使用者與群組都未用、小於 500 的 ID。

   ```sh
   dscl . -list /Users UniqueID | awk '$2 >= 400 && $2 < 500'          # 已用的使用者 ID
   dscl . -list /Groups PrimaryGroupID | awk '$2 >= 400 && $2 < 500'   # 已用的群組 ID
   ID=<未用的 ID>
   sudo dscl . -create /Groups/_monitoragent PrimaryGroupID "$ID"
   sudo dscl . -create /Users/_monitoragent UniqueID "$ID"
   sudo dscl . -create /Users/_monitoragent PrimaryGroupID "$ID"
   sudo dscl . -create /Users/_monitoragent UserShell /usr/bin/false
   sudo dscl . -create /Users/_monitoragent NFSHomeDirectory /var/empty
   sudo dscl . -create /Users/_monitoragent Password '*'
   sudo install -d -m 0755 /usr/local/bin /usr/local/etc/monitor-agent /usr/local/etc/monitor-agent/tls \
     /usr/local/etc/monitor-agent/secrets
   sudo install -d -o _monitoragent -g _monitoragent -m 0700 /usr/local/var/monitor-agent /usr/local/var/run/monitor-agent
   sudo install -d -o _monitoragent -g _monitoragent -m 0755 /usr/local/var/log/monitor-agent
   ```

   `agent.state_dir` 改到別處時，該目錄同樣以收集器帳號擁有、0700 建立。`secrets/` 目錄由 root 擁有，收集器帳號只擁有其中的檔案：帳號失陷時無法在目錄內放 symlink，誘使 root 執行的換證工具寫到別處。
3. 依 `uname -m` 複製執行檔：

   ```sh
   case "$(uname -s)-$(uname -m)" in
     Linux-x86_64)  p=linux-amd64 ;;
     Linux-aarch64) p=linux-arm64 ;;
     Darwin-arm64)  p=darwin-arm64 ;;
     *) echo "不支援的平台：$(uname -sm)" >&2; p= ;;
   esac
   [ -n "$p" ] && sudo install -m 0755 "dist/$p/monitor-agent" /usr/local/bin/monitor-agent
   ```

4. 設定：把 `config-example/agent.toml` 複製成設定目錄下的 `agent.toml`（擁有者 root、`0644`），改 `agent.id` 與項目，範例項目引用的 secret 檔（如 `secrets/web-auth`）要建好或連同項目刪掉，缺檔會以 `secret_unreadable` 啟動失敗；macOS 另把 `agent.state_dir` 改成 `/usr/local/var/monitor-agent`。再依〈API 與測試工具〉的「憑證、token 與白名單」產生 TLS 與 token，權限規則見〈設定〉的檔案權限。
5. 放服務檔並啟用：

   ```sh
   # Linux
   sudo install -m 0644 deploy/monitor-agent.service /etc/systemd/system/
   sudo systemctl daemon-reload && sudo systemctl enable --now monitor-agent
   systemctl status monitor-agent

   # macOS（放入 /Library/LaunchDaemons 後開機自動載入）
   sudo install -m 0644 -o root -g wheel deploy/monitor-agent.plist /Library/LaunchDaemons/
   sudo launchctl bootstrap system /Library/LaunchDaemons/monitor-agent.plist
   sudo launchctl print system/monitor-agent
   ```

   啟動失敗時看 log（位置見安裝佈局），原因見下方命令列的 exit code。

- **更新執行檔**：重做第 1、3 步，再 `sudo systemctl restart monitor-agent`（Linux）或 `sudo launchctl kickstart -k system/monitor-agent`（macOS）。
- **手動操作**：收集器拒絕以 root 執行，手動跑一律 `sudo -u <收集器帳號>`，例：`sudo -u monitor-agent /usr/local/bin/monitor-agent run --config /etc/monitor-agent/agent.toml`。服務運行中會因單一實例鎖被拒，要先停服務；Linux 停服務後 `/run/monitor-agent/` 隨之移除，手動跑前先 `sudo install -d -o monitor-agent -g monitor-agent -m 0755 /run/monitor-agent`。

**命令列**

```text
monitor-agent run      --config <path> [--log-level debug|info|warn|error] [--log-file <path>]
monitor-agent version
```

- `run`：前景常駐，由服務管理員管理；`--config` 必填，無預設路徑；`--log-level` 預設 `info`。stdout 不輸出；log 走 stderr，給 `--log-file` 時改寫到該檔（檔案超過 10 MiB 改名為 `.1` 再開新檔，所在目錄須收集器帳號可寫）。`SIGHUP` reload（失敗續用舊版，原因見健康 API 的 `config.last_reload`），`SIGTERM`、`SIGINT` 優雅停止（最多約 10 秒）。
- `version`：stdout 印一行 `monitor-agent <version> commit=<commit> <Go 版本> <os>/<arch>`。
- 除 `version` 外拒絕以 root 執行（stderr 印 `refuse to run as root`）；手動操作方式見上方安裝的「手動操作」。
- exit code：0 正常停止；1 拒絕 root、啟動失敗（設定錯誤、鎖被占用、暫存或 API 監聽失敗，原因見 log）或 API 運行期失敗；2 用法錯誤。
- 同一 `agent_id` 或同一狀態目錄只能跑一個實例：身分鎖在鎖目錄（路徑見安裝佈局，須預先存在且收集器帳號可寫）、狀態目錄鎖在 `<state_dir>/agent.lock`；被占用時 log 指出鎖檔與持有者 PID。

**執行限制**（自訂 script）
- 每次執行自成一個程序群組，script 衍生的子程序預設留在群組內。
- 逾時、stdout 超過 64 KiB 或收集器停止時，對整個群組送 SIGKILL，不先送 SIGTERM，script 沒有收尾機會；暫存檔、鎖檔等須能承受隨時被中斷。
- script 正常結束後，仍留在群組內的子程序一併被 SIGKILL；要背景常駐的工作不要由 script 啟動。
- 以 `setsid` 或自行 `setpgid` 脫離群組的程序不在終止範圍，會在收集器之外繼續存活；script 結束後若它仍抓著 stdout 或 stderr，收集器最多再等約 2 秒就不等它、照常記錄結果。
- 執行名額要等群組被終止或結束後才收回。

## 設定

範例在 [config-example/agent.toml](config-example/agent.toml)，複製後改值即可。本服務不用 `.env.example`：設定是有巢狀與陣列的 TOML 檔，由收集器自己讀取，不經 Docker Compose 的環境變數。

**檔案佈局**

- 只有一個設定檔，路徑由 `monitor-agent run --config <path>` 給定，不設平台預設路徑。
- 頂層只准有 `[agent]`、`[api]`、`[store]`、`[exec]`、`[relay]` 五個區段與 `[[item]]` 陣列；未定義的鍵一律報錯。
- 相對路徑一律以設定檔所在目錄為基準。
- 整數欄位填小數（如 `0.5`）視為型別錯誤。

**收集器層級欄位**（只在啟動時生效，改了要重啟）

| 鍵 | 型別 | 必填／預設 | 規則 |
|----|------|-----------|------|
| `agent.id` | string | 必填 | 即 agent_id；`^[a-z0-9][a-z0-9._-]{0,62}$`；不從主機名推導 |
| `agent.state_dir` | path | 必填 | 狀態目錄，暫存檔與鎖檔放其中 |
| `api.listen` | string | `:9851` | `host:port`，host 空白表示所有位址 |
| `api.allow_cidrs` | string array | `[]` | 來源白名單，空表示不限；每項為 IPv4 或 IPv6 CIDR |
| `api.tls_cert_file` | path | 必填 | TLS 憑證 |
| `api.tls_key_file` | path | 必填 | TLS 私鑰（secret 檔） |
| `api.token_file` | path | 必填 | API token（secret 檔）；去尾端換行後至少 32 bytes |
| `store.max_mb` | int | 256 | 16～102400 |
| `store.max_age_hours` | int | 72 | 1～8760 |
| `exec.max_concurrency` | int | 8 | 1～64；內建模組與 script 合計 |
| `exec.default_timeout_seconds` | int | 30 | 1～3600 |
| `relay.enabled` | bool | `false` | 轉送開關，用法見〈轉送〉；關閉時其餘 `relay.*` 可省，有填仍檢查格式但不讀檔 |
| `relay.allow_cidrs` | string array | 啟用時必填、非空 | 轉送的來源白名單，與 `api.allow_cidrs` 無關；每項為 IPv4 或 IPv6 CIDR |
| `relay.token_file` | path | 啟用時必填 | 轉送 token（secret 檔）；規則同 `api.token_file`，內容不得與 API token 相同 |
| `relay.target` | array of table | 啟用時至少一項 | `[[relay.target]]`，每項 `tag`、`url`、`ca_file` |
| `relay.target.tag` | string | 必填 | `^[a-z0-9][a-z0-9_-]{0,31}$`，區段內唯一 |
| `relay.target.url` | string | 必填 | 上游 base URL：`http://` 或 `https://host[:port][/path]`；不得帶 userinfo、query、fragment |
| `relay.target.ca_file` | path | 選填 | 只用於 https 上游；PEM，有填時只信它，否則用系統 CA |

同一格點到期的項目超過 `exec.max_concurrency` 時依 item_id 排隊，名額收回就出隊執行；到下一個格點仍未輪到的輪次記 `skipped`（`queue_expired`）。依同時到期的項目數與耗時設定此值，週期互為倍數的項目（如 1 與 5 分鐘）會在同一格點同時到期；健康 API 的 `scheduler.queued`、`oldest_queued_ms` 顯示排隊現況。

預設 port 9851 未查 IANA 登錄；安裝前確認沒被占用，被占用就改 `api.listen`：Linux 用 `ss -ltn`，macOS 用 `lsof -nP -iTCP -sTCP:LISTEN`，輸出中不應有 `:9851`。

**項目欄位**（`[[item]]`）

| 鍵 | 型別 | 必填／預設 | 規則 |
|----|------|-----------|------|
| `id` | string | 必填 | `^[a-z0-9][a-z0-9._-]{0,127}$`；設定檔內唯一 |
| `interval_minutes` | int | 必填 | ≥ 1 |
| `timeout_seconds` | int | `exec.default_timeout_seconds` | 1～3600；可大於週期 |
| `module` | string | 與 `script` 恰填一個 | 內建模組名，見〈模組〉 |
| `capability` | string | module 項目必填 | 模組的能力名，見〈模組〉 |
| `params` | table | `{}` | 只限 module 項目；可巢狀 table 與 array |
| `script` | path | 與 `module` 恰填一個 | 收集器帳號可執行 |
| `args` | string array | `[]` | 只限 script 項目；至多 64 個 |
| `env` | table | `{}` | 只限 script 項目；鍵 `^[A-Z_][A-Z0-9_]*$` 且不得以 `MONITOR_AGENT_` 開頭；值只接受 secret 引用 |
| `value_type` | string | 見下方 | `bool`、`number`、`text`、`json` |
| `kind` | string | 見下方；只限 number | `gauge`、`counter` |
| `unit` | string | 見下方；只限 number | 1～32 個可列印字元；無量綱填 `1` |
| `window` | string | 見下方；只限 number | `instant`、`since_previous_sample`、`moving_average:<秒>`、`since_counter_reset` |
| `target` | string | `self` | 被觀測對象；1～128 個可列印字元；`self` 指收集器所在主機 |
| `tags` | table | `{}` | 至多 16 組；鍵 `^[a-z][a-z0-9_]{0,31}$`，值 1～128 個可列印字元 |
| `description` | string | 省略 | 至多 256 字元；宣告 script 自算值的意義 |

- **語意欄位**（`value_type`、`kind`、`unit`、`window`）：`kind`、`unit`、`window` 只在值型別為 number 時適用，其他型別填了即報錯。
  - script 項目：`value_type` 必填；number 另須填 `kind` 與 `unit`，`window` 選填，省略表示未宣告。
  - module 項目：固定單欄 `value` 的能力依〈模組〉能力目錄，目錄給固定值者可省略、填了必須相同；其他能力（含欄位依參數展開的 `http.response`）語意逐欄取目錄，項目層填了即 `field_not_applicable`。`http.response` 的 JSON 欄語意寫在 `json_fields` 各鍵，規則同 script 項目。
- **secret 引用**：帳密一律寫成 `{ secret_file = "<路徑>" }`，任何深度皆可，但只能出現在 `params` 或 `env` 的值。其餘欄位都視為非機密，會原樣交給中央；**帳密寫成明文是設定錯誤**。

**檔案權限**（載入與 reload 時檢查，一律跟隨 symlink 看最終目標；不合格整份設定不生效）

「收集器帳號」指執行收集器的帳號（收集器不以 root 執行）。

| 檔案 | 擁有者 | 權限 | 不合格時的錯誤代碼 |
|------|--------|------|--------------------|
| 設定檔、`api.tls_cert_file`、`relay.target.ca_file` | root 或收集器帳號 | 群組與其他人不可寫（如 `0644`、`0444`） | `file_unreadable`、`file_owner_invalid`、`file_writable_by_others` |
| 項目的 `script` | 同上 | 同上，另須為一般檔且收集器帳號可執行（如 `0755`） | 同上，加 `script_not_executable` |
| `api.token_file`、`api.tls_key_file`、`relay.token_file`、secret 引用的檔案 | 只能是收集器帳號 | 群組與其他人無任何權限（`0600` 或 `0400`） | `secret_unreadable`、`secret_permission_invalid` |

- 他人擁有的檔案即使是 `0444` 也不通過：擁有者可以改權限後改寫。
- 例：`chown <收集器帳號> secrets/api-token && chmod 600 secrets/api-token`。

**secret 檔內容**

- 整個檔案就是值，至多 64 KiB；只去掉一個尾端換行（`\n` 或 `\r\n`），去完不得為空，否則 `secret_invalid_content`。
- 內容在載入時讀進記憶體，之後不再重讀；換 secret 內容要 reload，`api.*` 的 token、私鑰與憑證及 `relay.*` 的 token 與 CA 要重啟。
- 標為 `secret` 的模組參數與 `env` 的每個值只接受 secret 引用，填字面值回 `secret_required`。
- 錯誤訊息只帶路徑與違反的規則，不帶檔案內容；有效定義只留引用路徑。

**驗證錯誤代碼**（啟動與 reload 都做完整驗證，一次列出全部錯誤；有任何錯誤整份設定不生效）

每筆錯誤含代碼、檔案、行號（只有語法錯誤有）、項目 id（屬於項目時）、點號路徑的鍵（如 `item.params.headers`）與訊息，依檔案、行、項目、鍵排序。訊息只帶路徑與規則，不帶參數值或檔案內容。

| 代碼 | 觸發 |
|------|------|
| `syntax_error` | TOML 語法錯誤，附行號 |
| `file_unreadable` | 設定檔、script、`api.tls_cert_file` 或 `relay.target.ca_file` 不存在或讀不到 |
| `file_owner_invalid`、`file_writable_by_others` | 見〈檔案權限〉 |
| `unknown_key` | 未定義的鍵 |
| `missing_field` | 必填或條件式必填缺漏 |
| `invalid_type` | 型別不符，含整數欄位填小數 |
| `invalid_value` | 超出範圍、不符格式、不在列舉內，或 `env` 用了保留前綴；啟用轉送時 `relay.allow_cidrs` 為空、上游非 http/https、http 上游帶 `ca_file`、`ca_file` 不含 PEM 憑證也是 |
| `field_not_applicable` | 該鍵不適用於此項目的來源、值型別或能力 |
| `field_conflict` | `module` 與 `script` 同時填；`relay.token_file` 內容與 API token 相同 |
| `duplicate_id` | 項目 id 或 `relay.target.tag` 重複 |
| `unknown_module`、`unknown_capability` | 不在〈模組〉能力目錄 |
| `invalid_params` | 模組拒絕參數，訊息取自模組 |
| `semantic_mismatch` | module 項目填的語意欄位與能力目錄的固定值不同 |
| `script_not_executable` | script 不是一般檔，或收集器帳號不能執行 |
| `secret_required` | 只接受 secret 引用的位置填了字面值 |
| `secret_unreadable`、`secret_permission_invalid` | 見〈檔案權限〉 |
| `secret_invalid_content` | 見〈secret 檔內容〉；`api.token_file`、`relay.token_file` 去尾端換行後不足 32 bytes 也是 |
| `restart_required` | reload 時收集器層級欄位的值，或憑證、私鑰、token、上游 CA 的內容與執行中不同 |

**reload**

- 成功才換上新設定，換上那一刻生效；已在執行中的輪次照舊完成，結果帶舊的設定版本。失敗時沿用執行中的設定，錯誤清單同上。
- reload 只換項目集合。收集器層級欄位（`[agent]`、`[api]`、`[store]`、`[exec]`、`[relay]`）的值，或憑證、私鑰、token、上游 CA 的檔案內容與執行中不同，整次 reload 失敗並回 `restart_required`；這些要重啟才生效。
- 只換項目 secret 檔內容時設定版本不變，但 reload 後即改用新內容。

## 模組

內建模組在收集器程序內取值，項目以 `module`、`capability`、`params` 引用（項目欄位見〈設定〉）。

下列各表由程式內的能力目錄（`internal/plugin/catalog.go`）整理，`go test ./internal/plugin -run TestReadmeCatalog` 逐行對帳模組標題、分類標題、能力列與欄位列；改能力時先改目錄，再同步本表。

**讀表方式**
- 每個模組或分類先列能力表、再列欄位表。能力名為 `<module>.<capability>`，發布後不改名；能力欄第二行是標題。
- 一次執行取回該能力的全部欄位，紀錄的 `values` 以欄位名為鍵、每欄各帶狀態（見 docs〈結果紀錄與定義保存〉）。單值能力只有一欄 `value`。
- 排序：模組依模組名，`os`、`nifi` 再依量測對象分類（順序固定），分類內能力依能力名排序。欄位表依能力列序，能力內的欄依目錄宣告順序，同源相關欄相鄰。`discover_*` 放在所列對象的分類。
- 欄位表的欄位欄為 `<module>.<capability>.<欄位>`，第二行是標題；值語意欄第一行是簡述，第二行依序列出 `value_type`、`kind`、`unit`、`window` 中適用者：列出固定值者項目可省略，填了必須一致；列為 `item` 者項目必須自填；未列者不適用，項目不得填。窗口以本欄為準，不以排程週期代替。
- 參數標 `secret` 者只接受 secret 引用 `{ secret_file = "<路徑>" }`；其餘參數值可填字面值或 secret 引用。
- Linux 欄同時適用 x86_64 與 ARM64。條件不成立時該欄記 `unsupported`，不帶值。
- macOS 欄 ✘ 只有一種意思：該欄只支援 Linux，欄內寫原因。設定照常通過驗證，在 macOS 執行時該欄記 `unsupported`、摘要 `unsupported: 本能力只支援 Linux`，不帶值；能力表的 macOS 欄為全欄 ✔ 時標 ✔、全欄 ✘ 時標 ✘（整次記 `unsupported`），其餘標「部分欄 ✘」。跨平台共用設定時，✘ 欄在 macOS 上不會有值。

### `file` 模組

| 能力 | 參數 | 簡述 | 副作用 | 成本 | macOS arm64 |
|------|------|------|--------|------|-------------|
| `file.sha256`<br>檔案 SHA-256 | `path`（string；必填；絕對路徑，跟隨 symlink；只收一般檔） | 檔案內容的 SHA-256，64 字元小寫 hex | 無 | 每次讀完整個檔案；大檔要調高 `timeout_seconds` 或拉長週期 | ✔ |

| 欄位 | 值語意 | 重設來源 | Linux | macOS arm64 | 比對基準 |
|------|--------|----------|-------|-------------|----------|
| `file.sha256.value`<br>檔案 SHA-256 | 檔案內容的 SHA-256，64 字元小寫 hex<br>`text` | — | ✔ 讀取檔案內容 | ✔ 讀取檔案內容 | `sha256sum <path>` 第一欄；相等 |

- 讀取以收集器帳號進行，讀不到的檔要先給該帳號讀取權限。不存在記 `file_not_found`；無權限、目錄、FIFO 或裝置檔等非一般檔與讀取錯誤記 `file_unreadable`，都不記值。
- 讀取時間隨檔案大小成長，超過項目逾時記 `timeout`；監看大檔前先以 `time sha256sum <path>` 估時間，再設 `timeout_seconds`。

### `http` 模組

| 能力 | 參數 | 簡述 | 副作用 | 成本 | macOS arm64 |
|------|------|------|--------|------|-------------|
| `http.response`<br>HTTP 回應檢查 | `url`（string；必填；http 或 https，不得含帳密）<br>`headers`（string map；選填；值可為 secret 引用）<br>`ca_file`（string；選填）<br>`tls_skip_verify`（bool；選填；預設 `false`）<br>`keyword`（string；選填；非空；給了才有 `body_contains` 欄）<br>`json_fields`（table；選填；鍵為欄位名（`^[a-z][a-z0-9_]{0,31}$`，不得為 `status_code`、`body_contains`）；值為 `{pointer, value_type, kind, unit, window}`，`pointer` 為 RFC 6901） | 對 `url` 送一次 GET，取狀態碼，並依參數檢查本文關鍵字與取 JSON 欄 | 目標端留存取紀錄；有副作用的端點不得設為目標 | 每次一個 GET，不跟隨重導向、不走 proxy；每次重新連線與 TLS 交握，本文最多讀 1 MiB | ✔ |

| 欄位 | 值語意 | 重設來源 | Linux | macOS arm64 | 比對基準 |
|------|--------|----------|-------|-------------|----------|
| `http.response.status_code`<br>HTTP 狀態碼 | 第一個回應的狀態碼；取得回應即有值<br>`number`、`gauge`、`1`、`instant` | — | ✔ `url` 的 GET 回應 | ✔ `url` 的 GET 回應 | `curl -s -o /dev/null -w '%{http_code}' <url>`（不加 `-L`） |
| `http.response.body_contains`<br>本文含關鍵字 | 真＝回應本文（任何狀態碼）含 `keyword` 位元組序列，區分大小寫；給 `keyword` 時才有此欄<br>`bool` | — | ✔ `url` 的 GET 回應 | ✔ `url` 的 GET 回應 | `curl -s <url> \| grep -F -q <keyword>` |
| `http.response` 的 `json_fields` 各鍵<br>JSON 欄位 | `pointer` 指到的值；欄名為鍵，`value_type` 由各鍵自填，為 number 時 `kind`、`unit` 必填、`window` 選填，其他型別三者不適用<br>`item`、`item`、`item`、`item` | — | ✔ `url` 的 GET 回應 | ✔ `url` 的 GET 回應 | `curl -s <url> \| jq` 取同一路徑 |

- 每輪一次 GET，連線失敗整筆記 `http_request_failed`；取得回應後 `status_code` 必有值，其餘欄各自判定，失敗只影響該欄（紀錄為 `partial`）：
  - 本文超過 1 MiB：`body_contains` 與全部 JSON 欄記 `body_too_large`，關鍵字出現在前 1 MiB 也一樣。
  - 本文讀取中斷（如送完 header 後提前斷線）：`body_contains` 與全部 JSON 欄記 `body_read_failed`。
  - 本文不是 JSON：全部 JSON 欄記 `json_invalid`。
  - `pointer` 指到的值不存在：該欄記 `json_pointer_not_found`；值存在但不符宣告型別：該欄記 `type_mismatch`。型別對應：bool 對 JSON true／false，number 對 JSON number（記原字面），text 對 JSON string，json 接受任意值。
- 欄位集合在設定載入時依 `keyword`、`json_fields` 決定，寫進有效定義，不隨回應增減。`json_fields` 內不接受 secret 引用，填了即 `invalid_params`。關鍵字以位元組比對，gzip 依 Go 預設解壓，非 UTF-8 頁面的比對結果由設定者負責。

```toml
[[item]]
id = "app.health"
interval_minutes = 1
module = "http"
capability = "response"
params = { url = "https://app.lan.example.com/health", keyword = "UP", json_fields = { queue_depth = { pointer = "/queue/depth", value_type = "number", kind = "gauge", unit = "1" } } }
```

### `network` 模組

| 能力 | 參數 | 簡述 | 副作用 | 成本 | macOS arm64 |
|------|------|------|--------|------|-------------|
| `network.tcp_connect`<br>TCP 連線可達 | `host`（string；必填）<br>`port`（int；必填；1～65535）<br>`connect_timeout_ms`（int；選填；預設 `3000`；應小於項目逾時，否則連不上會記成逾時而不是假） | 真＝三向交握完成；假＝被拒、被重設、不可達或超過 `connect_timeout_ms`；只代表從收集器主機連得上，不代表外部入口可用 | 目標端留連線紀錄，可能觸發連線封鎖規則 | 一次交握 | ✔ |

| 欄位 | 值語意 | 重設來源 | Linux | macOS arm64 | 比對基準 |
|------|--------|----------|-------|-------------|----------|
| `network.tcp_connect.value`<br>TCP 連線可達 | 真＝三向交握完成；假＝被拒、被重設、不可達或超過 `connect_timeout_ms`；只代表從收集器主機連得上，不代表外部入口可用<br>`bool` | — | ✔ 對 `host:port` 發起 TCP 連線 | ✔ 對 `host:port` 發起 TCP 連線 | `nc -z -w <秒> host port` |

### `nifi` 模組

#### Process Group 狀態與佇列

| 能力 | 參數 | 簡述 | 副作用 | 成本 | macOS arm64 |
|------|------|------|--------|------|-------------|
| `nifi.pg_status`<br>PG 元件狀態與佇列 | `base_url`（string；必填）<br>`username`（string；選填）<br>`password`（string；選填；有 `username` 時必填；`secret`）<br>`ca_file`（string；選填）<br>`tls_skip_verify`（bool；選填；預設 `false`）<br>`pg_id`（string；必填；UUID） | NiFi 回報該 PG 的元件狀態計數與佇列量；叢集時為 NiFi 合併後的值，合併方式未驗證 | 有帳號時取 token 會在 NiFi 留登入紀錄；其餘只送 GET | 每次一個 GET，token 常駐重用到 401 才重取；大型 PG 回應較大 | ✔ |

| 欄位 | 值語意 | 重設來源 | Linux | macOS arm64 | 比對基準 |
|------|--------|----------|-------|-------------|----------|
| `nifi.pg_status.running_count`<br>PG 執行中元件數 | NiFi 回報該 PG 處於執行中的元件數；叢集時為 NiFi 合併後的值，合併方式未驗證<br>`number`、`gauge`、`1`、`instant` | — | ✔ `GET /nifi-api/process-groups/{id}` 的 `runningCount` | ✔ `GET /nifi-api/process-groups/{id}` 的 `runningCount` | 該 PG 處理器全停時與 NiFi API 的 PG 狀態逐值相等 |
| `nifi.pg_status.stopped_count`<br>PG 停止元件數 | NiFi 回報該 PG 已停止的元件數；叢集時為 NiFi 合併後的值，合併方式未驗證<br>`number`、`gauge`、`1`、`instant` | — | ✔ `GET /nifi-api/process-groups/{id}` 的 `stoppedCount` | ✔ `GET /nifi-api/process-groups/{id}` 的 `stoppedCount` | 該 PG 處理器全停時與 NiFi API 的 PG 狀態逐值相等 |
| `nifi.pg_status.invalid_count`<br>PG 無效元件數 | NiFi 回報該 PG 設定無效、無法啟動的元件數；叢集時為 NiFi 合併後的值，合併方式未驗證<br>`number`、`gauge`、`1`、`instant` | — | ✔ `GET /nifi-api/process-groups/{id}` 的 `invalidCount` | ✔ `GET /nifi-api/process-groups/{id}` 的 `invalidCount` | 該 PG 處理器全停時與 NiFi API 的 PG 狀態逐值相等 |
| `nifi.pg_status.disabled_count`<br>PG 停用元件數 | NiFi 回報該 PG 已停用的元件數；叢集時為 NiFi 合併後的值，合併方式未驗證<br>`number`、`gauge`、`1`、`instant` | — | ✔ `GET /nifi-api/process-groups/{id}` 的 `disabledCount` | ✔ `GET /nifi-api/process-groups/{id}` 的 `disabledCount` | 該 PG 處理器全停時與 NiFi API 的 PG 狀態逐值相等 |
| `nifi.pg_status.queued_count`<br>PG 佇列 FlowFile 數 | 該 PG 各連線佇列中等待處理的 FlowFile 數；叢集時為 NiFi 合併後的值，合併方式未驗證<br>`number`、`gauge`、`1`、`instant` | — | ✔ `GET /nifi-api/process-groups/{id}` 的 `status.aggregateSnapshot.flowFilesQueued` | ✔ `GET /nifi-api/process-groups/{id}` 的 `status.aggregateSnapshot.flowFilesQueued` | 該 PG 處理器全停時與 NiFi API 的 PG 狀態逐值相等 |
| `nifi.pg_status.queued_bytes`<br>PG 佇列資料量 | 該 PG 各連線佇列中 FlowFile 的總位元組數；叢集時為 NiFi 合併後的值，合併方式未驗證<br>`number`、`gauge`、`bytes`、`instant` | — | ✔ `GET /nifi-api/process-groups/{id}` 的 `status.aggregateSnapshot.bytesQueued` | ✔ `GET /nifi-api/process-groups/{id}` 的 `status.aggregateSnapshot.bytesQueued` | 該 PG 處理器全停時與 NiFi API 的 PG 狀態逐值相等 |

#### Repository 容量

| 能力 | 參數 | 簡述 | 副作用 | 成本 | macOS arm64 |
|------|------|------|--------|------|-------------|
| `nifi.repo_usage`<br>Repository 用量 | `base_url`（string；必填）<br>`username`（string；選填）<br>`password`（string；選填；有 `username` 時必填；`secret`）<br>`ca_file`（string；選填）<br>`tls_skip_verify`（bool；選填；預設 `false`）<br>`repository`（string；必填；flowfile、content、provenance）<br>`identifier`（string；選填） | `repository` 所在儲存空間的已用量、剩餘量與總容量；叢集時為 NiFi 合併後的值，合併方式未驗證 | 有帳號時取 token 會在 NiFi 留登入紀錄；其餘只送 GET | 每次一個 GET，token 常駐重用到 401 才重取；system-diagnostics 回應較大 | ✔ |

| 欄位 | 值語意 | 重設來源 | Linux | macOS arm64 | 比對基準 |
|------|--------|----------|-------|-------------|----------|
| `nifi.repo_usage.used_bytes`<br>Repository 已用空間 | `repository` 所在儲存空間的已用量；叢集時為 NiFi 合併後的值，合併方式未驗證<br>`number`、`gauge`、`bytes`、`instant` | — | ✔ `GET /nifi-api/system-diagnostics` 的 `aggregateSnapshot.<repo>RepositoryStorageUsage` 之 `usedSpaceBytes` | ✔ `GET /nifi-api/system-diagnostics` 的 `aggregateSnapshot.<repo>RepositoryStorageUsage` 之 `usedSpaceBytes` | 值落在呼叫前後兩次 system-diagnostics 讀值之間（含端點） |
| `nifi.repo_usage.free_bytes`<br>Repository 可用空間 | `repository` 所在儲存空間的剩餘量；叢集時為 NiFi 合併後的值，合併方式未驗證<br>`number`、`gauge`、`bytes`、`instant` | — | ✔ `GET /nifi-api/system-diagnostics` 的 `aggregateSnapshot.<repo>RepositoryStorageUsage` 之 `freeSpaceBytes` | ✔ `GET /nifi-api/system-diagnostics` 的 `aggregateSnapshot.<repo>RepositoryStorageUsage` 之 `freeSpaceBytes` | 值落在呼叫前後兩次 system-diagnostics 讀值之間（含端點） |
| `nifi.repo_usage.total_bytes`<br>Repository 總容量 | `repository` 所在儲存空間的總容量；叢集時為 NiFi 合併後的值，合併方式未驗證<br>`number`、`gauge`、`bytes`、`instant` | — | ✔ `GET /nifi-api/system-diagnostics` 的 `aggregateSnapshot.<repo>RepositoryStorageUsage` 之 `totalSpaceBytes` | ✔ `GET /nifi-api/system-diagnostics` 的 `aggregateSnapshot.<repo>RepositoryStorageUsage` 之 `totalSpaceBytes` | 值落在呼叫前後兩次 system-diagnostics 讀值之間（含端點） |

- `base_url` 填到 NiFi 根（如 `https://lan.example.com:8443`），不含 `/nifi-api`，模組自行附加。有 `username` 時 token 依 `base_url`＋`username` 共用並常駐，遇 401 只重登一次，仍失敗記 `nifi_http_status: 401`；登入非 2xx 記 `nifi_auth_failed`。
- 每輪一次 GET；某欄在回應中不存在或不是數字時只該欄記 `field_missing`，連線、登入、狀態碼、非 JSON 與 repository 選取失敗則整筆失敗。回應本文超過 8 MiB（登入回應超過 64 KiB）記 `body_too_large`，同樣整筆失敗。
- `flowfile` repository 只有一份，忽略 `identifier`；`content`、`provenance` 依 `identifier` 選取，未給時須恰一份，多份記 `repository_ambiguous`，無相符記 `repository_not_found`。

### `os` 模組

#### 主機資訊與運行時間

| 能力 | 參數 | 簡述 | 副作用 | 成本 | macOS arm64 |
|------|------|------|--------|------|-------------|
| `os.os_release`<br>作業系統發行版 | — | 發行版全名（PRETTY_NAME，已去引號與跳脫） | 無 | 讀一個檔或一次 syscall | ✘ |
| `os.uname`<br>核心與系統識別 | — | uname(2) 的核心與系統識別、硬體架構與主機名 | 無 | 一次 syscall | ✘ |
| `os.uptime_seconds`<br>開機以來時間 | — | 主機開機至今的秒數 | 無 | 讀一個檔或一次 syscall | ✔ |

| 欄位 | 值語意 | 重設來源 | Linux | macOS arm64 | 比對基準 |
|------|--------|----------|-------|-------------|----------|
| `os.os_release.value`<br>作業系統發行版 | 發行版全名（PRETTY_NAME，已去引號與跳脫）<br>`text` | — | ✔ `/etc/os-release` 的 PRETTY_NAME；無此檔改讀 `/usr/lib/os-release` | ✘ 本能力只支援 Linux：取自 `/etc/os-release`，macOS 無此檔 | `. /etc/os-release && echo "$PRETTY_NAME"`；相等 |
| `os.uname.uname`<br>核心與系統識別 | 核心名稱、主機名、核心版本、建置資訊、硬體架構五欄（uname 的 sysname～machine）以空白串接<br>`text` | — | ✔ `uname(2)` 五欄 | ✘ 本能力只支援 Linux：本期只實作 Linux 版 | `uname -snrvm`；相等 |
| `os.uname.arch`<br>硬體架構 | 硬體架構名稱，如 `x86_64`、`aarch64`<br>`text` | — | ✔ `uname(2)` machine | ✘ 本能力只支援 Linux：本期只實作 Linux 版 | `uname -m`；相等 |
| `os.uname.hostname`<br>主機名 | 核心回報的主機名（uname 的 nodename）<br>`text` | — | ✔ `uname(2)` nodename | ✘ 本能力只支援 Linux：本期只實作 Linux 版 | `uname -n`；相等 |
| `os.uptime_seconds.value`<br>開機以來時間 | 主機開機至今的秒數<br>`number`、`gauge`、`s`、`instant` | — | ✔ `/proc/uptime` | ✔ 現在時間 − sysctl `kern.boottime` | 同源指令；±2 s |

#### CPU、負載與排程

| 能力 | 參數 | 簡述 | 副作用 | 成本 | macOS arm64 |
|------|------|------|--------|------|-------------|
| `os.cpu_count`<br>線上 CPU 數 | — | 目前上線的邏輯 CPU 數 | 無 | 讀一個檔或一次 syscall | ✘ |
| `os.cpu_stats`<br>CPU 時間與中斷累計 | — | 各模式 CPU 時間、中斷與 context switch 的開機以來累計 | 無 | 讀一個檔或一次 syscall | ✘ |
| `os.cpu_usage`<br>CPU 使用率 | — | 取樣窗口內 CPU 忙碌時間的占比（不含 idle 與 iowait），0～100；首次記 `no_baseline` | 無 | 讀一個檔或一次 syscall | ✔ |
| `os.load`<br>系統負載 | — | 等待 CPU 或不可中斷 I/O 的平均程序數，1、5、15 分鐘三個移動平均 | 無 | 讀一個檔或一次 syscall | ✔ |

| 欄位 | 值語意 | 重設來源 | Linux | macOS arm64 | 比對基準 |
|------|--------|----------|-------|-------------|----------|
| `os.cpu_count.value`<br>線上 CPU 數 | 目前上線的邏輯 CPU 數<br>`number`、`gauge`、`1`、`instant` | — | ✔ `/sys/devices/system/cpu/online` 各區間 CPU 數和 | ✘ 本能力只支援 Linux：取自 `/sys`，macOS 無此來源 | `getconf _NPROCESSORS_ONLN`；相等 |
| `os.cpu_stats.user`<br>user 模式 CPU 時間 | `user` 模式累計的 CPU 時間，單位 USER_HZ（通常 1/100 秒）<br>`number`、`counter`、`ticks`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；中央見數值下降時視為重設；CPU 離線時首列累計值可能下降 | ✔ `/proc/stat` 首列 user 欄 | ✘ 本能力只支援 Linux：取自 `/proc`，macOS 無此來源 | 呼叫前後各讀一次 `/proc/stat` 首列 user 欄，值落在兩者之間（含端點） |
| `os.cpu_stats.nice`<br>nice 模式 CPU 時間 | `nice` 模式累計的 CPU 時間，單位 USER_HZ（通常 1/100 秒）<br>`number`、`counter`、`ticks`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；中央見數值下降時視為重設；CPU 離線時首列累計值可能下降 | ✔ `/proc/stat` 首列 nice 欄 | ✘ 本能力只支援 Linux：取自 `/proc`，macOS 無此來源 | 呼叫前後各讀一次 `/proc/stat` 首列 nice 欄，值落在兩者之間（含端點） |
| `os.cpu_stats.system`<br>system 模式 CPU 時間 | `system` 模式累計的 CPU 時間，單位 USER_HZ（通常 1/100 秒）<br>`number`、`counter`、`ticks`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；中央見數值下降時視為重設；CPU 離線時首列累計值可能下降 | ✔ `/proc/stat` 首列 system 欄 | ✘ 本能力只支援 Linux：取自 `/proc`，macOS 無此來源 | 呼叫前後各讀一次 `/proc/stat` 首列 system 欄，值落在兩者之間（含端點） |
| `os.cpu_stats.idle`<br>idle 模式 CPU 時間 | `idle` 模式累計的 CPU 時間，單位 USER_HZ（通常 1/100 秒）<br>`number`、`counter`、`ticks`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；中央見數值下降時視為重設；CPU 離線時首列累計值可能下降 | ✔ `/proc/stat` 首列 idle 欄 | ✘ 本能力只支援 Linux：取自 `/proc`，macOS 無此來源 | 呼叫前後各讀一次 `/proc/stat` 首列 idle 欄，值落在兩者之間（含端點） |
| `os.cpu_stats.iowait`<br>iowait 模式 CPU 時間 | `iowait` 模式累計的 CPU 時間，單位 USER_HZ（通常 1/100 秒）<br>`number`、`counter`、`ticks`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；中央見數值下降時視為重設；CPU 離線時首列累計值可能下降 | ✔ `/proc/stat` 首列 iowait 欄 | ✘ 本能力只支援 Linux：取自 `/proc`，macOS 無此來源 | 呼叫前後各讀一次 `/proc/stat` 首列 iowait 欄，值落在兩者之間（含端點） |
| `os.cpu_stats.irq`<br>irq 模式 CPU 時間 | `irq` 模式累計的 CPU 時間，單位 USER_HZ（通常 1/100 秒）<br>`number`、`counter`、`ticks`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；中央見數值下降時視為重設；CPU 離線時首列累計值可能下降 | ✔ `/proc/stat` 首列 irq 欄 | ✘ 本能力只支援 Linux：取自 `/proc`，macOS 無此來源 | 呼叫前後各讀一次 `/proc/stat` 首列 irq 欄，值落在兩者之間（含端點） |
| `os.cpu_stats.softirq`<br>softirq 模式 CPU 時間 | `softirq` 模式累計的 CPU 時間，單位 USER_HZ（通常 1/100 秒）<br>`number`、`counter`、`ticks`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；中央見數值下降時視為重設；CPU 離線時首列累計值可能下降 | ✔ `/proc/stat` 首列 softirq 欄 | ✘ 本能力只支援 Linux：取自 `/proc`，macOS 無此來源 | 呼叫前後各讀一次 `/proc/stat` 首列 softirq 欄，值落在兩者之間（含端點） |
| `os.cpu_stats.steal`<br>steal 模式 CPU 時間 | `steal` 模式累計的 CPU 時間，單位 USER_HZ（通常 1/100 秒）<br>`number`、`counter`、`ticks`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；中央見數值下降時視為重設；CPU 離線時首列累計值可能下降 | ✔ `/proc/stat` 首列 steal 欄 | ✘ 本能力只支援 Linux：取自 `/proc`，macOS 無此來源 | 呼叫前後各讀一次 `/proc/stat` 首列 steal 欄，值落在兩者之間（含端點） |
| `os.cpu_stats.guest`<br>guest 模式 CPU 時間 | `guest` 模式累計的 CPU 時間，單位 USER_HZ（通常 1/100 秒）<br>`number`、`counter`、`ticks`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；中央見數值下降時視為重設；CPU 離線時首列累計值可能下降 | ✔ `/proc/stat` 首列 guest 欄 | ✘ 本能力只支援 Linux：取自 `/proc`，macOS 無此來源 | 呼叫前後各讀一次 `/proc/stat` 首列 guest 欄，值落在兩者之間（含端點） |
| `os.cpu_stats.guest_nice`<br>guest_nice 模式 CPU 時間 | `guest_nice` 模式累計的 CPU 時間，單位 USER_HZ（通常 1/100 秒）<br>`number`、`counter`、`ticks`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；中央見數值下降時視為重設；CPU 離線時首列累計值可能下降 | ✔ `/proc/stat` 首列 guest_nice 欄 | ✘ 本能力只支援 Linux：取自 `/proc`，macOS 無此來源 | 呼叫前後各讀一次 `/proc/stat` 首列 guest_nice 欄，值落在兩者之間（含端點） |
| `os.cpu_stats.total`<br>CPU 時間合計 | user～steal 八項和，單位 USER_HZ（guest 已含在 user、nice）<br>`number`、`counter`、`ticks`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；中央見數值下降時視為重設；CPU 離線時首列累計值可能下降 | ✔ `/proc/stat` 首列前 8 欄和 | ✘ 本能力只支援 Linux：取自 `/proc`，macOS 無此來源 | 呼叫前後各讀一次 `/proc/stat` 首列前 8 欄和，值落在兩者之間（含端點） |
| `os.cpu_stats.interrupts`<br>中斷累計 | 開機以來的中斷總數<br>`number`、`counter`、`1`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；中央見數值下降時視為重設 | ✔ `/proc/stat` 的 `intr` 首欄 | ✘ 本能力只支援 Linux：取自 `/proc`，macOS 無此來源 | 呼叫前後各讀一次 `/proc/stat` 的 `intr` 首欄，值落在兩者之間（含端點） |
| `os.cpu_stats.context_switches`<br>Context switch 累計 | 開機以來的 context switch 總數<br>`number`、`counter`、`1`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；中央見數值下降時視為重設 | ✔ `/proc/stat` 的 `ctxt` | ✘ 本能力只支援 Linux：取自 `/proc`，macOS 無此來源 | 呼叫前後各讀一次 `/proc/stat` 的 `ctxt`，值落在兩者之間（含端點） |
| `os.cpu_usage.value`<br>CPU 使用率 | 取樣窗口內 CPU 忙碌時間的占比（不含 idle 與 iowait），0～100；首次記 `no_baseline`<br>`number`、`gauge`、`%`、`since_previous_sample` | — | ✔ `/proc/stat` 首列 | ✔ `host_statistics(HOST_CPU_LOAD_INFO)` | Linux `vmstat <N> 2` 次列 100−id−wa；macOS `top -l 2 -s <N> -n 0` 次份 user＋sys；同窗口 ±5 百分點 |
| `os.load.load_1m`<br>1 分鐘負載 | 等待 CPU 或不可中斷 I/O 的平均程序數，核心以 1 分鐘指數移動平均<br>`number`、`gauge`、`1`、`moving_average:60` | — | ✔ `/proc/loadavg` | ✔ sysctl `vm.loadavg` | `cat /proc/loadavg`、`sysctl -n vm.loadavg`；差 ≤ max(0.1, 10%) |
| `os.load.load_5m`<br>5 分鐘負載 | 等待 CPU 或不可中斷 I/O 的平均程序數，核心以 5 分鐘指數移動平均<br>`number`、`gauge`、`1`、`moving_average:300` | — | ✔ `/proc/loadavg` | ✔ sysctl `vm.loadavg` | `cat /proc/loadavg`、`sysctl -n vm.loadavg`；差 ≤ max(0.1, 10%) |
| `os.load.load_15m`<br>15 分鐘負載 | 等待 CPU 或不可中斷 I/O 的平均程序數，核心以 15 分鐘指數移動平均<br>`number`、`gauge`、`1`、`moving_average:900` | — | ✔ `/proc/loadavg` | ✔ sysctl `vm.loadavg` | `cat /proc/loadavg`、`sysctl -n vm.loadavg`；差 ≤ max(0.1, 10%) |

#### 記憶體與 Swap

| 能力 | 參數 | 簡述 | 副作用 | 成本 | macOS arm64 |
|------|------|------|--------|------|-------------|
| `os.memory`<br>記憶體與 Swap 用量 | — | 主機實體記憶體與 swap 的容量與用量 | 無 | 讀一個檔或一次 syscall | 部分欄 ✘ |

| 欄位 | 值語意 | 重設來源 | Linux | macOS arm64 | 比對基準 |
|------|--------|----------|-------|-------------|----------|
| `os.memory.total_bytes`<br>實體記憶體總量 | 主機實體記憶體總量<br>`number`、`gauge`、`bytes`、`instant` | — | ✔ `/proc/meminfo` MemTotal | ✔ sysctl `hw.memsize` | `free -b`、`sysctl -n hw.memsize`；相等 |
| `os.memory.available_bytes`<br>可用記憶體 | 不必換出即可再配置給程式的記憶體量<br>`number`、`gauge`、`bytes`、`instant` | — | 條件：`/proc/meminfo` 有 MemAvailable 時取該欄，否則 `unsupported` | ✔ `host_statistics64(HOST_VM_INFO64)` free＋inactive 頁 × `hw.pagesize` | Linux `free -b` available；macOS `vm_stat` 的 free＋speculative＋inactive 頁 × page size；總量 ±2%、百分比 ±2 百分點 |
| `os.memory.used_percent`<br>記憶體使用率 | （總量 − 可用）÷ 總量 × 100<br>`number`、`gauge`、`%`、`instant` | — | 條件：`/proc/meminfo` 有 MemAvailable 時取該欄，否則 `unsupported` | ✔ `host_statistics64(HOST_VM_INFO64)` free＋inactive 頁 × `hw.pagesize` | Linux `free -b` available；macOS `vm_stat` 的 free＋speculative＋inactive 頁 × page size；總量 ±2%、百分比 ±2 百分點 |
| `os.memory.swap_total_bytes`<br>Swap 總量 | 已啟用 swap 的總容量，未啟用為 0<br>`number`、`gauge`、`bytes`、`instant` | — | ✔ `/proc/meminfo` SwapTotal | ✘ 本能力只支援 Linux：取自 `/proc`，macOS 無此來源 | `free -b` Swap total；相等 |
| `os.memory.swap_free_bytes`<br>Swap 剩餘 | 尚未使用的 swap 空間<br>`number`、`gauge`、`bytes`、`instant` | — | ✔ `/proc/meminfo` SwapFree | ✘ 本能力只支援 Linux：取自 `/proc`，macOS 無此來源 | `free -b` Swap free；呼叫前後各跑一次，值落在兩者區間外擴 max(3, 5%) 內 |

#### 檔案描述符

| 能力 | 參數 | 簡述 | 副作用 | 成本 | macOS arm64 |
|------|------|------|--------|------|-------------|
| `os.file_handles`<br>檔案描述符用量 | — | 全系統已配置的檔案描述符數與上限 | 無 | 讀一個檔或一次 syscall | ✘ |

| 欄位 | 值語意 | 重設來源 | Linux | macOS arm64 | 比對基準 |
|------|--------|----------|-------|-------------|----------|
| `os.file_handles.open`<br>已配置檔案描述符 | 全系統已配置的檔案描述符數<br>`number`、`gauge`、`1`、`instant` | — | ✔ `/proc/sys/fs/file-nr` 第 1 欄 | ✘ 本能力只支援 Linux：取自 `/proc`，macOS 無此來源 | `/proc/sys/fs/file-nr` 第 1 欄；呼叫前後各跑一次，值落在兩者區間外擴 max(3, 5%) 內 |
| `os.file_handles.max`<br>檔案描述符上限 | 全系統可配置的檔案描述符上限<br>`number`、`gauge`、`1`、`instant` | — | ✔ `/proc/sys/fs/file-nr` 第 3 欄 | ✘ 本能力只支援 Linux：取自 `/proc`，macOS 無此來源 | `/proc/sys/fs/file-max`；相等 |

#### 檔案系統容量與狀態

| 能力 | 參數 | 簡述 | 副作用 | 成本 | macOS arm64 |
|------|------|------|--------|------|-------------|
| `os.discover_mounts`<br>列出掛載點 | — | 可量測的掛載點清單；依第一欄排序的 JSON 陣列，元素 `{"path","fstype"}`，無實例為 `[]`；已套預設排除 | 無 | 讀一個檔，每個候選掛載點一次 statx | ✘ |
| `os.filesystem`<br>檔案系統用量與狀態 | `path`（string；必填；絕對路徑，取其所在檔案系統） | `path` 所在檔案系統的容量、inode 與唯讀狀態 | 無 | 讀一個檔或一次 syscall | 部分欄 ✘ |

| 欄位 | 值語意 | 重設來源 | Linux | macOS arm64 | 比對基準 |
|------|--------|----------|-------|-------------|----------|
| `os.discover_mounts.value`<br>列出掛載點 | 可量測的掛載點清單；依第一欄排序的 JSON 陣列，元素 `{"path","fstype"}`，無實例為 `[]`；已套預設排除<br>`json` | — | 條件：`/proc/self/mountinfo`，以 statx 的 mount ID 濾掉被遮蔽者；核心不支援 `STATX_MNT_ID`（5.8 以前）時 `unsupported` | ✘ 本能力只支援 Linux：取自 `/proc`，macOS 無此來源 | 同源依預設排除規則篩選後集合相等 |
| `os.filesystem.total_bytes`<br>檔案系統總容量 | `path` 所在檔案系統的總容量<br>`number`、`gauge`、`bytes`、`instant` | — | ✔ `statfs(2)` | ✔ `statfs(2)` | `df -k <path>`；總量差 ≤ 1 KiB、free ±1% 總量、Use% ±1 百分點 |
| `os.filesystem.free_bytes`<br>檔案系統可用空間 | 一般帳號可用的剩餘空間，不含保留給 root 的區塊<br>`number`、`gauge`、`bytes`、`instant` | — | ✔ `statfs(2)` | ✔ `statfs(2)` | `df -k <path>`；總量差 ≤ 1 KiB、free ±1% 總量、Use% ±1 百分點 |
| `os.filesystem.used_bytes`<br>檔案系統已用空間 | 已使用的空間（總區塊減全部空閒區塊）<br>`number`、`gauge`、`bytes`、`instant` | — | ✔ `statfs(2)` （f_blocks − f_bfree）× f_frsize | ✘ 本能力只支援 Linux：本期只實作 Linux 版 | `df -B1 <path>` Used；差 ≤ 總量 1% |
| `os.filesystem.used_percent`<br>檔案系統使用率 | 已用 ÷（已用＋一般帳號可用）× 100，同 `df` 的 Use%<br>`number`、`gauge`、`%`、`instant` | — | ✔ `statfs(2)` | ✔ `statfs(2)` | `df -k <path>`；總量差 ≤ 1 KiB、free ±1% 總量、Use% ±1 百分點 |
| `os.filesystem.inodes_total`<br>inode 總數 | 檔案系統的 inode 總數；inode 數不固定的檔案系統（如 btrfs）為 0<br>`number`、`gauge`、`1`、`instant` | — | ✔ `statfs(2)` f_files | ✘ 本能力只支援 Linux：本期只實作 Linux 版 | `df -i <path>` Inodes；相等 |
| `os.filesystem.inodes_free`<br>可用 inode | 尚未使用的 inode 數<br>`number`、`gauge`、`1`、`instant` | — | ✔ `statfs(2)` f_ffree | ✘ 本能力只支援 Linux：本期只實作 Linux 版 | `df -i <path>` IFree；呼叫前後各跑一次，值落在兩者區間外擴 max(3, 5%) 內 |
| `os.filesystem.readonly`<br>唯讀掛載 | 真＝所在檔案系統以唯讀掛載<br>`bool` | — | ✔ `statfs(2)` f_flags 含 ST_RDONLY | ✘ 本能力只支援 Linux：本期只實作 Linux 版 | `findmnt -T <path> -no OPTIONS` 首項為 `ro` 時為真；相等 |

#### 區塊裝置 I/O

| 能力 | 參數 | 簡述 | 副作用 | 成本 | macOS arm64 |
|------|------|------|--------|------|-------------|
| `os.block_stats`<br>區塊裝置 I/O 累計 | `device`（string；必填；`/sys/block` 下的名稱，不得含 `/`） | `device` 的讀寫次數、位元組與耗時累計 | 無 | 讀一個檔或一次 syscall | ✘ |
| `os.discover_block_devices`<br>列出區塊裝置 | — | 可量測的區塊裝置清單；依第一欄排序的 JSON 陣列，元素 `{"device"}`，無實例為 `[]`；已套預設排除 | 無 | 讀一個目錄 | ✘ |

| 欄位 | 值語意 | 重設來源 | Linux | macOS arm64 | 比對基準 |
|------|--------|----------|-------|-------------|----------|
| `os.block_stats.reads`<br>讀取次數累計 | 完成的讀取次數<br>`number`、`counter`、`1`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；裝置移除後重建；中央見數值下降時視為重設 | ✔ `/sys/block/<device>/stat` 第 1 欄 | ✘ 本能力只支援 Linux：取自 `/sys`，macOS 無此來源 | 呼叫前後各讀一次 `/sys/block/<device>/stat` 第 1 欄，值落在兩者之間（含端點） |
| `os.block_stats.writes`<br>寫入次數累計 | 完成的寫入次數<br>`number`、`counter`、`1`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；裝置移除後重建；中央見數值下降時視為重設 | ✔ `/sys/block/<device>/stat` 第 5 欄 | ✘ 本能力只支援 Linux：取自 `/sys`，macOS 無此來源 | 呼叫前後各讀一次 `/sys/block/<device>/stat` 第 5 欄，值落在兩者之間（含端點） |
| `os.block_stats.read_bytes`<br>讀取位元組累計 | 讀取 sector 數 × 512<br>`number`、`counter`、`bytes`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；裝置移除後重建；中央見數值下降時視為重設 | ✔ `/sys/block/<device>/stat` 第 3 欄 | ✘ 本能力只支援 Linux：取自 `/sys`，macOS 無此來源 | 呼叫前後各讀一次 `/sys/block/<device>/stat` 第 3 欄，值落在兩者之間（含端點） |
| `os.block_stats.write_bytes`<br>寫入位元組累計 | 寫入 sector 數 × 512<br>`number`、`counter`、`bytes`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；裝置移除後重建；中央見數值下降時視為重設 | ✔ `/sys/block/<device>/stat` 第 7 欄 | ✘ 本能力只支援 Linux：取自 `/sys`，macOS 無此來源 | 呼叫前後各讀一次 `/sys/block/<device>/stat` 第 7 欄，值落在兩者之間（含端點） |
| `os.block_stats.read_time_ms`<br>讀取耗時累計 | 讀取累計耗時<br>`number`、`counter`、`ms`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；裝置移除後重建；中央見數值下降時視為重設；部分核心以 32 位元輸出，滿 2^32 ms 繞回 | ✔ `/sys/block/<device>/stat` 第 4 欄 | ✘ 本能力只支援 Linux：取自 `/sys`，macOS 無此來源 | 呼叫前後各讀一次 `/sys/block/<device>/stat` 第 4 欄，值落在兩者之間（含端點） |
| `os.block_stats.write_time_ms`<br>寫入耗時累計 | 寫入累計耗時<br>`number`、`counter`、`ms`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；裝置移除後重建；中央見數值下降時視為重設；部分核心以 32 位元輸出，滿 2^32 ms 繞回 | ✔ `/sys/block/<device>/stat` 第 8 欄 | ✘ 本能力只支援 Linux：取自 `/sys`，macOS 無此來源 | 呼叫前後各讀一次 `/sys/block/<device>/stat` 第 8 欄，值落在兩者之間（含端點） |
| `os.block_stats.io_time_ms`<br>裝置忙碌時間累計 | 裝置忙碌累計時間<br>`number`、`counter`、`ms`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；裝置移除後重建；中央見數值下降時視為重設；部分核心以 32 位元輸出，滿 2^32 ms 繞回 | ✔ `/sys/block/<device>/stat` 第 10 欄 | ✘ 本能力只支援 Linux：取自 `/sys`，macOS 無此來源 | 呼叫前後各讀一次 `/sys/block/<device>/stat` 第 10 欄，值落在兩者之間（含端點） |
| `os.block_stats.weighted_io_time_ms`<br>加權 I/O 時間累計 | 各 I/O 等待時間加權累計<br>`number`、`counter`、`ms`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；裝置移除後重建；中央見數值下降時視為重設；部分核心以 32 位元輸出，滿 2^32 ms 繞回 | ✔ `/sys/block/<device>/stat` 第 11 欄 | ✘ 本能力只支援 Linux：取自 `/sys`，macOS 無此來源 | 呼叫前後各讀一次 `/sys/block/<device>/stat` 第 11 欄，值落在兩者之間（含端點） |
| `os.discover_block_devices.value`<br>列出區塊裝置 | 可量測的區塊裝置清單；依第一欄排序的 JSON 陣列，元素 `{"device"}`，無實例為 `[]`；已套預設排除<br>`json` | — | ✔ `/sys/block`（整顆裝置，不含分割區） | ✘ 本能力只支援 Linux：取自 `/sys`，macOS 無此來源 | 同源依預設排除規則篩選後集合相等 |

#### 網路介面

| 能力 | 參數 | 簡述 | 副作用 | 成本 | macOS arm64 |
|------|------|------|--------|------|-------------|
| `os.discover_interfaces`<br>列出網卡 | — | 可量測的網卡清單；依第一欄排序的 JSON 陣列，元素 `{"interface"}`，無實例為 `[]`；已套預設排除 | 無 | 讀一個檔，每個介面一次 lstat | ✘ |
| `os.net_info`<br>網卡屬性 | `interface`（string；必填；介面名） | `interface` 的狀態、速率與硬體類型 | 無 | 讀三個檔，各一次 | ✘ |
| `os.net_stats`<br>網卡收送累計 | `interface`（string；必填；介面名） | `interface` 的收送位元組、封包、錯誤與丟包累計 | 無 | 讀一張介面表 | 部分欄 ✘ |

| 欄位 | 值語意 | 重設來源 | Linux | macOS arm64 | 比對基準 |
|------|--------|----------|-------|-------------|----------|
| `os.discover_interfaces.value`<br>列出網卡 | 可量測的網卡清單；依第一欄排序的 JSON 陣列，元素 `{"interface"}`，無實例為 `[]`；已套預設排除<br>`json` | — | ✔ `/proc/net/dev`，留 `/sys/class/net/<名稱>/device` 存在者 | ✘ 本能力只支援 Linux：取自 `/proc`，macOS 無此來源 | 同源依預設排除規則篩選後集合相等 |
| `os.net_info.operstate`<br>網卡狀態 | 核心回報的介面狀態，如 `up`、`down`、`unknown`<br>`text` | — | ✔ `/sys/class/net/<interface>/operstate` | ✘ 本能力只支援 Linux：取自 `/sys`，macOS 無此來源 | 同源讀值；相等 |
| `os.net_info.speed_mbps`<br>網卡速率 | 驅動回報的連線速率<br>`number`、`gauge`、`Mbit/s`、`instant` | — | 條件：`/sys/class/net/<interface>/speed` 可讀且非負時取該值，否則 `unsupported`（摘要「速率未知」） | ✘ 本能力只支援 Linux：取自 `/sys`，macOS 無此來源 | 同源讀值；相等 |
| `os.net_info.type`<br>網卡類型 | 介面的硬體類型，為 ARPHRD 代碼，如 1 為 Ethernet<br>`number`、`gauge`、`1`、`instant` | — | ✔ `/sys/class/net/<interface>/type` | ✘ 本能力只支援 Linux：取自 `/sys`，macOS 無此來源 | 同源讀值；相等 |
| `os.net_stats.rx_bytes`<br>接收位元組累計 | 介面收到的位元組數<br>`number`、`counter`、`bytes`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；介面移除後重建，例如驅動重載或虛擬介面重建（收集器無法標記，中央見數值下降時視為重設，辨識不到的區間標未知）；64 位元計數溢位實務上不發生 | ✔ `/proc/net/dev` | ✔ sysctl `NET_RT_IFLIST2`（`if_data64`） | 呼叫前後各以 `/proc/net/dev`、`netstat -ibn` 讀一次，值落在兩者之間（含端點） |
| `os.net_stats.tx_bytes`<br>傳送位元組累計 | 介面送出的位元組數<br>`number`、`counter`、`bytes`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；介面移除後重建，例如驅動重載或虛擬介面重建（收集器無法標記，中央見數值下降時視為重設，辨識不到的區間標未知）；64 位元計數溢位實務上不發生 | ✔ `/proc/net/dev` | ✔ sysctl `NET_RT_IFLIST2`（`if_data64`） | 呼叫前後各以 `/proc/net/dev`、`netstat -ibn` 讀一次，值落在兩者之間（含端點） |
| `os.net_stats.rx_packets`<br>接收封包累計 | 介面收到的封包數<br>`number`、`counter`、`packets`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；介面移除後重建，例如驅動重載或虛擬介面重建（收集器無法標記，中央見數值下降時視為重設，辨識不到的區間標未知）；64 位元計數溢位實務上不發生 | ✔ `/proc/net/dev` | ✔ sysctl `NET_RT_IFLIST2`（`if_data64`） | 呼叫前後各以 `/proc/net/dev`、`netstat -ibn` 讀一次，值落在兩者之間（含端點） |
| `os.net_stats.tx_packets`<br>傳送封包累計 | 介面送出的封包數<br>`number`、`counter`、`packets`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；介面移除後重建，例如驅動重載或虛擬介面重建（收集器無法標記，中央見數值下降時視為重設，辨識不到的區間標未知）；64 位元計數溢位實務上不發生 | ✔ `/proc/net/dev` | ✔ sysctl `NET_RT_IFLIST2`（`if_data64`） | 呼叫前後各以 `/proc/net/dev`、`netstat -ibn` 讀一次，值落在兩者之間（含端點） |
| `os.net_stats.rx_errors`<br>接收錯誤累計 | 接收時發生錯誤的封包數<br>`number`、`counter`、`packets`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；介面移除後重建，例如驅動重載或虛擬介面重建（收集器無法標記，中央見數值下降時視為重設，辨識不到的區間標未知）；64 位元計數溢位實務上不發生 | ✔ `/proc/net/dev` | ✔ sysctl `NET_RT_IFLIST2`（`if_data64`） | 呼叫前後各以 `/proc/net/dev`、`netstat -ibn` 讀一次，值落在兩者之間（含端點） |
| `os.net_stats.tx_errors`<br>傳送錯誤累計 | 傳送時發生錯誤的封包數<br>`number`、`counter`、`packets`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；介面移除後重建，例如驅動重載或虛擬介面重建（收集器無法標記，中央見數值下降時視為重設，辨識不到的區間標未知）；64 位元計數溢位實務上不發生 | ✔ `/proc/net/dev` | ✔ sysctl `NET_RT_IFLIST2`（`if_data64`） | 呼叫前後各以 `/proc/net/dev`、`netstat -ibn` 讀一次，值落在兩者之間（含端點） |
| `os.net_stats.rx_dropped`<br>接收丟包累計 | 接收時被核心丟棄的封包數<br>`number`、`counter`、`packets`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；介面移除後重建，例如驅動重載或虛擬介面重建（收集器無法標記，中央見數值下降時視為重設，辨識不到的區間標未知）；64 位元計數溢位實務上不發生 | ✔ `/proc/net/dev` 冒號後第 4 欄 | ✘ 本能力只支援 Linux：本期只實作 Linux 版 | 呼叫前後各讀一次 `/proc/net/dev` 冒號後第 4 欄，值落在兩者之間（含端點） |
| `os.net_stats.tx_dropped`<br>傳送丟包累計 | 傳送時被丟棄的封包數<br>`number`、`counter`、`packets`、`since_counter_reset` | 主機重開機（可由同主機 `os.uptime_seconds` 下降辨識）；介面移除後重建，例如驅動重載或虛擬介面重建（收集器無法標記，中央見數值下降時視為重設，辨識不到的區間標未知）；64 位元計數溢位實務上不發生 | ✔ `/proc/net/dev` 冒號後第 12 欄 | ✘ 本能力只支援 Linux：本期只實作 Linux 版 | 呼叫前後各讀一次 `/proc/net/dev` 冒號後第 12 欄，值落在兩者之間（含端點） |

- 容差：`memory.total_bytes` 相等與 `net_stats` 前後界由資料源決定；其餘容差是依指令輸出精度與讀取時間差推演的預設值，未經實測，實測超出時回修目錄。
- 動態值（cpu、load、free、uptime）只在指令讀取時刻與該筆 `observed_at` 落在同一取樣窗口時比對；對不齊的樣本重取，不判失敗。
- `cpu_stats` 各欄交開機以來的累計值，不在收集器算比率；各模式使用率與每秒次數由中央依觀測時間推導，式子見設計 README〈中央義務〉。`cpu_usage` 照舊是單次比率（100 − idle − iowait）。
- 「區間外擴 max(3, 5%)」與「相等」的容差同屬推演預設值；主機層資訊類能力讀不到來源、格式不符或缺 PRETTY_NAME 時記 `source_unreadable`。
- 多欄能力一次讀取：同一次執行每個資料源只讀一次，同一筆紀錄的各欄來自同一次讀取。目標不存在（`path_not_found`、`interface_not_found`、`device_not_found`）或共用來源讀不到時整筆失敗、不帶 `values`；只有部分欄取不到（如缺 MemAvailable、速率未知、macOS 的 ✘ 欄）時記 `partial`，該欄帶原因。
- `block_stats` 的 `device` 填 `/sys/block` 下的整顆裝置名（如 `sda`、`nvme0n1`），不在其中記 `device_not_found`；`net_info` 的介面目錄不存在記 `interface_not_found`。`block_stats` 的 sector 固定以 512 bytes 換算。
- 探索（`discover_*`）是選用的：不設這類項目時行為與設定版本都不受影響。清單元素的欄位名就是量測能力的參數名，依清單展開量測屬中央，收集器只交清單。預設排除規則固定、不能以參數覆寫；被排除的實例仍可在量測能力中逐一指定，多收的由中央再篩：
  - 掛載點：只留類型為 ext2、ext3、ext4、xfs、btrfs、zfs、jfs、reiserfs 者；不列 `/dev`、`/proc`、`/sys`、`/run`、`/var/lib/docker`、`/var/lib/containers`、`/var/lib/kubelet` 下的掛載點；同一路徑被後掛者蓋住的不列，收集器帳號 statx 不到的也不列。
  - 網卡：只留 `/sys/class/net/<名稱>/device` 存在者（實體或虛擬機 NIC），因此不列 `lo`、veth、bridge、tun、dummy、bond、vlan；bond 與 vlan 的底層 NIC 已在清單中，要看時逐一指定。
  - 區塊裝置：不列名稱以 `loop`、`ram`、`zram`、`dm-`、`md`、`nbd`、`sr`、`fd` 起頭者。
  - 來源讀不到記 `source_unreadable`；核心 5.8 以前沒有 `STATX_MNT_ID`，`discover_mounts` 記 `unsupported`，改以 `filesystem` 逐一指定。

### `process` 模組

| 能力 | 參數 | 簡述 | 副作用 | 成本 | macOS arm64 |
|------|------|------|--------|------|-------------|
| `process.alive`<br>程序存活 | `name`（string；必填；1～15 bytes，完全相符） | 真＝至少一個非 zombie 程序的程序名等於 `name` | 無 | 掃描全部程序 | ✔ |
| `process.counts`<br>程序數 | — | 程序總數與其中執行中者，取自同一次程序表掃描 | 無 | 掃描全部程序 | ✘ |
| `process.max`<br>程序 ID 上限 | — | 程序 ID 的上限值，約等於可同時存在的程序數上限 | 無 | 讀一個檔 | ✘ |

| 欄位 | 值語意 | 重設來源 | Linux | macOS arm64 | 比對基準 |
|------|--------|----------|-------|-------------|----------|
| `process.alive.value`<br>程序存活 | 真＝至少一個非 zombie 程序的程序名等於 `name`<br>`bool` | — | ✔ `/proc/<pid>/comm`、`stat` 狀態欄 | ✔ sysctl `kern.proc.all`（`p_comm`、`p_stat`） | `pgrep -x <name>` 的 exit code |
| `process.counts.count`<br>程序數 | 程序數，含 zombie<br>`number`、`gauge`、`1`、`instant` | — | ✔ `/proc` 下數字目錄數 | ✘ 本能力只支援 Linux：取自 `/proc`，macOS 無此來源 | `ls -d /proc/[0-9]*` 計數；呼叫前後各跑一次，值落在兩者區間外擴 max(3, 5%) 內 |
| `process.counts.running_count`<br>執行中程序數 | 狀態為 R（執行中或可執行）的程序數<br>`number`、`gauge`、`1`、`instant` | — | ✔ `/proc/<pid>/stat` 狀態欄為 R 者 | ✘ 本能力只支援 Linux：取自 `/proc`，macOS 無此來源 | `ps -eo stat=` 中 R 開頭者計數；呼叫前後各跑一次，值落在兩者區間外擴 max(3, 5%) 內 |
| `process.max.value`<br>程序 ID 上限 | 程序 ID 的上限值，約等於可同時存在的程序數上限<br>`number`、`gauge`、`1`、`instant` | — | ✔ `/proc/sys/kernel/pid_max` | ✘ 本能力只支援 Linux：取自 `/proc`，macOS 無此來源 | 同源讀值；相等 |

- `process.counts` 在 `/proc` 以 hidepid 掛載、看不到其他帳號的程序時整筆記 `process_visibility_restricted`，不記不完整的計數；`process.max` 不受影響。

### 自訂 script 規約

script 只需把一個值寫到 stdout；收集器依項目宣告的 `value_type` 原樣記錄，不套門檻、不做判定。script 的項目欄位（`script`、`args`、`env`、`value_type`、`timeout_seconds`）見〈設定〉。

**呼叫方式**
- 直接執行 script 檔，不經 shell；argv 為 script 路徑加項目的 `args`。script 須自帶 shebang 且可執行，語言不限。
- stdin 接 `/dev/null`，工作目錄為 `/`，以收集器帳號在獨立程序群組中執行；群組的終止方式與 `setsid` 限制見〈安裝與平台清冊〉的執行限制。

**環境變數**：不繼承收集器的環境，只給下列變數。

| 變數 | 值 |
|------|----|
| `PATH` | `/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin` |
| `HOME` | 收集器帳號家目錄 |
| `LANG` | `C` |
| `TMPDIR` | 收集器環境有設定時原樣帶入，否則不設 |
| `MONITOR_AGENT_ITEM_ID` | 項目 id |
| `MONITOR_AGENT_VALUE_TYPE` | 宣告型別：`bool`、`number`、`text`、`json` |
| `MONITOR_AGENT_TIMEOUT_MS` | 項目逾時毫秒數 |
| 項目 `env` 的各鍵 | secret 檔內容；名稱不得以 `MONITOR_AGENT_` 開頭 |

**上限**
- stdout 固定 65,536 bytes（64 KiB），不可設定；超過即判輸出超限，不記值。
- stderr 不構成失敗，只保留最後 1,024 bytes 作為錯誤摘要；截斷落在 UTF-8 字元邊界，非法位元組以 U+FFFD 取代。

**結果解讀**：由上往下取第一個成立的列。

| 條件 | 狀態 |
|------|------|
| 無法啟動（找不到、不可執行） | `start_failed`，無值 |
| 超過項目逾時 | `timeout`，無值 |
| stdout 超過上限 | `output_too_large`，無值 |
| 被信號終止 | `nonzero_exit`，摘要註明信號名 |
| exit 0 | 型別字面合格為 `success` 並記值，不合格為 `type_mismatch` |
| exit 非 0 | `nonzero_exit` |

- 非 `success` 的結果都附 stderr 摘要（`error_summary`）；`success` 不附。要回報失敗原因，寫到 stderr 並以非 0 結束。
- 「檢查不通過」若是要記下的值（例如 bool 的 `false`），應 exit 0 輸出該值；exit 非 0 代表執行失敗，不記值。

**型別字面**：先去掉 stdout 尾端全部的 `\n` 與 `\r`，再依下表判定。

| 型別 | 合格條件 | 記錄值 |
|------|----------|--------|
| `bool` | 再去前後 ASCII 空白後恰為 `1`、`0`、`true`、`false`（限小寫） | `true` 或 `false` |
| `number` | 再去前後 ASCII 空白後符合 RFC 8259 number 文法：十進位，可帶小數與指數；不接受 `NaN`、`Inf`、十六進位、前置 `+` | 去空白後的原字面，不轉成浮點數 |
| `text` | 合法 UTF-8，可為空字串 | 原文，保留前後空白 |
| `json` | 單一合法 JSON 值（RFC 8259） | 原文，不重排 |

例：bool 輸出 `TRUE` 是 `type_mismatch`；number 輸出 `1.`、`+1`、`0x10` 都是 `type_mismatch`，` 7 \r\n` 記為 `7`；json 輸出兩個並列物件是 `type_mismatch`。

**機密**
- 帳密只經項目 `env` 以 secret 引用傳入（`{ secret_file = "<路徑>" }`），script 從環境變數讀取；🚫 不要放進 `args`，其他帳號可用 `ps` 看到參數。非機密輸入才用 `args`。
- stdout 與 stderr 原樣記錄，收集器不遮蔽；script 自己印出的機密由作者負責，🚫 不要把帳密寫到任何輸出。

**範例**：以 bool 回報指定檔案是否存在；檔案路徑由 `args` 傳入。

```sh
#!/bin/sh
# 用法：file-exists.sh <路徑>；存在輸出 true，不存在輸出 false
set -eu
if [ $# -ne 1 ]; then
  echo "usage: $0 <path>" >&2
  exit 2                      # 參數錯誤屬執行失敗，記為 nonzero_exit
fi
if [ -e "$1" ]; then
  echo true
else
  echo false                  # 不存在是要記的值，仍 exit 0
fi
```

```toml
[[item]]
id = "example.file_exists"
interval_minutes = 5
script = "/usr/local/libexec/monitor-agent/file-exists.sh"
args = ["/etc/hostname"]
value_type = "bool"
```

**範本**：自寫 script 時從 [scripts/templates/](scripts/templates/) 複製對應語言的檔案（`template.sh`、`template.js`、`template.py`、`template.php`，分別需 bash、Node.js、Python 3、PHP CLI），改用法檢查與 `measure` 即可；失敗處理、stdout 只印一個值、逾時與機密的讀法已依本節寫好。範本本身以 `number` 輸出 `args` 第一個目錄的項目數（含隱藏檔）。

### 隨附 script

通用流程放在 [scripts/](scripts/)，隨服務目錄同步到主機（`agent-cert.sh` 是換證用的維運工具、`templates/` 是範本，都不當項目 script 安裝）；特定應用的 URL、欄位名與成功條件只寫在主機的項目設定，帳密以 secret 引用傳入，不進 repo。安裝：`sudo install -D -m 0755 -o root -g root scripts/<檔名> /usr/local/libexec/monitor-agent/<檔名>`（目錄與檔案須為 root 所有、他人不可寫）。

**`http-login-check.py`**：先以 JSON POST 登入取 token，再帶 `Authorization: Bearer <token>` GET 一個需登入的端點，兩段都符合條件才算通過。只用 Python 3 標準函式庫。

- **副作用**：每次執行都真的登入一次，受測系統通常會留下登入紀錄；帳密錯誤時可能觸發鎖帳，週期不要設太短。
- **參數**（`args`，皆非機密）：

  | 參數 | 必填 | 說明 |
  |------|------|------|
  | `--login-url <URL>` | ✔ | 登入端點，POST JSON `{<帳號欄>: 帳號, <密碼欄>: 密碼}` |
  | `--token <JSON Pointer>` | ✔ | 登入回應中 token 的位置（RFC 6901，例：`/token`），須為非空字串 |
  | `--check-url <URL>` | ✔ | 登入後要驗的端點；`{user}` 會換成 URL 編碼後的帳號 |
  | `--expect <Pointer>=<值>` | | 登入回應該位置須為字串且等於該值，可重複 |
  | `--check-expect <Pointer>=<值>` | | 同上，用於檢查端點的回應 |
  | `--check-object <Pointer>` | | 檢查端點回應該位置須為 JSON 物件，可重複 |
  | `--user-field`、`--password-field` | | 登入 JSON 的帳號、密碼欄名，預設 `username`、`password` |
  | `--insecure` | | 不驗證伺服器憑證（自簽憑證用）；預設以系統 CA 驗證 |
  | `--ca-file <路徑>` | | 以指定 CA 驗證，不可與 `--insecure` 併用 |

- **環境變數**（項目 `env`，以 secret 引用）：`LOGIN_USER`、`LOGIN_PASSWORD`。
- **輸出**：`value_type = "json"`，exit 0。通過為 `{"ok":true}`；不通過為 `{"ok":false,"stage":"login"|"check","code":<代碼>}`，條件不符時另帶 `"actual"`（實際值，最多 64 字元）。token 與帳密不會出現在任何輸出。

  | 代碼 | 意義 |
  |------|------|
  | `HTTP_<狀態碼>` | 非 2xx；不跟隨導向，3xx 也是此代碼 |
  | `TIMEOUT`、`CONNECT`、`TLS` | 逾時、連線失敗、憑證驗證失敗 |
  | `BAD_JSON` | 回應不是 JSON 或超過 1 MiB |
  | `EXPECT:<Pointer>` | 條件不符或該位置不存在 |
  | `NO_TOKEN` | token 位置不存在或不是非空字串 |
  | `NOT_OBJECT:<Pointer>` | 該位置不是 JSON 物件 |

- **逾時**：兩段請求共用項目逾時（`MONITOR_AGENT_TIMEOUT_MS`）的 90%，留餘裕讓 script 自己回報 `TIMEOUT`，不被收集器強制終止。
- **錯誤**：參數錯誤或缺環境變數時 stderr 印原因、exit 2，記為 `nonzero_exit`。
- **測試**：`cd services/monitor-agent/scripts && python3 -m unittest discover -s tests -v`（本機 HTTP 伺服器模擬，未涵蓋 HTTPS 憑證驗證）。

```toml
[[item]]
id = "app.login"
interval_minutes = 5
timeout_seconds  = 30
script = "/usr/local/libexec/monitor-agent/http-login-check.py"
args = ["--login-url", "https://app.lan.example.com/api/login", "--user-field", "login",
        "--expect", "/status=ok", "--token", "/token",
        "--check-url", "https://app.lan.example.com/api/users/{user}", "--check-expect", "/status=ok",
        "--check-object", "/profile", "--insecure"]
env = { LOGIN_USER = { secret_file = "secrets/app-user" }, LOGIN_PASSWORD = { secret_file = "secrets/app-password" } }
value_type = "json"
```

## 暫存上限

暫存檔是 `agent.state_dir/store.db`（旁有 SQLite 的 `-wal`、`-shm`）。結果只在中央 ACK 後刪除，超過上限是唯一例外。

- **上限語意**：每次寫入（結果寫入、定義保存）與啟動時，先刪觀測時間早於 `store.max_age_hours` 的結果，再在已用頁位元組超過 `store.max_mb` 時繼續刪；兩者都只從最舊序號往後連續刪，遇到第一筆未過期就停，所以剩下的序號連續。已用位元組含結果、定義與索引，不含 `-wal`、`-shm`。被刪結果所引、且不在生效中的舊版定義一併釋放。
- **容不下定義**：結果刪光後生效中的定義仍超過 `max_mb` 時，該次寫入整個回捲並回 `capacity_exceeded`；reload 時新版不啟用、沿用舊設定，啟動時則啟動失敗。調高 `max_mb` 或減少項目後重試。調低 `max_mb` 後重啟，啟動時的檢查會把用量收回新上限內。
- **磁碟占用估算**：不做 VACUUM，刪除留下的空頁給後續寫入重用，所以 `store.db` 停在 `max_mb` 附近、不會再長。`-wal` 平時在 checkpoint 後截回 8 MiB 內，`-shm` 為數十 KB，規劃磁碟時預留 `max_mb` 加上約 8 MiB 與少量餘裕；外部程式（如以 `sqlite3` 檢視）長時間持有讀取交易時 checkpoint 無法完成，`-wal` 會持續變大，讀取交易結束後於下一次成功 checkpoint 時回收。保留時間依觀測時刻判定，主機時鐘大幅回撥時會多留或多丟。
- **缺口**：被上限刪掉、中央尚未確認的序號區間，由下一次取批以 pending_gap（起訖序號與筆數）交出；丟棄筆數累計在 dropped_total，隨世代保存。健康資訊的 `storage.usage` 帶 records、used_bytes、pending_gap_count、dropped_total 與 oldest_observed_at，都是記憶體計數，讀取時不碰檔案。
- **寫入失敗**：磁碟滿、唯讀或 IO 錯誤時該筆回捲、不耗用序號，下次照常重試；`storage.usage` 的 last_write_ok 轉為 false、write_failures 加 1（自程序啟動起累計），last_error 為 `disk_full`、`read_only`、`io_error`、`corrupt` 之一，下一次成功寫入後恢復。目錄權限被改掉時已開啟的檔案仍寫得進去，要看健康資訊的背景探測。
- **損毀時的處置**：開檔或寫入回 `store_corrupt` 時不自動重建，以免暫時性錯誤丟掉未確認資料。確認無法修復後停服務，把 `store.db` 與同名 `-wal`、`-shm` 移出 `state_dir`，再啟動即建新檔與新世代；舊檔中未確認的資料不會再交給中央，需要時另以 `sqlite3` 檢視。

## API 與測試工具

API 只開 HTTPS（最低 TLS 1.2），每個請求都要通過來源白名單與 bearer token；契約、錯誤代碼與逾時見 [docs/monitor-agent/README.md](../../docs/monitor-agent/README.md)〈API 契約〉。`api.*` 只在啟動時生效，換憑證、token 或白名單都要重啟服務。

### 憑證、token 與白名單

以下在收集器主機執行：憑證在服務目錄（`~/monitor-agent`）用換證工具，token 以 root shell（`sudo -s`）在設定檔所在目錄產生；路徑對應 [config-example/agent.toml](config-example/agent.toml) 的 `[api]`。權限規則見〈設定〉的檔案權限。

1. **TLS 憑證與私鑰**：每台在本機各自自簽，私鑰不離開主機；中央以指紋釘選（信任方式見〈憑證信任與換證〉）。用服務目錄的換證工具產生並放到預設路徑，SAN 填中央連線時用的位址：連 IP 填 `IP:<位址>`，連網域填 `DNS:<名稱>`，兩者可逗號並列。

   ```sh
   sudo sh scripts/agent-cert.sh issue --san IP:192.0.2.10   # 印出指紋與到期時間
   sudo sh scripts/agent-cert.sh apply                       # 首次安裝只放檔，不重啟
   ```

   印出的指紋跟 token 一起交給中央登記。已有內部 CA 簽發的憑證也可直接放到 `tls/agent.crt`、`secrets/agent.key`；憑證與私鑰不成對或不是 PEM 時啟動失敗。
2. **token**：至少 32 bytes（去尾端換行後）；同一 token 給中央與測試工具，交付走帶外管道，不放進 repo 或命令列參數。

   ```sh
   (umask 077 && openssl rand -hex 32 > secrets/api-token)
   chown <收集器帳號> secrets/api-token
   ```

3. **來源白名單**：`api.allow_cidrs` 填中央的來源位址，判定看 TCP 連線對端 IP，不看 `X-Forwarded-For`；中間有 NAT 或反向代理時要填轉換後的位址。留空表示不限來源，只靠 token。

   ```toml
   [api]
   allow_cidrs = ["192.0.2.10/32", "2001:db8::/64"]
   ```

4. **確認**：重啟後從中央所在主機以測試工具取一批（見下節）；回 403 `forbidden_source` 表示來源不在白名單，401 `unauthorized` 表示 token 不符。收集器 log 只記被拒與 5xx 請求的來源 IP、路徑與代碼，不記 token。

### 憑證信任與換證

- **信任方式**：預設每台自簽、中央逐台釘指紋（`--fingerprint`）；指紋在收集器主機上取，經可信管道交中央，不從網路連線取。主機多、不想逐台登記時才用內部 CA，中央只信任 CA（`--ca-file`），各台仍在本機產生私鑰再送簽。
- **兩種驗證的差異**：

  | | 指紋釘選 | CA |
  |---|---|---|
  | 比對 | 葉憑證 DER 的 SHA-256 | 憑證鏈與連線位址 |
  | SAN | 不比對 | 連 IP 只比對 IP SAN（不看 DNS SAN 與 CN），連網域比對 DNS SAN |
  | 效期 | 不驗，過期照常連線 | 驗，過期即握手失敗 |
  | 換證時中央 | 要更新指紋 | 不用改；換 CA 時 CA 檔可並列新舊兩張過渡 |

  連 IP 時兩種都不送 SNI。到期由中央監看（docs〈中央義務〉），收集器不回報自身憑證。
- **Let's Encrypt**：只適用中央以網域連線，且要能控制該網域的公開 DNS（DNS-01，不必開 80/443）；續期後要重啟收集器，中央改用 `--ca-file`。私有 IP 任何公開 CA 都不簽；公開 IP 的 IP 憑證效期約 6 天且要開 80 或 443 驗證，不適用。
- **換證流程**（換證工具 `scripts/agent-cert.sh`，在收集器主機以 root 執行）：

  1. `issue --san <SAN> [--days N]`：新私鑰與憑證放到設定目錄的 `pending/`，不動使用中的檔案；印出新指紋與到期時間。`--days` 預設 825；`pending/` 已有檔案時拒絕。
  2. 新指紋經可信管道交中央預先登記。
  3. `apply [--connect HOST:PORT] [--wait SECONDS]`：使用中的檔案備份成 `.prev`，換上新檔並設權限，重啟服務，再以 TLS 連本機 API（預設 `127.0.0.1:9851`，`api.listen` 綁特定位址時用 `--connect` 指定）比對線上憑證指紋。在 `--wait`（預設 30 秒）內等於新指紋才算成功；否則還原舊檔並重啟、exit 1，`pending/` 保留供排查。
  4. 中央確認連得上後移除舊指紋。

  `show` 印出使用中與 `pending/` 憑證的指紋、到期時間與 SAN。重啟期間 API 短暫中斷、進行中的採集取消，跨過的格點不補跑；已存的結果保留，中央之後補取。懷疑私鑰外洩時不能靠舊通道交付新指紋，須經獨立管道重新登記。設定目錄不在預設位置時，各子指令加 `--config-dir <目錄>`。

### 測試取值工具 monitor-agent-pull

驗收 API 用的客戶端，照中央義務跑一輪：驗伺服器憑證、取批、寫出 stdout、確認，有積壓就同一輪取到 `more` 為 false。落地、去重與續傳不做，結果自行導向檔案保存。

```sh
monitor-agent-pull --url https://agent.lan.example.com:9851 --token-file ./token \
  --fingerprint <sha256> >> out.jsonl
```

- `--url`：收集器 API 基底 URL，只收 `https`；不跟隨重新導向。
- `--token-file`：token 只從檔案讀，去掉尾端換行；不提供命令列 token 參數。
- `--fingerprint` 與 `--ca-file` 必須且只能給一個；憑證驗證失敗時在握手中止，token 不送出。
  - `--fingerprint`：伺服器葉憑證 DER 的 SHA-256，用於自簽憑證；冒號可有可無、不分大小寫。在收集器主機上對 API 憑證檔取得：`openssl x509 -in <API 憑證檔> -noout -fingerprint -sha256`。勿從網路連線取指紋，否則失去釘選意義。
  - `--ca-file`：PEM 格式 CA 憑證，可並列多張；照標準鏈驗證並核對連線位址（差異見〈憑證信任與換證〉）。
- `--timeout`：單一請求逾時，預設 `30s`。

輸出：

- stdout（JSON Lines，依取得順序）：
  - 紀錄行 `{"kind":"record","record":{…},"definition":{…}}`：`definition` 是該筆以 `def_version`＋`item_id` 對到的定義。
  - 缺口行 `{"kind":"gap","agent_id":…,"stream_epoch":…,"pending_gap":{"from_seq":…,"to_seq":…,"count":…},"dropped_total":…}`（`pending_gap` 可為 null）：該批帶缺口或 `dropped_total > 0` 時，寫在該批紀錄行之前。
- 整批寫出成功才送 ACK，`upto_seq` 取該批最大 seq 與缺口終點的較大者。
- stderr：成功時印一行摘要 `{"requests":…,"batches":…,"records":…,"acked":{"stream_epoch":…,"acked_upto":…}}`，沒有確認時 `acked` 為 null；失敗時印一行錯誤訊息。

| exit | 情境 |
|------|------|
| 0 | 成功 |
| 1 | 用法錯誤、輸入檔讀不到，或 stdout 寫出失敗（未送 ACK，資料留在收集器） |
| 2 | 連線失敗、逾時或伺服器憑證驗證失敗 |
| 3 | API 回錯誤（含 3xx）或回應不合契約，錯誤訊息附 `error.code` |

### 轉送

中央要呼叫只有受管主機連得到的服務時，經收集器的 API 埠轉送：`/v1/relay/<tag>/<rest>?<query>` 轉到該標籤設定的上游（`url` 的路徑接 `/<rest>`，query 原樣），回應原樣串流回中央。預設關閉；閘門、改寫規則與上限見 [docs/monitor-agent/README.md](../../docs/monitor-agent/README.md)〈API 契約〉的轉送。

1. **轉送 token**：與 API token 分開，內容不得相同；交付方式同 API token。

   ```sh
   (umask 077 && openssl rand -hex 32 > secrets/relay-token)
   chown <收集器帳號> secrets/relay-token
   ```

2. **設定**：在 `agent.toml` 加 `[relay]`（欄位見〈設定〉），白名單填中央的來源位址；上游為自簽或內部 CA 時，把 CA 的 PEM 放進設定目錄並填 `ca_file`。改了要重啟。

   ```toml
   [relay]
   enabled     = true
   allow_cidrs = ["192.0.2.10/32"]
   token_file  = "secrets/relay-token"

   [[relay.target]]
   tag     = "app"
   url     = "https://app.example.com:8443/api"
   ca_file = "tls/app-ca.pem"
   ```

3. **呼叫**：轉送 token 放 `Proxy-Authorization`，上游自己要的 `Authorization` 照常帶，會原樣轉過去；收集器憑證的信任方式同測試取值工具（下例以 `--cacert` 信任收集器的自簽憑證）。

   ```sh
   curl --cacert agent.crt \
     -H "Proxy-Authorization: Bearer $(cat relay-token)" \
     -H "Authorization: Bearer <上游的 token>" \
     "https://agent.lan.example.com:9851/v1/relay/app/v1/status?verbose=1"
   ```

   上例到達上游的是 `GET https://app.example.com:8443/api/v1/status?verbose=1`。

使用者須知：

- 呼叫端要能加 `Proxy-Authorization` 標頭並信任收集器憑證；只能改 base URL 的 SDK 用不了，簽名綁定上游主機的 SDK 也不適用。
- 上游收到的 `Host` 是上游主機，不是收集器；3xx 原樣回傳、不跟隨，`Location` 不改寫，呼叫端要自己處理。
- 收集器看得到轉送內容（終止 TLS），log 只記來源 IP、標籤、方法、狀態與耗時。http 上游那一段為明文，只用於受管端可信網段的約定服務。
- 收集器自己產生的錯誤為錯誤封套（`error.code`），上游的錯誤回應原樣回傳；兩者以 `Content-Type` 與 body 區分。

## 排查

先看 log（位置見〈安裝與平台清冊〉的安裝佈局），再以任一 HTTPS 用戶端帶同一 token 讀健康 API `GET /v1/health`（欄位見 [docs/monitor-agent/README.md](../../docs/monitor-agent/README.md)〈Daemon：健康快照〉）。讀健康 API 不動暫存；測試取值工具會 ACK 並刪除資料，中央正在取值時不要拿它排查。由上往下找第一個符合的現象。

| 現象 | 先查 | 處置 |
|------|------|------|
| 服務起不來、反覆重啟 | log 的錯誤代碼與 exit code（〈命令列〉） | 設定錯誤依〈設定〉的驗證錯誤代碼修正；鎖被占用時依 log 的持有者 PID 停掉另一個實例；port 被占就改 `api.listen` |
| 改了設定但沒生效 | 健康 API 的 `config.last_reload` 與 `config.active_version` | `restart_required` 表示改到收集器層級欄位或憑證、token，要重啟；其他代碼依〈設定〉修正後再 reload |
| 項目一直 `stale` 或記 `skipped` | 健康 API `items[]` 的 `last_status`、`running`、`queued` 與 `scheduler.queued`、`oldest_queued_ms`，以及中央取得紀錄的 `skip_reason` | `previous_running`：上一輪還沒結束（執行中或仍在排隊），查 script 或模組為何逾時，必要時調高逾時或週期；`queue_expired`：排隊到下一個格點仍未輪到，表示名額長期不足或被卡住的呼叫占著，調高 `exec.max_concurrency` 或縮短耗時 |
| 中央取不到資料 | 從中央所在主機讀健康 API，看 HTTP 狀態與錯誤代碼（〈API 與測試工具〉） | 403、401 依〈憑證、token 與白名單〉處理；連不上時先查網路路徑，資料會留在暫存，路徑恢復後補取，超過〈暫存上限〉才會丟舊並以缺口回報 |
| 轉送回錯誤封套 | `error.code` 與收集器 log 的轉送紀錄（`tag`、`status`、`code`） | `forbidden_source`：來源不在 `relay.allow_cidrs`；`relay_unauthorized`：`Proxy-Authorization` 不是轉送 token；`unknown_relay_target`：標籤沒設定，或改了 `[relay]` 未重啟；`relay_busy`：同時超過 16 個轉送，稍後重試；`upstream_unreachable`：在收集器主機上查上游位址、port 與憑證（https 要信得過且主機名相符）；`upstream_timeout`：上游 30 s 內沒回標頭，或整次超過 60 s |
| `storage.usage.last_write_ok` 為 false | `storage.usage.last_error` | 依〈暫存上限〉的寫入失敗與損毀處置 |
| `storage.writable` 為 false、`last_write_ok` 為 true | 先等下一次背景探測（約每分鐘一次；`last_write_ok` 可能先恢復），仍為 false 再查狀態目錄的擁有者、權限與是否唯讀掛載（背景探測在該目錄建立並刪除 `.write-probe`，失敗不更新 `last_error`） | 改回收集器帳號可寫；已開啟的暫存檔可能仍寫得進去，不代表目錄正常 |
| macOS 的 CPU 或記憶體能力記 `unsupported` | 該筆的 `error_summary` | 註明符號解析失敗時屬已知限制（docs〈Plugin 層〉的 macOS CPU 與記憶體），其他能力不受影響 |
