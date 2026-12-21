#!/bin/sh
# E-CTR 容器內的佈署步驟（由 up.sh 以 docker exec 呼叫，root 執行）
#   tls                  產生 TDAT01 的自簽憑證、私鑰、token 與指紋到 /share/tdat01（只跑一次）
#   install <agent_id>   把 /share/tdat01 裝進本容器的設定目錄、寫主設定 base.toml，並給 tester 一份客戶端材料
#   nifi <url> <user>    等 NiFi 就緒後建一個處理器全停的 PG，PG id 與版本寫到 /share/tdat04/nifi.env
set -eu
S=/share/tdat01
case "$1" in
tls)
  install -d -m 0755 "$S"
  openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:P-256 -nodes -days 30 \
    -subj "/CN=agent" -addext "subjectAltName=DNS:agent,DNS:agent2,DNS:localhost" \
    -keyout "$S/agent.key" -out "$S/agent.crt" 2>/dev/null
  openssl rand -hex 32 > "$S/api-token"
  openssl x509 -in "$S/agent.crt" -noout -fingerprint -sha256 | sed 's/^.*=//' > "$S/fingerprint"
  chmod 0644 "$S"/*
  ;;
install)
  C=/etc/monitor-agent
  install -m 0644 -o root -g root "$S/agent.crt" "$C/tls/agent.crt"
  install -m 0600 -o monitor-agent -g monitor-agent "$S/agent.key" "$C/secrets/agent.key"
  install -m 0600 -o monitor-agent -g monitor-agent "$S/api-token" "$C/secrets/api-token"
  cat > "$C/base.toml" <<TOML
# T01-TDAT01 主設定；各 TC 的項目由 test/at/lib.sh 的 set_config 接在後面成為 agent.toml
[agent]
id        = "$2"
state_dir = "/var/lib/monitor-agent"

[api]
tls_cert_file = "tls/agent.crt"
tls_key_file  = "secrets/agent.key"
token_file    = "secrets/api-token"
TOML
  chmod 0644 "$C/base.toml"
  for f in agent.crt api-token fingerprint; do install -m 0600 -o tester -g tester "$S/$f" "/home/tester/$f"; done
  ;;
nifi)
  url=$2 user=$3 pass=$(cat /share/tdat04/nifi-password)
  i=0
  until tok=$(curl -skf -X POST "$url/nifi-api/access/token" --data-urlencode "username=$user" --data-urlencode "password=$pass"); do
    i=$((i + 1)); [ "$i" -lt 100 ] || { echo "nifi not ready" >&2; exit 1; }; sleep 5
  done
  api() { curl -skf -H "Authorization: Bearer $tok" -H 'Content-Type: application/json' "$@"; }
  root=$(api "$url/nifi-api/flow/process-groups/root" | jq -r .processGroupFlow.id)
  pg=$(api -X POST -d '{"revision":{"version":0},"component":{"name":"ma-at-pg","position":{"x":0,"y":0}}}' \
    "$url/nifi-api/process-groups/$root/process-groups" | jq -r .id)
  # 新建處理器預設為停止；success 設為自動終止讓處理器有效，PG 即處理器全停
  for n in 1 2; do
    api -X POST -d "{\"revision\":{\"version\":0},\"component\":{\"type\":\"org.apache.nifi.processors.standard.GenerateFlowFile\",\"name\":\"gen$n\",\"config\":{\"autoTerminatedRelationships\":[\"success\"]},\"position\":{\"x\":$((n * 400)),\"y\":0}}}" \
      "$url/nifi-api/process-groups/$pg/processors" >/dev/null
  done
  ver=$(api "$url/nifi-api/flow/about" | jq -r .about.version)
  printf 'NIFI_URL=%s\nNIFI_USER=%s\nNIFI_PG_ID=%s\nNIFI_VERSION=%s\n' "$url" "$user" "$pg" "$ver" > /share/tdat04/nifi.env
  api "$url/nifi-api/process-groups/$pg" | jq -c '{runningCount, stoppedCount, invalidCount, disabledCount}'
  ;;
*) echo "usage: provision.sh tls|install <agent_id>|nifi <url> <user>" >&2; exit 2 ;;
esac
