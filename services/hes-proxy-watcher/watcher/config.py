"""設定：只從環境變數讀（變數定義見 .env.example）；逾時為固定值，不開放設定。"""
import os
from dataclasses import dataclass, fields
from urllib.parse import urlsplit

TARGETS = ('nifi', 'backend', 'frontend', 'login')
TIMEOUT = 10
NOTIFY_INTERVAL = 60
CLEANUP_INTERVAL = 86400
DB_PATH = '/data/watcher.db'
LISTEN_PORT = 8080
USER_AGENT = 'hes-proxy-watcher'

REQUIRED = ('HES_TARGET_HOST', 'NIFI_PG_ID', 'HES_LOGIN_USERID', 'HES_LOGIN_PASSWD',
            'GMAIL_CLIENT_ID', 'GMAIL_CLIENT_SECRET', 'GMAIL_REFRESH_TOKEN',
            'MAIL_FROM', 'MAIL_TO', 'DASHBOARD_URL')
# 印出設定時遮蔽的欄位
SECRETS = {'login_passwd', 'gmail_client_secret', 'gmail_refresh_token', 'line_group_id', 'line_relay_token'}


class ConfigError(Exception):
    """必填缺漏或格式錯誤；訊息只含變數名。"""


@dataclass(frozen=True)
class Config:
    """執行期設定；URL 已套用 HES_TARGET_HOST 預設值。"""
    nifi_api: str
    nifi_pg_id: str
    nifi_max_stopped: int
    nifi_max_invalid: int
    nifi_content_max_pct: float
    nifi_flowfile_max_pct: float
    backend_url: str
    frontend_url: str
    login_url: str
    frontend_marker: str
    login_userid: str
    login_passwd: str
    check_interval_sec: int
    login_interval_sec: int
    fail_confirm: int
    ok_confirm: int
    tls_verify: bool
    gmail_client_id: str
    gmail_client_secret: str
    gmail_refresh_token: str
    mail_from: str
    mail_to: tuple
    line_relay_url: str
    line_relay_token: str
    line_group_id: str
    line_env_label: str
    line_retry_min: tuple
    dashboard_url: str
    retention_days: int

    def interval(self, target):
        """對象的檢查週期（秒）：登入另計，其餘共用。"""
        return self.login_interval_sec if target == 'login' else self.check_interval_sec

    @property
    def line_enabled(self):
        """是否啟用 LINE 通知；load() 已確保 URL 與接收對象同時有值或同時為空。"""
        return bool(self.line_relay_url)

    def target_url(self, target):
        """對象的觀測位置（設定的 URL），供信件與共用入口判定。"""
        return {'nifi': self.nifi_api, 'backend': self.backend_url,
                'frontend': self.frontend_url, 'login': self.login_url}[target]

    def masked(self):
        """可印出的設定文字，密碼與授權值以 *** 取代。"""
        return '\n'.join(f'  {f.name}={"***" if f.name in SECRETS else getattr(self, f.name)}'
                         for f in fields(self))


def load(env=os.environ):
    """env（dict）→ Config；缺必填或數值格式錯誤時拋 ConfigError，列出全部問題變數名。"""
    get = lambda k, d='': (env.get(k) or d).strip()
    missing = [k for k in REQUIRED if not get(k)]
    if missing:
        raise ConfigError('缺少必填變數：' + ', '.join(missing))
    # 只設一半或網址不完整時在啟動就擋下，避免以為 LINE 已啟用
    relay = get('LINE_RELAY_URL')
    if bool(relay) != bool(get('LINE_GROUP_ID')):
        raise ConfigError('LINE_RELAY_URL 與 LINE_GROUP_ID 須同時設定或同時留空')
    if relay and not (relay.startswith(('http://', 'https://')) and urlsplit(relay).hostname):
        raise ConfigError('LINE_RELAY_URL 須為完整的 http(s) 網址')
    host = get('HES_TARGET_HOST')
    entry = f'https://{host}'
    bad = []

    def num(key, default, cast, minimum=None):
        try:
            v = cast(get(key, default))
        except ValueError:
            bad.append(key)
            return None
        if minimum is not None and v < minimum:
            bad.append(f'{key}（須 ≥ {minimum}）')
        return v

    def minutes(key, default):
        """逗號分隔的正整數 → tuple；格式錯誤記入 bad。"""
        try:
            v = tuple(int(x) for x in get(key, default).split(','))
        except ValueError:
            v = ()
        if not v or min(v) < 1:
            bad.append(f'{key}（須為逗號分隔的正整數）')
        return v

    cfg = dict(
        nifi_api=get('NIFI_API', f'http://{host}:9010/nifi-api').rstrip('/'),
        nifi_pg_id=get('NIFI_PG_ID'),
        nifi_max_stopped=num('NIFI_MAX_STOPPED', '0', int),
        nifi_max_invalid=num('NIFI_MAX_INVALID', '0', int),
        nifi_content_max_pct=num('NIFI_CONTENT_MAX_PCT', '50', float),
        nifi_flowfile_max_pct=num('NIFI_FLOWFILE_MAX_PCT', '50', float),
        backend_url=get('BACKEND_URL', entry).rstrip('/'),
        frontend_url=get('FRONTEND_URL', entry).rstrip('/'),
        login_url=get('LOGIN_URL', entry).rstrip('/'),
        frontend_marker=get('FRONTEND_MARKER', 'id="__nuxt"'),
        login_userid=get('HES_LOGIN_USERID'),
        login_passwd=env.get('HES_LOGIN_PASSWD', ''),
        check_interval_sec=num('CHECK_INTERVAL_SEC', '120', int, 60),
        login_interval_sec=num('LOGIN_INTERVAL_SEC', '600', int, 60),
        fail_confirm=num('FAIL_CONFIRM', '5', int, 1),
        ok_confirm=num('OK_CONFIRM', '2', int, 1),
        tls_verify=get('TLS_VERIFY', 'false').lower() == 'true',
        gmail_client_id=get('GMAIL_CLIENT_ID'),
        gmail_client_secret=get('GMAIL_CLIENT_SECRET'),
        gmail_refresh_token=get('GMAIL_REFRESH_TOKEN'),
        mail_from=get('MAIL_FROM'),
        mail_to=tuple(a.strip() for a in get('MAIL_TO').split(',') if a.strip()),
        line_relay_url=relay,
        line_relay_token=get('LINE_RELAY_TOKEN'),
        line_group_id=get('LINE_GROUP_ID'),
        line_env_label=get('LINE_ENV_LABEL'),
        line_retry_min=minutes('LINE_RETRY_MIN', '1,3,5,10,20,60'),
        dashboard_url=get('DASHBOARD_URL'),
        retention_days=num('RETENTION_DAYS', '30', int),
    )
    if bad:
        raise ConfigError('數值格式或範圍錯誤：' + ', '.join(bad))
    return Config(**cfg)
