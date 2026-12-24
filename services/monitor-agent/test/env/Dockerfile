# E-CTR 測試映像（T01-TH02、T02-TH02、T04-TH01）：收集器、HTTP 測試伺服器與測試客戶端共用；context 為 services/monitor-agent
# 前提：已以 build.sh 產出 dist/linux-amd64/
FROM debian:bookworm-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends python3 jq curl sqlite3 openssl procps netcat-openbsd ca-certificates tini \
      iproute2 e2fsprogs \
 && rm -rf /var/lib/apt/lists/*
# 帳號：收集器 uid 1000；他人帳號 uid 2000 兼測試客戶端（PULL／HEALTH 以非 root 執行）
RUN groupadd -g 1000 monitor-agent \
 && useradd -u 1000 -g 1000 -M -d /nonexistent -s /usr/sbin/nologin monitor-agent \
 && groupadd -g 2000 tester && useradd -u 2000 -g 2000 -m -s /bin/bash tester
# 目錄依 README〈安裝佈局〉；鎖目錄在容器內預先建立（無 systemd RuntimeDirectory）
RUN install -d -m 0755 /etc/monitor-agent /etc/monitor-agent/tls /etc/monitor-agent/secrets \
 && install -d -o monitor-agent -g monitor-agent -m 0700 /var/lib/monitor-agent \
 && install -d -o monitor-agent -g monitor-agent -m 0755 /run/monitor-agent /var/log/monitor-agent
COPY dist/linux-amd64/monitor-agent dist/linux-amd64/monitor-agent-pull /usr/local/bin/
COPY test/scripts/ /opt/ma-test/scripts/
COPY test/data/ /opt/ma-test/data/
COPY test/tools/ /opt/ma-test/tools/
COPY test/env/websrv.py test/env/provision.sh test/env/relayup.py /opt/ma-test/env/
# 隨附 script 與其單元測試（T02-TC04）
COPY scripts/ /opt/ma-test/agent-scripts/
# TDAT02：script 擁有者 root、0755；其餘測試資產唯讀
RUN chown -R root:root /opt/ma-test && chmod -R go-w /opt/ma-test && chmod 0755 /opt/ma-test/scripts/* /opt/ma-test/env/*
ENTRYPOINT ["tini", "--"]
CMD ["sleep", "infinity"]
