"""單元測試：排程、各檢查判定、事故狀態機、清理、卡片狀態、寄送循環。
執行（於 services/hes-proxy-watcher/）：python3 -m unittest discover -s tests -v"""
import json
import os
import tempfile
import time
import unittest
from datetime import datetime, timedelta, timezone

from watcher import config
from watcher.notifier import MailError, build_mail, notify_once
from watcher.probes import Result, probe_login, probe_nifi, schedule, utc_iso
from watcher.store import Store
from watcher.web import BadRequest, card_status, handle_api, make_server, shared_entry_hint

ENV = {'HES_TARGET_HOST': 'hes.lan.example.com', 'NIFI_PG_ID': 'pg-1', 'HES_LOGIN_USERID': 'watcher',
       'HES_LOGIN_PASSWD': 'secret-pw', 'GMAIL_CLIENT_ID': 'cid', 'GMAIL_CLIENT_SECRET': 'csecret',
       'GMAIL_REFRESH_TOKEN': 'rtoken', 'MAIL_FROM': 'a@example.com', 'MAIL_TO': 'b@example.com,c@example.com',
       'DASHBOARD_URL': 'https://hes-proxy-watcher.lan.example.com'}


def cfg(**over):
    return config.load({**ENV, **over})


def fake_fetch(responses):
    """依 URL 結尾回傳 (status, JSON bytes)；responses：{url 結尾: (status, obj)}。"""
    def fetch(method, url, stage, body=None, headers=None):
        for suffix, (status, obj) in responses.items():
            if url.endswith(suffix):
                return status, json.dumps(obj).encode()
        raise AssertionError(url)
    return fetch


def iso_ago(seconds, base=None):
    base = base or datetime.now(timezone.utc)
    return (base - timedelta(seconds=seconds)).strftime('%Y-%m-%dT%H:%M:%SZ')


