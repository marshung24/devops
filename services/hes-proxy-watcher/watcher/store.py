"""SQLite 紀錄：檢查結果、對象狀態、事故與通知。
寫入集中在一條連線＋一把鎖；讀取各執行緒各自連線（WAL）。事故與通知狀態只由 record() 寫入。"""
import json
import sqlite3
import threading
import time
from datetime import datetime, timedelta, timezone

from .config import TARGETS

SCHEMA = """
CREATE TABLE IF NOT EXISTS probe_result (
  id INTEGER PRIMARY KEY, target TEXT NOT NULL, started_at TEXT NOT NULL, duration_ms INTEGER NOT NULL,
  ok INTEGER NOT NULL, http_status INTEGER, stage TEXT, error_code TEXT, summary TEXT);
CREATE INDEX IF NOT EXISTS probe_result_target ON probe_result(target, started_at);
CREATE TABLE IF NOT EXISTS target_state (
  target TEXT PRIMARY KEY, fail_streak INTEGER NOT NULL DEFAULT 0, ok_streak INTEGER NOT NULL DEFAULT 0,
  first_fail_at TEXT, open_incident_id INTEGER);
CREATE TABLE IF NOT EXISTS incident (
  id INTEGER PRIMARY KEY, target TEXT NOT NULL, first_fail_at TEXT NOT NULL, confirmed_at TEXT NOT NULL,
  recovered_at TEXT, last_error TEXT);
CREATE TABLE IF NOT EXISTS notification (
  id INTEGER PRIMARY KEY, incident_id INTEGER NOT NULL, kind TEXT NOT NULL, status TEXT NOT NULL,
  attempts INTEGER NOT NULL DEFAULT 0, last_error TEXT, created_at TEXT NOT NULL, sent_at TEXT,
  channel TEXT NOT NULL DEFAULT 'mail', next_at TEXT);
CREATE INDEX IF NOT EXISTS notification_status ON notification(status);
"""


