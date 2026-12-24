# monitor-agent：受管主機收集器（設計）

中央從外部逐項探測，看不到受管主機內部，而且項目越多，來回的請求就越多。
所以把採集搬到受管主機：收集器依本機設定定時執行內建模組或自訂 script，結果先存在本機，再由中央整批取走、確認後才清除。
收集器只交原始觀測，判讀與告警留給中央。各層只靠本文件定義的契約銜接，每個契約只在一處定義。

> 何時讀：要知道收集器的目標、責任邊界與選案理由，或要改架構、層間契約、儲存格式或 API 時。要安裝、設定或排查讀 [services/monitor-agent/README.md](../../services/monitor-agent/README.md)。

## 目標

在 Linux 與 macOS 受管主機上，以主機視角收集 OS、程序、網路、HTTP、NiFi 與自訂 script 的觀測，交給中央一個可延後取值、不掉資料的來源。

```text
設定 ──→ 排程 ──→ 內建模組（同程序）或自訂 script（子程序） ──→ 本機暫存
中央 ──取批──→ API ──→ 本機暫存（讀取不刪）
中央 ──ACK───→ API ──→ 本機暫存（刪除已確認的連續資料）
```

- **原始且可解讀**：每次執行一筆結果，不跨次彙總。每筆都能還原採集者、被觀測對象、項目、觀測時間與當時的有效定義，中央延後取值也照當時語意解讀。
- **收妥才清除**：中央回報收妥（ACK）前資料可重取；唯一例外是暫存超過容量或保留時間上限，此時丟最舊並記為缺口。
- **請求數不隨項目數成長**：中央每輪取批加 ACK，積壓時同一輪連續取批到清空。
- **單項出錯不拖垮收集器**：script 失控、模組逾時或 panic 時，收集器照常運行，其他項目照週期產出。卡死的內建模組會持續占用並行名額，見〈風險、限制與驗證範圍〉。
- 🚫 不影響主機既有服務：只監聽 `api.listen` 一個 port，port 被占用就啟動失敗、不搶占；不改路由、防火牆與其他服務。

## 責任邊界

收集器落在原始採集層，只負責「在本機量到什麼、何時量、當時怎麼定義」；怎麼判讀、何時告警是中央的政策。

### 收集器不做的事

- **跨次彙總、counter 速率、分桶、降採樣、保留分層、圖表**：屬中央。收集器先彙總，中央就還原不了原始值。唯一例外是內建模組依業界慣例以比率呈現的值（如 CPU 使用率），由模組用前次樣本算單次比率，並在定義中宣告量測窗口。
- **門檻、事故確認、恢復與告警**：屬中央政策。中央應能設定門檻、依狀況類別給不同門檻，並有預設值。放進收集器的話，改政策就要更新每一台。
- **中央下發設定、script 或遠端命令**：等於開放遠端執行任意命令，所以設定只在受管主機本機維護。
- **依探索清單自動展開量測、資產管理、多個正式消費者**：取走就清的語意只容一個正式消費者。收集器只以選用的探索能力交出掛載點、網卡與區塊裝置清單。

### 觀測位置

收集器在受管主機本機採集，觀測結果與中央到主機之間的網路路徑無關。

- 中央與收集器之間的網路路徑中斷時，結果照常寫進本機暫存，只是中央延後取得；這不等於受管服務故障。中央要把「取不到資料」與「服務異常」分開判讀。路徑恢復後可補取，暫存超過上限時才會有缺口。
- 主機內看 localhost 成功，不代表使用者經外部入口可用；`network.tcp_connect` 與 `http` 模組也只代表從收集器主機連得上。所以從使用者端觀察可達性的外部探測仍要保留，與收集器並存、互不取代。
- 中央得知故障的延遲，等於中央的取值週期，由使用者依可接受的延遲設定。

### 中央義務

本服務不含中央端改造，以下是中央要做到的事，測試取值工具 `monitor-agent-pull` 只驗 API、不示範這些行為。

- 持久化後才 ACK，依資料身分去重；ACK 的細則見〈API 契約〉的 ACK 中央義務。
- 依觀測時間（不是到達時間）與該筆的有效定義解讀，保留失敗、被略過與缺口資訊。
- counter 依觀測時間算差值與速率並處理重設，不直接平均累計值。bool 只在項目明示「真代表可用」時才算可用率。
- 比率與速率由中央從原始值推導，收集器不算（能力名省略 `os.`，欄位寫成 `<能力>.<欄位>`）。Δ 為同項目同欄相鄰兩筆成功值的差，Δt 為兩筆 `observed_at` 的秒差；counter 值下降視為重設、該區間不算，分母為 0 時不適用。
  - CPU 各模式使用率＝Δ`cpu_stats.<mode>` ÷ Δ`cpu_stats.total` × 100；CPU 使用率（含 iowait）＝100 − idle 使用率。
  - 每秒中斷、context switch、網卡錯誤與丟包、磁碟讀寫次數與位元組＝Δ ÷ Δt；網卡位元速率＝Δ`net_stats.rx_bytes`／`tx_bytes` × 8 ÷ Δt。
  - 磁碟使用率＝Δ`block_stats.io_time_ms` ÷（Δt × 1000）× 100；平均佇列長度＝Δ`block_stats.weighted_io_time_ms` ÷（Δt × 1000）；讀寫耗時率＝Δ`block_stats.*_time_ms` ÷ Δt ÷ 1000；平均每次讀寫耗時（await，ms）＝Δ`block_stats.read_time_ms`／`write_time_ms` ÷ Δ`block_stats.reads`／`writes`。
  - swap 可用比例＝`memory.swap_free_bytes` ÷ `memory.swap_total_bytes` × 100；記憶體可用比例＝`memory.available_bytes` ÷ `memory.total_bytes` × 100，使用率＝100 − 可用比例；inode 可用比例＝`filesystem.inodes_free` ÷ `filesystem.inodes_total` × 100。
  - 網卡速率（bit/s）＝`net_info.speed_mbps` × 10^6；開機時刻＝`observed_at` − `uptime_seconds`，主機當地時間即 `observed_at`。
- 依探索清單展開量測屬中央：收集器的 `discover_*` 只交套過預設排除的實例清單，元素欄位名即量測能力的參數名；中央依清單決定要看哪些實例；量測項目仍在受管主機本機設定逐一列出，收集器不依清單自動新增項目。
- script 耗時不等於服務延遲，定期一筆的量測也推不出真實流量的百分位；json 值不自動具有可彙總的語意。
- 原始值不足以支持某種推導時，中央應呈現限制，不補造結果。
- 收集器憑證的到期由中央監看：握手驗證通過後記錄該主機葉憑證的指紋、NotAfter 與觀測時間，臨到期告警；斷線期間沿用上次紀錄。釘選模式不驗效期，過期仍連得上，告警表示輪替逾期、不代表屆時斷線；CA 模式過期即握手失敗。收集器不回報自身憑證：讀檔得到的可能不是程序線上在用的那張。

## 前提

- **平台**：Linux x86_64、Linux ARM64（核心 3.10 以上、以 systemd 管理服務）與 macOS arm64（13 以上，launchd）；清冊見 [services/monitor-agent/README.md](../../services/monitor-agent/README.md)〈安裝與平台清冊〉。
- **安裝者**：受管主機上有 sudo 權限，負責建立收集器專用帳號、目錄與服務檔。
- **身分**：每台收集器的 `agent.id` 唯一。同機重複由單一實例鎖擋下，跨主機複製後沿用同一 id 偵測不到，屬部署責任。
- **中央**：只有一個正式消費者，能以 HTTPS 連到收集器的 `api.listen`，並履行〈中央義務〉。

## 選案

