#!/usr/bin/env python3
"""登入檢查：JSON POST 登入取 token，再帶 Bearer token GET 一個需登入的端點，輸出單一 JSON 結果。

monitor-agent 自訂 script；參數、輸出與代碼見 ../README.md〈隨附 script〉。特定應用的 URL、欄位與條件由項目 args 帶入，
帳密由環境變數 LOGIN_USER、LOGIN_PASSWORD 帶入；token 與帳密不寫入任何輸出。
"""
import argparse
import json
import os
import socket
import ssl
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request

MAX_BODY = 1024 * 1024
ACTUAL_MAX = 64


class Fail(Exception):
    """檢查不通過：stage 為 login 或 check，code 為 README 代碼表之一。"""

    def __init__(self, stage, code, actual=None):
        super().__init__(code)
        self.stage, self.code, self.actual = stage, code, actual


class NoRedirect(urllib.request.HTTPRedirectHandler):
    """不跟隨導向：3xx 直接成為 HTTPError。"""

    def redirect_request(self, *args, **kwargs):
        return None


def parse_args(argv):
    """解析 args；錯誤時 argparse 印到 stderr 並 exit 2。"""
    p = argparse.ArgumentParser(prog='http-login-check.py')
    p.add_argument('--login-url', required=True)
    p.add_argument('--token', required=True)
    p.add_argument('--check-url', required=True)
    p.add_argument('--expect', action='append', default=[])
    p.add_argument('--check-expect', action='append', default=[])
    p.add_argument('--check-object', action='append', default=[])
    p.add_argument('--user-field', default='username')
    p.add_argument('--password-field', default='password')
    p.add_argument('--insecure', action='store_true')
    p.add_argument('--ca-file')
    a = p.parse_args(argv)
    if a.insecure and a.ca_file:
        p.error('--insecure 與 --ca-file 不可併用')
    for ptr in [a.token] + a.check_object:
        check_pointer(p, ptr)
    a.expect = [split_expect(p, e) for e in a.expect]
    a.check_expect = [split_expect(p, e) for e in a.check_expect]
    return a


def check_pointer(p, ptr):
    """JSON Pointer 須為空字串或以 / 開頭（RFC 6901）。"""
    if ptr and not ptr.startswith('/'):
        p.error(f'JSON Pointer 須以 / 開頭：{ptr}')


def split_expect(p, s):
    """<Pointer>=<值> → (pointer, value)；以第一個 = 切開。"""
    ptr, sep, val = s.partition('=')
    if not sep:
        p.error(f'條件須為 <Pointer>=<值>：{s}')
    check_pointer(p, ptr)
    return ptr, val


def resolve(doc, ptr):
    """依 RFC 6901 取值；不存在時拋 KeyError。"""
    if ptr == '':
        return doc
    for raw in ptr[1:].split('/'):
        key = raw.replace('~1', '/').replace('~0', '~')
        if isinstance(doc, dict) and key in doc:
            doc = doc[key]
        elif isinstance(doc, list) and key.isdigit() and int(key) < len(doc) and (key == '0' or not key.startswith('0')):
            doc = doc[int(key)]
        else:
            raise KeyError(ptr)
    return doc


def short(v, secrets):
    """實際值摘要：字串原樣、其他型別以 JSON 表示，最多 ACTUAL_MAX 字元；含任一機密時回 None 不輸出。"""
    if any(x and x in t for t in strings(v) for x in secrets):
        return None
    s = v if isinstance(v, str) else json.dumps(v, ensure_ascii=False)
    return s[:ACTUAL_MAX]


def strings(v):
    """逐一產出值內所有字串（含物件鍵）；在序列化前比對，避免 JSON 跳脫讓機密比不到。"""
    if isinstance(v, str):
        yield v
    elif isinstance(v, dict):
        for k, x in v.items():
            yield k
            yield from strings(x)
    elif isinstance(v, list):
        for x in v:
            yield from strings(x)


def make_opener(a):
    """建立不跟隨導向的 opener；TLS 依 --insecure／--ca-file。"""
    ctx = ssl.create_default_context(cafile=a.ca_file)
    if a.insecure:
        ctx.check_hostname = False
        ctx.verify_mode = ssl.CERT_NONE
    return urllib.request.build_opener(NoRedirect, urllib.request.HTTPSHandler(context=ctx))


