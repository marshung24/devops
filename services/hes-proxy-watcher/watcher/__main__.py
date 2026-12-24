"""進入點：讀設定、開資料庫，啟動四條排程、各通知管道、每日清理執行緒，主執行緒跑網頁伺服器。"""
import signal
import sys
import threading
import time
from functools import partial

from . import config
from .notifier import Gmail, Line, build_line, build_mail, notifier_loop
from .probes import PROBES, make_fetch, schedule
from .store import Store
from .web import make_server


def cleanup_loop(store, days):
    """啟動後先清一次，之後每 24 小時一次；例外只印出。"""
    while True:
        try:
            store.cleanup(days)
        except Exception as e:  # noqa: BLE001
            print(f'[cleanup] 失敗：{type(e).__name__}', flush=True)
        time.sleep(config.CLEANUP_INTERVAL)


def main():
    try:
        cfg = config.load()
    except config.ConfigError as e:
        print(f'設定錯誤：{e}', file=sys.stderr, flush=True)
        sys.exit(1)
    print('hes-proxy-watcher 啟動，設定：\n' + cfg.masked(), flush=True)
    # docker stop 送 SIGTERM；PID 1 預設忽略，需自行結束
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(0))

    # 每個管道各一條執行緒與喚醒旗標，LINE 逾時或失敗不影響寄信
    gmail = Gmail(cfg.gmail_client_id, cfg.gmail_client_secret, cfg.gmail_refresh_token)
    channels = {'mail': (gmail.send, partial(build_mail, cfg=cfg), None)}
    if cfg.line_enabled:
        line = Line(cfg.line_relay_url, cfg.line_relay_token, cfg.line_group_id, cfg.tls_verify)
        channels['line'] = (line.send, partial(build_line, cfg=cfg), cfg.line_retry_min)
    wakes = {ch: threading.Event() for ch in channels}

    store = Store(config.DB_PATH, cfg.fail_confirm, cfg.ok_confirm, tuple(channels))
    fetch = make_fetch(cfg.tls_verify)

    def record(target, started_at, duration_ms, r):
        if store.record(target, started_at, duration_ms, r):
            print(f'[{target}] 事故狀態變更，排入通知', flush=True)
            for w in wakes.values():
                w.set()

    def start(fn, *args):
        threading.Thread(target=fn, args=args, daemon=True).start()

    for t in config.TARGETS:
        start(schedule, t, cfg.interval(t), partial(PROBES[t], cfg, fetch), record)
    for ch, (send, build, retry_min) in channels.items():
        start(notifier_loop, store, send, build, wakes[ch], ch, retry_min)
    start(cleanup_loop, store, cfg.retention_days)

    make_server(store, cfg, config.LISTEN_PORT).serve_forever()


if __name__ == '__main__':
    main()
