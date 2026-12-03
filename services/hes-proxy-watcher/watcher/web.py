"""唯讀狀態網頁：伺服器端產生 HTML＋內嵌 SVG，只讀資料庫；存取保護由 traefik（Basic Auth＋ClientIP）負責。"""
import json
import time
from html import escape
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlsplit

from .config import INTERVALS, TARGETS
from .notifier import LABELS, duration_text, local_time, parse_iso
from .probes import DISK_THRESHOLD_REASON

RANGES = {'24h': 86400, '7d': 7 * 86400}
BUCKETS = 288
# 共用入口判定的對象：走同一個公開入口 nginx
ENTRY_TARGETS = ('backend', 'frontend', 'login')
COLORS = {'正常': '#2e7d32', '待確認': '#f9a825', '故障': '#c62828', '未知': '#757575'}


# ---- 狀態判定：卡片狀態只由 target_state 與最新結果導出 ----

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
        return '—'
    if r['error_code'] == 'DISK_THRESHOLD':
        return DISK_THRESHOLD_REASON
    return ':'.join(x for x in (r['stage'], r['error_code']) if x)


def summary_text(r):
    """摘要（版本、計數、用量）轉成一行文字。"""
    if r is None or not r['summary']:
        return ''
    return ', '.join(f'{k}={v}' for k, v in json.loads(r['summary']).items())


# ---- 頁面 ----

