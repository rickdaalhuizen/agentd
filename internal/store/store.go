package store

import (
	"context"
	"database/sql"
	_ "embed"
	"errors"
	"fmt"
	"time"

	"github.com/mattn/go-sqlite3"
)

//go:embed schema.sql
var schema string

const driverName = "agentd_sqlite3"

// busy_timeout comes first so the statements after it wait for a lock instead of failing.
const pragmas = `
PRAGMA busy_timeout = 5000;
PRAGMA journal_mode = WAL;
PRAGMA synchronous = FULL;
PRAGMA foreign_keys = ON;
PRAGMA wal_autocheckpoint = 1000;
`

func init() {
	sql.Register(driverName, &sqlite3.SQLiteDriver{
		ConnectHook: func(conn *sqlite3.SQLiteConn) error {
			_, err := conn.Exec(pragmas, nil)
			return err
		},
	})
}

type DB struct {
	// Write holds one connection: a statement on it outside Tx blocks while a Tx is open.
	Write *sql.DB
	Read  *sql.DB
}

func Open(path string) (*DB, error) {
	write, err := sql.Open(driverName, path)
	if err != nil {
		return nil, err
	}
	write.SetMaxOpenConns(1)
	read, err := sql.Open(driverName, path)
	if err != nil {
		return nil, err
	}
	db := &DB{Write: write, Read: read}
	if err := db.migrate(context.Background()); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func (db *DB) Close() error {
	return errors.Join(db.Read.Close(), db.Write.Close())
}

// migrations[i] takes a database from version i+1 to i+2. A new database gets schema.sql, which is already at the last version.
var migrations = []string{
	`ALTER TABLE memory_notes ADD COLUMN source TEXT NOT NULL DEFAULT 'owner' CHECK (length(source) >= 1);`,
	`ALTER TABLE schedules ADD COLUMN paused_at_unix_ms INTEGER CHECK (paused_at_unix_ms IS NULL OR paused_at_unix_ms >= 0);
	ALTER TABLE schedules ADD COLUMN failure_count_from_unix_ms INTEGER NOT NULL DEFAULT 0 CHECK (failure_count_from_unix_ms >= 0);`,
	`ALTER TABLE schedules ADD COLUMN watch_url TEXT CHECK (watch_url IS NULL OR length(watch_url) BETWEEN 1 AND 2048);
	ALTER TABLE schedules ADD COLUMN watch_hash TEXT CHECK (watch_hash IS NULL OR length(watch_hash) = 64);`,
	`CREATE TABLE todos (
  id INTEGER PRIMARY KEY,
  text TEXT NOT NULL CHECK (length(text) BETWEEN 1 AND 1000),
  due_at_unix_ms INTEGER NOT NULL CHECK (due_at_unix_ms >= 0),
  time_zone TEXT NOT NULL CHECK (length(time_zone) BETWEEN 1 AND 64),
  reminded_at_unix_ms INTEGER CHECK (reminded_at_unix_ms IS NULL OR reminded_at_unix_ms >= 0),
  done_at_unix_ms INTEGER CHECK (done_at_unix_ms IS NULL OR done_at_unix_ms >= 0),
  created_at_unix_ms INTEGER NOT NULL CHECK (created_at_unix_ms >= 0)
) STRICT;`,
}

func (db *DB) migrate(ctx context.Context) error {
	latest := len(migrations) + 1
	var version int
	if err := db.Write.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version > latest {
		return fmt.Errorf("store: schema version %d is newer than this binary", version)
	}
	if version == 0 {
		return db.apply(ctx, schema, latest)
	}
	for ; version < latest; version++ {
		if err := db.apply(ctx, migrations[version-1], version+1); err != nil {
			return err
		}
	}
	return nil
}

func (db *DB) apply(ctx context.Context, statements string, version int) error {
	return db.Tx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, fmt.Sprintf("%s PRAGMA user_version = %d;", statements, version))
		return err
	})
}

func (db *DB) Tx(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := db.Write.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

func (db *DB) Setting(ctx context.Context, key string) (string, error) {
	var value string
	err := db.Read.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&value)
	return value, err
}

func (db *DB) SetSetting(ctx context.Context, key, value string) error {
	_, err := db.Write.ExecContext(ctx, `INSERT INTO settings (key, value, updated_at_unix_ms) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at_unix_ms = excluded.updated_at_unix_ms`,
		key, value, time.Now().UnixMilli())
	return err
}

// Backup writes a consistent copy of the database to path, which must not exist yet.
func (db *DB) Backup(ctx context.Context, path string) error {
	_, err := db.Write.ExecContext(ctx, `VACUUM INTO ?`, path)
	return err
}
