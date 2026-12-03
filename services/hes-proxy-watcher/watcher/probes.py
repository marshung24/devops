"""檢查程式與排程：每個檢查只回傳 Result，不碰事故狀態；只用 GET 與登入，不送業務請求。"""
import http.client
import json
import socket
import ssl
import threading
import time
from dataclasses import dataclass, field
from datetime import datetime, timezone
from urllib.parse import urlsplit

from .config import TIMEOUT, USER_AGENT

MAX_BODY = 1024 * 1024
DISK_THRESHOLD_REASON = '磁碟門檻超標（背壓風險）'


@dataclass
class Result:
    """一次檢查的結果；summary 只放版本、計數、用量，error_code 只放短碼。"""
    ok: bool
    stage: str = None
    error_code: str = None
    http_status: int = None
    summary: dict = field(default=None)


class ProbeFail(Exception):
    """檢查中途判失敗；由各 probe 轉成 Result。"""

    def __init__(self, stage, code, status=None):
        super().__init__(code)
        self.result = Result(False, stage, short(code), status)


def short(text, limit=200):
    """錯誤碼與短訊息上限 200 字。"""
    text = str(text)
    return text if len(text) <= limit else text[:limit]


def utc_iso(ts):
    """epoch 秒 → UTC ISO 8601（秒精度、Z 結尾），字串排序即時間排序。"""
    return datetime.fromtimestamp(ts, timezone.utc).strftime('%Y-%m-%dT%H:%M:%SZ')


# ---- 共用 HTTP：整次呼叫（連線、標頭、本文）10 秒期限、不跟隨導向，回應最多讀 1 MiB；非 2xx 也回傳狀態碼 ----

def make_fetch(tls_verify):
    """回傳 fetch(method, url, stage, body=None, headers=None) → (status, bytes)；連線層錯誤拋 ProbeFail。"""
    ctx = ssl.create_default_context() if tls_verify else ssl._create_unverified_context()

    def fetch(method, url, stage, body=None, headers=None):
        u = urlsplit(url)
        if u.scheme == 'https':
            conn = http.client.HTTPSConnection(u.hostname, u.port, timeout=TIMEOUT, context=ctx)
        else:
            conn = http.client.HTTPConnection(u.hostname, u.port, timeout=TIMEOUT)
        expired = threading.Event()
        held = []

        def expire():
            # 期限到即關閉 socket，讓卡在標頭或本文的讀取立即中斷；自留參照，因回應會關閉時 conn.sock 會被清空
            expired.set()
            for sk in held:
                try:
                    sk.shutdown(socket.SHUT_RDWR)
                except OSError:
                    pass

        deadline = time.monotonic() + TIMEOUT
        timer = threading.Timer(TIMEOUT, expire)
        timer.daemon = True
        timer.start()
        try:
            # 自行建連：TCP 受 TIMEOUT 限制，TLS 握手只給剩餘時間，且握手前先登記 socket 供期限中斷
            sock = socket.create_connection((u.hostname, u.port or (443 if u.scheme == 'https' else 80)), TIMEOUT)
            held.append(sock)
            remaining = deadline - time.monotonic()
            if expired.is_set() or remaining <= 0:
                raise TimeoutError
            if u.scheme == 'https':
                sock.settimeout(remaining)
                sock = ctx.wrap_socket(sock, server_hostname=u.hostname)
                held.append(sock)
                sock.settimeout(TIMEOUT)
            conn.sock = sock
            path = (u.path or '/') + (f'?{u.query}' if u.query else '')
            conn.request(method, path, body=body, headers={'User-Agent': USER_AGENT, **(headers or {})})
            r = conn.getresponse()
            data = r.read(MAX_BODY)
            if expired.is_set():
                raise TimeoutError
            return r.status, data
        except ssl.SSLCertVerificationError:
            raise ProbeFail(stage, 'TLS_VERIFY') from None
        except (socket.timeout, TimeoutError):
            raise ProbeFail(stage, 'TIMEOUT') from None
        except (OSError, http.client.HTTPException):
            raise ProbeFail(stage, 'TIMEOUT' if expired.is_set() else 'CONNECT') from None
        finally:
            timer.cancel()
            conn.close()
    return fetch


def parse_json(status, raw, stage):
    """HTTP 200 且可解析才回傳物件，否則拋 HTTP_<status>／BAD_JSON。"""
    if status != 200:
        raise ProbeFail(stage, f'HTTP_{status}', status)
    try:
        return json.loads(raw)
    except ValueError:
        raise ProbeFail(stage, 'BAD_JSON', status) from None


# ---- 各對象檢查：輸入設定與 fetch，輸出 Result ----

def probe_nifi(cfg, fetch):
    """PG 停止／無效計數不超過容許值，且 content、flowfile repository 用量不超過門檻才成功。"""
    try:
        pg = parse_json(*fetch('GET', f'{cfg.nifi_api}/process-groups/{cfg.nifi_pg_id}', 'pg'), 'pg')
        counts = {}
        for key in ('stoppedCount', 'invalidCount'):
            v = pg.get(key) if isinstance(pg, dict) else None
            # 缺欄位或非非負整數一律失敗，不當 0
            if type(v) is not int or v < 0:
                return Result(False, 'pg', f'FIELD_MISSING:{key}', 200)
            counts[key] = v
        summary = {'stopped': counts['stoppedCount'], 'invalid': counts['invalidCount']}
        if summary['stopped'] > cfg.nifi_max_stopped or summary['invalid'] > cfg.nifi_max_invalid:
            return Result(False, 'pg', 'COUNT_EXCEEDED', 200, summary)

        sd = parse_json(*fetch('GET', f'{cfg.nifi_api}/system-diagnostics', 'disk'), 'disk')
        usage = disk_usage(sd)
        if usage is None:
            return Result(False, 'disk', 'DISK_DATA_MISSING', 200, summary)
        summary.update(usage)
        over = (usage['content_pct'] > cfg.nifi_content_max_pct
                or usage['flowfile_pct'] > cfg.nifi_flowfile_max_pct)
        if over:
            return Result(False, 'disk', 'DISK_THRESHOLD', 200, summary)
        return Result(True, http_status=200, summary=summary)
    except ProbeFail as e:
        return e.result