| 決策 | 採用 | 未採 |
|---|---|---|
| 執行形態 | **Go 實作的原生常駐程序**，每個平台一支執行檔；Linux 用 systemd、macOS 用 launchd | Java：JVM 常駐占用高，且要附 runtime；Python：效能與 runtime 相依；容器：要另外補正 OS 與 localhost 視角 |
| 內建模組 | **每個監控分類一個同程序模組**，被項目引用才建立 | 每次開子程序：程序成本高。代價是卡死的模組無法強制終止，見〈風險、限制與驗證範圍〉 |
| 自訂 script | **一律子程序**，自成程序群組，逾時終止整個群組 | — |
| 取值方式 | **中央拉批次＋累積式 ACK**，至少一次傳遞，中央依資料身分去重 | 回應即刪：斷線就遺失；保留期內多個讀者：不符合取走就清 |
| 判定分工 | **收集器不判定、不套門檻**，只忠實記錄 | 收集器內做門檻與事故判定：與中央政策耦合，改政策要更新每台 |
| 設定來源 | **本機單一設定檔**，啟動與 reload 時完整驗證，失敗沿用舊版 | 中央下發：等於遠端執行任意命令 |
| API 保護 | **HTTPS（自簽憑證由中央釘指紋，或用 CA）＋每台一個 bearer token**，來源白名單只是補強 | 只限來源 IP：那不是身分驗證 |
| 排程 | **Unix 時間格點、同項目不重疊、不補跑**；上一輪未結束就略過並記錄，名額額滿就排隊、等到下一個格點仍未輪到即逾期略過 | 額滿即略過：同格點湧入的項目沒有值；無上限排隊補跑：落後時會雪崩 |
| 執行身分 | **非 root 專用帳號**；設定檔與 script 須為 root 或收集器帳號所有、不可被他人寫入 | 以 root 執行：script 就是任意命令，任何缺陷都直接取得 root 權限 |
| 採集者身分 | **`agent.id` 由設定給定** | 取主機名：複製 VM 後會重複 |
| 多實例對象 | **選用的探索能力只交清單**，排除規則固定、掛載點以檔案系統類型白名單篩選；被排除者可逐一指定 | 參數覆寫排除規則：多收的中央可再篩，不值得多一套設定；黑名單排除虛擬類型：虛擬類型會增加，漏一個就混進清單 |
| 多值能力 | **同一次讀取＋同一實例參數的量合成一個能力**，一次執行回全部欄位、每欄各帶狀態 | 依主題合併（如全部主機資訊一個能力）：週期、成本與失敗範圍綁在一起。代價是 `os_release`、`cpu_count` 等同主題不同來源者仍為單值 |
| HTTP 檢查 | **單一 `http.response`**：一次 GET 取狀態碼，依參數加關鍵字與具名 JSON 欄 | 新舊能力並存：同一次 GET 有兩種寫法、兩份實作。代價是只看狀態碼的項目也要改用新能力名 |
| 暫存升版 | **v1 暫存不遷移**：開啟 v1 檔回 `schema_too_old`，刪除狀態目錄後重啟 | 寫 v1 → v2 遷移：v1 只存在於未發布的試裝，舊紀錄引用的能力在新版已不存在。代價是試裝主機要刪除狀態目錄 |
| 中央連不到的服務 | **既有 API 埠上的反向代理（轉送）**：中央依標籤選事先約定的上游，收集器終止 TLS 後轉送、串流回應；專用白名單與 token，預設關閉 | CONNECT 正向代理：要另開明文埠、token 明文傳送，且上游不限於約定服務。代價是收集器看得到轉送內容，只能改 URL 或簽名綁定主機的呼叫端用不了 |
| 特定應用檢查 | **通用流程寫成隨附 script**，應用的 URL、欄位與成功條件只寫在主機項目設定，帳密走 secret 引用 | 做成內建模組：流程隨應用而異，放進收集器就要為每個應用改版 |

**首版不做**：

- Windows 與 Intel Mac。
- 低於 1 分鐘或非整數分鐘的週期：最小粒度定為分鐘。
- Nagios 相容輸出模式：只有值模式，所以現成 Nagios plugin 的 exit 1～3（WARNING、CRITICAL、UNKNOWN）會記成 `nonzero_exit`，不會記成值。
- 項目相位錯開：格點是 Unix 時間的週期整數倍，週期互為倍數的項目會在同一格點同時到期。
- include 設定檔、離線驗證設定與單項試跑：驗證只在啟動與 reload 時做。
- histogram 或分布彙總：數值只支援 gauge 與 counter，json 是不透明值。

## 建置與交付

建置方式與編譯條件；建置指令與產物位置見服務 README〈安裝與平台清冊〉。

- **Go 版本**：採 Go 1.27，建置映像固定 `golang:1.27.4`。未採 Go 1.26，因 Go 1.28 發布（約 2027 年 2 月）後即停止支援。Go 1.27 要求 macOS 13 以上、Linux 核心 3.2 以上，涵蓋平台下限 macOS 13 與核心 3.10；支援到 Go 1.29 發布，推估約 2027 年 8 月。macOS 13 實機啟動未驗證。
- **建置方式**：以 docker 多階段建置，`docker build --output` 匯出產物，需要 BuildKit。未採 `docker run -v` 掛載原始碼，因在掛 docker socket 的環境中 bind mount 來源會被解成宿主路徑而失敗。
- **編譯條件**：所有套件都須能在 `CGO_ENABLED=0` 下編出三個目標平台，選用第三方套件時以此為前提，執行檔因此不依賴 glibc。未採 cgo 版 SQLite，因會綁住 glibc 版本與交叉編譯工具鏈。版本與 commit 由 `-X` 寫入各 `main` 套件，再由 `main` 傳給下層。

### 外部依據

下列選案依賴的官方資料與查證版本；升級 Go、依賴套件或平台下限時重查對應來源。

| 來源 | 查證版本與日期 | 支撐的選案 | 重查時機 |
|------|----------------|------------|----------|
| Go 發行紀錄、Go 1.27 release notes、Go wiki MinimumRequirements | 2026-12-04 | Go 版本、支援期與平台下限（本節〈Go 版本〉） | 新版 Go 發布、改平台下限 |
| `modernc.org/sqlite` 套件說明 | v1.64.0，2026-12-04 | 免 cgo SQLite 驅動的平台支援與鎖模式（〈儲存〉） | 升級驅動或 Go |
| SQLite 官方 `pragma.html`、`autoinc.html` | 2026-12-04 | WAL 下 `synchronous` 的持久性、`user_version`、序號配發（〈儲存〉） | 改 PRAGMA 或序號策略 |
| `github.com/ebitengine/purego` README 與 `go.mod` | v0.11.3，2026-12-04 | macOS 免 cgo 呼叫系統程式庫（〈Plugin 層〉） | 升級 purego 或 Go |
| gopsutil v4 的 `cpu_darwin.go`、`mem_darwin.go`、`net_darwin.go`；Apple `system_cmds` 的 `vm_stat.c` | gopsutil v4.26.11，2026-12-04 | macOS CPU、記憶體、網卡取值方式與比對基準；只作參照、不是依賴（〈Plugin 層〉） | 改 macOS 取值實作 |
| `github.com/BurntSushi/toml` | v1.6.0，2026-12-04 | 設定檔解析與錯誤位置（〈設定契約〉） | 升級套件 |
| systemd.exec 手冊 `RuntimeDirectory=` | 2026-12-04 | Linux 鎖目錄由 systemd 建立（服務 README〈安裝與平台清冊〉） | 改平台下限 |

## Daemon：生命週期

程式在 `internal/daemon`（`Main` 命令列、`Run` 組裝與主迴圈、`acquireLock` 單一實例鎖）；`cmd/monitor-agent` 只把參數與建置版本交給 `Main`。命令列與 exit code 見 [services/monitor-agent/README.md](../../services/monitor-agent/README.md)〈安裝與平台清冊〉。

- **拒絕 root**：除 `version` 外，有效 UID 為 0 就 exit 1。收集器帳號即程序有效 UID，檔案信任檢查以它判定擁有者。
- **啟動順序**：載入設定 → 身分鎖 → 狀態目錄鎖 → 開暫存 → 存定義並啟用（`SwitchTo`）→ 健康彙整與背景探測 → API `New`、`Start` → 開始排程（`Apply`）。先存定義才派工，結果一定引得到定義；API 同步 bind 成功才派工，port 被占用就啟動失敗、不搶占。狀態目錄不存在時以 0700 建立。
- **啟動失敗**：任何一步失敗都記 error log、反序釋放已建立的資源並 exit 1：設定錯誤逐項記 `code` 與位置；鎖被占用的訊息含 `agent_id`、鎖檔路徑與持有者 PID；暫存或存定義失敗記暫存錯誤代碼（含 `capacity_exceeded`）；API 組裝或監聽失敗記原因。重試交給服務管理員的重啟間隔，程序不自行重試。
- **單一實例鎖**：兩道 `flock(LOCK_EX|LOCK_NB)`。身分鎖 `<鎖目錄>/<agent_id>.lock` 擋同一身分的第二個實例，不論狀態目錄；狀態目錄鎖 `<state_dir>/agent.lock` 擋兩個身分共用同一份暫存。檔內寫 PID 與 `agent_id` 只供錯誤訊息。程序結束時核心自動釋放，`kill -9` 後不需清理。未採 PID 檔，因強制結束後殘留需人工清除。鎖目錄是平台固定路徑（Linux `/run/monitor-agent`、macOS `/usr/local/var/run/monitor-agent`），不存在即啟動失敗。跨主機複製沿用同一 `agent_id` 偵測不到，屬部署責任。
- **reload**（SIGHUP）：在主迴圈依序處理，不並行。重新載入設定（收集器層級區段變更由設定層回 `restart_required`）→ `SwitchTo` → 健康快照換生效版本 → `Apply`。載入或切換任何一步失敗都續用舊版，原因記入健康快照 `config.last_reload` 並記 warn；暫存容不下新版定義即 `capacity_exceeded`，暫存內容不變。`def_version` 相同也切換，不重存定義，但新輪次改用新快照，所以只換 secret 檔內容也會生效。
- **優雅停止**（SIGTERM、SIGINT）：停排程並取消執行中的模組呼叫與 script（被打斷的輪次不寫結果，記成失敗會讓中央誤判目標異常）→ API `Shutdown`（等進行中請求最多 10 秒，須短於服務範本 `TimeoutStopSec` 20 秒）→ 停背景探測 → 註冊表 `Close` → 暫存 `Close` → 釋放狀態目錄鎖與身分鎖，exit 0。卡住不返回的模組呼叫不等。
- **API 運行期失敗**：API 非預期停止時記 error、照優雅停止流程收尾後 exit 1，交服務管理員重啟。

## Daemon：排程與執行

程式在 `internal/daemon`（`Scheduler`）；時間經 `Clock` 注入，測試以假時鐘取代。

