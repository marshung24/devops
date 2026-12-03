"""設定：只從環境變數讀（變數定義見 .env.example）；週期、逾時、確認次數為固定值，不開放設定。"""
import os
from dataclasses import dataclass, fields

TARGETS = ('nifi', 'backend', 'frontend', 'login')
# 各對象檢查週期（秒）
INTERVALS = {'nifi': 60, 'backend': 60, 'frontend': 60, 'login': 300}
TIMEOUT = 10
FAIL_CONFIRM = 3
OK_CONFIRM = 2
NOTIFY_INTERVAL = 60
CLEANUP_INTERVAL = 86400
DB_PATH = '/data/watcher.db'
LISTEN_PORT = 8080
USER_AGENT = 'hes-proxy-watcher'

REQUIRED = ('HES_TARGET_HOST', 'NIFI_PG_ID', 'HES_LOGIN_USERID', 'HES_LOGIN_PASSWD',
            'GMAIL_CLIENT_ID', 'GMAIL_CLIENT_SECRET', 'GMAIL_REFRESH_TOKEN',
            'MAIL_FROM', 'MAIL_TO', 'DASHBOARD_URL')
# 印出設定時遮蔽的欄位
SECRETS = {'login_passwd', 'gmail_client_secret', 'gmail_refresh_token'}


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
    tls_verify: bool
    gmail_client_id: str
    gmail_client_secret: str
    gmail_refresh_token: str
    mail_from: str
    mail_to: tuple
    dashboard_url: str
    retention_days: int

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
    host = get('HES_TARGET_HOST')
    entry = f'https://{host}'
    bad = []

    def num(key, default, cast):
        try:
            return cast(get(key, default))
        except ValueError:
            bad.append(key)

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
        tls_verify=get('TLS_VERIFY', 'false').lower() == 'true',
        gmail_client_id=get('GMAIL_CLIENT_ID'),
        gmail_client_secret=get('GMAIL_CLIENT_SECRET'),
        gmail_refresh_token=get('GMAIL_REFRESH_TOKEN'),
        mail_from=get('MAIL_FROM'),
        mail_to=tuple(a.strip() for a in get('MAIL_TO').split(',') if a.strip()),
        dashboard_url=get('DASHBOARD_URL'),
        retention_days=num('RETENTION_DAYS', '30', int),
    )
    if bad:
        raise ConfigError('數值格式錯誤：' + ', '.join(bad))
    return Config(**cfg)