class TempStore(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.store = Store(os.path.join(self.dir.name, 't.db'), 5, 2)

    def tearDown(self):
        self.store.w.close()
        self.dir.cleanup()

    def count(self, sql, *args):
        return self.store.read().execute(sql, args).fetchone()[0]


class ConfigTest(unittest.TestCase):
    def test_missing_required_lists_names(self):
        with self.assertRaises(config.ConfigError) as ctx:
            config.load({'HES_TARGET_HOST': 'h'})
        self.assertIn('NIFI_PG_ID', str(ctx.exception))
        self.assertIn('GMAIL_REFRESH_TOKEN', str(ctx.exception))

    def test_defaults_and_mask(self):
        c = cfg()
        self.assertEqual(c.nifi_api, 'http://hes.lan.example.com:9010/nifi-api')
        self.assertEqual(c.backend_url, 'https://hes.lan.example.com')
        self.assertFalse(c.tls_verify)
        self.assertNotIn('secret-pw', c.masked())
        self.assertNotIn('rtoken', c.masked())
        self.assertEqual((c.interval('nifi'), c.interval('login'), c.fail_confirm, c.ok_confirm), (120, 600, 5, 2))

    def test_interval_and_confirm_settings(self):
        c = cfg(CHECK_INTERVAL_SEC='90', LOGIN_INTERVAL_SEC='300', FAIL_CONFIRM='3', OK_CONFIRM='1')
        self.assertEqual((c.interval('backend'), c.interval('login'), c.fail_confirm, c.ok_confirm), (90, 300, 3, 1))
        for key, bad in (('CHECK_INTERVAL_SEC', '10'), ('FAIL_CONFIRM', '0'), ('OK_CONFIRM', 'x')):
            with self.assertRaises(config.ConfigError) as ctx:
                cfg(**{key: bad})
            self.assertIn(key, str(ctx.exception))


class ScheduleTest(unittest.TestCase):
    """落後時不補跑，例外轉成失敗結果。"""

    def test_no_catch_up_and_exception_becomes_failure(self):
        clock = [0.0]
        calls = [0]

        def probe():
            calls[0] += 1
            if calls[0] == 1:
                clock[0] += 180  # 耗時 3 個週期
                return Result(True)
            raise RuntimeError('boom')

        records = []
        schedule('nifi', 60, probe, lambda *a: records.append(a),
                 now=lambda: clock[0], sleep=lambda s: clock.__setitem__(0, clock[0] + s),
                 running=lambda: len(records) < 3)
        starts = [datetime.strptime(r[1], '%Y-%m-%dT%H:%M:%SZ').timestamp() for r in records]
        self.assertEqual(len(records), 3)
        self.assertEqual(starts[1] - starts[0], 180)  # 第 2 次開始＝第 1 次結束
        self.assertEqual(starts[2] - starts[1], 60)
        self.assertFalse(records[1][3].ok)
        self.assertEqual(records[1][3].error_code, 'EXCEPTION:RuntimeError')


def nifi_responses(pg=None, content=None, flowfile=None):
    pg = {'stoppedCount': 0, 'invalidCount': 0} if pg is None else pg
    content = [{'usedSpaceBytes': 50, 'totalSpaceBytes': 100}] if content is None else content
    flowfile = {'usedSpaceBytes': 10, 'totalSpaceBytes': 100} if flowfile is None else flowfile
    return fake_fetch({'/process-groups/pg-1': (200, pg), '/system-diagnostics': (200, {
        'systemDiagnostics': {'aggregateSnapshot': {'contentRepositoryStorageUsage': content,
                                                    'flowFileRepositoryStorageUsage': flowfile}}})})


class NifiTest(unittest.TestCase):
    """缺欄位、空清單判失敗，用量等於門檻判成功。"""

    def test_missing_field(self):
        r = probe_nifi(cfg(), nifi_responses(pg={'stoppedCount': 0}))
        self.assertEqual(r.error_code, 'FIELD_MISSING:invalidCount')
        self.assertFalse(r.ok)

    def test_empty_content_list(self):
        r = probe_nifi(cfg(), nifi_responses(content=[]))
        self.assertEqual((r.stage, r.error_code), ('disk', 'DISK_DATA_MISSING'))

    def test_equal_threshold_is_ok(self):
        r = probe_nifi(cfg(), nifi_responses())
        self.assertTrue(r.ok)
        self.assertEqual(r.summary, {'stopped': 0, 'invalid': 0, 'content_pct': 50.0, 'flowfile_pct': 10.0})

    def test_over_threshold_and_count(self):
        r = probe_nifi(cfg(), nifi_responses(content=[{'usedSpaceBytes': 501, 'totalSpaceBytes': 1000}]))
        self.assertEqual((r.stage, r.error_code), ('disk', 'DISK_THRESHOLD'))
        r = probe_nifi(cfg(), nifi_responses(pg={'stoppedCount': 1, 'invalidCount': 0}))
        self.assertEqual((r.stage, r.error_code), ('pg', 'COUNT_EXCEEDED'))


class LoginTest(unittest.TestCase):
    """各失敗點對應正確的失敗段。"""

    def run_login(self, login, authz=(200, {'returnCode': 'SUCCESS', 'data': {}})):
        return probe_login(cfg(), fake_fetch({'/api/login': (200, login),
                                              '/api/account-authorization/watcher': authz}))

    def test_locked(self):
        r = self.run_login({'returnCode': 'ERROR_USER_IS_LOCK'})
        self.assertEqual((r.stage, r.error_code), ('login', 'ERROR_USER_IS_LOCK'))

    def test_no_token(self):
        r = self.run_login({'returnCode': 'SUCCESS', 'accessToken': None})
        self.assertEqual((r.stage, r.error_code), ('login', 'NO_TOKEN'))

    def test_authz_data_is_list(self):
        r = self.run_login({'returnCode': 'SUCCESS', 'accessToken': 'tok'},
                           (200, {'returnCode': 'SUCCESS', 'data': []}))
        self.assertEqual(r.stage, 'authz')
        self.assertFalse(r.ok)

    def test_success_keeps_no_token(self):
        r = self.run_login({'returnCode': 'SUCCESS', 'accessToken': 'tok'})
        self.assertTrue(r.ok)
        self.assertNotIn('tok', json.dumps(r.__dict__))


class CleanupTest(TempStore):
    """有待寄通知的過期事故不刪。"""

    def test_keep_incident_with_pending_notification(self):
        w = self.store.w
        old = iso_ago(40 * 86400)
        for status in ('pending', 'sent'):
            iid = w.execute('INSERT INTO incident(target, first_fail_at, confirmed_at, recovered_at)'
                            ' VALUES (?,?,?,?)', ('backend', old, old, old)).lastrowid
            w.execute("INSERT INTO notification(incident_id, kind, status, created_at) VALUES (?,'up',?,?)",
                      (iid, status, old))
        w.execute("INSERT INTO incident(target, first_fail_at, confirmed_at) VALUES ('nifi', ?, ?)", (old, old))
        w.execute('INSERT INTO probe_result(target, started_at, duration_ms, ok) VALUES (?,?,1,1)',
                  ('nifi', iso_ago(31 * 86400)))
        w.execute('INSERT INTO probe_result(target, started_at, duration_ms, ok) VALUES (?,?,1,1)',
                  ('nifi', iso_ago(29 * 86400)))
        w.commit()
        self.store.cleanup(30)
        self.assertEqual(self.count("SELECT count(*) FROM notification WHERE status='pending'"), 1)
        self.assertEqual(self.count("SELECT count(*) FROM notification WHERE status='sent'"), 0)
        self.assertEqual(self.count('SELECT count(*) FROM incident WHERE recovered_at IS NOT NULL'), 1)
        self.assertEqual(self.count('SELECT count(*) FROM incident WHERE recovered_at IS NULL'), 1)
        self.assertEqual(self.count('SELECT count(*) FROM probe_result'), 1)


class IncidentTest(TempStore):
    """失敗與成功序列產生正確的事故與通知，重新開啟資料庫後延續。"""

    def test_sequence(self):
        seq = [False] * 4 + [True] + [False] * 6 + [True, False, True, True]
        base = time.time() - 3600
        for i, ok in enumerate(seq, 1):
            self.store.record('frontend', utc_iso(base + i * 60), 5,
                              Result(ok) if ok else Result(False, 'frontend', 'NO_MARKER', 200))
            n_inc = self.count('SELECT count(*) FROM incident')
            n_down = self.count("SELECT count(*) FROM notification WHERE kind='down'")
            if i == 9:
                self.assertEqual(n_inc, 0)
            if i == 10:
                self.assertEqual((n_inc, n_down), (1, 1))
                # 模擬重啟：重新開啟資料庫，target_state 由檔案讀回
                self.store.w.close()
                self.store = Store(self.store.path, 5, 2)
            if i == 11:
                self.assertEqual((n_inc, n_down), (1, 1))
            if i == 13:
                self.assertIsNone(self.store.read().execute('SELECT recovered_at FROM incident').fetchone()[0])
        self.assertIsNotNone(self.store.read().execute('SELECT recovered_at FROM incident').fetchone()[0])
        self.assertEqual(self.count("SELECT count(*) FROM notification WHERE kind='up'"), 1)
        self.assertEqual(self.count('SELECT count(*) FROM incident'), 1)


class ConfirmSettingTest(TempStore):
    """事故的開啟與結束依傳入的確認次數。"""

    def test_custom_counts(self):
        s = Store(os.path.join(self.dir.name, 'c.db'), 2, 1)
        self.addCleanup(s.w.close)
        queued = [s.record('login', utc_iso(1e9 + i * 60), 5, Result(ok)) for i, ok in enumerate([False, False, True])]
        self.assertEqual(queued, [False, True, True])


class CardTest(unittest.TestCase):
    """新鮮度優先於故障，同入口兩項失敗才提示。"""

    def test_stale_is_unknown_even_with_incident(self):
        now = time.time()
        last = {'started_at': utc_iso(now - 121), 'ok': 0}
        self.assertEqual(card_status(last, {'open_incident_id': 1}, 60, now), '未知')
        self.assertEqual(card_status({'started_at': utc_iso(now - 30), 'ok': 0}, {'open_incident_id': 1}, 60, now),
                         '故障')
        self.assertEqual(card_status(None, {'open_incident_id': None}, 60, now), '未知')

    def test_shared_entry_hint(self):
        c = cfg()
        fail, ok = {'ok': 0}, {'ok': 1}
        self.assertTrue(shared_entry_hint({'backend': fail, 'frontend': fail, 'login': ok}, c))
        self.assertFalse(shared_entry_hint({'backend': fail, 'frontend': ok, 'login': ok}, c))
        # 不同入口不合併計算
        c2 = cfg(FRONTEND_URL='http://10.0.0.1:3000')
        self.assertFalse(shared_entry_hint({'backend': fail, 'frontend': fail, 'login': ok}, c2))


class NotifyTest(TempStore):
    """故障信未寄出時恢復信不寄，寄送失敗累計次數。"""

    def test_order_and_retry(self):
        base = time.time() - 3600
        for i, ok in enumerate([False] * 5 + [True, True], 1):
            self.store.record('backend', utc_iso(base + i * 60), 5,
                              Result(ok) if ok else Result(False, 'backend', 'TIMEOUT'))
        sent = []
        fail = [True]

        def send(msg):
            if fail[0]:
                raise MailError('token 換發失敗 HTTP 400 invalid_grant')
            sent.append(msg['Subject'])

        build = lambda n: build_mail(n, cfg())
        notify_once(self.store, send, build)
        rows = {r['kind']: r for r in self.store.read().execute('SELECT * FROM notification')}
        self.assertEqual((rows['down']['attempts'], rows['up']['attempts']), (1, 0))
        self.assertEqual({r['status'] for r in rows.values()}, {'pending'})
        self.assertIn('invalid_grant', rows['down']['last_error'])
        self.assertNotIn('rtoken', rows['down']['last_error'])

        fail[0] = False
        notify_once(self.store, send, build)
        rows = {r['kind']: r for r in self.store.read().execute('SELECT * FROM notification')}
        self.assertEqual({r['status'] for r in rows.values()}, {'sent'})
        self.assertLessEqual(rows['down']['sent_at'], rows['up']['sent_at'])
        self.assertEqual(sent, ['[hes-proxy-watcher] 後端 故障', '[hes-proxy-watcher] 後端 恢復'])

    def test_mail_body(self):
        base = time.time() - 3600
        for i, ok in enumerate([False] * 5 + [True, True], 1):
            self.store.record('backend', utc_iso(base + i * 60), 5,
                              Result(ok) if ok else Result(False, 'backend', 'TIMEOUT'))
        up = [n for n in self.store.pending_notifications() if n['kind'] == 'up'][0]
        body = build_mail(up, cfg()).get_content()
        for text in ('觀測位置：https://hes.lan.example.com', '首次失敗', '確認故障', '錯誤摘要：TIMEOUT',
                     '事故 ID：1', '持續時間：6 分 0 秒', 'https://hes-proxy-watcher.lan.example.com'):
            self.assertIn(text, body)


class ApiTest(TempStore):
    """儀表板 API：區間驗證、KPI 口徑、分桶、游標分頁、事故重疊與下鑽。"""

    def setUp(self):
        super().setUp()
        self.now = time.time()
        self.base = self.now - 3600
        # 後端：5 次失敗開事故、2 次成功恢復；前端：1 次成功
        for i, ok in enumerate([False] * 5 + [True, True], 1):
            self.store.record('backend', utc_iso(self.base + i * 60), 100 * i,
                              Result(ok) if ok else Result(False, 'backend', 'TIMEOUT'))
        self.store.record('frontend', utc_iso(self.base + 60), 50, Result(True, summary={'k': 1}))

    def api(self, name, **q):
        return handle_api(name, q, self.store, cfg(), self.now)

    def rng(self, ago=7200, until=0):
        return {'from': utc_iso(self.now - ago), 'to': utc_iso(self.now - until)}

    def test_range_validation(self):
        for q in ({}, {'from': 'x', 'to': 'y'}, self.rng(0, -1) | {'to': utc_iso(self.now - 10)},
                  self.rng(31 * 86400)):
            with self.assertRaises(BadRequest):
                self.api('summary', **q)
        with self.assertRaises(BadRequest):
            self.api('results', **self.rng(), target='bogus')
        self.assertIsNone(self.api('bogus', **self.rng()))

    def test_overview(self):
        d = self.api('overview')
        cards = {c['target']: c for c in d['cards']}
        self.assertEqual(d['retentionDays'], 30)
        self.assertEqual(cards['nifi']['status'], '未知')
        self.assertEqual(cards['frontend']['summary'], 'k=1')

    def test_summary(self):
        rows = {t['target']: t for t in self.api('summary', **self.rng())['targets']}
        b = rows['backend']
        self.assertEqual((b['checks'], b['fails'], b['successRate'], b['incidents'], b['maxMs']), (7, 5, 28.57, 1, 700))
        self.assertEqual(b['avgMs'], 400)
        self.assertEqual((rows['nifi']['checks'], rows['nifi']['successRate']), (0, None))
        # 區間不含事故首次失敗時不計事故數
        later = self.api('summary', **self.rng(3600 - 150))
        self.assertEqual({t['target']: t for t in later['targets']}['backend']['incidents'], 0)

    def test_history_buckets(self):
        d = self.api('history', **self.rng())
        self.assertEqual((d['stepSec'], d['buckets']), (600, 12))
        pts = {t['target']: t['points'] for t in d['targets']}['backend']
        self.assertEqual(sum(p['n'] for p in pts), 7)
        self.assertEqual(sum(p['fails'] for p in pts), 5)
        self.assertEqual(self.api('history', **self.rng(7 * 86400))['stepSec'], 2100)

    def test_results_paging_and_filters(self):
        for i in range(60):
            self.store.record('nifi', utc_iso(self.base + 400 + i), 1, Result(True))
        p1 = self.api('results', **self.rng(), target='nifi')
        self.assertEqual(len(p1['items']), 50)
        p2 = self.api('results', **self.rng(), target='nifi', cursor=str(p1['nextCursor']))
        self.assertEqual((len(p2['items']), p2['nextCursor']), (10, None))
        self.assertLess(p2['items'][0]['id'], p1['items'][-1]['id'])
        fails = self.api('results', **self.rng(), outcome='fail')['items']
        self.assertEqual({(r['target'], r['reason']) for r in fails}, {('backend', 'backend:TIMEOUT')})

    def test_incidents_overlap(self):
        items = self.api('incidents', **self.rng())['items']
        self.assertEqual(len(items), 1)
        self.assertEqual((items[0]['durationSec'], items[0]['downMail'][:3]), (360, '未寄出'))
        # 恢復後才開始的區間、只看其他對象：都不列出
        self.assertEqual(self.api('incidents', **self.rng(3600 - 450))['items'], [])
        self.assertEqual(self.api('incidents', **self.rng(), target='frontend')['items'], [])


class ServerTest(TempStore):
    """HTTP 路由：首頁與 Chart.js 回靜態檔、API 回 JSON、參數錯誤 400、未知路徑 404。"""

    def test_routes(self):
        import threading
        import urllib.error
        from urllib.request import urlopen
        srv = make_server(self.store, cfg(), 0)
        threading.Thread(target=srv.serve_forever, daemon=True).start()
        url = f'http://127.0.0.1:{srv.server_address[1]}'
        try:
            with urlopen(url + '/') as r:
                self.assertIn('data-tour-id="filters"', r.read().decode())
            with urlopen(url + '/static/chart.umd.min.js') as r:
                self.assertIn('Chart.js v4.4.3', r.read().decode()[:200])
            with urlopen(url + '/api/overview') as r:
                self.assertEqual(len(json.loads(r.read())['cards']), 4)
            for path, code in (('/api/summary?from=x', 400), ('/api/nope?from=x', 404), ('/other', 404)):
                with self.assertRaises(urllib.error.HTTPError) as e:
                    urlopen(url + path)
                self.assertEqual(e.exception.code, code)
        finally:
            srv.shutdown()
            srv.server_close()


class FetchTest(unittest.TestCase):
    """共用 HTTP：不跟隨導向、整次呼叫期限。"""

    @classmethod
    def setUpClass(cls):
        import threading
        from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

        class H(BaseHTTPRequestHandler):
            def log_message(self, *a):
                pass

            def do_GET(self):
                if self.path == '/redirect':
                    self.send_response(302)
                    self.send_header('Location', '/ok')
                    self.end_headers()
                elif self.path == '/slowhead':
                    self.wfile.write(b'HTTP/1.1 200 OK\r\n')
                    for i in range(100):
                        self.wfile.write(b'X-%d: y\r\n' % i)
                        self.wfile.flush()
                        time.sleep(0.05)
                    self.wfile.write(b'\r\n')
                elif self.path in ('/slow', '/slowerr'):
                    self.send_response(200 if self.path == '/slow' else 401)
                    self.send_header('Content-Length', '100')
                    self.end_headers()
                    for _ in range(100):
                        self.wfile.write(b'x')
                        self.wfile.flush()
                        time.sleep(0.05)
                else:
                    self.send_response(200)
                    self.end_headers()
                    self.wfile.write(b'ok')

        cls.srv = ThreadingHTTPServer(('127.0.0.1', 0), H)
        cls.base = f'http://127.0.0.1:{cls.srv.server_address[1]}'
        threading.Thread(target=cls.srv.serve_forever, daemon=True).start()

    @classmethod
    def tearDownClass(cls):
        cls.srv.shutdown()

    def test_tls_handshake_stall(self):
        import socket as so
        from unittest import mock
        from watcher import probes
        lsn = so.socket()
        lsn.bind(('127.0.0.1', 0))
        lsn.listen(1)
        try:
            with mock.patch.object(probes, 'TIMEOUT', 1):
                t0 = time.monotonic()
                with self.assertRaises(probes.ProbeFail) as cm:
                    probes.make_fetch(False)('GET', f'https://127.0.0.1:{lsn.getsockname()[1]}/', 'page')
            self.assertEqual(cm.exception.result.error_code, 'TIMEOUT')
            self.assertLess(time.monotonic() - t0, 2)
        finally:
            lsn.close()

    def test_redirect_not_followed(self):
        from watcher.probes import make_fetch
        status, _ = make_fetch(False)('GET', self.base + '/redirect', 'page')
        self.assertEqual(status, 302)

    def test_total_deadline(self):
        from unittest import mock
        from watcher import probes
        for path, stage in (('/slow', 'page'), ('/slowhead', 'page'), ('/slowerr', 'authz')):
            with self.subTest(path=path), mock.patch.object(probes, 'TIMEOUT', 1):
                t0 = time.monotonic()
                with self.assertRaises(probes.ProbeFail) as cm:
                    probes.make_fetch(False)('GET', self.base + path, stage)
                self.assertEqual((cm.exception.result.stage, cm.exception.result.error_code), (stage, 'TIMEOUT'))
                self.assertLess(time.monotonic() - t0, 2)