def iso_now():
    """目前 UTC 時間，格式同 probes.utc_iso。"""
    return datetime.now(timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')


class Store:
    """資料庫存取。用法：s = Store(path, 5, 2)；排程呼叫 record()，網頁與寄送以 read() 取各自執行緒的連線。
    fail_confirm／ok_confirm：開事故／結束事故所需的連續失敗／成功次數；channels：啟用的通知管道，每次事故狀態變更各排一則。"""

    def __init__(self, path, fail_confirm, ok_confirm, channels=('mail',)):
        self.path = path
        self.fail_confirm, self.ok_confirm = fail_confirm, ok_confirm
        self.channels = channels
        self.lock = threading.Lock()
        self.local = threading.local()
        self.w = self._connect()
        self.w.execute('PRAGMA journal_mode=WAL')
        with self.lock, self.w:
            self.w.executescript(SCHEMA)
            # 舊資料庫補欄位：沒有 channel 的舊列即為 mail，next_at 空值即可立即寄送
            have = {r['name'] for r in self.w.execute('PRAGMA table_info(notification)')}
            for name, ddl in (('channel', "TEXT NOT NULL DEFAULT 'mail'"), ('next_at', 'TEXT')):
                if name not in have:
                    self.w.execute(f'ALTER TABLE notification ADD COLUMN {name} {ddl}')
            # 已停用管道的待送通知就地結案，再啟用時不補送舊訊息
            self.w.execute("UPDATE notification SET status='failed', last_error='管道已停用' WHERE status='pending'"
                           f" AND channel NOT IN ({','.join('?' * len(channels))})", channels)
            self.w.executemany('INSERT OR IGNORE INTO target_state(target) VALUES (?)', [(t,) for t in TARGETS])

    def _connect(self):
        c = sqlite3.connect(self.path, check_same_thread=False, timeout=30)
        c.row_factory = sqlite3.Row
        return c

    def read(self):
        """本執行緒的唯讀用連線。"""
        c = getattr(self.local, 'conn', None)
        if c is None:
            c = self.local.conn = self._connect()
        return c

    # ---- 事故狀態機：寫結果、更新連續計數、開關事故、排通知，同一交易 ----

    def record(self, target, started_at, duration_ms, r):
        """寫入一筆檢查結果並推進事故狀態；回傳本次是否排入新通知（供喚醒寄信執行緒）。
        連續 fail_confirm 次失敗開事故＋故障通知；故障中連續 ok_confirm 次成功結束事故＋恢復通知；持續故障不再排通知。"""
        queued = False
        with self.lock, self.w as c:
            c.execute('INSERT INTO probe_result(target, started_at, duration_ms, ok, http_status, stage, error_code,'
                      ' summary) VALUES (?,?,?,?,?,?,?,?)',
                      (target, started_at, duration_ms, int(r.ok), r.http_status, r.stage, r.error_code,
                       None if r.summary is None else json.dumps(r.summary, ensure_ascii=False)))
            s = dict(c.execute('SELECT * FROM target_state WHERE target=?', (target,)).fetchone())
            inc = s['open_incident_id']
            if r.ok:
                s['fail_streak'] = 0
                s['ok_streak'] += 1
                if inc and s['ok_streak'] >= self.ok_confirm:
                    c.execute('UPDATE incident SET recovered_at=? WHERE id=?', (started_at, inc))
                    self._queue(c, inc, 'up', started_at)
                    s['open_incident_id'] = s['first_fail_at'] = None
                    queued = True
                elif not inc:
                    s['first_fail_at'] = None
            else:
                s['ok_streak'] = 0
                s['fail_streak'] += 1
                if s['fail_streak'] == 1 and not inc:
                    s['first_fail_at'] = started_at
                if not inc and s['fail_streak'] >= self.fail_confirm:
                    cur = c.execute('INSERT INTO incident(target, first_fail_at, confirmed_at, last_error)'
                                    ' VALUES (?,?,?,?)', (target, s['first_fail_at'], started_at, r.error_code))
                    s['open_incident_id'] = cur.lastrowid
                    self._queue(c, cur.lastrowid, 'down', started_at)
                    queued = True
                elif inc:
                    c.execute('UPDATE incident SET last_error=? WHERE id=?', (r.error_code, inc))
            c.execute('UPDATE target_state SET fail_streak=?, ok_streak=?, first_fail_at=?, open_incident_id=?'
                      ' WHERE target=?', (s['fail_streak'], s['ok_streak'], s['first_fail_at'],
                                          s['open_incident_id'], target))
        return queued

    def _queue(self, c, incident_id, kind, at):
        """每個啟用的管道各排一則待送通知。"""
        c.executemany("INSERT INTO notification(incident_id, kind, status, created_at, channel)"
                      " VALUES (?,?, 'pending', ?,?)", [(incident_id, kind, at, ch) for ch in self.channels])

    # ---- 寄送執行緒只改通知的寄送欄位 ----

    def pending_notifications(self, channel='mail'):
        """該管道已到重送時間的待送通知（依 id），附事故欄位。"""
        return self.read().execute(
            "SELECT n.*, i.target, i.first_fail_at, i.confirmed_at, i.recovered_at, i.last_error AS incident_error"
            " FROM notification n JOIN incident i ON i.id = n.incident_id"
            " WHERE n.status='pending' AND n.channel=? AND (n.next_at IS NULL OR n.next_at <= ?) ORDER BY n.id",
            (channel, iso_now())).fetchall()

    def down_pending(self, incident_id, channel='mail'):
        """同事故、同管道的故障通知是否仍待送（恢復通知不得越過）。"""
        return self.read().execute("SELECT 1 FROM notification WHERE incident_id=? AND kind='down'"
                                   " AND status='pending' AND channel=?", (incident_id, channel)).fetchone() is not None

    def mark_sent(self, nid, at=None):
        with self.lock, self.w as c:
            c.execute("UPDATE notification SET status='sent', sent_at=? WHERE id=?", (at or iso_now(), nid))

    def mark_failed(self, nid, error, retry_min=None):
        """累計次數與最後錯誤，第 n 次失敗排在 retry_min[n-1] 分鐘後重送，用完結案為 failed；None 為下一輪即重送。"""
        with self.lock, self.w as c:
            n = c.execute('SELECT attempts FROM notification WHERE id=?', (nid,)).fetchone()['attempts'] + 1
            status, next_at = 'pending', None
            if retry_min is not None:
                if n > len(retry_min):
                    status = 'failed'
                else:
                    next_at = (datetime.now(timezone.utc) + timedelta(minutes=retry_min[n - 1])
                               ).strftime('%Y-%m-%dT%H:%M:%SZ')
            c.execute('UPDATE notification SET attempts=?, last_error=?, status=?, next_at=? WHERE id=?',
                      (n, error[:200], status, next_at, nid))

    # ---- 保留清理 ----

    def cleanup(self, retention_days, now=time.time):
        """刪除超過保留期的檢查結果，以及已結束超過保留期、且無待寄通知的事故與其通知。"""
        cutoff = (datetime.fromtimestamp(now(), timezone.utc) - timedelta(days=retention_days)
                  ).strftime('%Y-%m-%dT%H:%M:%SZ')
        old = ("SELECT id FROM incident WHERE recovered_at IS NOT NULL AND recovered_at < :cut AND NOT EXISTS"
               " (SELECT 1 FROM notification n WHERE n.incident_id = incident.id AND n.status='pending')")
        with self.lock, self.w as c:
            c.execute('DELETE FROM probe_result WHERE started_at < :cut', {'cut': cutoff})
            c.execute(f'DELETE FROM notification WHERE incident_id IN ({old})', {'cut': cutoff})
            c.execute(f'DELETE FROM incident WHERE id IN ({old})', {'cut': cutoff})