- **格點**：每個項目的格點是 Unix 時間（UTC 毫秒）上週期毫秒的整數倍，`slot_at` 即格點。迴圈啟動時讀一次牆鐘定錨，取嚴格晚於當下的第一個格點，之後只以單調時鐘推進，所以運行中牆鐘跳動不影響排程，重啟後格點序列不變。未採以啟動時刻起算，因重啟後格點會漂移。
  - 啟動、新增項目或改週期時不立即執行，從下一個格點開始。
  - 不補跑：程序停頓超過一個週期時，跳到嚴格晚於當下的下一個格點，停頓與停機期間的格點不派工、不留紀錄。略過紀錄只表示收集器在線但閘門擋下。
  - 到點依單調時鐘判定，派工延遲無保證上界；觀測時間與格點的關係見〈結果紀錄與定義保存〉的時間錨點。
- **派工閘門**：到點先清逾期，再查執行資格（同一項目上一輪是否仍在執行或排隊）；上一輪未結束就寫一筆 `skipped`（`previous_running`），否則進隊列，有並行名額就從隊首出隊交執行器。
  - 並行名額取 `exec.max_concurrency`，內建模組與 script 合計；名額收回時出隊下一筆。逾時自實際開始執行起算。
  - 順序：同一格點依 item_id，不同格點依到點先後；同一時刻到點的迴圈都入列後才出隊。持續過載時固定順序可能讓後段項目反覆逾期，不保證公平。
  - 等待上限為該輪的下一個格點（格點＋派工當時的週期），入列時固定、不另設參數。到點、名額收回與排隊輪次的期限到時都會清逾期，所以名額被長期占住也準時逾期；逾期寫一筆 `skipped`（`queue_expired`），`observed_at` 為判定時刻。
  - 排隊輪次綁定派工當時的快照與版本保留：reload 不取消它們，比照執行中的輪次帶原版本完成，期限也不因新週期改變；刪除的項目已排隊者仍依原期限。停機時停止入列，排隊輪次直接丟棄、不寫入，並釋放版本保留。
  - 名額與執行資格要等模組呼叫或 script 群組真正結束才收回，逾時後仍未返回的模組呼叫照樣占著。
  - 執行資格以 item id 為鍵、跨 reload 保留：定義改了但舊輪還沒結束（含 reload 縮短週期後舊輪次仍排隊未到期），新輪仍判 `previous_running`。
- **執行器介面**：閘門之後經 `Executor` 交出輪次 `Round`（項目內容、`def_version`、基準世代、格點）。`Execute` 在獨立 goroutine 執行並寫入一筆結果，寫入完成或確定丟棄才返回；底層呼叫真正結束時呼叫 `Round.ReleaseSlot` 收回名額與執行資格。`Skip` 同步寫入略過紀錄。停機時兩者收到的 ctx 被取消。
- **內建模組呼叫**（`CallModule`）：經註冊表 `Collect` 呼叫，`Request` 的 `params` 取 `Item.PluginParams()`（secret 換成內容）、世代取輪次的基準世代。期限＝項目逾時，以單調時鐘計；期限前返回才採用其 Outcome，期限到就交出逾時、取消呼叫的 ctx，之後才返回的 Outcome 直接丟棄。
  - 卡住的模組不強制終止，是已接受的限制；名額的占用規則見上方〈派工閘門〉。
  - 停機取消時不等卡住的呼叫，立即交出 `canceled`。
  - 交給結果判定的原始輸入：`observed_at`（呼叫前一刻的牆鐘）、耗時（到取得結果或判定逾時）、是否逾時、Outcome。模組按需建立、panic 隔離由註冊表負責，啟動與 reload 都不預先建立。
- **自訂 script 執行**（`RunScript`）：每次執行自成一個程序群組，逾時、stdout 超限或停機時對整個群組送 SIGKILL；群組外程序的限制見服務 README〈安裝與平台清冊〉的執行限制。
  - 未採先送 SIGTERM、寬限後再 SIGKILL，因寬限期間名額仍被占用，而監視 script 不需要收尾清理。
  - stdout 上限固定 64 KiB。未採數 MB 級上限，因每筆值都進暫存並整批交出；以單批 300 筆計，最壞約 19 MiB 仍有界。
  - 機密只經環境變數傳給 script。未採經 argv 傳，因其他帳號可用 `ps` 看到參數。
- **結果判定與寫入**（`RunExecutor`，執行狀態只在此判定）：項目有 script 路徑時經 `RunScript` 執行，否則經 `CallModule`；判定後經暫存 `Append` 寫入一筆，每個格點最多一筆。依序取第一個成立的條件，判定不看值的內容、不套門檻：
  - script：無法啟動 `start_failed` → 逾時 `timeout` → stdout 超限 `output_too_large` → 被信號終止 `nonzero_exit` → exit 非 0 `nonzero_exit` → exit 0 時型別字面合格為 `success`、不合格為 `type_mismatch`。
  - 模組：期限到仍未返回 `timeout`。整次失敗的 `error`、`unsupported`、`no_baseline` 依序為 `module_error`、`unsupported`、`no_baseline`，`error_summary` 取 Outcome 的 summary。逐欄結果先核對欄位：欄位集合須恰為有效定義的欄位表，只有 `value` 欄帶值，否則記 `module_error`、摘要 `module_error: outcome fields mismatch`；`values` 序列化超過 64 KiB 記 `module_error`、摘要 `module_error: values_too_large`。通過後全欄 `value` 為 `success`、部分為 `partial`，兩者 `values` 都含全欄；無一欄 `value` 時依〈結果紀錄與定義保存〉的全欄未成功規則。模組值型別由模組介面保證，不再驗。
  - 型別字面的合格條件與記錄值見服務 README〈自訂 script 規約〉的型別字面表。
  - 只有 `success`、`partial` 記 `values`，script 的 `success` 寫成單欄 `{"value": {"status": "success", "value": <字面>}}`；其餘實際執行者都有 `error_summary`：script 為 stderr 摘要，模組見上。被信號終止加一行信號名，逾時與無法啟動加一行固定說明（無法啟動另附啟動錯誤）。`duration_ms` 為單調時鐘耗時無條件捨去到毫秒；略過者 `observed_at` 取判定時刻、`duration_ms` 為空。
  - 停機取消的輪次視同被打斷，不寫入。寫入失敗這筆即遺失、不重試，失敗次數由暫存用量統計累計；寫入回 `canceled` 不算失敗。log 只在寫入轉為失敗（`store_unavailable`、`store_corrupt`）與恢復成功時各記一次 warn；其他被暫存拒收的代碼表示上游缺陷，逐筆記 warn。
- **reload 調和**：只重排週期改變或新增的項目；刪除的項目停止排程，執行中的輪次照舊完成並帶舊版本；其餘項目沿用原迴圈與格點。每個輪次在派工當下綁定生效快照，結果帶該快照的 `def_version`。
- **設定生效**（啟動與 reload 共用 `SwitchTo`）：版本與生效中不同時先存有效定義，失敗就不啟用、沿用舊快照；成功則基準世代加 1、以新世代呼叫註冊表的 `Reconcile`，再換上新快照，所以帶新世代的呼叫一定在 `Reconcile` 之後派出。版本相同也要呼叫，因 secret 內容可能已換。
- **版本保留與生效集合**：每個實際執行的輪次持有兩份版本保留，一份到結果寫入完成或丟棄，一份到底層呼叫真正返回；略過的輪次只持有前者。傳給暫存 `SetActive` 的集合是「生效版本 ∪ 保留計數大於 0 的舊版本 ∪ 待啟用版本」，在換上新快照後、以及某個舊版本保留歸零時各同步一次，兩者都在同一把啟用鎖內，存定義到 `SetActive` 之間不會插入別的同步。因此舊版輪次跨 reload 寫入時，其定義不會先被釋放。停機後不再同步。

## Daemon：健康快照

程式在 `internal/daemon`（`Health`、`NewLogger`）；線上型別 `api.Health` 在 `internal/api`，由 API 層的健康端點原樣序列化。

- **讀取不被暫存卡住**：快照每次呼叫只讀記憶體——自身累計、排程器的名額、執行資格與隊列（`Scheduler.Occupancy`）、暫存 `Usage` 的記憶體計數，不碰資料庫、不做檔案系統操作。拿得到快照即表示程序存活。
- **欄位**（JSON 名稱；時間為 UTC RFC 3339 毫秒，計數自 `started_at` 起算、重啟歸零）：
  - 身分與建置：`agent_id`、`started_at`、`generated_at`、`build.version`、`build.commit`、`build.go_version`、`build.platform`（`<os>/<arch>`）。
  - 設定：`config.active_version`（生效 `def_version`）、`config.active_since`（最近一次快照生效時刻）、`config.last_reload`（未 reload 過為 null；否則 `at`、`result` 為 `ok` 或 `failed`、`errors[]` 各含 `code`、`message`、`item_id`，代碼取自設定驗證或暫存錯誤清單）。reload 失敗時生效版本不變。
  - 排程：`scheduler.max_concurrency`、`scheduler.running`（占用中名額，含逾時未返回的模組呼叫）、`scheduler.queued`（排隊中的輪次數）、`scheduler.oldest_queued_ms`（隊首已等待的毫秒數，單調時鐘；無排隊為 null）。
  - `items[]`：生效設定中每個項目一列，依設定順序；`module`（自訂 script 為 `script`）、`last_run_at`（最近一次實際執行的 `observed_at`）、`last_status`（最近一筆結果，略過也算）、`last_success_at`（最近一次 `success` 或 `partial` 的 `observed_at`）、`freshness`、`running`（是否占著執行資格）、`queued`（是否有輪次在排隊）。
  - `modules[]`：每個模組名稱一列，依名稱排序，自訂 script 合為 `script`；進過生效設定的模組就列出，reload 不刪。`runs_total`（實際執行次數，略過不算）、`errors_total`（`success`、`partial`、`unsupported`、`no_baseline` 以外的執行）、`timeouts_total`、`duration_ms_sum`、`duration_ms_last`，平均由讀方相除。
  - 暫存：`storage.usage`（暫存 `Usage` 原樣嵌入，欄位見〈儲存〉）、`storage.writable`、`storage.probed_at`（未探測過皆為 null）。
  - 不含項目參數、環境變數、script 參數與任何 stdout、stderr。
