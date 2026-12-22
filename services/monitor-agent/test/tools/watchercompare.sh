#!/bin/sh
# T02-TH03 watcher 對照腳本（T02-TC03）：收集器 PULL 紀錄與 watcher probe_result 匯出依 D02-DAT02 配對並判一致。
# 在 E-BLD 執行，需 python3（標準函式庫）。項目 id 依 test/REALMACHINE.md〈T02-TC03〉產生的主機設定：
#   tc03.nifi.stopped、tc03.nifi.invalid、tc03.nifi.content.<n>.used／.total、tc03.nifi.flowfile.used／.total
#   tc03.be.status、tc03.be.rc、tc03.be.ver、tc03.be.build、tc03.fe.status、tc03.fe.marker、tc03.login
#
# 用法：watchercompare.sh <收集器 out.jsonl> <watcher 匯出 jsonl>
#   watcher 匯出每行一筆 probe_result：{"target","started_at","duration_ms","ok","http_status","stage","error_code","summary"}
#   WC_VERBOSE=1 時不一致列附兩端值（預設不印值，避免應用值進入輸出檔）
# exit：0 全數一致且配對數足夠；1 有不一致或缺項目；2 無不一致但配對數不足（延長 TC03 後重跑）；3 用法或輸入錯誤。
set -eu
[ $# -eq 2 ] && [ -r "$1" ] && [ -r "$2" ] || { echo "用法：watchercompare.sh <out.jsonl> <watcher.jsonl>" >&2; exit 3; }
exec python3 - "$1" "$2" <<'PY'
import json, os, sys
from datetime import datetime, timezone

PAIR_SEC = 150                 # D02-DAT02：與 watcher 最近一筆相差 ≤ 150 秒
PCT_TOL = 0.5                  # D02-DAT02：repository 用量差 ≤ 0.5 百分點（推演值）
MIN_PAIRS = {'tc03.login': 8}  # T02-TC03 EXP1：登入 ≥ 8 組，其餘 1 分鐘項目 ≥ 30 組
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
    if not r['item_id'].startswith('tc03.') or (r['stream_epoch'], r['seq']) in seen:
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

# 收集器端：success 即取得 HTTP 回應；值依型別轉成可與 watcher 比的形式
def c_num(r): return float(r['value'])
def c_text(r): return r['value']
def c_json(r): return json.loads(r['value'])
def c_bool(r): return r['value'] == 'true'

# 單一項目對照：id → (watcher target, 收集器取值, watcher 取值, 比較)
eq = lambda a, b: a == b
SIMPLE = {
    'tc03.nifi.stopped': ('nifi', c_num, w_summary('stopped'), eq),
    'tc03.nifi.invalid': ('nifi', c_num, w_summary('invalid'), eq),
    'tc03.be.status': ('backend', c_num, lambda w: (True, w['http_status']), eq),
    'tc03.be.rc': ('backend', c_text, w_rc, eq),
    'tc03.be.ver': ('backend', c_text, w_ok_only('appVersion'), eq),
    'tc03.be.build': ('backend', c_json, w_ok_only('buildtime'), eq),
    'tc03.fe.status': ('frontend', c_num, lambda w: (True, w['http_status']), eq),
    'tc03.fe.marker': ('frontend', c_bool, w_marker, eq),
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

for item, (target, cget, wget, cmp) in SIMPLE.items():
    for r in recs.get(item, []):
        if r['status'] == 'success':
            judge(item, ts(r['observed_at']), target, cget(r), wget, cmp)
        else:
            result.setdefault(item, [0, 0, 0])[2] += 1

# repository 用量：同一格點的 used、total 組成 %，content 取各份最大，與 watcher 的 content_pct、flowfile_pct 比
def repo_pct(prefix):
    """prefix 下各份 used/total 依 slot_at 合併 → {slot_at: (observed 秒, 最大 %)}；有任一份缺值的格點不列。"""
    parts = sorted({i.rsplit('.', 1)[0] for i in recs if i.startswith(prefix) and i.endswith(('.used', '.total'))})
    slots = {}
    for p in parts:
        for kind in ('used', 'total'):
            for r in recs.get(f'{p}.{kind}', []):
                if r['status'] == 'success':
                    slots.setdefault(r['slot_at'], {}).setdefault(p, {})[kind] = float(r['value'])
                    slots[r['slot_at']].setdefault('_t', {})[p + kind] = ts(r['observed_at'])
    out = {}
    for slot, v in slots.items():
        vals = [v[p] for p in parts if p in v and 'used' in v[p] and v[p].get('total', 0) > 0]
        if parts and len(vals) == len(parts):
            out[slot] = (max(v['_t'].values()), max(x['used'] / x['total'] * 100 for x in vals))
    return parts, out

for name, prefix, key in (('tc03.nifi.content', 'tc03.nifi.content.', 'content_pct'),
                          ('tc03.nifi.flowfile', 'tc03.nifi.flowfile', 'flowfile_pct')):
    parts, slots = repo_pct(prefix)
    result.setdefault(name, [0, 0, 0])
    for slot, (t, pct) in sorted(slots.items()):
        judge(name, t, 'nifi', pct, w_summary(key), lambda a, b: abs(a - b) <= PCT_TOL)

# 登入：收集器 script 的 ok 與 watcher ok；收集器端連線層失敗（無 HTTP 回應）不比
NO_RESP = ('TIMEOUT', 'CONNECT', 'TLS')
for r in recs.get('tc03.login', []):
    if r['status'] != 'success':
        result.setdefault('tc03.login', [0, 0, 0])[2] += 1
        continue
    v = json.loads(r['value'])
    if not v.get('ok') and v.get('code') in NO_RESP:
        result.setdefault('tc03.login', [0, 0, 0])[2] += 1
        continue
    judge('tc03.login', ts(r['observed_at']), 'login', bool(v.get('ok')), lambda w: (True, bool(w['ok'])), eq)

# ---- 輸出與判定 ----
expect = list(SIMPLE) + ['tc03.nifi.content', 'tc03.nifi.flowfile', 'tc03.login']
short, missing = [], []
for item in expect:
    p, m, u = result.get(item, [0, 0, 0])
    need = MIN_PAIRS.get(item, MIN_DEFAULT)
    print(f'{"PASS" if m == 0 and p >= need else "FAIL" if m else "SHORT"} {item} pairs={p} mismatch={m} unpaired={u} need={need}')
    if item != 'tc03.nifi.content' and item != 'tc03.nifi.flowfile' and item not in recs:
        missing.append(item)
    elif p < need:
        short.append(item)
if not any(i.startswith('tc03.nifi.content.') for i in recs):
    missing.append('tc03.nifi.content.<n>')
for f in fails:
    print(f)
print('----')
if missing:
    print('NOTE 缺項目紀錄：' + ' '.join(missing))
if fails or missing:
    print('RESULT FAIL'); sys.exit(1)
if short:
    print('RESULT SHORT 配對數不足：' + ' '.join(short)); sys.exit(2)
print('RESULT PASS')
PY
