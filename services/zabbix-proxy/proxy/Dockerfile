# 官方 proxy 只有 unixODBC、沒有資料庫驅動；加 PostgreSQL 與 MariaDB／MySQL 驅動供 SQL 監控項目使用
FROM zabbix/zabbix-proxy-sqlite3:alpine-8.0.0
USER root
RUN apk add --no-cache psqlodbc mariadb-connector-odbc
COPY odbcinst.ini /etc/odbcinst.ini
USER 1997