- **統計來源**：執行器的每筆結果（含略過）在暫存寫入返回後計入健康彙整，寫入失敗的結果照樣計入，停機取消的不計；寫入阻塞期間統計尚未更新，新鮮度仍依先前成功紀錄與當下時間計算；已移出生效設定的項目，其遲到結果不再計入。寫入失敗次數由暫存 `Usage` 累計，不另計。
- **新鮮度**：只看最近一次成功，逾時、失敗、略過都不會讓項目變新鮮。`staleAfter = 2 × 週期 + 逾時`（容許漏一輪，加上一次最長執行）。
  - 有成功紀錄：距最近一次成功 ≤ `staleAfter` 為 `fresh`，否則 `stale`。
  - 沒有成功紀錄：距 `tracked_since` ≤ `staleAfter` 為 `pending`，否則 `stale`。`tracked_since` 是項目進入生效設定的時刻（啟動時即程序啟動時刻），reload 不重設；週期或逾時改了就用新值計算。
- **可寫探測**：背景在狀態目錄建立、寫入（含 fsync）並刪除暫時檔 `.write-probe`，啟動時一次、之後每 60 秒一次；成功且暫存最近一次寫入成功才算可寫。不開 `store.db` 及其 `-wal`、`-shm`，因關閉會釋放 SQLite 的鎖。探測不在請求路徑上，不可寫最多延遲 60 秒反映；轉為不可寫與恢復時各記一次 warn。
- **log**：`log/slog` TextHandler 寫到 stderr（Linux 由 journald 收集），或寫到 `--log-file` 指定的檔案（macOS 範本採用），時間為 UTC，等級由 `--log-level` 決定、預設 `info`。
  - `--log-file` 檔案超過 10 MiB 時改名為 `<檔名>.1`（覆蓋舊的）再開新檔，磁碟占用至多約 20 MiB。未採 launchd `StandardErrorPath` 搭配 newsyslog，因 launchd 持有開啟中的檔案，改名式輪替後仍寫舊檔，占用無上限。
  - 屬性只留白名單鍵：`item_id`、`module`、`status`、`code`、`message`、`version`、`duration_ms`、`pid`、`config_path`、`script_path`，以及 API 被拒請求用的 `ip`、`method`、`path` 與轉送用的 `tag`；白名單外的鍵與群組內屬性一律丟棄。其他層錯誤只輸出代碼（`code`）與訊息（`message`），訊息不含機密由該層契約保證。
  - info：啟動、reload 成功（`version`）、停止。warn：reload 失敗的每項原因、暫存寫入或探測轉為失敗與恢復。debug：每一輪的 `item_id`、`status`、`duration_ms`（略過無耗時）。

## 設定契約

設定檔的格式選型與生效時機；欄位、預設值與錯誤代碼見服務 README〈設定〉。

- **格式**：設定檔採 TOML，以 `github.com/BurntSushi/toml` v1 解析成泛型樹，再由 Config 層逐鍵檢查 schema，一次回報全部錯誤。未採 YAML，因隱式型別與縮排易誤寫，且 `gopkg.in/yaml.v3` 已封存。未採 JSON，因不能寫註解。未採直接解碼進 struct，因遇到第一個錯誤就停，無法一次回報全部錯誤。
- **套件前提**：MIT 授權、無第三方依賴；語法錯誤帶行號。泛型樹保留整數與小數之分（整數欄位填小數因此能判為型別錯誤），且可在 `CGO_ENABLED=0` 下建置三平台，兩者由 `internal/config` 的測試與建置確認。
- **替換影響**：替換解析套件只影響解析一處，schema 檢查與錯誤代碼不變。
- **收集器層級設定只在啟動時生效**：reload 只換項目集合；收集器層級區段（含 `[relay]`）的值，或憑證、私鑰、token、上游 CA 的內容與執行中不同時，整次 reload 失敗並回 `restart_required`。未採 reload 時部分套用收集器層級設定，因 agent_id、狀態目錄與 API 設定一換就牽動資料身分與連線，部分套用會讓生效狀態說不清。代價是換 token、憑證或調整上限都要重啟；出現不停機換 token 或憑證的需求時重評。
- **轉送預設關閉**：`[relay]` 啟用時強制非空的 `relay.allow_cidrs`、專用 token 與至少一個上游，錯誤在載入時擋下；轉送關閉時不讀轉送 token 與 CA。未沿用 `api.allow_cidrs`，因其空值表示不限來源，轉送必須強制白名單。上游 TLS 只給逐項 `ca_file`、不給 `tls_skip_verify`，因轉送帶著中央的憑證，不驗上游就可能交給冒充者。

## 有效定義與版本

中央延後取值時，要用產生結果當時的定義解讀結果。Config 層（`internal/config` 的 `Project`）把通過驗證的設定逐項投影成不含機密的有效定義，儲存層以 `def_version＋item_id` 保存，API 層以同一鍵把紀錄對回定義。

- **結構**：一份設定交出 `def_version` 加多筆 `{item_id, body}`，`body` 是下列 JSON 的決定性序列化位元組。
  ```json
  {"def_schema": 2, "id": "web.health", "interval_minutes": 5, "timeout_seconds": 20,
   "source": {"type": "module", "module": "http", "capability": "response",
              "params": {"url": "https://wan.example.com/health",
                         "headers": {"Authorization": {"secret_file": "/etc/monitor-agent/secrets/web-auth"}}}},
   "fields": {"status_code": {"value_type": "number", "kind": "gauge", "unit": "1", "window": "instant"}},
   "target": "web-frontend", "tags": {"category": "app"}, "description": null}
  ```
  - `source` 二擇一：上例的 module 形式，或 `{"type": "script", "path", "args", "env"}`。
  - `fields` 是該項目紀錄 `values` 的欄位表：鍵為欄位名（`^[a-z][a-z0-9_]{0,31}$`），值為 `{"value_type", "kind", "unit", "window"}`。欄位集合在投影時決定，同一份有效定義固定不變。
  - module 項目的欄位與語意取能力目錄；`http.response` 另依參數展開：給 `keyword` 才有 `body_contains`，`json_fields` 每個鍵一欄、語意取該鍵自填，因此投影結果唯一。script 項目固定一欄 `value`，語意取項目自填。
  - 欄位一律出現，`null` 表示不適用或未宣告。`kind`、`unit`、`window` 只有 number 才可能有值，非 number 一律為 `null`。重設來源、欄位標題與簡述只在能力目錄與服務 README，不進有效定義。
  - `timeout_seconds` 已套用預設值，`path` 與 `secret_file` 已轉為絕對路徑。
  - secret 引用在任何深度都只留 `{"secret_file": 絕對路徑}`，不含檔案內容；其餘欄位原樣出現。
  - `def_schema` 在投影欄位或其意義改變時遞增。
- **序列化**：欄位順序固定、map 鍵排序、不轉義 HTML、結尾無換行。`params` 只容許字串、整數、有限小數、布林、table 與 array；TOML 日期時間等型別無決定性 JSON 表示，投影直接失敗。能力參數本就不接受這些型別，驗證會先擋下。
- **版本算法**：項目依 `item_id` 排序，各 `body` 後接一個 `\n` 串起來，取 SHA-256 小寫十六進位的前 16 字元。由此得到兩個性質。
  - 全部投影位元組相同，版本就相同；設定改回舊內容會得到舊版本，所以同一 `def_version＋item_id` 的 `body` 永遠相同。
  - 只換 secret 檔內容時版本不變。
- **生效前保存**：結果引用的 `def_version＋item_id` 必須已存在暫存，Daemon 層在新版本生效前先保存有效定義。健康資訊的「生效設定版本」即 `def_version`。
- **版本取內容摘要**：`def_version` 由程式從全部投影位元組算出，一份設定一個版本。未採維運人員手填版本號，因忘了改號會讓兩版語意共用一個版本，延後取值時套錯語意。

## Plugin 層

內建模組的介面、生命週期與平台取值方式；各能力的參數與值語意見服務 README〈模組〉。

