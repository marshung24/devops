# 官方 agent2 沒有 python3；加上它讓 UserParameter 能執行 Python 腳本
FROM zabbix/zabbix-agent2:alpine-8.0.0
USER root
RUN apk add --no-cache python3
USER 1997
