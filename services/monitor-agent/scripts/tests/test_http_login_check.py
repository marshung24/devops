"""http-login-check.py 的單元測試：以本機 HTTP 伺服器模擬登入與檢查端點。

執行：cd services/monitor-agent/scripts && python3 -m unittest discover -s tests -v
"""
import contextlib
import importlib.util
import io
import json
import socket
import threading
import time
import unittest
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

SCRIPT = Path(__file__).resolve().parent.parent / 'http-login-check.py'
spec = importlib.util.spec_from_file_location('hlc', SCRIPT)
hlc = importlib.util.module_from_spec(spec)
spec.loader.exec_module(hlc)

TOKEN = 'tok-SECRET-123'
ENV = {'LOGIN_USER': 'u@x', 'LOGIN_PASSWORD': 'pw-SECRET', 'MONITOR_AGENT_TIMEOUT_MS': '3000'}


class Handler(BaseHTTPRequestHandler):
    """依 server.behave 回應：login 與 check 各一組 (status, body)；另記錄收到的請求。"""

    def log_message(self, *a):
        pass

    def _send(self, status, body, headers=None):
        self.send_response(status)
        for k, v in (headers or {}).items():
            self.send_header(k, v)
        data = body if isinstance(body, bytes) else json.dumps(body).encode()
        self.send_header('Content-Length', str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_POST(self):
        n = int(self.headers.get('Content-Length', 0))
        self.server.seen.append(('POST', self.path, json.loads(self.rfile.read(n)), None))
        b = self.server.behave
        if b.get('sleep'):
            time.sleep(b['sleep'])
        self._send(*b['login'])

    def do_GET(self):
        self.server.seen.append(('GET', self.path, None, self.headers.get('Authorization')))
        if self.server.behave.get('trickle'):
            self.send_response(200)
            self.send_header('Content-Length', '100')
            self.end_headers()
            for _ in range(100):
                self.wfile.write(b' ')
                self.wfile.flush()
                time.sleep(0.05)
            return
        self._send(*self.server.behave['check'])


class LoginCheckTest(unittest.TestCase):
    def setUp(self):
        self.srv = ThreadingHTTPServer(('127.0.0.1', 0), Handler)
        self.srv.seen = []
        self.srv.behave = {'login': (200, {'status': 'ok', 'token': TOKEN}),
                           'check': (200, {'status': 'ok', 'profile': {}})}
        threading.Thread(target=self.srv.serve_forever, daemon=True).start()
        self.base = f'http://127.0.0.1:{self.srv.server_address[1]}'

    def tearDown(self):
        self.srv.shutdown()
        self.srv.server_close()

    def run_script(self, extra=(), env=ENV, base=None):
        """執行 main，回傳 (exit code, stdout 解析後的 JSON 或 None, stdout 原文)。"""
        base = base or self.base
        argv = ['--login-url', f'{base}/api/login', '--user-field', 'login', '--password-field', 'secret',
                '--expect', '/status=ok', '--token', '/token',
                '--check-url', f'{base}/api/users/{{user}}', '--check-expect', '/status=ok',
                '--check-object', '/profile', *extra]
        out = io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(io.StringIO()):
            try:
                rc = hlc.main(argv, env)
            except SystemExit as e:
                rc = e.code
        text = out.getvalue()
        return rc, (json.loads(text) if text.strip() else None), text

    def test_success_sends_fields_token_and_encoded_user(self):
        rc, out, text = self.run_script()
        self.assertEqual((rc, out), (0, {'ok': True}))
        post, get = self.srv.seen
        self.assertEqual(post[2], {'login': 'u@x', 'secret': 'pw-SECRET'})
        self.assertEqual(get[1], '/api/users/u%40x')
        self.assertEqual(get[3], f'Bearer {TOKEN}')
        self.assertNotIn(TOKEN, text)
        self.assertNotIn('pw-SECRET', text)

    def test_login_http_error(self):
        self.srv.behave['login'] = (401, {'status': 'X'})
        self.assertEqual(self.run_script()[1], {'ok': False, 'stage': 'login', 'code': 'HTTP_401'})

    def test_login_expect_mismatch_reports_actual(self):
        self.srv.behave['login'] = (200, {'status': 'bad_password'})
        self.assertEqual(self.run_script()[1], {'ok': False, 'stage': 'login', 'code': 'EXPECT:/status',
                                                'actual': 'bad_password'})

    def test_login_expect_missing_field(self):
        self.srv.behave['login'] = (200, {'token': TOKEN})
        self.assertEqual(self.run_script()[1], {'ok': False, 'stage': 'login', 'code': 'EXPECT:/status'})

    def test_no_token(self):
        self.srv.behave['login'] = (200, {'status': 'ok', 'token': ''})
        self.assertEqual(self.run_script()[1], {'ok': False, 'stage': 'login', 'code': 'NO_TOKEN'})

    def test_bad_json(self):
        self.srv.behave['login'] = (200, b'<html>')
        self.assertEqual(self.run_script()[1], {'ok': False, 'stage': 'login', 'code': 'BAD_JSON'})

    def test_redirect_not_followed(self):
        self.srv.behave['login'] = (302, b'', {'Location': '/elsewhere'})
        self.assertEqual(self.run_script()[1], {'ok': False, 'stage': 'login', 'code': 'HTTP_302'})

    def test_check_http_error(self):
        self.srv.behave['check'] = (403, {})
        self.assertEqual(self.run_script()[1], {'ok': False, 'stage': 'check', 'code': 'HTTP_403'})

    def test_check_expect_and_object(self):
        self.srv.behave['check'] = (200, {'status': 'denied', 'profile': {}})
        self.assertEqual(self.run_script()[1]['code'], 'EXPECT:/status')
        self.srv.behave['check'] = (200, {'status': 'ok', 'profile': []})
        self.assertEqual(self.run_script()[1], {'ok': False, 'stage': 'check', 'code': 'NOT_OBJECT:/profile'})

    def test_timeout_within_item_timeout(self):
        self.srv.behave['sleep'] = 2
        env = dict(ENV, MONITOR_AGENT_TIMEOUT_MS='1000')
        t = time.monotonic()
        rc, out, _ = self.run_script(env=env)
        self.assertEqual((rc, out), (0, {'ok': False, 'stage': 'login', 'code': 'TIMEOUT'}))
        self.assertLess(time.monotonic() - t, 1.0)

    def test_actual_hides_secrets(self):
        self.srv.behave['login'] = (200, {'status': 'ok', 'token': TOKEN, 'user': {'name': 'u@x'}})
        out = self.run_script(extra=['--expect', '/token=x'])[1]
        self.assertEqual(out, {'ok': False, 'stage': 'login', 'code': 'EXPECT:/token'})
        out = self.run_script(extra=['--expect', '/user=x'])[1]
        self.assertEqual(out, {'ok': False, 'stage': 'login', 'code': 'EXPECT:/user'})
        self.srv.behave['check'] = (200, {'status': f'echo {TOKEN}', 'profile': {}})
        self.assertNotIn('actual', self.run_script()[1])
        self.srv.behave['check'] = (200, {'status': {'pw': 'a"b'}, 'profile': {}})
        self.assertNotIn('actual', self.run_script(env=dict(ENV, LOGIN_PASSWORD='a"b'))[1])

    def test_slow_body_bounded_by_deadline(self):
        self.srv.behave['trickle'] = True
        env = dict(ENV, MONITOR_AGENT_TIMEOUT_MS='1000')
        t = time.monotonic()
        rc, out, _ = self.run_script(env=env)
        self.assertEqual((rc, out), (0, {'ok': False, 'stage': 'check', 'code': 'TIMEOUT'}))
        self.assertLess(time.monotonic() - t, 1.0)

    def test_connect_error(self):
        s = socket.socket()
        s.bind(('127.0.0.1', 0))
        port = s.getsockname()[1]
        s.close()
        out = self.run_script(base=f'http://127.0.0.1:{port}')[1]
        self.assertEqual(out, {'ok': False, 'stage': 'login', 'code': 'CONNECT'})

    def test_missing_env_exits_2(self):
        rc, out, _ = self.run_script(env={'LOGIN_USER': 'u'})
        self.assertEqual((rc, out), (2, None))

    def test_bad_args_exit_2(self):
        self.assertEqual(self.run_script(extra=['--expect', 'noequals'])[0], 2)
        self.assertEqual(self.run_script(extra=['--insecure', '--ca-file', '/x'])[0], 2)

    def test_resolve_pointer(self):
        doc = {'a': [{'b/c': 1}], 'm~n': 2}
        self.assertEqual(hlc.resolve(doc, '/a/0/b~1c'), 1)
        self.assertEqual(hlc.resolve(doc, '/m~0n'), 2)
        for bad in ('/a/01', '/a/1', '/x'):
            with self.assertRaises(KeyError):
                hlc.resolve(doc, bad)


if __name__ == '__main__':
    unittest.main()
