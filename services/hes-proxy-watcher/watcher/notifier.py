"""通知：依待送通知寄出故障與恢復通知（mail、選用 LINE），各管道獨立執行；規則見 docs/hes-proxy-watcher/README.md §3。
寄信走 Gmail API（OAuth refresh token），HTTPS 一律驗證憑證；錯誤訊息不得含 client secret 或任何 token。"""
import base64
import http.client
import json
import ssl
import threading
import time
import urllib.error
import urllib.parse
from datetime import datetime, timedelta, timezone
from email.message import EmailMessage
from urllib.request import Request, urlopen
from uuid import uuid4

from .config import NOTIFY_INTERVAL, TIMEOUT, USER_AGENT

TOKEN_URL = 'https://oauth2.googleapis.com/token'
SEND_URL = 'https://gmail.googleapis.com/gmail/v1/users/me/messages/send'
# 台北無日光節約，固定 UTC+8
TAIPEI = timezone(timedelta(hours=8), 'Asia/Taipei')
LABELS = {'nifi': 'NiFi', 'backend': '後端', 'frontend': '前端', 'login': '登入'}


class MailError(Exception):
    """寄送失敗；訊息只含錯誤類別、HTTP 狀態與 OAuth 錯誤碼。"""


class LineError(Exception):
    """LINE 送出失敗；final 表示請求已送出、可能已受理，不可重送。訊息只含錯誤類別與 HTTP 狀態。"""

    def __init__(self, message, final=False):
        super().__init__(message)
        self.final = final


def local_time(iso):
    """UTC ISO → 台北時間字串；None 回 —。"""
    if not iso:
        return '—'
    return parse_iso(iso).astimezone(TAIPEI).strftime('%Y-%m-%d %H:%M:%S')


def parse_iso(iso):
    return datetime.strptime(iso, '%Y-%m-%dT%H:%M:%SZ').replace(tzinfo=timezone.utc)


def duration_text(seconds):
    """秒數 → 「X 天 X 小時 X 分 X 秒」，省略前導 0 單位。"""
    d, rem = divmod(int(seconds), 86400)
    h, rem = divmod(rem, 3600)
    m, s = divmod(rem, 60)
    parts = [(d, '天'), (h, '小時'), (m, '分'), (s, '秒')]
    while len(parts) > 1 and parts[0][0] == 0:
        parts.pop(0)
    return ' '.join(f'{v} {u}' for v, u in parts)


class Gmail:
    """Gmail API 寄信；access token 只放記憶體，到期前 60 秒換新。"""

    def __init__(self, client_id, client_secret, refresh_token, now=time.time):
        self.cred = {'client_id': client_id, 'client_secret': client_secret, 'refresh_token': refresh_token}
        self.token, self.expires, self.now = None, 0, now

    def _post(self, url, payload, headers, label):
        """POST → JSON；失敗拋 MailError（label＋類別／狀態，OAuth 回應只取 error 欄位）。"""
        try:
            with urlopen(Request(url, data=payload, headers=headers, method='POST'), timeout=TIMEOUT) as r:
                return json.loads(r.read())
        except urllib.error.HTTPError as e:
            code = ''
            try:
                err = json.loads(e.read(4096)).get('error')
                code = err if isinstance(err, str) else (err or {}).get('status', '')
            except (ValueError, AttributeError):
                pass
            raise MailError(f'{label} HTTP {e.code} {code}'.strip()) from None
        except (urllib.error.URLError, OSError, ValueError) as e:
            raise MailError(f'{label} {type(e).__name__}') from None

    def access_token(self):
        if self.token and self.now() < self.expires:
            return self.token
        data = urllib.parse.urlencode({'grant_type': 'refresh_token', **self.cred}).encode()
        r = self._post(TOKEN_URL, data, {'Content-Type': 'application/x-www-form-urlencoded'}, 'token 換發失敗')
        if not r.get('access_token'):
            raise MailError('token 換發失敗 無 access_token')
        self.token = r['access_token']
        self.expires = self.now() + int(r.get('expires_in', 3600)) - 60
        return self.token

    def send(self, msg):
        """寄出 EmailMessage；401 時清掉快取 token，下一輪重換。"""
        raw = base64.urlsafe_b64encode(msg.as_bytes()).decode()
        headers = {'Authorization': f'Bearer {self.access_token()}', 'Content-Type': 'application/json'}
        try:
            self._post(SEND_URL, json.dumps({'raw': raw}).encode(), headers, '寄信 API 失敗')
        except MailError as e:
            if 'HTTP 401' in str(e):
                self.token = None
            raise


