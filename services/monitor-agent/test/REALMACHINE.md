# monitor-agent 實機測項操作手冊（TC01、TC02、TC11、TC49）

> 何時讀：拿到 Linux x86_64、Linux ARM64、macOS 13 arm64 三台實機，要跑實機測項時。讀了得到每步的指令、要存的輸出、判定方式與清理。
> 各測項的前置、步驟與判定以本手冊為準；目前的實機驗證範圍見 [docs〈驗證範圍〉](../../../docs/monitor-agent/README.md#驗證範圍)。安裝步驟以 [README〈安裝與平台清冊〉](../README.md#安裝與平台清冊) 為準，這裡只指出各測項要在哪一步改什麼。

## 環境與權限

| 環境 | 機器 | 權限 | 跑的測項 |
|------|------|------|----------|
| E-BLD | 開發機：本 repo、docker、可 ssh 到三台實機 | 一般帳號 | 建置與跨平台測試執行檔 |
| E-LX | Linux x86_64 實機或 VM，systemd，未裝過收集器 | 可 sudo 的一般帳號 | TC01、TC02、TC11 |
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
# recs <名稱>：每筆紀錄印「item_id observed_at status value」
recs() {
  sed -nE 's/^[{]"kind":"record","record":[{]([^}]*)[}].*/\1/p' "$R/$1.jsonl" |
    sed -E 's/.*"item_id":"([^"]*)".*"observed_at":"([^"]*)","status":"([^"]*)".*"value":("[^"]*"|null).*/\1 \2 \3 \4/'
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

**前置**：收集器已安裝並運行（承 TC02：`mstart`）。設定加入 `exec.max_concurrency = 64` 與 `os` 每項能力各一個 1 分鐘項目（`disk_*` 的 `path` 為 `/`，`net_*` 的 `interface` 為主要網卡），先備份原設定：

```sh
OSC="$H/test/tools/oscompare.sh"
IF=$(ip route show default | awk '{ print $5; exit }')                 # Linux
IF=$(route -n get default | awk '$1 == "interface:" { print $2 }')     # macOS
sudo cp -p "$C/agent.toml" "$C/agent.toml.tc11bak"
{ printf '\n[exec]\nmax_concurrency = 64\n'; sh "$OSC" items "$IF"; } | sudo tee -a "$C/agent.toml" >/dev/null
```

> 原設定已有 `[exec]` 時，改為在該區段把 `max_concurrency` 設為 64，只追加 `items` 的輸出。

1. **重啟並取樣**：`sudo -v` 先取得 sudo 憑證，再執行（約 5 分鐘；腳本在秒數 5～45 之間才重啟，之後取 4 個整分鐘格點）：

   ```sh
   # Linux 用 systemctl restart，macOS 用 launchctl kickstart -k
   sh "$OSC" sample "$R/tc11-osc" "$IF" -- sudo systemctl restart monitor-agent
   sh "$OSC" sample "$R/tc11-osc" "$IF" -- sudo launchctl kickstart -k system/monitor-agent
   ```

   取樣結束後取回紀錄並比對：

   ```sh
   PULL tc11
   sh "$OSC" compare "$R/tc11-osc" "$R/tc11.jsonl" | tee $R/tc11-compare.txt
   ```

   輸出有 `NOTE 未滿 3 輪紀錄` 時再 `PULL tc11` 後重跑 compare；自重啟起 5 分鐘仍未滿即判 FAIL。要存的是整個 `$R/tc11-osc/`（`t0`、`samples.txt`、`raw/` 指令原始輸出）、`tc11.jsonl` 與 `tc11-compare.txt`。

**判定**（`compare` 自動判 EXP1～EXP3 與 EXP4 的紀錄面；exit 0 全數 PASS、1 有 FAIL、2 需重跑）

- EXP1：逐筆 `PASS`／`FAIL` 為容差判定，`SKIP … 未比對` 是窗口對不齊，不算失敗。結尾 `RESULT RERUN` 表示有能力完全沒有對齊樣本：以新的輸出目錄（如 `tc11-osc2`）重跑步驟 1，`compare` 只看該次重啟後的紀錄。
- EXP2、EXP3：見 compare 的 `EXP2`、`EXP3` 行。
- EXP4：compare 只驗 `net_*` 所附定義為 `counter`、`since_counter_reset`；另人工核對 README〈模組〉`os` 表 `net_*` 的「重設來源」欄列出主機重開機、介面移除後重建、64 位元溢位三項，且與能力目錄 `internal/plugin/catalog.go` 的重設來源一致，結論寫入報告。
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

**判定**：`tc49.txt` 含 `--- PASS: TestTC49MachLoadFailure` 與結尾 `PASS`。測試以掛鉤讓 libSystem 符號解析失敗，斷言 `cpu_usage`、`mem_available_bytes`、`mem_used_percent` 為 `unsupported` 且 summary 註明解析失敗、`uptime_seconds` 有值（EXP1）；移除掛鉤後 `mem_available_bytes`、`mem_total_bytes` 有值且可用量 ≤ 總量（EXP2）。顯示 `no tests to run` 表示執行檔不是 darwin 版或測試名不符，需重做準備。

**清理**：無（測試只在程序內替換掛鉤）。

## 最終清理

全部測項跑完、報告收齊後，每台執行 TC01 的清理，再移除同步目錄與 PULL 材料：`rm -rf ~/monitor-agent ~/ma-token`。報告目錄 `~/ma-report/` 取回後自行刪除。