- **OS 取值自行實作**：Linux 直讀 `/proc`，macOS 用 `golang.org/x/sys/unix` 的 sysctl、`golang.org/x/net/route` 與 purego。未採 gopsutil v4 整包，因其 macOS 網卡計數會開子程序執行 `netstat`，而內建模組不得產生子程序；Linux 缺 MemAvailable 時它以估算值補上，違反不記假值。gopsutil 只作實作參照。
- **模組介面**：內建模組與收集器同程序執行，一律經註冊表（`internal/plugin` 的 `Registry`）呼叫，不直接呼叫模組。
  - `Validate`：Config 層驗證模組項目時呼叫，回逐項錯誤 `{param, reason}`。純函式，不建立模組、不做 I/O，`reason` 不回顯參數值。
  - `Collect`：Daemon 層在項目到點時呼叫，ctx 在項目逾時到時被取消（以單調時鐘計時，ctx 不帶 Deadline，模組不得以 `ctx.Deadline()` 安排剩餘時間），可並行呼叫。Outcome 二擇一：整次失敗 `{kind, summary}`，kind 為 `error`、`unsupported`、`no_baseline`（目標不存在、連線失敗、panic、首次無基準等）；或逐欄結果，涵蓋該能力全部欄位、不缺不多，每欄 kind 為 `value`、`unsupported`、`no_baseline`、`type_mismatch`、`error`。只有 `value` 欄帶值，值一律為字串字面；其餘帶 `<reason>: <訊息>` 摘要，上限 1,024 bytes，不帶 0 或預設值。映射見〈Daemon：排程與執行〉結果判定；ctx 已結束者由 Daemon 層判 `timeout`。
  - 一次讀取：同一次 `Collect` 內每個必要來源最多讀一次；不同來源不承諾同一瞬間，不跨項目共用讀取。
  - `Reconcile`：每次設定生效後、派出新世代的呼叫前，傳入新快照的世代與全部模組項目。
  - `Close`：停機時呼叫。
- **註冊表 reason**：`module_panic`（模組 panic）、`canceled`（呼叫者 ctx 結束）；`unknown_capability`、`invalid_params` 只做防禦，Config 層已先驗證。各模組自有的 reason 定義在該模組。
- **能力目錄欄位**：每個能力依顯示順序宣告欄位，每欄有名稱、標題、簡述、語意欄、重設來源（只 counter）、Linux 與 macOS 支援與來源、比對基準；能力層只留參數、副作用、成本、分類、標題與簡述。欄位排序依宣告順序，同源相關欄相鄰；Config 投影與 Daemon 判定共用目錄的同一份欄位規則。
- **Linux 限定欄**：只支援 Linux 的欄只在能力目錄 macOS 欄標 ✘ 並寫原因。macOS 上全欄 ✘ 的能力由註冊表在 `Collect` 檢查 ctx 之後、建立模組之前擋下，整次回 `unsupported`（摘要 `unsupported: 本能力只支援 Linux`）、不建模組；部分欄 ✘ 者照常呼叫模組，返回後由註冊表把 ✘ 欄覆寫為該欄 `unsupported`、同一摘要。各模組不自行判斷平台，標示與行為只有目錄一處來源。平台取 `runtime.GOOS`，測試可注入；`Validate` 不看平台，同一份設定在兩平台都通過驗證。
- **模組生命週期**：
  - 建立：項目第一次呼叫到某模組時才建立，之後常駐；未被任何項目引用的模組從不建立。
  - panic：轉為 `error`（`module_panic`）並記 log，log 不含參數值。該實例作廢，下次呼叫重建，前次樣本隨之清空。
  - 釋放：`Reconcile` 時把不再被引用的模組移出註冊表，等其進行中的呼叫都返回後才關閉，不阻塞 Daemon 層。`Close` 也一樣，不等待卡住的呼叫。卡死的呼叫無法強制終止，只能等它返回。
- **前次樣本**：需前次樣本的能力（如 `cpu_usage`），每個項目在模組實例內各有一份基準，以 `item_id` 區分，只在取樣成功時更新。呼叫帶著派工所依快照的世代；世代比對與寫入基準在同一把鎖內完成，所以依舊快照派出的呼叫不論何時返回，都不會寫入新世代的基準。
- **首次無基準**：需前次樣本的能力在沒有基準時記 `no_baseline`、不記值，不記 0 或假值。未採在單次呼叫內取兩次樣本的短窗口，因每次呼叫都要阻塞整個窗口，而且窗口與週期無關。
- **設定生效時清空前次樣本**：每次 `Reconcile` 換世代並清空全部前次樣本，未變更的項目也不沿用基準。未採沿用，因取樣窗口會橫跨兩版有效定義。影響：每次 reload 後，需基準的項目各記一筆 `no_baseline`。
- **macOS CPU 與記憶體**：`CGO_ENABLED=0` 下 CPU ticks 與記憶體頁數只能經 Mach API 取得，sysctl 沒有對應項，因此以 `github.com/ebitengine/purego` v0.11.3 在執行期載入 `/usr/lib/libSystem.B.dylib`，呼叫 `host_statistics`、`host_statistics64`。未採把 macOS 的 `cpu_usage`、`memory.available_bytes`、`memory.used_percent` 記不支援，因 purego 已支援 macOS arm64 免 cgo，gopsutil v4 亦經 purego 呼叫同一組 Mach API。
  - 函式在模組建立時解析一次並常駐；解析失敗時上述三項回 `unsupported`，summary 註明原因，其他能力不受影響。
  - 風險：只依原始碼與文件查證，macOS 13 arm64 實機未驗證。purego 依賴對 Go runtime 的 fakecgo 處理，Go 升版可能失效。purego 不支援選定的 Go 版本，或實測值超出容差時，改記這三項不支援。

## 儲存

程式在 `internal/store`；Daemon 層與 API 層只依賴 `Store` 介面，測試以替身取代。

- **選型**：`modernc.org/sqlite`（純 Go，`database/sql` 驅動名 `sqlite`），首版 v1.64.0、內含 SQLite 3.54.1；`modernc.org/libc` 須與該版 sqlite 的 go.mod 同版，升級時一起改。未採 `github.com/ncruces/go-sqlite3`，因每條連線各跑一個 Wasm 沙箱，記憶體較高。維持預設 POSIX 鎖、不開 OFD 鎖；因 POSIX 鎖在同檔任一描述子關閉時即釋放，程序內其他程式（含可寫探測）不得開啟 `store.db` 與其 `-wal`、`-shm`。
- **檔案**：`<state_dir>/store.db`。state_dir 不存在時以 0700 建立；新檔先以 `O_EXCL` 建 0600 空檔再交給 SQLite，`-wal`、`-shm` 沿用資料檔權限。
- **連線與 PRAGMA**：只開一條連線，各操作在套件內排隊；每條連線套用下列設定，交易一律 `BEGIN IMMEDIATE`。

  | PRAGMA | 值 | 理由 |
  |---|---|---|
  | `journal_mode` | WAL | 讀寫不互擋 |
  | `synchronous` | FULL | 未採 NORMAL：WAL＋NORMAL 斷電可回捲已提交交易，next_seq 退回後已交給中央的序號會被重用 |
  | `foreign_keys` | ON | 結果必須引用已保存的定義 |
  | `busy_timeout` | 5000 ms | 只防外部讀取者短暫持鎖 |
  | `journal_size_limit` | 8 MiB | WAL 在提交或重設時截回此值內 |
  | `auto_vacuum` | NONE（預設） | 刪除後的空頁留給後續寫入重用 |

  checkpoint 採 SQLite 預設自動 checkpoint（1000 頁）；`Close` 時再做一次 `wal_checkpoint(TRUNCATE)`。磁碟占用約為容量上限加 WAL 檔；外部程式長時間持有讀取鎖時 checkpoint 無法完成，WAL 會暫時變大。
- **schema 版本**：記在 `PRAGMA user_version`，目前為 2。三張表：`stream`（單列：世代 `stream_epoch`、下一個序號 `next_seq`、已確認邊界 `acked_upto`、累計丟棄 `dropped_total`、建檔時刻）、`definitions`（鍵 `def_version`＋`item_id`，body 原樣位元組）、`results`（以 `seq` 為鍵，外鍵指向 definitions；逐欄值存在 `values TEXT`，為 JSON 原文，暫存不解析）。結果的條件式規則（略過才有 skip_reason 且無耗時、`success` 與 `partial` 才有 `values`、`success`、`partial` 與略過不帶錯誤摘要、耗時 ≥ 0）以 CHECK 落實，寫錯的結果進不了檔。`values` 是否涵蓋定義的全部欄位由 Daemon 層保證，暫存不驗。
- **schema 遷移**：`Open` 讀 `user_version`，高於程式支援就回 `schema_too_new` 拒開且不動檔；早於起始版 2 回 `schema_too_old` 拒開且不動檔，啟動失敗、log 說明「刪除狀態目錄後重啟」（v1 只存在於未發布的試裝，不提供遷移）；落後就逐版遷移，每版一個 `BEGIN IMMEDIATE` 交易，步驟與新的 `user_version` 同交易提交，失敗回 `migration_failed`、該步回捲、檔案停在上一版（`user_version` 隨交易回捲由單元測試確認）。新檔先建成起始版 2 再走同一流程。遷移後 stream 表或其單列不存在即回 `store_corrupt`；建檔交易提交前中斷留下的空檔（`user_version`＝0）也因此回 `store_corrupt`。步驟登記在 `internal/store/migrate_v*.go`，撰寫規則：
  - 每步只做 v → v＋1，在單一交易內完成；需要重建表時，在同一交易內建新表、複製、改名。
  - 不得改動 stream 列的 `stream_epoch`、`next_seq`、`acked_upto` 與 `dropped_total`。
  - results 每列的身分欄與內容逐列保留，不得因格式變更刪列。
  - 每個步驟附一個以前一版資料檔為輸入的測試，比對遷移前後的身分與內容相同。
  - 起始版 2 沒有正式步驟。升級情境以 build tag `storetest_v3` 加入測試用 v3 步驟（`migrate_v3.go`），`go test -tags storetest_v3` 或 `go build -tags storetest_v3` 建出測試用新版執行檔驗證；不進正式建置。
