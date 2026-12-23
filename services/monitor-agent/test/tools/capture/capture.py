#!/usr/bin/env python3
"""T01-TH04 擷取伺服器：以另一張自簽憑證監聽 TLS，記錄收到的 HTTP 請求數與標頭。

用法：capture.py <port> <cert.pem> <key.pem> <紀錄檔>
紀錄檔每個請求一行 JSON：{"method","path","headers"}；TLS 握手失敗的連線不會成為請求，不記。
所有請求回 503，讓用戶端不會誤以為成功。
"""
import json
import ssl
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

port, cert, key, log_path = int(sys.argv[1]), sys.argv[2], sys.argv[3], sys.argv[4]


class Handler(BaseHTTPRequestHandler):
    def _capture(self):
        with open(log_path, "a") as f:
            f.write(json.dumps({"method": self.command, "path": self.path, "headers": dict(self.headers)}) + "\n")
        self.send_response(503)
        self.send_header("Content-Length", "0")
        self.end_headers()

    do_GET = do_POST = _capture

    def log_message(self, fmt, *args):
        pass


srv = ThreadingHTTPServer(("0.0.0.0", port), Handler)
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
ctx.load_cert_chain(cert, key)
srv.socket = ctx.wrap_socket(srv.socket, server_side=True)
srv.serve_forever()
