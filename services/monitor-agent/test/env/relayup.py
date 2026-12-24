#!/usr/bin/env python3
"""T04-TH01 轉送上游：同一程序開多個 HTTP／HTTPS 埠，記錄每個請求，提供固定行為的端點。

用法：relayup.py <紀錄檔> <名稱>:<port>[:<憑證>:<私鑰>] ...（給憑證與私鑰即為 HTTPS）
紀錄：每個請求一行 JSON {srv, method, path, query, host, headers（鍵小寫）, body_len, body_sha256}，讀完 body 才寫。
端點（看路徑最後一段）：created → 201＋X-Up；moved → 302＋Location；hang → 不回應直到用戶端離開；
big → 持續送資料直到寫不出去；其餘 → 200 "ok"。
"""
import hashlib
import json
import ssl
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import urlsplit

LOG = sys.argv[1]
lock = threading.Lock()


class Handler(BaseHTTPRequestHandler):
    def _any(self):
        n = int(self.headers.get("Content-Length") or 0)
        body = self.rfile.read(n) if n else b""
        u = urlsplit(self.path)
        rec = {
            "srv": self.server.name,
            "method": self.command,
            "path": u.path,
            "query": u.query,
            "host": self.headers.get("Host"),
            "headers": {k.lower(): v for k, v in self.headers.items()},
            "body_len": len(body),
            "body_sha256": hashlib.sha256(body).hexdigest(),
        }
        with lock, open(LOG, "a") as f:
            f.write(json.dumps(rec) + "\n")
        last = u.path.rsplit("/", 1)[-1]
        if last == "created":
            self._reply(201, b"made\n", {"X-Up": "yes"})
        elif last == "moved":
            self._reply(302, b"", {"Location": "https://elsewhere.example.com/x"})
        elif last == "hang":
            while True:
                time.sleep(3600)
        elif last == "big":
            self.send_response(200)
            self.send_header("Content-Type", "application/octet-stream")
            self.end_headers()
            chunk = b"x" * 65536
            try:
                while True:
                    self.wfile.write(chunk)
            except OSError:
                return
        else:
            self._reply(200, b"ok\n", {})

    do_GET = do_POST = do_PUT = do_DELETE = do_PATCH = do_HEAD = do_OPTIONS = _any

    def _reply(self, code, body, headers):
        self.send_response(code)
        self.send_header("Content-Type", "text/plain")
        self.send_header("Content-Length", str(len(body)))
        for k, v in headers.items():
            self.send_header(k, v)
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(body)

    def log_message(self, fmt, *args):
        pass


ThreadingHTTPServer.daemon_threads = True
ThreadingHTTPServer.request_queue_size = 128  # 滿載測項同時開 16 個以上的連線
servers = []
for spec in sys.argv[2:]:
    parts = spec.split(":")
    srv = ThreadingHTTPServer(("0.0.0.0", int(parts[1])), Handler)
    srv.name = parts[0]
    if len(parts) == 4:
        ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        ctx.load_cert_chain(parts[2], parts[3])
        # 握手延到處理執行緒，握手失敗或卡住的連線不擋住接受新連線
        srv.socket = ctx.wrap_socket(srv.socket, server_side=True, do_handshake_on_connect=False)
    servers.append(srv)
for s in servers[1:]:
    threading.Thread(target=s.serve_forever, daemon=True).start()
servers[0].serve_forever()
