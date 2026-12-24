"""唯讀網頁：靜態儀表板（static/）＋JSON API，只讀資料庫；存取保護由 traefik（Basic Auth＋ClientIP）負責。
API 與口徑見 docs/hes-proxy-watcher/README.md §4；時間一律以 UTC ISO 傳遞，由頁面轉台北時間顯示。"""
import json
import math
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

from .config import TARGETS
from .notifier import LABELS, local_time, parse_iso
from .probes import DISK_THRESHOLD_REASON, utc_iso

MAX_BUCKETS = 288
PAGE_SIZE = 50
MAX_INCIDENTS = 200
# 共用入口判定的對象：走同一個公開入口
ENTRY_TARGETS = ('backend', 'frontend', 'login')
STATIC_DIR = Path(__file__).parent / 'static'
# 路徑 → (檔名, Content-Type)；只服務這兩個檔
STATIC_FILES = {'/': ('index.html', 'text/html; charset=utf-8'),
                '/static/chart.umd.min.js': ('chart.umd.min.js', 'text/javascript; charset=utf-8')}


class BadRequest(Exception):
    """查詢參數不合法；訊息回給頁面顯示。"""


# ---- 狀態判定：現況卡狀態只由 target_state 與最新結果導出 ----

def card_status(last, state, interval, now):
    """last：最新 probe_result（可 None）；state：target_state。新鮮度優先，超過 2 個週期沒有結果即未知。"""
    if last is None or now - parse_iso(last['started_at']).timestamp() > 2 * interval:
        return '未知'
    if state['open_incident_id']:
        return '故障'
    if not last['ok']:
        return '待確認'
    return '正常'


def entry_of(url):
    """URL → (scheme, host, port)，省略的 port 補預設值。"""
    u = urlsplit(url)
    return u.scheme, (u.hostname or '').lower(), u.port or {'http': 80, 'https': 443}.get(u.scheme)


def shared_entry_hint(latest, cfg):
    """後端、前端、登入中，同一 scheme+host+port 且最新結果失敗者達 2 個以上 → True。latest：target → 最新結果。"""
    fails = {}
    for t in ENTRY_TARGETS:
        r = latest.get(t)
        if r is not None and not r['ok']:
            key = entry_of(cfg.target_url(t))
            fails[key] = fails.get(key, 0) + 1
    return any(n >= 2 for n in fails.values())


def reason_text(r):
    """失敗原因：stage＋error_code；NiFi 磁碟超標改顯示背壓風險文字。"""
    if r is None or r['ok']:
        return ''
    if r['error_code'] == 'DISK_THRESHOLD':
        return DISK_THRESHOLD_REASON
    return ':'.join(x for x in (r['stage'], r['error_code']) if x)


def summary_text(r):
    """摘要（版本、計數、用量）轉成一行文字。"""
    if r is None or not r['summary']:
        return ''
    return ', '.join(f'{k}={v}' for k, v in json.loads(r['summary']).items())


def mail_text(n):
    """通知列（mail 或 LINE）→ 寄送狀態文字；未寄出時帶嘗試次數與最後錯誤。"""
    if n is None:
        return '—'
    if n['status'] == 'sent':
        return f'已寄出 {local_time(n["sent_at"])}'
    if n['status'] == 'failed':
        return f'未送達或結果不明，不再重送（嘗試 {n["attempts"]} 次；最後錯誤：{n["last_error"]}）'
    err = f'；最後錯誤：{n["last_error"]}' if n['last_error'] else ''
    return f'未寄出（嘗試 {n["attempts"]} 次{err}）'


# ---- 查詢參數 ----

def parse_range(q, retention_days):
    """from／to（UTC ISO）→ (since_iso, until_iso, since_ts, until_ts)；區間 [from, to)，長度須 >0 且 ≤ 保留天數。"""
    try:
        since, until = parse_iso(q.get('from', '')), parse_iso(q.get('to', ''))
    except ValueError:
        raise BadRequest('from／to 須為 UTC ISO（例：2026-01-01T00:00:00Z）') from None
    span = (until - since).total_seconds()
    if span <= 0:
        raise BadRequest('迄須晚於起')
    if span > retention_days * 86400:
        raise BadRequest(f'區間不可超過保留期 {retention_days} 天')
    return utc_iso(since.timestamp()), utc_iso(until.timestamp()), since.timestamp(), until.timestamp()


def parse_target(q):
    """target 參數：空字串＝全部，否則須為已知對象。"""
    t = q.get('target', '')
    if t and t not in TARGETS:
        raise BadRequest(f'未知對象：{t}')
    return t


