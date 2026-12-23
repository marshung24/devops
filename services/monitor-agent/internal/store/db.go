package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite" // 註冊 database/sql 驅動 "sqlite"
)

// FileName 是暫存檔在 state_dir 下的檔名；-wal、-shm 由 SQLite 在旁建立。
const FileName = "store.db"

// 連線 PRAGMA：每條新連線依序套用。busy_timeout 只防外部讀取者短暫持鎖；
// journal_size_limit 讓 WAL 在提交或重設時截回 8 MiB 內；auto_vacuum 維持 NONE。
var connPragmas = []string{
	"journal_mode(WAL)",
	"synchronous(FULL)",
	"foreign_keys(ON)",
	"busy_timeout(5000)",
	"journal_size_limit(8388608)",
}

// baseSchema 是新檔建立時的 schema 版本；更舊的檔不遷移，Open 回 schema_too_old。
const baseSchema = 2

// schemaV2 建立 schema v2；結果的條件式規則以 CHECK 落實，寫錯的結果進不了檔。values 為逐欄值的 JSON 原文，暫存不解析。
const schemaV2 = `
CREATE TABLE stream (
  id            INTEGER PRIMARY KEY CHECK (id = 1),
  stream_epoch  TEXT    NOT NULL,
  next_seq      INTEGER NOT NULL,
  acked_upto    INTEGER NOT NULL,
  dropped_total INTEGER NOT NULL,
  created_at    INTEGER NOT NULL
);
CREATE TABLE definitions (
  def_version TEXT NOT NULL,
  item_id     TEXT NOT NULL,
  body        BLOB NOT NULL,
  saved_at    INTEGER NOT NULL,
  PRIMARY KEY (def_version, item_id)
) WITHOUT ROWID;
CREATE TABLE results (
  seq INTEGER PRIMARY KEY CHECK (seq >= 1),
  agent_id TEXT NOT NULL, item_id TEXT NOT NULL, def_version TEXT NOT NULL,
  slot_at INTEGER NOT NULL, observed_at INTEGER NOT NULL,
  status TEXT NOT NULL, skip_reason TEXT,
  duration_ms INTEGER CHECK (duration_ms >= 0),
  "values" TEXT, error_summary TEXT,
  FOREIGN KEY (def_version, item_id) REFERENCES definitions (def_version, item_id),
  CHECK ((status = 'skipped') = (skip_reason IS NOT NULL)),
  CHECK ((status = 'skipped') = (duration_ms IS NULL)),
  CHECK ((status IN ('success', 'partial')) = ("values" IS NOT NULL)),
  CHECK (error_summary IS NULL OR status NOT IN ('success', 'partial', 'skipped'))
);
CREATE INDEX results_def ON results (def_version, item_id);
`

// Config 是 Open 的輸入，取自設定快照（已換算單位）。
type Config struct {
	StateDir      string
	AgentID       string
	MaxBytes      int64
	MaxAgeSeconds int64
	Now           func() time.Time // 牆鐘；nil 時用 time.Now，測試可注入
}

// DB 是 Store 的 SQLite 實作。只開一條連線，各操作經 database/sql 連線池排隊。
type DB struct {
	db     *sql.DB
	cfg    Config
	active activeSet
	usage  usage
	hook   func() error // 測試用：Append 交易內、上限檢查前呼叫；nil 表示不掛
	// delivered 是已交出邊界：曾由 FetchBatch 交出的最大序號（含缺口終點）；只在記憶體，Open 時為 acked_upto
	delivered atomic.Int64
}