- **世代**：只在建新檔時產生（`crypto/rand` 16 bytes 小寫 hex），與 stream 列、`user_version` 在同一交易寫入；之後重開沿用。刪除暫存檔重啟即得新世代與自 1 起的序號。
- **容量上限**：以已用頁位元組（含定義）加最長保留時間界定，丟舊語意與磁碟估算見服務 README〈暫存上限〉。
  - 未採筆數上限，因單筆大小由輸出上限決定，從數十 bytes 到數十 KB 都有，筆數界定不了磁碟用量。
  - 不做 VACUUM，刪除後的空頁留給後續寫入重用，檔案大小停在上限附近。未採 `auto_vacuum=INCREMENTAL` 在積壓清空後回收，因會增加寫入量；完整 VACUUM 則要額外一倍空間並擋住寫入。需要在積壓清空後把磁碟還給主機時再改用 INCREMENTAL；auto_vacuum 只能在建表前設定或經 VACUUM 切換，所以要走 schema 遷移。
- **暫存操作**：

  | 操作 | 語意 |
  |---|---|
  | `Open` | 不存在就建新檔與新世代；存在就做版本檢查與遷移；套用 PRAGMA 並做一次上限檢查 |
  | `SaveDefinitions` | 一個交易保存同版本的逐項定義：鍵不存在寫入、內容相同略過、內容不同整批拒絕；版本加入生效集合，容不下就整批回捲 |
  | `SetActive` | 以傳入集合取代生效集合（只在記憶體，重啟為空），再釋放非生效且無結果引用的定義 |
  | `Append` | 一個交易配發序號並寫入一筆結果，回傳資料身分 |
  | `FetchBatch` | 從最小序號起取至多 limit 筆，附所引定義、缺口與丟棄累計；只讀不刪 |
  | `Ack` | 累積確認世代內 `seq ≤ upto_seq` 的結果並刪除 |
  | `Usage` | 只回記憶體計數，不碰資料庫、不等鎖 |
  | `Close` | checkpoint 後關閉 |

  寫入類操作回傳成功時已落盤。阻塞操作接受 context：BEGIN 前或交易中取消即回捲並回 `canceled`，不寫資料、不耗用序號；COMMIT 開始後不再中斷。
- **錯誤代碼**（`store.Code`，唯一清單在 `internal/store/errors.go`）：`store_unavailable`（開檔或讀寫失敗，下次呼叫照常重試）、`store_corrupt`（損毀或 stream 列不存在；不自動重建，需停服務移走檔案）、`schema_too_new`、`schema_too_old`（皆拒開且不動檔）、`migration_failed`（停在原版本）、`canceled`、`definition_conflict`、`capacity_exceeded`、`definition_missing`、`invalid_result`、`invalid_limit`、`invalid_ack`、`epoch_mismatch`、`ack_beyond_delivered`。

### 結果紀錄與定義保存

- **結果紀錄**：`agent_id`、`stream_epoch`、`seq`（資料身分，寫入時配發）、`item_id`、`def_version`、`slot_at`、`observed_at`、`status`、`skip_reason`（僅 skipped，必填）、`duration_ms`（實際執行者必填，skipped 為空）、`values`（僅 `success`、`partial`，必填）、`error_summary`（`success`、`partial`、skipped 以外可有）。值型別、gauge／counter、單位、標籤等語意不放在結果上，由 `def_version`＋`item_id` 所引定義的 `fields` 承載。
- **逐欄值**（`values`）：JSON 物件，鍵為定義 `fields` 的欄位名，且涵蓋全部欄位；值為 `{"status", "value", "summary"}`。
  - 欄位狀態為 `success`、`unsupported`、`no_baseline`、`type_mismatch`、`error`；只有 `success` 帶 `value`（字串字面：bool 為 `true`／`false`，number 為十進位字面，text、json 為原文），其餘帶 `summary`（`<reason>: <訊息>`，≤ 1,024 bytes），不帶 0 或預設值。
  - `success` 表示全欄成功，`partial` 表示至少一欄成功、至少一欄未成功，原因在各欄，不帶 `error_summary`。
  - 全欄都未成功時不帶 `values`：各欄失敗種類相同就以該種類為紀錄狀態（`unsupported`、`no_baseline`、`type_mismatch`；`error` 對應 `module_error`），不同則為 `module_error`；`error_summary` 依欄位名順序以換行串接各欄 summary，截到 1,024 bytes。
  - module 項目的 `values` 序列化後至多 64 KiB，超過時整筆改記 `module_error`（`module_error: values_too_large`），單批 300 筆仍有界；script 項目的界限是 stdout 上限。script 結果寫成單欄 `value`。
- **資料身分**：`agent_id`＋`stream_epoch`＋`seq`，中央依它去重與 ACK。agent_id 取自設定，寫入時蓋在每筆；序號在寫入交易內由 `stream.next_seq` 配發並前移，失敗回捲時一起退回，所以同世代序號連續、不重用。未採 `AUTOINCREMENT`，因插入失敗可能留下空洞。全域唯一的前提是同一 agent_id 不在兩台主機共用；暫存檔被還原成舊副本時會重用身分。
- **時間錨點**：時間點一律 UTC，以整數毫秒（截去毫秒以下）保存；寫入與取回時刻都不保存。
  - `slot_at`：該輪排程格點（Unix 時間的週期整數倍），實際執行與被略過都有。
  - `observed_at`：系統時鐘；實際執行者取開始呼叫模組或啟動 script 的時刻，被略過者取判定略過的時刻。排程依單調時鐘推進，所以主機校時可能使它早於 `slot_at` 或落在該格點的週期之外；兩者不保證先後與差距，收集器照實保存，不補償也不夾限。
  - `duration_ms`：單調時鐘，從實際開始到取得結果，逾時者量到判定逾時，無條件捨去到毫秒。
- **執行狀態**（唯一清單在 `internal/store/record.go`；由 Daemon 層判定，暫存只驗合法值）：

  | status | 何時記 |
  |---|---|
  | `success` | script exit 0 且符合宣告型別；內建模組全欄取得值 |
  | `partial` | 內建模組至少一欄取得值、至少一欄未取得 |
  | `skipped` | 本輪未執行；skip_reason 為 `previous_running`（上一輪未結束：執行中或仍在排隊且未到期）或 `queue_expired`（排隊到下一個格點仍未輪到） |
  | `timeout` | 超過項目逾時 |
  | `nonzero_exit` | script exit 非 0，或被信號終止 |
  | `start_failed` | script 無法啟動 |
  | `type_mismatch` | 輸出不符宣告型別 |
  | `output_too_large` | 輸出超過上限 |
  | `module_error` | 內建模組回報錯誤或發生 panic |
  | `unsupported` | 模組回報平台不支援 |
  | `no_baseline` | 模組回報缺前次樣本 |

- **寫入規則**：一輪一筆由 Daemon 層保證；暫存不合併、不去重、不彙總，`values` 以 JSON 原文原樣保存（counter 原值照存）。`Append` 先驗必填欄、代碼與條件式規則（不合回 `invalid_result`，不進交易），再於交易內確認所引定義已保存（否則 `definition_missing`），任一步失敗都不耗用序號。
- **定義保存**：`SaveDefinitions` 只比 body 位元組判定衝突；def_version 是整份設定的雜湊、投影序列化固定，所以同版本 reload 時整批略過。衝突或交易失敗時整批不寫，該版本移出生效集合（原已生效者保留）。`SetActive` 失敗時生效集合不變。

### 累積式 ACK 與定義釋放

- **判斷順序**（固定，`Ack(epoch, upto)`）：`upto < 1` 回 `invalid_ack` → 世代不是目前世代回 `epoch_mismatch` → `upto ≤ acked_upto` 視為重送，回刪除 0 筆與目前 `acked_upto` → `upto` 大於已交出邊界回 `ack_beyond_delivered`。被拒與重送都不動資料；ACK 遺失、重送或來自舊世代都不會多刪或誤報失敗。
- **已交出邊界**：`FetchBatch` 曾交出的最大序號（含缺口終點），只在記憶體，`Open` 時設為 `acked_upto`。重開後須先取批才能確認新的序號；`acked_upto` 已持久化，所以重開前已確認的範圍重送照樣成功。
- **刪除**：通過檢查後在一個 `BEGIN IMMEDIATE` 交易內刪除 `seq ≤ upto` 的結果、把 `acked_upto` 設為 `upto`、釋放定義；留下的序號仍連續。COMMIT 前取消回 `canceled`、讀寫失敗回 `store_unavailable`，皆整個回捲。提交後更新用量計數；重送與被拒不算寫入，不動 `last_write_ok`。
- **定義釋放**：刪除不屬生效集合、且沒有任何殘存結果引用的定義；在 `Ack`、`SetActive` 與上限丟舊的交易內執行。生效集合只在記憶體、重啟為空，所以重開後只留被結果引用的定義，直到 Daemon 層重新保存與 `SetActive`。