class Line:
    """經轉送入口送 LINE 文字訊息。用法：Line(url, token, group_id, tls_verify).send('訊息')"""

    def __init__(self, url, token, group_id, tls_verify):
        self.url, self.token, self.group_id = urllib.parse.urlsplit(url), token, group_id
        self.ctx = ssl.create_default_context() if tls_verify else ssl._create_unverified_context()

    def send(self, text):
        """HTTP 2xx 即受理；連線未建立拋可重送的 LineError，請求送出後的失敗一律 final。"""
        u, boundary = self.url, uuid4().hex
        body = ''.join(f'--{boundary}\r\nContent-Disposition: form-data; name="{k}"\r\n\r\n{v}\r\n'
                       for k, v in (('groupId', self.group_id), ('message', text))) + f'--{boundary}--\r\n'
        headers = {'Content-Type': f'multipart/form-data; boundary={boundary}', 'User-Agent': USER_AGENT}
        if self.token:
            headers['X-Relay-Token'] = self.token
        if u.scheme == 'https':
            conn = http.client.HTTPSConnection(u.hostname, u.port, timeout=TIMEOUT, context=self.ctx)
        else:
            conn = http.client.HTTPConnection(u.hostname, u.port, timeout=TIMEOUT)
        try:
            try:
                conn.connect()
            except OSError as e:
                raise LineError(f'LINE 連線失敗 {type(e).__name__}') from None
            try:
                conn.request('POST', (u.path or '/') + (f'?{u.query}' if u.query else ''), body.encode(), headers)
                status = conn.getresponse().status
            except (OSError, http.client.HTTPException) as e:
                raise LineError(f'LINE 結果不明 {type(e).__name__}', final=True) from None
            if not 200 <= status < 300:
                raise LineError(f'LINE 轉送 HTTP {status}', final=True)
        finally:
            conn.close()


def incident_text(n, cfg):
    """通知列（含事故欄位）→ (主旨, 內容行)，mail 與 LINE 共用：對象、觀測位置、首次失敗與確認時間、錯誤摘要、事故 ID、網頁連結；
    恢復信另加恢復時間與持續時間（recovered_at - first_fail_at）。"""
    up = n['kind'] == 'up'
    label = LABELS.get(n['target'], n['target'])
    lines = [f'對象：{label}（{n["target"]}）',
             f'觀測位置：{cfg.target_url(n["target"])}',
             f'首次失敗：{local_time(n["first_fail_at"])}（台北時間）',
             f'確認故障：{local_time(n["confirmed_at"])}',
             f'錯誤摘要：{n["incident_error"] or "—"}']
    if up:
        lasted = (parse_iso(n['recovered_at']) - parse_iso(n['first_fail_at'])).total_seconds()
        lines += [f'恢復時間：{local_time(n["recovered_at"])}', f'持續時間：{duration_text(lasted)}']
    lines += [f'事故 ID：{n["incident_id"]}', f'狀態網頁：{cfg.dashboard_url}']
    return f'[hes-proxy-watcher] {label} {"恢復" if up else "故障"}', lines


def build_mail(n, cfg):
    """通知列 → EmailMessage。"""
    subject, lines = incident_text(n, cfg)
    msg = EmailMessage()
    msg['Subject'] = subject
    msg['From'] = cfg.mail_from
    msg['To'] = ', '.join(cfg.mail_to)
    msg.set_content('\n'.join(lines) + '\n')
    return msg


def build_line(n, cfg):
    """通知列 → LINE 文字：主旨、空行、環境（有設定才列）、內容行。"""
    subject, lines = incident_text(n, cfg)
    env = [f'環境：{cfg.line_env_label}'] if cfg.line_env_label else []
    return '\n'.join([subject, ''] + env + lines)


def notify_once(store, send, build, channel='mail'):
    """寄一輪該管道的待送通知（依 id）：同事故的故障通知待送時跳過恢復通知；失敗記最後錯誤，不可重送者結案。"""
    for n in store.pending_notifications(channel):
        if n['kind'] == 'up' and store.down_pending(n['incident_id'], channel):
            continue
        try:
            send(build(n))
            store.mark_sent(n['id'])
            print(f'[{channel}] 已寄出 事故 {n["incident_id"]} {n["kind"]}', flush=True)
        except Exception as e:  # noqa: BLE001 寄送例外不得中斷寄送執行緒
            err = str(e) if isinstance(e, (MailError, LineError)) else type(e).__name__
            store.mark_failed(n['id'], err, getattr(e, 'final', False))
            print(f'[{channel}] 寄送失敗 事故 {n["incident_id"]} {n["kind"]}：{err}', flush=True)


def notifier_loop(store, send, build, wake: threading.Event, channel='mail'):
    """每 60 秒一輪；事故判定排入新通知時由 wake 立即喚醒。"""
    while True:
        wake.clear()  # 先清再寄：寄送期間排入的新通知會讓下一次 wait 立即返回
        notify_once(store, send, build, channel)
        wake.wait(NOTIFY_INTERVAL)
