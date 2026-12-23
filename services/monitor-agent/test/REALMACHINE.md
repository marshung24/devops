# monitor-agent 實機測項操作手冊（首期 TC01、TC02、TC11、TC49；第三期 T03-TC01、TC03、TC02）

> 何時讀：拿到 Linux x86_64、Linux ARM64、macOS 13 arm64 三台實機，要跑實機測項時。讀了得到每步的指令、要存的輸出、判定方式與清理。
> 各測項的前置、步驟與判定以本手冊為準；目前的實機驗證範圍見 [docs〈驗證範圍〉](../../../docs/monitor-agent/README.md#驗證範圍)。安裝步驟以 [README〈安裝與平台清冊〉](../README.md#安裝與平台清冊) 為準，這裡只指出各測項要在哪一步改什麼。

## 環境與權限

| 環境 | 機器 | 權限 | 跑的測項 |
|------|------|------|----------|
| E-BLD | 開發機：本 repo、docker、可 ssh 到三台實機 | 一般帳號 | 建置與跨平台測試執行檔 |
| E-LX | Linux x86_64 實機或 VM，systemd，未裝過收集器 | 可 sudo 的一般帳號 | TC01、TC02、TC11；第三期 T03-TC01、TC03，有 watcher 對照對象者另跑 T03-TC02 |
| E-LA | Linux ARM64 實機或 VM，其餘同 E-LX | 同上 | TC01、TC02、TC11 |
| E-MAC | macOS 13（Ventura）arm64 實機，未裝過收集器 | 可 sudo 的管理員帳號 | TC01、TC02、TC11、TC49 |

- 實機需有 rsync、openssl（README 安裝步驟用到）；不需 Go、jq。比對工具 `test/tools/oscompare.sh` 只用兩平台內建指令。
- 會動到的只有收集器自己的帳號、目錄、服務檔與 `api.listen` port（預設 9851，安裝前依 README〈設定〉確認未被占用）；不改路由、防火牆或其他服務。

## 執行順序

每台依序：準備 → TC01 → TC02 → TC11 →（僅 E-MAC）TC49 → 最終清理。TC01 的清理會移除整套安裝，所以 TC02 前要重裝；TC02 結束時服務停止，TC11 前重新啟動。

## 準備

**E-BLD**（每次換受測 commit 都重做）：

```sh
services/monitor-agent/build.sh
services/monitor-agent/test/crossbuild.sh   # TC49 用；產出 dist/test/，會隨下一步同步到主機
tools/install.sh monitor-agent <ssh 主機>    # 對三台各執行一次，同步到主機 ~/monitor-agent/
```

**實機**：每開一個 shell 先貼入對應平台的定義（macOS 預設 zsh 亦可用），再建報告目錄。之後各步的 `$R/<檔名>` 就是要存進測試報告的輸出。

```sh
# Linux
U=monitor-agent C=/etc/monitor-agent S=/var/lib/monitor-agent
mpid()     { systemctl show -p MainPID --value monitor-agent; }
mlog()     { sudo journalctl -u monitor-agent -o cat --no-pager; }
mstart()   { sudo systemctl start monitor-agent; }
mstop()    { sudo systemctl stop monitor-agent; }
mrestart() { sudo systemctl restart monitor-agent; }
case "$(uname -m)" in x86_64) p=linux-amd64 ;; aarch64) p=linux-arm64 ;; esac
```

```sh
# macOS
U=_monitoragent C=/usr/local/etc/monitor-agent S=/usr/local/var/monitor-agent
mpid()     { sudo launchctl print system/monitor-agent | awk '$1 == "pid" { print $3 }'; }
mlog()     { cat /usr/local/var/log/monitor-agent/monitor-agent.log; }
mstart()   { sudo launchctl bootstrap system /Library/LaunchDaemons/monitor-agent.plist; }
mstop()    { sudo launchctl bootout system/monitor-agent; }
mrestart() { sudo launchctl kickstart -k system/monitor-agent; }
p=darwin-arm64
```

```sh
# 兩平台共用：報告目錄、PULL（取值指令，在本機以非 root 帳號連 127.0.0.1）與紀錄摘要
H=~/monitor-agent R=~/ma-report/$(hostname -s)
mkdir -p "$R"
pullsetup() {   # 安裝第 4 步產生 TLS 與 token 後執行一次
  (umask 077 && sudo cat "$C/secrets/api-token" > ~/ma-token)
  FP=$(openssl x509 -in "$C/tls/agent.crt" -noout -fingerprint -sha256 | sed 's/^.*=//')
}
PULL() { "$H/dist/$p/monitor-agent-pull" --url https://127.0.0.1:9851 --token-file ~/ma-token --fingerprint "$FP" >> "$R/$1.jsonl"; }
# recs <名稱>：每筆紀錄印「item_id observed_at status values」
recs() {
  grep '^{"kind":"record"' "$R/$1.jsonl" |
    sed -E 's/.*"item_id":"([^"]*)".*"observed_at":"([^"]*)","status":"([^"]*)".*"values":(null|[{].*[}]),"error_summary".*/\1 \2 \3 \4/'
}
```

## TC01 — 安裝後設為開機啟動，強制結束後自動恢復，以非 root 帳號執行

**前置**：主機未裝過收集器（`id $U` 應失敗、`/usr/local/bin/monitor-agent` 不存在）。

1. **安裝**：依 README〈安裝〉第 2～5 步在主機 `~/monitor-agent/` 下執行（第 1 步已在準備完成）。第 4 步的設定把 `[[item]]` 全部換成下列唯一項目；第 5 步後執行 `pullsetup`。

   ```toml
   [[item]]
   id = "tc01.uptime"
   interval_minutes = 1
   module = "os"
   capability = "uptime_seconds"
   ```

   存：`"$H/dist/$p/monitor-agent" version > $R/tc01-1-version.txt`、`mpid > $R/tc01-1-pid.txt`。
2. **開機啟動**：Linux `systemctl is-enabled monitor-agent > $R/tc01-2-enabled.txt`；macOS 確認 `/Library/LaunchDaemons/monitor-agent.plist` 存在（`ls -l … > $R/tc01-2-enabled.txt`）。不實際重開機，重開機後的啟動不在驗證範圍。

3. **強制結束**：

   ```sh
   sudo kill -9 "$(mpid)"; sleep 120
   PULL tc01-3
   mpid > $R/tc01-3-pid.txt
   mlog | grep 'daemon: started' | tail -1 > $R/tc01-3-start.txt
   recs tc01-3 > $R/tc01-3-recs.txt
   ```

4. **執行帳號**：`ps -o user= -p "$(mpid)" > $R/tc01-4-user.txt`。

**判定**

- EXP1：`tc01-2-enabled.txt` 為 `enabled`（macOS 為該 plist 存在）；`tc01-3-pid.txt` 非空、非 0，且與 `tc01-1-pid.txt` 不同。
- EXP2：`tc01-3-start.txt` 的 `time=` 為該次服務啟動時刻；`tc01-3-recs.txt` 中至少一筆 `tc01.uptime` 的 `observed_at` 晚於該時刻且相差 ≤ 61 秒（兩者皆 UTC）。
- EXP3：`tc01-4-user.txt` 為 `monitor-agent`（Linux）或 `_monitoragent`（macOS）。

**清理**（停用並刪除服務檔、執行檔、設定目錄、狀態目錄與收集器帳號；`~/monitor-agent/` 保留給後續測項）

```sh
# Linux
sudo systemctl disable --now monitor-agent
sudo rm -f /etc/systemd/system/monitor-agent.service && sudo systemctl daemon-reload
sudo rm -rf /usr/local/bin/monitor-agent /etc/monitor-agent /var/lib/monitor-agent
sudo userdel monitor-agent; getent group monitor-agent && sudo groupdel monitor-agent
```

```sh
# macOS
sudo launchctl bootout system/monitor-agent
sudo rm -f /Library/LaunchDaemons/monitor-agent.plist /usr/local/bin/monitor-agent
sudo rm -rf /usr/local/etc/monitor-agent /usr/local/var/monitor-agent /usr/local/var/run/monitor-agent /usr/local/var/log/monitor-agent
sudo dscl . -delete /Users/_monitoragent; sudo dscl . -delete /Groups/_monitoragent
```

## TC02 — 第二實例與以 root 啟動都被拒，主機既有 port 與連線不變

**前置**：依 README〈安裝〉第 2～5 步重裝，設定同 TC01；但第 5 步只放服務檔、不啟動——Linux 只做 `install` 與 `daemon-reload`，macOS 只做 `install`（不 `bootstrap`）。之後 `pullsetup`。再建複製的主設定，只改 `agent.state_dir`：

```sh
S2=$S-tc02
sudo install -d -o $U -g $U -m 0700 "$S2"
sed "s#^state_dir *=.*#state_dir = \"$S2\"#" "$C/agent.toml" | sudo tee "$C/agent-tc02.toml" >/dev/null
sudo chmod 0644 "$C/agent-tc02.toml"
grep -n state_dir "$C/agent-tc02.toml" > $R/tc02-0-copy.txt   # 只此一行不同
```

> 複製檔放在原設定目錄，設定中的相對路徑（TLS、token）才指向同一組檔案。

1. **記主機現況**：

   ```sh
   # Linux
   snap() { sudo ss -ltnp | sort > $R/tc02-$1-listen.txt; ip route | sort > $R/tc02-$1-route.txt; sudo nft list ruleset > $R/tc02-$1-fw.txt; }
   # macOS
   snap() { sudo lsof -nP -iTCP -sTCP:LISTEN | sort > $R/tc02-$1-listen.txt; netstat -rn | sort > $R/tc02-$1-route.txt; sudo pfctl -sr > $R/tc02-$1-fw.txt 2>&1; }
   snap 1
   ```

2. **啟動後再記**：`mstart; sleep 120; snap 2`。
3. **第二實例**（服務運行中）：

   ```sh
   sudo -u $U /usr/local/bin/monitor-agent run --config "$C/agent.toml" 2> $R/tc02-3a-stderr.txt; echo "exit=$?" >> $R/tc02-3a-stderr.txt
   sudo -u $U /usr/local/bin/monitor-agent run --config "$C/agent-tc02.toml" 2> $R/tc02-3b-stderr.txt; echo "exit=$?" >> $R/tc02-3b-stderr.txt
   ```

4. **以 root 啟動**：

   ```sh
   sudo /usr/local/bin/monitor-agent run --config "$C/agent.toml" 2> $R/tc02-4-stderr.txt; echo "exit=$?" >> $R/tc02-4-stderr.txt
   ```

5. **檢視**：README〈安裝與平台清冊〉的平台清冊表。

**判定**

- EXP1：`diff $R/tc02-1-listen.txt $R/tc02-2-listen.txt` 只多出收集器在 `api.listen` port 的監聽列，其餘列的位址、port 與所屬程序相同；`route`、`fw` 兩組 diff 為空。macOS 的 `netstat -rn` 含動態學到的主機路由（ARP／NDP 項目），若有差異，逐列確認與收集器無關並在報告註明。
- EXP2：`tc02-3a`、`tc02-3b` 都是 `exit=1`，stderr 含 `agent_id`、鎖檔路徑與持有者 PID（PID 等於 `mpid`）。
- EXP3：`tc02-4` 是 `exit=1`，stderr 含 `refuse to run as root`。
- EXP4：平台清冊恰為 Linux x86_64、Linux ARM64、macOS arm64 三列，並註明最低版本。

**清理**：`mstop; sudo rm -rf "$C/agent-tc02.toml" "$S2"`。

## TC11 — OS 各能力值與同窗口系統指令在容差內，CPU 使用率首筆記無基準

**前置**：收集器已安裝並運行（承 TC02：`mstart`）。設定加入 `oscompare.sh items` 的 1 分鐘項目（`filesystem` 的 `path` 為 `/`，`net_stats`、`net_info` 的 `interface` 為主要網卡；Linux 另含根檔案系統所在磁碟的 `block_stats` 與主機資訊類），先備份原設定：

```sh
OSC="$H/test/tools/oscompare.sh"
# Linux
IF=$(ip route show default | awk '{ print $5; exit }')
DEV=$(lsblk -rsno NAME,TYPE "$(findmnt -no SOURCE /)" | awk '$2 == "disk" { print $1; exit }')
# macOS（不給裝置）
IF=$(route -n get default | awk '$1 == "interface:" { print $2 }'); DEV=
sudo cp -p "$C/agent.toml" "$C/agent.toml.tc11bak"
sh "$OSC" items "$IF" $DEV | sudo tee -a "$C/agent.toml" >/dev/null
```

1. **重啟並取樣**：`sudo -v` 先取得 sudo 憑證，再執行（約 5 分鐘；腳本在秒數 5～45 之間才重啟，之後取 4 個整分鐘格點）：

   ```sh
   # Linux 用 systemctl restart，macOS 用 launchctl kickstart -k
   sh "$OSC" sample "$R/tc11-osc" "$IF" $DEV -- sudo systemctl restart monitor-agent
   sh "$OSC" sample "$R/tc11-osc" "$IF" -- sudo launchctl kickstart -k system/monitor-agent
   ```

   取樣結束後取回紀錄並比對：

   ```sh
   PULL tc11
   sh "$OSC" compare "$R/tc11-osc" "$R/tc11.jsonl" | tee $R/tc11-compare.txt
   ```

   輸出有 `NOTE 未滿 3 輪紀錄` 時再 `PULL tc11` 後重跑 compare；自重啟起 5 分鐘仍未滿即判 FAIL。要存的是整個 `$R/tc11-osc/`（`t0`、`samples.txt`、`raw/` 指令原始輸出）、`tc11.jsonl` 與 `tc11-compare.txt`。

**判定**（`compare` 逐欄自動判 EXP1～EXP3 與 EXP4 的紀錄面；exit 0 全數 PASS、1 有 FAIL、2 需重跑）

- EXP1：逐欄 `PASS`／`FAIL` 為容差判定，`SKIP … 未比對` 是窗口對不齊，不算失敗。結尾 `RESULT RERUN` 表示有欄位完全沒有對齊樣本：以新的輸出目錄（如 `tc11-osc2`）重跑步驟 1，`compare` 只看該次重啟後的紀錄。
- EXP2、EXP3：見 compare 的 `EXP2`、`EXP3` 行；macOS 上 README〈模組〉標 ✘ 的欄只接受 `unsupported`。
- EXP4：compare 只驗 counter 欄（`net_stats` 各欄等）所附定義為 `counter`、`since_counter_reset`；另人工核對 README〈模組〉`os.net_stats` 欄位表的「重設來源」欄列出主機重開機、介面移除後重建、64 位元溢位三項，且與能力目錄 `internal/plugin/catalog.go` 的重設來源一致，結論寫入報告。compare 的 `EXP5` 為有效定義 `fields` 對帳，一併須 PASS。
- 首次實測若有 FAIL 落在容差邊緣，依 README〈模組〉`os` 表後的容差說明回報，不在現場改容差。

**清理**：還原設定並重啟——`[exec]` 屬收集器層級欄位，HUP 會因 `restart_required` 失敗（README〈設定〉）。收集器保留安裝狀態。

```sh
sudo mv "$C/agent.toml.tc11bak" "$C/agent.toml" && mrestart
```

## TC49 — purego 符號解析失敗時 CPU 與記憶體類能力回不支援（僅 E-MAC）

**前置**：準備階段已跑 `test/crossbuild.sh` 並同步，主機有 `~/monitor-agent/dist/test/darwin-arm64/`。不需 sudo，與收集器服務無關。

1. **執行**：

   ```sh
   cd "$H/dist/test/darwin-arm64/internal/plugin"
   ./plugin.test -test.run '^TestTC49' -test.v -test.count=1 2>&1 | tee $R/tc49.txt
   cd -
   ```

**判定**：`tc49.txt` 含 `--- PASS: TestTC49MachLoadFailure` 與結尾 `PASS`。測試以掛鉤讓 libSystem 符號解析失敗，斷言 `cpu_usage` 與 `memory` 的 `available_bytes`、`used_percent` 欄為 `unsupported` 且 summary 註明解析失敗、`memory.total_bytes` 與 `uptime_seconds` 有值（EXP1）；移除掛鉤後 `memory.available_bytes`、`total_bytes` 有值且可用量 ≤ 總量（EXP2）。顯示 `no tests to run` 表示執行檔不是 darwin 版或測試名不符，需重做準備。

**清理**：無（測試只在程序內替換掛鉤）。

## 第三期（T03-TC01、TC03、TC02）

> 何時讀：E-LX 要跑第三期實機測項時。測項定義與判準在測試計畫 T03，這裡寫每步的指令、要存的輸出與清理。只限 Linux。第二期的取值改由本章以多值能力重跑，舊能力名在本期版本已不存在。

**順序**：每台 準備 → T03-TC01 → T03-TC03；有 watcher 對照對象的主機再跑 T03-TC02 → 第三期清理。三項共用一次安裝，不在測項之間移除。

**準備**：E-BLD 與實機 shell 定義同首期〈準備〉（Linux）。

1. **刪除舊狀態目錄**：主機裝過前期版本時，本期版本開啟舊暫存會因 `schema_too_old` 啟動失敗，先停服務並清空狀態目錄（保留目錄本身的擁有者與權限）；未裝過則略過。

   ```sh
   mstop 2>/dev/null || true
   sudo find "$S" -mindepth 1 -delete
   sudo ls -la "$S" > $R/t3-0-state.txt   # 只剩 . 與 ..
   ```

2. **安裝**：依 README〈安裝〉第 2～5 步安裝本期版本並 `pullsetup`，主設定的 `[[item]]` 先只放首期 TC01 的 `tc01.uptime`；`[exec]` 不設，`max_concurrency` 用預設值。之後只換項目、以 HUP 生效。`"$H/dist/$p/monitor-agent" version > $R/t3-0-version.txt`。
3. **主要對象**：

   ```sh
   OSC="$H/test/tools/oscompare.sh"
   IF=$(ip route show default | awk '{ print $5; exit }')
   DEV=$(lsblk -rsno NAME,TYPE "$(findmnt -no SOURCE /)" | awk '$2 == "disk" { print $1; exit }')
   sudo cp -p "$C/agent.toml" "$C/agent.toml.t03bak"
   # setitems：以備份的主設定加上 stdin 的項目取代主設定（只換項目，HUP 即可生效）
   setitems() { { sudo cat "$C/agent.toml.t03bak"; cat; } | sudo tee "$C/agent.toml" >/dev/null; }
   ```

### T03-TC01 — 新能力逐欄比對

1. **取樣**：`sh "$OSC" items "$IF" "$DEV" | setitems`，`sudo -v` 後執行（約 5 分鐘；重啟時機與格點同首期 TC11）：

   ```sh
   sh "$OSC" sample "$R/t3tc01-osc" "$IF" "$DEV" -- sudo systemctl restart monitor-agent
   PULL t3tc01
   sh "$OSC" compare "$R/t3tc01-osc" "$R/t3tc01.jsonl" | tee $R/t3tc01-compare.txt
   ```

   主機量在格點讀、net 在格點前 1 秒與後 3 秒；counter 與動態值在格點前 1 秒與後 3 秒各讀一次，其餘在格點讀。輸出有 `NOTE 未滿 3 輪紀錄` 時再 `PULL t3tc01` 後重跑 compare，自重啟起 6 分鐘仍未滿即判 FAIL；`RESULT RERUN` 以新輸出目錄重跑本步。
2. **範本落點**（E-BLD）：取回 `$R`，母體同 T02-TC01 步驟 3 所列 key；每個 key 依 D02-DAT01 的列經 D03-DAT02 換成能力與欄位，該欄在本步 1 或 T03-TC03 的紀錄中要有 `success` 值，結果寫入報告並與 T02-TC01 EXP3 的覆蓋對照。

**判定**：`t3tc01-compare.txt` exit 0——EXP1 逐欄在容差內；EXP3 全部紀錄為 `success` 或 `partial`、無 `skipped`，`partial` 只出現在速率檔不可讀的 `net_info.speed_mbps` 或缺 MemAvailable 的 `memory` 兩欄；EXP4 counter 欄定義與不下降（README 重設來源另人工核對）；EXP5 有效定義 `fields` 與能力欄位一致。範本落點見本步 2。

### T03-TC03 — 探索元素以新能力取值

1. **探索**：三項探索各一個 1 分鐘項目，`setitems` 後 `sudo systemctl reload monitor-agent`，等兩個格點後 `PULL t3tc03`。

   ```sh
   for c in discover_mounts discover_interfaces discover_block_devices; do
     printf '\n[[item]]\nid = "t3.%s"\ninterval_minutes = 1\nmodule = "os"\ncapability = "%s"\n' "$c" "$c"
   done | setitems
   ```

2. **預期集合**：以收集器帳號獨立算出，再依 README〈模組〉`os` 表後的預設排除規則篩選，三份皆依第一欄排序：

   ```sh
   # 掛載點：findmnt -T 對同一路徑疊掛時列出多筆，取最後一筆（可見頂層）的 ID，等於該列 ID 才列；失敗不列
   sudo -u $U sh -c 'findmnt -rn -o ID,TARGET,FSTYPE | while read -r id target fstype; do
     top=$(findmnt -no ID -T "$target" 2>/dev/null | tail -n 1) || continue
     [ "$top" = "$id" ] && printf "%s %s\n" "$target" "$fstype"; done' > $R/t3tc03-exp-mounts-raw.txt
   # 網卡：/proc/net/dev 中 /sys/class/net/<名稱>/device 存在者；裝置：/sys/block 全部
   sed -n 's/^ *\([^:]*\):.*/\1/p' /proc/net/dev | while read -r n; do [ -e /sys/class/net/$n/device ] && echo $n; done > $R/t3tc03-exp-ifaces-raw.txt
   ls /sys/block > $R/t3tc03-exp-devs-raw.txt
   ```

   `findmnt -T` 的路徑含空白或特殊字元時以 `-r` 的跳脫形式比對。
3. **元素取值**：每個掛載點一個 `filesystem`（`path`）、每張網卡各一個 `net_stats` 與 `net_info`（`interface`）、每個裝置一個 `block_stats`（`device`），週期 1 分；清單取自步驟 1 的探索值。`setitems` 後 reload，等兩個格點後 `PULL t3tc03-fill`，`recs t3tc03-fill > $R/t3tc03-fill-recs.txt`。

**判定**：探索清單與預期集合相等，且含 `/`、`$IF`、`$DEV`，不含 `lo`、`veth*`、`docker0`、`br-*` 與 `/var/lib/docker`、`/run` 下的掛載點；EXP1 步驟 3 每個項目每筆為 `success` 或 `partial`，`partial` 只出現在 `net_info.speed_mbps`（`speed` 不可讀或為負），且該欄 `unsupported` 附原因。

### T03-TC02 — watcher 同時段對照

**前置**：同 T02-TC03——watcher 主機的 `.env` 與收集器主機的 secret 檔由負責人授權取得；應用值（URL、PG ID、帳號）只寫主機設定，帳密只寫設定目錄下的 secret 檔（收集器帳號擁有、`0600`），🚫 不進 repo、報告或測項輸出。`http-login-check.py` 依 README〈隨附 script〉安裝。

1. **項目**：依 D02-DAT02 經 D03-DAT02 換成下列項目（id 與欄位為 `test/tools/watchercompare.sh` 的對照鍵），`setitems` 後 reload，健康 API 的 `config.last_reload.result` 為 `ok`、log 無驗證錯誤：

   | id | 來源 |
   |----|------|
   | `wc.nifi` | `nifi.pg_status`（比 `stopped_count`、`invalid_count`） |
   | `wc.nifi.content.<n>` | content repository 每份（`identifier`）一個 `nifi.repo_usage` |
   | `wc.nifi.flowfile` | flowfile repository 一個 `nifi.repo_usage` |
   | `wc.be` | 後端版本端點一個 `http.response`：`json_fields` 為 `rc`（`/returnCode`，text）、`ver`（`/data/appVersion`，text）、`build`（`/data/buildtime`，json） |
   | `wc.fe` | 前端首頁一個 `http.response`，`keyword` 為首頁標記 |
   | `wc.login` | `http-login-check.py`，週期 5 分；其餘 1 分 |

2. **取樣**：記開始時刻（UTC），跑 ≥ 60 分鐘後 `PULL t3tc02`；1 分鐘項目各 ≥ 30 筆、登入 ≥ 8 筆有回應的紀錄才結束，不足就延長。記結束時刻。
3. **watcher 匯出**（watcher 主機，唯讀）：同 T02-TC03 步驟 3，輸出 `watcher.jsonl`。

   ```sh
   cd ~/hes-proxy-watcher && docker compose exec -T watcher python3 -c '
   import json, sqlite3, sys
   c = sqlite3.connect("file:/data/watcher.db?mode=ro", uri=True); c.row_factory = sqlite3.Row
   for r in c.execute("SELECT target, started_at, duration_ms, ok, http_status, stage, error_code, summary FROM probe_result"
                      " WHERE started_at BETWEEN ? AND ? ORDER BY id", sys.argv[1:3]):
       print(json.dumps(dict(r), ensure_ascii=False))' <開始> <結束> > watcher.jsonl
   ```

   `<開始>`、`<結束>` 為 `YYYY-MM-DDTHH:MM:SSZ`，前後各多取 3 分鐘。
4. **比對**（E-BLD）：`test/tools/watchercompare.sh t3tc02.jsonl watcher.jsonl | tee t3tc02-compare.txt`。兩份輸入含應用值，比對完即刪除，只留 compare 輸出。

**判定**：compare exit 0（每列 `PASS`、結尾 `RESULT PASS`）；其中「每輪一次 GET」列驗後端、前端各只有一個 HTTP 項目且每個格點一筆紀錄。exit 2 表示配對數不足，延長步驟 2 後重做 3、4。

**清理**：刪除本 TC 項目、secret 檔與 `/usr/local/libexec/monitor-agent/` 後重啟收集器（或直接做第三期清理）。🚫 不以錯誤密碼製造登入失敗。

### 第三期清理

`sudo mv "$C/agent.toml.t03bak" "$C/agent.toml"` 後依首期〈TC01〉的清理移除整套安裝，再 `sudo rm -rf /usr/local/libexec/monitor-agent`、`rm -f ~/ma-token`；`$R` 取回 E-BLD 後刪除。

## 最終清理

全部測項跑完、報告收齊後，每台執行 TC01 的清理，再移除同步目錄與 PULL 材料：`rm -rf ~/monitor-agent ~/ma-token`。報告目錄 `~/ma-report/` 取回後自行刪除。
