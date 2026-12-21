#!/usr/bin/env bash
# T01-TH02 E-CTR 佈署：建測試映像、網路、具名 volume 與容器，產生並安裝 TDAT01，起 TDAT04 外部目標。
# 用法：MA_ENV=<前綴> test/env/up.sh（可在任意目錄執行）
#   MA_ENV    資源名前綴，預設 ma-at；多組並行時各給不同值。所有資源名為 <前綴>-<角色>，並帶 label ma.env=<前綴>
#   MA_BUILD  1（預設）先跑 build.sh 重建 dist/；0 沿用現有 dist/（並行起多組時先建一次再全用 0）
#   MA_NIFI   1 另起 NiFi 容器並建處理器全停的 PG（TDAT04；TC13、TC24 用）；預設 0
#   MA_PRIVILEGED 1 以 --privileged 起 agent 容器，供容器內 mount --bind 蓋 /proc 檔（TC12 用）；預設 0
# 產出（容器內）：
#   <前綴>-agent、<前綴>-agent2  收集器容器，主機名 agent／agent2；/etc/monitor-agent/base.toml 為主設定，尚未啟動收集器
#   /home/tester/{agent.crt,api-token,fingerprint}  測試客戶端材料（uid 2000）
#   /share/tdat04/env  外部目標位址；MA_NIFI=1 時另有 nifi.env、nifi-password
set -euo pipefail
cd "$(dirname "$0")/../.."

MA_ENV=${MA_ENV:-ma-at}
[[ $MA_ENV =~ ^[a-z0-9][a-z0-9_.-]{0,30}$ ]] || { echo "MA_ENV 不合法：$MA_ENV" >&2; exit 2; }
NIFI_IMAGE=apache/nifi:2.13.0
IMG=$MA_ENV-img NET=$MA_ENV-net VOL=$MA_ENV-share
lbl=(--label "ma.env=$MA_ENV")

# 產物與映像：測試映像直接 COPY dist/，不掛載宿主路徑
[[ ${MA_BUILD:-1} == 0 ]] || ./build.sh
[[ -x dist/linux-amd64/monitor-agent ]] || { echo "缺 dist/linux-amd64/，先跑 build.sh" >&2; exit 1; }
docker build -q "${lbl[@]}" -t "$IMG" -f test/env/Dockerfile . >/dev/null

docker network create "${lbl[@]}" "$NET" >/dev/null
docker volume create "${lbl[@]}" "$VOL" >/dev/null
run() { # <角色> [docker run 參數...] -- [指令...]
  local role=$1; shift
  docker run -d "${lbl[@]}" --name "$MA_ENV-$role" --hostname "$role" --network "$NET" --network-alias "$role" \
    -v "$VOL:/share" "$@" >/dev/null
}

# TDAT04：HTTP 測試伺服器（web:8080 兼開放 port；web:8081 無人監聽為關閉 port）
run web "$IMG" python3 /opt/ma-test/env/websrv.py 8080
priv=(); [[ ${MA_PRIVILEGED:-0} != 1 ]] || priv=(--privileged)
run agent "${priv[@]}" "$IMG"
run agent2 "$IMG"

# TDAT01：自簽憑證、token、指紋只產一份，兩台收集器共用；第二台的 agent.id 由需要的 TC 自行改設
docker exec "$MA_ENV-agent" /opt/ma-test/env/provision.sh tls
for c in agent agent2; do docker exec "$MA_ENV-$c" /opt/ma-test/env/provision.sh install ctr-agent; done
docker exec "$MA_ENV-agent" sh -c 'install -d -m 0755 /share/tdat04 && printf "%s\n" \
  WEB_URL=http://web:8080 TCP_OPEN=web:8080 TCP_CLOSED=web:8081 > /share/tdat04/env'

if [[ ${MA_NIFI:-0} == 1 ]]; then
  pass=$(openssl rand -hex 16)
  docker exec "$MA_ENV-agent" sh -c "umask 077 && echo $pass > /share/tdat04/nifi-password && chown 1000 /share/tdat04/nifi-password"
  run nifi -e SINGLE_USER_CREDENTIALS_USERNAME=matest -e SINGLE_USER_CREDENTIALS_PASSWORD="$pass" "$NIFI_IMAGE"
  docker exec "$MA_ENV-agent" /opt/ma-test/env/provision.sh nifi https://nifi:8443 matest
fi
echo "E-CTR $MA_ENV up"
