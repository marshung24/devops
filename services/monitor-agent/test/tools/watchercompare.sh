#!/bin/sh
# watcher 對照腳本：收集器 PULL 紀錄的各欄與 watcher probe_result 匯出依對照表配對並判一致。
# 在 E-BLD 執行，需 python3（標準函式庫）。項目 id 與欄位依 test/REALMACHINE.md〈watcher 同時段對照〉的主機設定：
#   wc.nifi（nifi.pg_status）、wc.nifi.content.<n>、wc.nifi.flowfile（nifi.repo_usage）
#   wc.be（http.response，json_fields rc、ver、build）、wc.fe（http.response，keyword）、wc.login（script）
#
# 用法：watchercompare.sh <收集器 out.jsonl> <watcher 匯出 jsonl>
#   watcher 匯出每行一筆 probe_result：{"target","started_at","duration_ms","ok","http_status","stage","error_code","summary"}
#   WC_VERBOSE=1 時不一致列附兩端值（預設不印值，避免應用值進入輸出檔）
# exit：0 全數一致且配對數足夠；1 有不一致或缺項目；2 無不一致但配對數不足（延長取樣後重跑）；3 用法或輸入錯誤。
set -eu
[ $# -eq 2 ] && [ -r "$1" ] && [ -r "$2" ] || { echo "用法：watchercompare.sh <out.jsonl> <watcher.jsonl>" >&2; exit 3; }
exec python3 - "$1" "$2" <<'PY'
import json, os, sys
from datetime import datetime, timezone

PAIR_SEC = 150                 # 對照表：與 watcher 最近一筆相差 ≤ 150 秒
PCT_TOL = 0.5                  # 對照表：repository 用量差 ≤ 0.5 百分點（推演值）
MIN_PAIRS = {'wc.login': 8}    # 登入 ≥ 8 組，其餘 1 分鐘項目 ≥ 30 組
MIN_DEFAULT = 30
VERBOSE = os.environ.get('WC_VERBOSE') == '1'

def ts(s):
    """ISO 8601（Z 結尾，秒或毫秒精度）→ epoch 秒。"""
    return datetime.fromisoformat(s.replace('Z', '+00:00')).timestamp()

# ---- 讀入：收集器紀錄以資料身分去重；watcher 依 target 分組 ----
recs, seen = {}, set()
for line in open(sys.argv[1], encoding='utf-8'):
    o = json.loads(line)
    if o.get('kind') != 'record':
        continue
    r = o['record']
    if not r['item_id'].startswith('wc.') or (r['stream_epoch'], r['seq']) in seen:
        continue
    seen.add((r['stream_epoch'], r['seq']))
    recs.setdefault(r['item_id'], []).append(r)
wat = {}
for line in open(sys.argv[2], encoding='utf-8'):
    w = json.loads(line)
    w['t'] = ts(w['started_at'])
    w['summary'] = json.loads(w['summary']) if w.get('summary') else None
    wat.setdefault(w['target'], []).append(w)

def nearest(target, t):
    """target 中 started_at 最接近 t 且 ≤ PAIR_SEC 者，且 watcher 取得 HTTP 回應（http_status 非 null）；否則 None。"""
    best = min(wat.get(target, []), key=lambda w: abs(w['t'] - t), default=None)
    if best is None or abs(best['t'] - t) > PAIR_SEC or best['http_status'] is None:
        return None
    return best

# ---- watcher 端取值：回 (可比, 值)；不可比（該次結果不含此欄）回 (False, None) ----
def w_rc(w):
    if w['ok'] or w['error_code'] == 'NO_VERSION':
        return True, 'SUCCESS'
    if (w['error_code'] or '').startswith('RC_'):
        return True, w['error_code'][3:]
    return False, None

def w_summary(key):
    return lambda w: (True, w['summary'][key]) if w['summary'] and key in w['summary'] else (False, None)

def w_ok_only(key):
    return lambda w: (True, w['summary'].get(key)) if w['ok'] and w['summary'] else (False, None)

def w_marker(w):
    if w['ok']:
        return True, True
    return (True, False) if w['error_code'] == 'NO_MARKER' else (False, None)

# 收集器端：欄位 success 即取得該值；值依型別轉成可與 watcher 比的形式
def c_num(v): return float(v)
def c_text(v): return v
def c_json(v): return json.loads(v)
def c_bool(v): return v == 'true'

def field(r, f):
    """紀錄 r 的欄位 f 為 success 時回其值字串，否則 None（含整筆失敗、values 為 null）。"""
    x = (r.get('values') or {}).get(f)
    return x['value'] if x and x['status'] == 'success' else None

# 單一欄位對照：鍵 → (項目 id, 欄位, watcher target, 收集器取值, watcher 取值, 比較)
eq = lambda a, b: a == b
SIMPLE = {
    'wc.nifi.stopped_count': ('wc.nifi', 'stopped_count', 'nifi', c_num, w_summary('stopped'), eq),
    'wc.nifi.invalid_count': ('wc.nifi', 'invalid_count', 'nifi', c_num, w_summary('invalid'), eq),
    'wc.be.status_code': ('wc.be', 'status_code', 'backend', c_num, lambda w: (True, w['http_status']), eq),
    'wc.be.rc': ('wc.be', 'rc', 'backend', c_text, w_rc, eq),
    'wc.be.ver': ('wc.be', 'ver', 'backend', c_text, w_ok_only('appVersion'), eq),
    'wc.be.build': ('wc.be', 'build', 'backend', c_json, w_ok_only('buildtime'), eq),
    'wc.fe.status_code': ('wc.fe', 'status_code', 'frontend', c_num, lambda w: (True, w['http_status']), eq),
    'wc.fe.body_contains': ('wc.fe', 'body_contains', 'frontend', c_bool, w_marker, eq),
}

result = {}   # 項目 → [配對數, 不一致數, 未配對數]
fails = []

def judge(item, r_time, target, cval, wget, cmp):
    st = result.setdefault(item, [0, 0, 0])
    w = nearest(target, r_time)
    if w is None:
        st[2] += 1
        return
    ok, wval = wget(w)
    if not ok:
        st[2] += 1
        return
    st[0] += 1
    if not cmp(cval, wval):
        st[1] += 1
        fails.append(f'MISMATCH {item} observed={datetime.fromtimestamp(r_time, timezone.utc):%Y-%m-%dT%H:%M:%SZ} watcher={w["started_at"]}' +
                     (f' collector={cval!r} watcher={wval!r}' if VERBOSE else ''))

for key, (item, f, target, cget, wget, cmp) in SIMPLE.items():
    for r in recs.get(item, []):
        v = field(r, f)
        if v is not None:
            judge(key, ts(r['observed_at']), target, cget(v), wget, cmp)
        else:
            result.setdefault(key, [0, 0, 0])[2] += 1

# 每輪一次 GET：後端、前端各只有一個項目，且同一格點只有一筆紀錄
dup = sorted({f"{i}@{r['slot_at']}" for i in ('wc.be', 'wc.fe') for r in recs.get(i, [])
              if sum(x['slot_at'] == r['slot_at'] for x in recs[i]) > 1})
http_items = sorted({i for i in recs if i.startswith(('wc.be', 'wc.fe'))} - {'wc.be', 'wc.fe'})

# repository 用量：同一格點的 used_bytes、total_bytes 組成 %，content 取各份最大，與 watcher 的 content_pct、flowfile_pct 比
def repo_pct(prefix):
    """prefix 開頭各項目的 used/total 依 slot_at 合併 → {slot_at: (observed 秒, 最大 %)}；有任一份缺值的格點不列。"""
    parts = sorted(i for i in recs if i.startswith(prefix))
    slots = {}
    for p in parts:
        for r in recs[p]:
            used, total = field(r, 'used_bytes'), field(r, 'total_bytes')
            if used is not None and total is not None and float(total) > 0:
                slots.setdefault(r['slot_at'], {})[p] = (ts(r['observed_at']), float(used) / float(total) * 100)
    out = {}
    for slot, v in slots.items():
        if parts and len(v) == len(parts):
            out[slot] = (max(t for t, _ in v.values()), max(pct for _, pct in v.values()))
    return parts, out

for name, prefix, key in (('wc.nifi.content', 'wc.nifi.content.', 'content_pct'),
                          ('wc.nifi.flowfile', 'wc.nifi.flowfile', 'flowfile_pct')):
    parts, slots = repo_pct(prefix)
    result.setdefault(name, [0, 0, 0])
    for slot, (t, pct) in sorted(slots.items()):
        judge(name, t, 'nifi', pct, w_summary(key), lambda a, b: abs(a - b) <= PCT_TOL)

# 登入：收集器 script 的 ok 與 watcher ok；收集器端連線層失敗（無 HTTP 回應）不比
NO_RESP = ('TIMEOUT', 'CONNECT', 'TLS')
for r in recs.get('wc.login', []):
    s = field(r, 'value')
    if s is None:
        result.setdefault('wc.login', [0, 0, 0])[2] += 1
        continue
    v = json.loads(s)
    if not v.get('ok') and v.get('code') in NO_RESP:
        result.setdefault('wc.login', [0, 0, 0])[2] += 1
        continue
    judge('wc.login', ts(r['observed_at']), 'login', bool(v.get('ok')), lambda w: (True, bool(w['ok'])), eq)

# ---- 輸出與判定 ----
expect = list(SIMPLE) + ['wc.nifi.content', 'wc.nifi.flowfile', 'wc.login']
short, missing = [], []
for key in expect:
    p, m, u = result.get(key, [0, 0, 0])
    need = MIN_PAIRS.get(key, MIN_DEFAULT)
    print(f'{"PASS" if m == 0 and p >= need else "FAIL" if m else "SHORT"} {key} pairs={p} mismatch={m} unpaired={u} need={need}')
    item = SIMPLE[key][0] if key in SIMPLE else key
    if item not in ('wc.nifi.content', 'wc.nifi.flowfile') and item not in recs:
        missing.append(item)
    elif p < need:
        short.append(key)
if not any(i.startswith('wc.nifi.content.') for i in recs):
    missing.append('wc.nifi.content.<n>')
for f in fails:
    print(f)
print(f'{"FAIL" if dup or http_items else "PASS"} 每輪一次 GET：重複格點={" ".join(dup) or "無"} 多餘 HTTP 項目={" ".join(http_items) or "無"}')
print('----')
if missing:
    print('NOTE 缺項目紀錄：' + ' '.join(sorted(set(missing))))
if fails or missing or dup or http_items:
    print('RESULT FAIL'); sys.exit(1)
if short:
    print('RESULT SHORT 配對數不足：' + ' '.join(short)); sys.exit(2)
print('RESULT PASS')
PY
