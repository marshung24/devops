#!/usr/bin/env python3
"""T01-TH05 計數代理：以測試憑證終結 TLS，轉發給收集器，逐請求記方法、路徑、時刻與 ACK body。

用法：countproxy.py <port> <cert.pem> <key.pem> <上游 URL，如 https://agent:9851> <上游 CA（收集器憑證）> <紀錄檔>
紀錄檔每個請求一行 JSON：{"at": RFC 3339 毫秒 UTC, "method", "path", "status", "body"}；body 只記 POST /v1/ack 的請求本文。
請求標頭（含 Authorization）原樣轉發，但不寫入紀錄。
"""
import datetime
import http.client
import json
import ssl
import sys
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

port, cert, key, upstream, upstream_ca, log_path = sys.argv[1:7]
up = urllib.parse.urlsplit(upstream)
up_ctx = ssl.create_default_context(cafile=upstream_ca)


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def _forward(self):
        at = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%S.%f")[:-3] + "Z"
        body = self.rfile.read(int(self.headers.get("Content-Length") or 0))
        conn = http.client.HTTPSConnection(up.hostname, up.port or 443, context=up_ctx, timeout=60)
        hdrs = {k: v for k, v in self.headers.items() if k.lower() not in ("host", "connection")}
        conn.request(self.command, self.path, body=body or None, headers=hdrs)
        resp = conn.getresponse()
        data = resp.read()
        rec = {"at": at, "method": self.command, "path": self.path, "status": resp.status, "body": None}
        if self.command == "POST" and self.path.startswith("/v1/ack"):
            rec["body"] = body.decode("utf-8", "replace")
        with open(log_path, "a") as f:
            f.write(json.dumps(rec) + "\n")
        self.send_response(resp.status)
        for k, v in resp.getheaders():
            if k.lower() not in ("transfer-encoding", "connection", "content-length"):
                self.send_header(k, v)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)
        conn.close()

    do_GET = do_POST = _forward

    def log_message(self, fmt, *args):
        pass


srv = ThreadingHTTPServer(("0.0.0.0", int(port)), Handler)
ctx = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
ctx.load_cert_chain(cert, key)
srv.socket = ctx.wrap_socket(srv.socket, server_side=True)
srv.serve_forever()