## API 契約

程式在 `internal/api`，是收集器唯一的對外監聽；Daemon 層本身不開任何 port。線上型別（錯誤封套等）只在此套件定義一份，測試取值工具直接引用。

- **組裝與生命週期**：唯一呼叫端是 Daemon 層。

  | 操作 | 語意 |
  |---|---|
  | `New(cfg, store, health, logger)` | 取快照的收集器層級設定（`config.Collector`：agent_id、監聽位址、白名單、憑證、私鑰與 token 的內容，及轉送設定），解析 TLS 材料；材料不合法回錯誤。不開 port、不讀檔 |
  | `Start(ctx)` | 同步 bind，失敗（含 port 被占）立即回錯、不重試、不搶占；成功後才在背景服務。`ctx` 是所有請求的基底 context，取消它時進行中的暫存呼叫跟著取消 |
  | `Err()` | 運行期非預期停止時送出一個錯誤；`Shutdown` 造成的停止不送。收到後的處置由 Daemon 層決定 |
  | `Shutdown(ctx)` | 停止接受新連線，等進行中請求到 `ctx` 期限；逾期就強制關閉並回期限錯誤 |

  `store` 是 API 層宣告的消費端介面，只含 `FetchBatch`、`Ack`，簽名同 `store.Store`；`health` 回傳健康快照，只讀記憶體、不阻塞。設定只在 `New` 時取用一次，reload 不經 API 層，`api.*` 變更要重啟（未採 reload 熱換，因要處理進行中連線與新舊 token 並存）。
- **傳輸**：只開 HTTPS，不開明文 HTTP。憑證與私鑰為 PEM，自簽可；最低 TLS 1.2，加密套件用 Go 預設。未採只收 TLS 1.3，因中央端用戶端支援度未知。
- **伺服器限制**：

  | 項目 | 值 | 說明 |
  |---|---|---|
  | 讀標頭逾時 | 10 s | |
  | 讀取逾時 | 30 s | 含 body |
  | 寫出逾時 | 5 min | 滿載批次 300 筆 × 64 KiB 約 19 MiB，鏈路約 0.55 Mbps 以上可寫完 |
  | 閒置逾時 | 2 min | keep-alive 連線 |
  | 標頭上限 | 16 KiB | |
  | 單次暫存呼叫期限 | 30 s | 逾期回 `store_unavailable` |

- **請求閘門**：每個請求依序檢查，被拒的請求不會走到暫存。
  1. 來源：`api.allow_cidrs` 非空時，TCP 連線對端 IP 須落在任一 CIDR，否則 403 `forbidden_source`。IPv4 映射的 IPv6 位址先還原成 IPv4；不採信 `X-Forwarded-For` 等標頭。
  2. token：取 `Authorization: Bearer <token>`，scheme 不分大小寫；缺少、格式不符與錯誤都回 401 `unauthorized` 並附 `WWW-Authenticate: Bearer`，不區分原因。兩邊先取 SHA-256 摘要再常數時間比較；未採直接比原文，因長度不同會提早返回、洩漏 token 長度。記憶體只留 token 摘要。
  3. 路由：路徑不存在回 404 `not_found`；方法不符回 405 `method_not_allowed` 並附 `Allow`。身分檢查在路由之前，未授權者看不出哪些路徑存在。
- **轉送**（`<METHOD> /v1/relay/<tag>[/<rest>][?<query>]`，程式在 `internal/api/relay.go`）：`[relay]` 啟用時才有；關閉時這組路徑走上述閘門，結果同不存在的路徑。設定見服務 README〈設定〉、呼叫方式見服務 README〈轉送〉。
  - 閘門：`/v1/relay/` 前綴改走轉送閘門，不經上述來源與 token 檢查。來源只看 TCP 對端是否落在 `relay.allow_cidrs`；身分取 `Proxy-Authorization: Bearer <轉送 token>`，比較方式同 API token。轉送 token 與 API token 互不相通：API token 不能轉送，轉送 token 拿去取批、健康、ACK 一律 401 `unauthorized`。
  - 依序檢查：來源 → token → 方法（拒 CONNECT、TRACE）與 `Upgrade` → 標籤 → `rest` 不含 `.`、`..` 段（解碼後判斷，含 `%2e`、`%2f` 形式）→ `Content-Length` 不超過 1 MiB → 取名額。都在轉送前，被拒請求不觸及上游。
  - 改寫：上游 URL＝`url` 的路徑（去尾斜線）接 `/<rest>`，`rest` 為空時就是 `url`；query 原字串接上；`Host` 為上游主機。刪 hop-by-hop 標頭（含 `Connection` 列出者與 `Proxy-Authorization`）、`Forwarded` 與所有 `X-Forwarded-*`，不加轉送標頭，也不補 `Accept-Encoding` 與 `User-Agent`；`Authorization` 等其餘標頭原樣轉給上游。
  - 回應：上游的狀態、標頭與 body 原樣串流回去，3xx 不跟隨、`Location` 不改寫。收集器自己產生的錯誤用錯誤封套；回應標頭送出後才出錯就中斷連線。
  - 上游 TLS：https 上游驗憑證與主機名，有 `ca_file` 只信它，否則用系統 CA；不提供略過驗證。不用環境變數的代理設定。
  - 上限（程式常數）：

    | 項目 | 值 | 說明 |
    |---|---|---|
    | 並行轉送 | 16 | 滿了不排隊，回 503 `relay_busy`；取批、健康不占這些名額 |
    | 請求 body | 1 MiB | 先看 `Content-Length`、再於讀入時計（含 chunked）；body 讀完才送上游 |
    | 撥出、上游 TLS 握手 | 各 10 s | 逾時 504 |
    | 等上游回應標頭 | 30 s | 逾時 504 |
    | 單次轉送總期限 | 60 s | 含讀 body 與寫回應；以連線讀寫 deadline 執行，中央不讀回應也會在期限到時中斷 |

  - log：每個轉送一筆，上游有回應記 info、其餘記 warn；欄位為來源 IP、標籤、方法、HTTP 狀態、錯誤代碼與耗時，不記 `rest`、query、標頭與 body。與下述 API log 共用每分鐘 60 筆的限速。
- **log**：只記被拒（401、403）與 5xx 的請求：時間、來源 IP、方法、路徑、HTTP 狀態與錯誤代碼；不記標頭與 body。這些與 TLS 握手錯誤都不需認證即可觸發，API 層 log 合計每分鐘至多 60 筆（含上一分鐘的丟棄筆數摘要），超過的丟棄；方法與路徑各截到 256 bytes。未採逐筆全記，因連得到 port 者就能灌爆 log 所在磁碟。
- **錯誤封套**：非 200 回應的 body 一律為 `{"error":{"code":"<snake_case>","message":"<人讀訊息>"}}`，`Content-Type: application/json`；`message` 是每個代碼固定的訊息，不含 token、請求內容或機密。所有 JSON 回應加 `Cache-Control: no-store`。
- **錯誤代碼**（唯一清單在 `internal/api/errors.go`，發布後不改名）：

  | 代碼 | HTTP | 情境 | 端點 |
  |---|---|---|---|
  | `forbidden_source` | 403 | 來源 IP 不在白名單 | 全部 |
  | `unauthorized` | 401 | token 缺少或錯誤 | 全部 |
  | `not_found` | 404 | 路徑不存在 | 全部 |
  | `method_not_allowed` | 405 | 方法不符，附 `Allow` | 全部 |
  | `invalid_request` | 400 | ACK body 不合結構、超過大小，或暫存回 `invalid_ack` | ACK |
  | `epoch_mismatch` | 409 | 暫存回 `epoch_mismatch` | ACK |
  | `ack_beyond_delivered` | 409 | 暫存回 `ack_beyond_delivered` | ACK |
  | `store_unavailable` | 503 | 暫存回 `store_unavailable`、`store_corrupt`，或呼叫逾期、被取消（`canceled`） | 取批、ACK |
  | `internal_error` | 500 | 非預期錯誤，含其餘暫存代碼 | 全部 |
  | `relay_unauthorized` | 401 | `Proxy-Authorization` 缺少、格式不符或錯誤（帶 API token 也是） | 轉送 |
  | `unknown_relay_target` | 404 | 標籤不在轉送表 | 轉送 |
  | `request_too_large` | 413 | body 超過 1 MiB | 轉送 |
  | `relay_busy` | 503 | 已有 16 個轉送在進行 | 轉送 |
  | `upstream_unreachable` | 502 | 上游解析失敗、拒連、TLS 驗證失敗，或回應標頭前斷線 | 轉送 |
  | `upstream_timeout` | 504 | 撥出、TLS 握手、等回應標頭逾時，或超過總期限 | 轉送 |

  轉送另用 `forbidden_source`（`relay.allow_cidrs`）、`method_not_allowed`（CONNECT、TRACE，附 `Allow`）與 `invalid_request`（帶 `Upgrade`、`rest` 含點段）。

  被拒或出錯的請求都不刪資料；ACK 是否刪除只看暫存的交易結果。
