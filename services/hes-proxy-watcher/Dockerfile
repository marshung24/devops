# hes-proxy-watcher：Python 標準函式庫單一程序，零第三方依賴
FROM python:3.13.14-alpine3.24
ENV PYTHONUNBUFFERED=1 PYTHONDONTWRITEBYTECODE=1
# 非 root 執行；/data 預先建好並交給 app，named volume 首次建立時沿用此擁有者
RUN adduser -D -u 10001 app && mkdir /data && chown app /data
COPY watcher /app/watcher
WORKDIR /app
USER app
EXPOSE 8080
CMD ["python", "-m", "watcher"]
