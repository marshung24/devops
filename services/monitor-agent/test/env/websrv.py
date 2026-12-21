#!/usr/bin/env python3
"""T01-TDAT04 HTTP 測試伺服器：/ok、/json、/missing、/hang 四個固定端點。

用法：websrv.py <port>；/hang 接受連線後不回應，直到用戶端斷線。
"""
import sys
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

OK_BODY = b"monitor-agent test page: MA-OK-KEYWORD\n"
JSON_BODY = b'{"a":{"b":7}}'


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        if self.path == "/ok":
            self._reply(200, "text/plain", OK_BODY)
        elif self.path == "/json":
            self._reply(200, "application/json", JSON_BODY)
        elif self.path == "/hang":
            # 不寫任何回應，只等用戶端放棄
            while True:
                time.sleep(3600)
        else:
            self._reply(404, "text/plain", b"not found\n")

    def _reply(self, code, ctype, body):
        self.send_response(code)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, fmt, *args):
        sys.stderr.write("%s %s\n" % (self.log_date_time_string(), fmt % args))


ThreadingHTTPServer.daemon_threads = True
ThreadingHTTPServer(("0.0.0.0", int(sys.argv[1])), Handler).serve_forever()