# ---- API：各自獨立查詢，回傳可直接 JSON 序列化的 dict ----

def api_overview(db, cfg, now):
    """現況卡（不受區間影響）、共用入口提示、保留天數、確認次數。"""
    latest = {t: db.execute('SELECT * FROM probe_result WHERE target=? ORDER BY started_at DESC, id DESC LIMIT 1',
                            (t,)).fetchone() for t in TARGETS}
    states = {r['target']: r for r in db.execute('SELECT * FROM target_state')}
    cards = []
    for t in TARGETS:
        r = latest[t]
        cards.append({'target': t, 'label': LABELS[t], 'intervalSec': cfg.interval(t),
                      'status': card_status(r, states[t], cfg.interval(t), now),
                      'startedAt': r['started_at'] if r else None, 'durationMs': r['duration_ms'] if r else None,
                      'reason': reason_text(r), 'summary': summary_text(r)})
    return {'now': utc_iso(now), 'retentionDays': cfg.retention_days,
            'failConfirm': cfg.fail_confirm, 'okConfirm': cfg.ok_confirm, 'cards': cards,
            'sharedEntryHint': shared_entry_hint(latest, cfg)}


def api_summary(db, since, until):
    """區間 KPI：每對象檢查數、失敗數、成功率（檢查數 0 為 None）、平均／最大耗時、首次失敗落在區間的事故數。"""
    stats = {r['target']: r for r in db.execute(
        'SELECT target, count(*) n, sum(1 - ok) fails, avg(duration_ms) avg_ms, max(duration_ms) max_ms'
        ' FROM probe_result WHERE started_at >= ? AND started_at < ? GROUP BY target', (since, until))}
    incidents = dict(db.execute('SELECT target, count(*) FROM incident WHERE first_fail_at >= ? AND first_fail_at < ?'
                                ' GROUP BY target', (since, until)).fetchall())
    rows = []
    for t in TARGETS:
        s = stats.get(t)
        n = s['n'] if s else 0
        rows.append({'target': t, 'label': LABELS[t], 'checks': n, 'fails': s['fails'] if s else 0,
                     'successRate': round(100 * (n - s['fails']) / n, 2) if n else None,
                     'avgMs': round(s['avg_ms']) if s else None, 'maxMs': s['max_ms'] if s else None,
                     'incidents': incidents.get(t, 0)})
    return {'from': since, 'to': until, 'targets': rows}


def api_history(db, since, until, since_ts, until_ts, min_step):
    """區間趨勢：依時間分桶（≤288 桶、每桶 ≥min_step 秒），每對象每桶的檢查數、失敗數、平均耗時；無資料的桶不回傳。"""
    step = max(min_step, math.ceil((until_ts - since_ts) / MAX_BUCKETS / 60) * 60)
    series = {t: [] for t in TARGETS}
    for r in db.execute(
            "SELECT target, CAST((strftime('%s', started_at) - ?) / ? AS INTEGER) b, count(*) n,"
            ' sum(1 - ok) fails, avg(duration_ms) avg_ms FROM probe_result'
            ' WHERE started_at >= ? AND started_at < ? GROUP BY target, b ORDER BY b',
            (int(since_ts), step, since, until)):
        series[r['target']].append({'i': r['b'], 'n': r['n'], 'fails': r['fails'], 'avgMs': round(r['avg_ms'])})
    return {'from': since, 'to': until, 'stepSec': step, 'buckets': math.ceil((until_ts - since_ts) / step),
            'targets': [{'target': t, 'label': LABELS[t], 'points': series[t]} for t in TARGETS]}


def api_results(db, since, until, target, outcome, cursor):
    """區間檢查記錄，新到舊；outcome：''／ok／fail；cursor：上一頁最後一筆 id，往更舊翻。"""
    sql, args = 'SELECT * FROM probe_result WHERE started_at >= ? AND started_at < ?', [since, until]
    if target:
        sql, args = sql + ' AND target = ?', args + [target]
    if outcome in ('ok', 'fail'):
        sql, args = sql + ' AND ok = ?', args + [int(outcome == 'ok')]
    if cursor:
        sql, args = sql + ' AND id < ?', args + [cursor]
    rows = db.execute(sql + ' ORDER BY id DESC LIMIT ?', args + [PAGE_SIZE + 1]).fetchall()
    items = [{'id': r['id'], 'target': r['target'], 'label': LABELS.get(r['target'], r['target']),
              'startedAt': r['started_at'], 'durationMs': r['duration_ms'], 'ok': bool(r['ok']),
              'httpStatus': r['http_status'], 'reason': reason_text(r), 'summary': summary_text(r)}
             for r in rows[:PAGE_SIZE]]
    return {'items': items, 'nextCursor': items[-1]['id'] if len(rows) > PAGE_SIZE else None}