- **健康端點** `GET /v1/health`：經同一閘門與 token，無 body、無參數。200 回 `application/json`，body 為健康快照（欄位與語意見〈Daemon：健康快照〉），只序列化、不增減欄位，路徑上不讀暫存，所以暫存不可寫時仍回 200，由 `storage.writable`、`storage.usage.last_write_ok` 表示。錯誤只有上表端點為「全部」的代碼。
  - **線上表示**：Go 型別 `api.Health` 只在 `internal/api` 定義，Daemon 層填值。時間點為 RFC 3339、UTC、含毫秒、以 `Z` 結尾；可為 null 的欄位輸出 `null` 不省略鍵；`items`、`modules`、`config.last_reload.errors` 無元素時輸出 `[]`。
  - **`storage.usage`**：暫存 `Usage` 原樣嵌入，鍵為 `records`、`used_bytes`、`max_bytes`、`max_age_seconds`、`oldest_observed_at`（表空為 null）、`pending_gap_count`、`dropped_total`、`write_failures`、`last_write_ok`、`last_error`（無錯誤為 null）、`stream_epoch`。
- **取批**（`GET /v1/batch`）：無 body、無參數，帶了也忽略。每次從最小 seq 起取至多 300 筆（程式常數；未採可設定，因驗收以 300 為準且單一消費者無調整需求），附這些紀錄引用的定義、缺口與 more。讀取不刪資料，未 ACK 時重取得到相同的最前段資料；缺口與 more 直接取自暫存，API 層不另算。

  | 欄位 | 型別 | 說明 |
  |---|---|---|
  | `agent_id` | string | 取自設定，空批次也能歸屬採集者 |
  | `stream_epoch` | string | 暫存世代 |
  | `records` | array | 0～300 筆，seq 升冪；元素為結果紀錄全欄（見〈結果紀錄與定義保存〉） |
  | `definitions` | array | `{"def_version","item_id","definition"}`；每筆紀錄以 `def_version`＋`item_id` 對到恰好一筆，不含未被引用者 |
  | `pending_gap` | object 或 null | `{"from_seq","to_seq","count"}`：已確認之後、目前最舊之前被丟棄的序號；沒有時為 null |
  | `dropped_total` | integer | 本世代因上限丟棄的累計筆數 |
  | `more` | boolean | 這批之後是否還有資料 |

- **線上表示規則**：取批、ACK、健康回應與測試取值工具共用；Go 型別只在 `internal/api` 定義一份，工具直接引用。
  - 鍵名沿用定義處的 snake_case 欄位名。
  - 時間點為 RFC 3339、UTC、固定三位毫秒、以 `Z` 結尾；耗時為整數毫秒。
  - 可為 null 的欄位輸出 JSON `null`，不省略鍵；暫存以空字串表示的 `skip_reason` 也輸出 null。
  - `values` 原樣嵌入保存的 JSON 物件，各欄 `value` 是字串字面，中央依該筆定義 `fields` 的值型別解析；未採依型別輸出 number，因 uint64 counter 會超出 JSON 安全整數範圍。
  - `definition` 嵌入有效定義的原始位元組，不重新序列化；回應不轉義 HTML 字元，中央拿到的內容與 `def_version` 的摘要來源一致。
  - `seq` 輸出為 JSON integer。
- **ACK（`POST /v1/ack`）**：累積式確認，程式在 `internal/api/ack.go`（線上型別 `AckRequest`、`AckResponse`）。
  - Request：`application/json`，body 不超過 4 KiB，須為單一 JSON 物件、不接受未知欄位，否則 400 `invalid_request`。

    | 欄位 | 型別 | 必填 | 說明 |
    |---|---|---|---|
    | `stream_epoch` | string | 是 | 要確認的世代，值取自取批回應；缺漏或空字串回 400 |
    | `upto_seq` | integer，至少 1 | 是 | 確認該世代中 seq 不大於此值的資料都已持久化；缺漏或小於 1 回 400 |

  - 處理：以請求 context 原樣轉給暫存 `Ack(stream_epoch, upto_seq)`；邊界、冪等與刪除全由暫存判定，API 層不另做判斷。
  - Response 200：`{"stream_epoch": …, "acked_upto": <integer>, "deleted": <integer>}`。`upto_seq` 不大於已確認邊界時視為重送（含重啟後），回 200、`deleted` 為 0、`acked_upto` 為現有邊界。
  - 錯誤：依上表映射。`epoch_mismatch` 表示暫存已換世代，`ack_beyond_delivered` 表示超出已交出範圍（重啟後已交出範圍回到已確認邊界），兩者都要中央重新取批。
  - 中央義務：只確認自己已持久化的連續前綴，包括取批回應中已記錄的缺口。伺服器無法驗證中央是否真的持久化，確認過的資料即刪除、不可復原。

## 風險、限制與驗證範圍

收集器已接受的風險與限制，以及目前驗證涵蓋到哪裡；未列為已驗證的項目，上線前要自行確認。

### 風險與限制

| 風險 | 後果與對策 |
|---|---|
| script 失控（衍生子程序、無限輸出、卡住） | 逾時連同程序群組一起終止，stdout 與並行數都有上限（見〈Daemon：排程與執行〉）；以 `setsid` 脫離群組的程序不在終止範圍 |
| 內建模組卡死 | 與收集器同程序，無法強制終止，是已接受的限制。該輪記 `timeout`，呼叫返回前持續占著名額與執行資格，後續輪次記 `skipped`，健康快照顯示 `stale` |
| 中央長期失聯 | 暫存受容量與保留時間上限約束，超過時丟最舊並以缺口回報（見〈儲存〉） |
| 模組或 script 有副作用（登入留紀錄、觸發鎖帳、連線封鎖） | 能力目錄逐項宣告副作用與成本（服務 README〈模組〉）；自訂 script 的副作用由作者負責 |
| script 自行輸出機密 | 收集器原樣記錄 stdout 與 stderr，不遮蔽；責任屬 script 作者。收集器自身的 log、API 回應、健康快照與有效定義不含機密 |
| 主機時鐘錯誤或回校 | 排程只看單調時鐘，不受牆鐘跳動影響；`observed_at` 照實記錄，不補償也不夾限，可能早於 `slot_at`。保留時間依觀測時刻判定，時鐘大幅回撥時會多留或多丟 |
| 身分重複（複製 VM、還原暫存備份） | 同機由單一實例鎖擋下；跨主機複製須在部署時改 `agent.id`。暫存檔被還原成舊副本時會重用資料身分 |
| counter 重設辨識不全 | 重設後累加超過前值時，只看數值下降辨識不到。能力目錄列出重設來源，辨識不到的區間由中央標為未知，速率不保證正確 |
| 轉送內容經過收集器 | 收集器終止 TLS，看得到中央送出的內容與憑證；log 不記標頭與 body，轉送 token 走既有 TLS。http 上游那一段（收集器→上游）為明文，只用於受管端可信網段的約定服務 |
| macOS 依賴 purego | Go 升版可能使 purego 失效；處置見〈Plugin 層〉的 macOS CPU 與記憶體 |

### 驗證範圍

- **自動化測試**：單元、整合與容器化驗收測試都在開發機 docker 上以 Linux x86_64 執行。
- **實機**：實機驗證只排 Linux x86_64，操作手冊見 [services/monitor-agent/test/REALMACHINE.md](../../services/monitor-agent/test/REALMACHINE.md)。已在兩台主機通過：OS 各能力（含只支援 Linux 者）與同窗口系統指令在容差內、範本項目都取得到原始值、探索清單等於獨立算出的預期集合，以及與既有外部探測同時段的 NiFi、HTTP、登入結果一致。安裝常駐與不干擾主機兩項尚未實機執行，完成前視同未驗證。
- **交付物人工審查**：服務 README 逐能力列出參數、副作用、成本與平台支援，以及 repo 不含部署環境資訊，兩者的自動檢查（能力目錄與 README 一致性測試、部署識別掃描）已通過；人工閱讀審查尚未完成。
- **Linux ARM64 與 macOS arm64**：只驗過建置與不依賴平台的單元測試。安裝、常駐與 OS 取值都未經實機驗證，macOS 13 啟動與 purego 取值也包含在內。Linux 限定能力在 macOS 回 `unsupported`，只在 Linux 上注入平台 `darwin` 驗過。
- **重開機後自動啟動**：不在實機驗證範圍。實機只排驗服務已設為開機啟動，以及被強制結束後自動重啟，兩者都屬上述尚未執行的安裝常駐。
- **Linux 核心下限 3.10**：依 Go 官方需求確認，未在該版核心實機執行。舊核心已知的差異只有缺 MemAvailable，已用假的 meminfo 驗過紀錄為 `partial`：`memory` 的 `available_bytes`、`used_percent` 為 `unsupported`，其餘欄照常。
- **OS 能力容差**：多數依指令輸出精度推演，實機只驗過兩台的值落在容差內，未以實測校準容差本身，見服務 README〈模組〉`os` 表的容差說明。
- **NiFi**：只以單機 NiFi 2.13.0 驗證；1.x 版與叢集時的合併值未驗證。