def svg_history(rows, since, span):
    """單一對象的成敗時間軸（色塊）與耗時折線（0～10 秒固定刻度）；rows 依時間排序。"""
    width = BUCKETS * 3
    step = span / BUCKETS
    buckets = [[] for _ in range(BUCKETS)]
    for r in rows:
        i = int((parse_iso(r['started_at']).timestamp() - since) // step)
        if 0 <= i < BUCKETS:
            buckets[i].append(r)
    rects, points = [], []
    for i, b in enumerate(buckets):
        if not b:
            continue
        color = '#2e7d32' if all(r['ok'] for r in b) else '#c62828'
        rects.append(f'<rect x="{i * 3}" y="0" width="3" height="16" fill="{color}"/>')
        avg = sum(r['duration_ms'] for r in b) / len(b)
        points.append(f'{i * 3 + 1.5},{40 - min(avg, 10000) / 10000 * 38:.1f}')
    return (f'<svg width="{width}" height="16" class="tl">{"".join(rects)}</svg>'
            f'<svg width="{width}" height="40" class="dur"><polyline fill="none" stroke="#1565c0" '
            f'stroke-width="1" points="{" ".join(points)}"/></svg>')


def mail_text(n):
    """通知列 → 寄送狀態文字；未寄出時帶嘗試次數與最後錯誤。"""
    if n is None:
        return '—'
    if n['status'] == 'sent':
        return f'已寄出 {local_time(n["sent_at"])}'
    err = f'；最後錯誤：{n["last_error"]}' if n['last_error'] else ''
    return f'未寄出（嘗試 {n["attempts"]} 次{err}）'


def render(store, cfg, range_key, now=None):
    """組出整頁 HTML。range_key 不在 RANGES 時用 24h。"""
    now = now or time.time()
    range_key = range_key if range_key in RANGES else '24h'
    span = RANGES[range_key]
    since = now - span
    since_iso = time.strftime('%Y-%m-%dT%H:%M:%SZ', time.gmtime(since))
    db = store.read()
    latest = {t: db.execute('SELECT * FROM probe_result WHERE target=? ORDER BY started_at DESC, id DESC LIMIT 1',
                            (t,)).fetchone() for t in TARGETS}
    states = {r['target']: r for r in db.execute('SELECT * FROM target_state')}
    has_data = any(latest.values())

    out = ['<!DOCTYPE html><html lang="zh-Hant"><head><meta charset="utf-8">',
           '<meta http-equiv="refresh" content="30"><title>hes-proxy-watcher</title><style>',
           'body{font-family:sans-serif;margin:1.5em;color:#222}.cards{display:flex;gap:1em;flex-wrap:wrap}',
           '.card{border:1px solid #ccc;border-radius:6px;padding:.8em;min-width:14em}',
           '.st{font-weight:bold;color:#fff;padding:.1em .5em;border-radius:4px}.hint{background:#fff3e0;',
           'border:1px solid #fb8c00;padding:.6em;margin:1em 0}table{border-collapse:collapse}',
           'td,th{border:1px solid #ddd;padding:.3em .6em;text-align:left;font-size:.9em}svg{display:block}',
           '.small{color:#666;font-size:.85em}</style></head><body><h1>hes-proxy-watcher</h1>',
           f'<p class="small">顯示時間為台北時間；頁面每 30 秒自動更新。現在：{local_time(time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(now)))}</p>']
    if shared_entry_hint(latest, cfg):
        out.append('<div class="hint">疑似共用入口或路徑故障：後端、前端、登入中有兩項以上經同一入口失敗。</div>')

    out.append('<div class="cards">')
    for t in TARGETS:
        r = latest[t]
        st = card_status(r, states[t], INTERVALS[t], now)
        dur = f'{r["duration_ms"]} ms' if r else '—'
        out.append(f'<div class="card"><h3>{escape(LABELS[t])}</h3>'
                   f'<p><span class="st" style="background:{COLORS[st]}">{st}</span></p>'
                   f'<p>最後檢查：{local_time(r["started_at"]) if r else "—"}</p>'
                   f'<p>耗時：{dur}</p>'
                   f'<p>原因：{escape(reason_text(r))}</p>'
                   f'<p class="small">{escape(summary_text(r))}</p></div>')
    out.append('</div>')

    other = '7d' if range_key == '24h' else '24h'
    out.append(f'<h2>歷史（{"近 24 小時" if range_key == "24h" else "近 7 天"}）'
               f' <a class="small" href="?range={other}">切換{"7 天" if other == "7d" else "24 小時"}</a></h2>')
    if not has_data:
        out.append('<p>尚無資料</p>')
    else:
        out.append('<p class="small">色塊：綠＝全部成功、紅＝有失敗；藍線：平均耗時（0～10 秒）。</p>')
        for t in TARGETS:
            rows = db.execute('SELECT started_at, ok, duration_ms FROM probe_result WHERE target=? AND started_at>=?'
                              ' ORDER BY started_at', (t, since_iso)).fetchall()
            out.append(f'<h4>{escape(LABELS[t])}</h4>{svg_history(rows, since, span)}')

    out.append('<h2>事故</h2>')
    incidents = db.execute('SELECT * FROM incident ORDER BY id DESC LIMIT 50').fetchall()
    if not incidents:
        out.append('<p>尚無資料</p>')
    else:
        out.append('<table><tr><th>ID</th><th>對象</th><th>開始</th><th>持續</th><th>恢復</th><th>最後錯誤</th>'
                   '<th>故障信</th><th>恢復信</th></tr>')
        for i in incidents:
            mails = {n['kind']: n for n in db.execute('SELECT * FROM notification WHERE incident_id=?', (i['id'],))}
            end = parse_iso(i['recovered_at']).timestamp() if i['recovered_at'] else now
            lasted = duration_text(end - parse_iso(i['first_fail_at']).timestamp())
            out.append(f'<tr><td>{i["id"]}</td><td>{escape(LABELS.get(i["target"], i["target"]))}</td>'
                       f'<td>{local_time(i["first_fail_at"])}</td><td>{lasted}{"" if i["recovered_at"] else "（持續中）"}</td>'
                       f'<td>{local_time(i["recovered_at"])}</td><td>{escape(i["last_error"] or "—")}</td>'
                       f'<td>{escape(mail_text(mails.get("down")))}</td><td>{escape(mail_text(mails.get("up")))}</td></tr>')
        out.append('</table>')
    out.append('</body></html>')
    return ''.join(out)


def make_server(store, cfg, port):
    """建立 ThreadingHTTPServer：GET / 回狀態頁（?range=7d 切 7 天），其餘路徑 404。"""

    class Handler(BaseHTTPRequestHandler):
        def do_GET(self):
            u = urlsplit(self.path)
            if u.path != '/':
                self.send_error(404)
                return
            try:
                body = render(store, cfg, parse_qs(u.query).get('range', [''])[0]).encode()
            except Exception as e:  # noqa: BLE001
                print(f'[web] 產生頁面失敗：{type(e).__name__}: {e}', flush=True)
                self.send_error(500)
                return
            self.send_response(200)
            self.send_header('Content-Type', 'text/html; charset=utf-8')
            self.send_header('Cache-Control', 'no-store')
            self.send_header('Content-Length', str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def log_message(self, *args):
            pass  # 每 30 秒自動更新，不記存取日誌

    return ThreadingHTTPServer(('0.0.0.0', port), Handler)