// Open 開啟 state_dir/store.db；不存在就建新檔與新世代，存在就沿用檔內世代。
// 開啟後以空的生效集合做一次上限檢查並建立用量計數，所以調低 max_bytes 後重啟也收得回來。
// 錯誤為 *Error：無法建立或開啟為 store_unavailable，非資料庫、損毀或無 stream 列為 store_corrupt，
// 版本過新為 schema_too_new，早於起始版為 schema_too_old，遷移失敗為 migration_failed，丟光結果仍超過 max_bytes 為 capacity_exceeded。
func Open(cfg Config) (*DB, error) {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		return nil, &Error{Code: CodeUnavailable, Err: err}
	}
	path := filepath.Join(cfg.StateDir, FileName)

	// 新檔判定：先以 O_EXCL 建 0600 空檔，權限由我方決定，之後才交給 SQLite
	_, err := os.Stat(path)
	fresh := errors.Is(err, fs.ErrNotExist)
	if err != nil && !fresh {
		return nil, &Error{Code: CodeUnavailable, Err: err}
	}
	if fresh {
		f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return nil, &Error{Code: CodeUnavailable, Err: err}
		}
		if err := f.Close(); err != nil {
			return nil, &Error{Code: CodeUnavailable, Err: err}
		}
	}

	sqldb, err := sql.Open("sqlite", dsn(path))
	if err != nil {
		return nil, sqlError(err)
	}
	sqldb.SetMaxOpenConns(1)
	d := &DB{db: sqldb, cfg: cfg}
	// Ping 建立連線並套用 PRAGMA；非資料庫檔在此回報
	if err := sqldb.Ping(); err != nil {
		sqldb.Close()
		return nil, sqlError(err)
	}

	// 新檔先建成起始版，再與既有檔一樣經版本檢查與遷移升到 CurrentSchema
	if fresh {
		if err := d.create(); err != nil {
			sqldb.Close()
			return nil, err
		}
	}
	if err := d.migrate(); err != nil {
		sqldb.Close()
		return nil, err
	}
	if err := d.loadDelivered(); err != nil {
		sqldb.Close()
		return nil, err
	}
	if err := d.openLimits(); err != nil {
		sqldb.Close()
		return nil, err
	}
	return d, nil
}

// openLimits 在一個交易內做開啟時的上限檢查並算出初始用量計數；此時生效集合為空，未被引用的定義先釋放。
func (d *DB) openLimits() error {
	ctx := context.Background()
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return sqlError(err)
	}
	defer tx.Rollback()
	if err := d.enforceLimits(ctx, tx, nil); err != nil {
		return txError(ctx, err)
	}
	c, err := d.count(ctx, tx)
	if err != nil {
		return txError(ctx, err)
	}
	if err := tx.Commit(); err != nil {
		return sqlError(err)
	}
	d.usage.s.MaxBytes, d.usage.s.MaxAgeSeconds = d.cfg.MaxBytes, d.cfg.MaxAgeSeconds
	d.usage.record(nil, c)
	return nil
}

// dsn 組出 modernc 驅動的連線字串：每條連線套用 connPragmas，交易以 BEGIN IMMEDIATE 開始。
func dsn(path string) string {
	q := url.Values{}
	for _, p := range connPragmas {
		q.Add("_pragma", p)
	}
	q.Set("_txlock", "immediate")
	return path + "?" + q.Encode()
}

// create 在一個交易內建起始版 schema、插入 stream 列並設 user_version，產生新世代。
func (d *DB) create() error {
	epoch, err := newEpoch()
	if err != nil {
		return &Error{Code: CodeUnavailable, Err: err}
	}
	tx, err := d.db.BeginTx(context.Background(), nil)
	if err != nil {
		return sqlError(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(schemaV2); err != nil {
		return sqlError(err)
	}
	_, err = tx.Exec(`INSERT INTO stream (id, stream_epoch, next_seq, acked_upto, dropped_total, created_at)
		VALUES (1, ?, 1, 0, 0, ?)`, epoch, d.cfg.Now().UnixMilli())
	if err != nil {
		return sqlError(err)
	}
	if _, err := tx.Exec(`PRAGMA user_version = ` + strconv.Itoa(baseSchema)); err != nil {
		return sqlError(err)
	}
	if err := tx.Commit(); err != nil {
		return sqlError(err)
	}
	return nil
}

// newEpoch 產生世代：crypto/rand 16 bytes 的小寫 hex（32 字元）。
func newEpoch() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// Close 先把 WAL checkpoint 回主檔並截斷，再關閉連線；checkpoint 失敗仍會關閉。
func (d *DB) Close() error {
	_, cpErr := d.db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`)
	if cpErr != nil {
		cpErr = sqlError(cpErr)
	}
	return errors.Join(cpErr, d.db.Close())
}