def api_incidents(db, since, until, target, now):
    """與區間重疊的事故（新到舊，最多 200 筆）：首次失敗早於迄，且未恢復或恢復不早於起；附寄信與 LINE 狀態（沒有 LINE 通知時為 None）、持續秒數。"""
    sql = ('SELECT * FROM incident WHERE first_fail_at < ? AND (recovered_at IS NULL OR recovered_at >= ?)'
           + (' AND target = ?' if target else '') + ' ORDER BY id DESC LIMIT ?')
    args = [until, since] + ([target] if target else []) + [MAX_INCIDENTS]
    items = []
    for i in db.execute(sql, args).fetchall():
        sent = {(n['channel'], n['kind']): n
                for n in db.execute('SELECT * FROM notification WHERE incident_id=?', (i['id'],))}
        line = {kind: mail_text(n) for (ch, kind), n in sent.items() if ch == 'line'}
        end = parse_iso(i['recovered_at']).timestamp() if i['recovered_at'] else now
        items.append({'id': i['id'], 'target': i['target'], 'label': LABELS.get(i['target'], i['target']),
                      'firstFailAt': i['first_fail_at'], 'confirmedAt': i['confirmed_at'],
                      'recoveredAt': i['recovered_at'], 'lastError': i['last_error'],
                      'durationSec': int(end - parse_iso(i['first_fail_at']).timestamp()),
                      'downMail': mail_text(sent.get(('mail', 'down'))), 'upMail': mail_text(sent.get(('mail', 'up'))),
                      'downLine': line.get('down'), 'upLine': line.get('up')})
    return {'items': items, 'truncated': len(items) == MAX_INCIDENTS}


def handle_api(name, q, store, cfg, now):
    """API 名稱＋查詢參數 → dict；未知名稱回 None，參數錯誤拋 BadRequest。"""
    db = store.read()
    if name == 'overview':
        return api_overview(db, cfg, now)
    if name not in ('summary', 'history', 'results', 'incidents'):
        return None
    since, until, since_ts, until_ts = parse_range(q, cfg.retention_days)
    if name == 'summary':
        return api_summary(db, since, until)
    if name == 'history':
        # 每桶不短於最長的檢查週期，避免出現空桶使線斷開
        return api_history(db, since, until, since_ts, until_ts, max(cfg.interval(t) for t in TARGETS))
    if name == 'incidents':
        return api_incidents(db, since, until, parse_target(q), now)
    try:
        cursor = int(q['cursor']) if q.get('cursor') else None
    except ValueError:
        raise BadRequest('cursor 須為整數') from None
    return api_results(db, since, until, parse_target(q), q.get('outcome', ''), cursor)


def make_server(store, cfg, port):
    """建立 ThreadingHTTPServer：GET / 與 Chart.js 回靜態檔、/api/<名稱> 回 JSON，其餘 404。"""
    static = {path: ((STATIC_DIR / name).read_bytes(), ctype) for path, (name, ctype) in STATIC_FILES.items()}

    class Handler(BaseHTTPRequestHandler):
        def do_GET(self):
            u = urlsplit(self.path)
            if u.path in static:
                self._send(200, *static[u.path])
                return
            if not u.path.startswith('/api/'):
                self.send_error(404)
                return
            q = {k: v[0] for k, v in parse_qs(u.query).items()}
            try:
                data = handle_api(u.path[5:], q, store, cfg, time.time())
                status = 200 if data is not None else 404
                data = data if data is not None else {'error': 'not-found'}
            except BadRequest as e:
                status, data = 400, {'error': 'bad-request', 'detail': str(e)}
            except Exception as e:  # noqa: BLE001
                print(f'[web] {u.path} 失敗：{type(e).__name__}: {e}', flush=True)
                status, data = 500, {'error': 'internal'}
            self._send(status, json.dumps(data, ensure_ascii=False).encode(), 'application/json; charset=utf-8')

        def _send(self, status, body, ctype):
            self.send_response(status)
            self.send_header('Content-Type', ctype)
            self.send_header('Cache-Control', 'no-store')
            self.send_header('Content-Length', str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def log_message(self, *args):
            pass  # 頁面定時自動更新，不記存取日誌

    return ThreadingHTTPServer(('0.0.0.0', port), Handler)