def disk_usage(sd):
    """system-diagnostics 回應 → {content_pct, flowfile_pct}（檔案系統用量 %，小數 1 位）；資料不全回 None。
    用量由位元組自算，不解析 NiFi 回傳的百分比字串；content 有多個 repository 時取最大值。"""
    try:
        snap = sd['systemDiagnostics']['aggregateSnapshot']
        content = snap['contentRepositoryStorageUsage']
        flowfile = snap['flowFileRepositoryStorageUsage']
        if not isinstance(content, list) or not content:
            return None
        pcts = [pct(u) for u in content]
        return {'content_pct': max(pcts), 'flowfile_pct': pct(flowfile)}
    except (KeyError, TypeError, ValueError):
        return None


def pct(u):
    """單一 repository 用量 %；缺欄位或 total<=0 拋 ValueError。"""
    used, total = u.get('usedSpaceBytes'), u.get('totalSpaceBytes')
    if type(used) is not int or type(total) is not int or total <= 0:
        raise ValueError
    return round(used / total * 100, 1)


def probe_backend(cfg, fetch):
    """版本端點 200、JSON、returnCode=SUCCESS 且 appVersion 非空才成功；摘要記版本。"""
    try:
        status, raw = fetch('GET', f'{cfg.backend_url}/api/app-version', 'backend')
        body = parse_json(status, raw, 'backend')
        rc = body.get('returnCode') if isinstance(body, dict) else None
        if rc != 'SUCCESS':
            return Result(False, 'backend', short(f'RC_{rc}'), status)
        data = body.get('data')
        ver = data.get('appVersion') if isinstance(data, dict) else None
        if not isinstance(ver, str) or not ver:
            return Result(False, 'backend', 'NO_VERSION', status)
        return Result(True, http_status=status, summary={'appVersion': ver, 'buildtime': data.get('buildtime')})
    except ProbeFail as e:
        return e.result


def probe_frontend(cfg, fetch):
    """首頁 200 且含 FRONTEND_MARKER 才成功；不驗證瀏覽器端 JS。"""
    try:
        status, raw = fetch('GET', f'{cfg.frontend_url}/', 'frontend')
        if status != 200:
            return Result(False, 'frontend', f'HTTP_{status}', status)
        if cfg.frontend_marker not in raw.decode('utf-8', 'replace'):
            return Result(False, 'frontend', 'NO_MARKER', status)
        return Result(True, http_status=status)
    except ProbeFail as e:
        return e.result


def probe_login(cfg, fetch):
    """登入（stage=login）後以 token 查本人權限（stage=authz），兩段都成功才成功；token 不寫入任何紀錄。
    副作用：每次登入在受測系統寫一筆 login history。"""
    try:
        body = json.dumps({'userid': cfg.login_userid, 'passwd': cfg.login_passwd}).encode()
        r = parse_json(*fetch('POST', f'{cfg.login_url}/api/login', 'login', body,
                              {'Content-Type': 'application/json'}), 'login')
        rc = r.get('returnCode') if isinstance(r, dict) else None
        if rc != 'SUCCESS':
            return Result(False, 'login', short(rc or 'NO_RETURN_CODE'), 200)
        token = r.get('accessToken')
        if not isinstance(token, str) or not token:
            return Result(False, 'login', 'NO_TOKEN', 200)

        status, raw = fetch('GET', f'{cfg.login_url}/api/account-authorization/{cfg.login_userid}', 'authz',
                            headers={'Authorization': f'Bearer {token}'})
        a = parse_json(status, raw, 'authz')
        rc = a.get('returnCode') if isinstance(a, dict) else None
        if rc != 'SUCCESS':
            return Result(False, 'authz', short(f'RC_{rc}'), status)
        if not isinstance(a.get('data'), dict):
            return Result(False, 'authz', 'BAD_DATA', status)
        return Result(True, http_status=status, summary={})
    except ProbeFail as e:
        return e.result


PROBES = {'nifi': probe_nifi, 'backend': probe_backend, 'frontend': probe_frontend, 'login': probe_login}


# ---- 排程 ----

def run_probe(probe, now=time.time):
    """執行一次檢查 → (started_at ISO, duration_ms, Result)；例外一律轉成失敗結果。"""
    started = now()
    try:
        r = probe()
    except Exception as e:  # noqa: BLE001 例外不得中斷排程執行緒
        r = Result(False, None, short(f'EXCEPTION:{type(e).__name__}'))
    return utc_iso(started), int((now() - started) * 1000), r


def schedule(target, interval, probe, record, now=time.time, sleep=time.sleep, running=lambda: True):
    """每個對象一條執行緒：上一輪沒跑完不開下一輪；落後時從現在重排，不補跑漏掉的輪次。
    record(target, started_at, duration_ms, Result) 例外只印出，不中斷排程。"""
    nxt = now()
    while running():
        started_at, duration_ms, r = run_probe(probe, now)
        try:
            record(target, started_at, duration_ms, r)
        except Exception as e:  # noqa: BLE001
            print(f'[{target}] 寫入結果失敗：{type(e).__name__}', flush=True)
        nxt = max(nxt + interval, now())
        sleep(max(0, nxt - now()))