def fetch_json(opener, req, deadline, stage):
    """送出請求並解析 JSON；非 2xx、逾時、連線或 TLS 錯誤、非 JSON 都轉成 Fail。"""
    remain = deadline - time.monotonic()
    if remain <= 0:
        raise Fail(stage, 'TIMEOUT')
    box = {}

    def work():
        try:
            with opener.open(req, timeout=remain) as r:
                box['body'] = r.read(MAX_BODY + 1)
        except Exception as e:
            box['err'] = e

    # socket timeout 只限單次阻塞，慢速滴送仍可超過總期限；改以執行緒 join 限住整次請求
    t = threading.Thread(target=work, daemon=True)
    t.start()
    t.join(remain)
    if t.is_alive():
        raise Fail(stage, 'TIMEOUT')
    try:
        if 'err' in box:
            raise box['err']
        body = box['body']
    except urllib.error.HTTPError as e:
        raise Fail(stage, f'HTTP_{e.code}') from None
    except urllib.error.URLError as e:
        reason = e.reason
        if isinstance(reason, ssl.SSLError):
            raise Fail(stage, 'TLS') from None
        if isinstance(reason, (socket.timeout, TimeoutError)):
            raise Fail(stage, 'TIMEOUT') from None
        raise Fail(stage, 'CONNECT') from None
    except (socket.timeout, TimeoutError):
        raise Fail(stage, 'TIMEOUT') from None
    except ssl.SSLError:
        raise Fail(stage, 'TLS') from None
    except OSError:
        raise Fail(stage, 'CONNECT') from None
    if len(body) > MAX_BODY:
        raise Fail(stage, 'BAD_JSON')
    try:
        return json.loads(body)
    except ValueError:
        raise Fail(stage, 'BAD_JSON') from None


def expect_all(doc, conds, stage, secrets):
    """每個條件：該位置須為字串且等於預期值；不符時 actual 遮掉含機密（token、帳密）的值。"""
    for ptr, want in conds:
        try:
            got = resolve(doc, ptr)
        except KeyError:
            raise Fail(stage, f'EXPECT:{ptr}') from None
        if got != want:
            raise Fail(stage, f'EXPECT:{ptr}', short(got, secrets))


def run(a, user, password, timeout_s):
    """登入 → 取 token → 檢查端點；通過回 None，不通過拋 Fail。"""
    deadline = time.monotonic() + timeout_s
    opener = make_opener(a)

    # 登入：POST JSON，取回應中的 token
    body = json.dumps({a.user_field: user, a.password_field: password}).encode()
    req = urllib.request.Request(a.login_url, data=body, method='POST',
                                 headers={'Content-Type': 'application/json', 'Accept': 'application/json'})
    doc = fetch_json(opener, req, deadline, 'login')
    try:
        token = resolve(doc, a.token)
    except KeyError:
        token = None
    secrets = [user, password] + ([token] if isinstance(token, str) else [])
    expect_all(doc, a.expect, 'login', secrets)
    if not isinstance(token, str) or not token:
        raise Fail('login', 'NO_TOKEN')

    # 檢查端點：帶 token GET，比對條件與物件位置
    url = a.check_url.replace('{user}', urllib.parse.quote(user, safe=''))
    req = urllib.request.Request(url, headers={'Authorization': f'Bearer {token}', 'Accept': 'application/json'})
    doc = fetch_json(opener, req, deadline, 'check')
    expect_all(doc, a.check_expect, 'check', secrets)
    for ptr in a.check_object:
        try:
            ok = isinstance(resolve(doc, ptr), dict)
        except KeyError:
            ok = False
        if not ok:
            raise Fail('check', f'NOT_OBJECT:{ptr}')


def main(argv=None, env=None):
    """入口：回傳 exit code；結果 JSON 印到 stdout。"""
    env = os.environ if env is None else env
    a = parse_args(sys.argv[1:] if argv is None else argv)
    user, password = env.get('LOGIN_USER', '').strip('\r\n'), env.get('LOGIN_PASSWORD', '').strip('\r\n')
    if not user or not password:
        print('缺環境變數 LOGIN_USER 或 LOGIN_PASSWORD', file=sys.stderr)
        return 2
    try:
        timeout_s = int(env.get('MONITOR_AGENT_TIMEOUT_MS', '10000')) / 1000 * 0.9
    except ValueError:
        timeout_s = 9.0
    try:
        run(a, user, password, timeout_s)
        out = {'ok': True}
    except Fail as f:
        out = {'ok': False, 'stage': f.stage, 'code': f.code}
        if f.actual is not None:
            out['actual'] = f.actual
    print(json.dumps(out, ensure_ascii=False, separators=(',', ':')))
    return 0


if __name__ == '__main__':
    sys.exit(main())
