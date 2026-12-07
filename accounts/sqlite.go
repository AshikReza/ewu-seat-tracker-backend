package accounts

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"ewu-portal/backend/store"
	_ "modernc.org/sqlite"
)

// sqliteBackend persists per-account snapshots and secrets in a fast WAL-mode SQLite database.
type sqliteBackend struct {
	db         *sql.DB
	path       string
	persistent bool
}

// NewSQLitePersistence opens (or creates) a local SQLite database at dbPath.
func NewSQLitePersistence(dbPath string, persistent bool) (PersistenceBackend, error) {
	if dir := filepath.Dir(dbPath); dir != "" && dir != "." {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return nil, err
		}
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // SQLite single-writer best practice

	pragmas := []string{
		`PRAGMA journal_mode=WAL;`,
		`PRAGMA synchronous=NORMAL;`,
		`PRAGMA busy_timeout=5000;`,
	}
	for _, p := range pragmas {
		if _, err := db.Exec(p); err != nil {
			_ = db.Close()
			return nil, err
		}
	}

	schema := `
	CREATE TABLE IF NOT EXISTS ewu_accounts (
		account_id TEXT PRIMARY KEY,
		snapshot   TEXT NOT NULL,
		updated_at TEXT NOT NULL
	);
	CREATE TABLE IF NOT EXISTS ewu_secrets (
		key   TEXT PRIMARY KEY,
		value TEXT NOT NULL
	);`
	if _, err := db.Exec(schema); err != nil {
		_ = db.Close()
		return nil, err
	}

	return &sqliteBackend{
		db:         db,
		path:       dbPath,
		persistent: persistent,
	}, nil
}

func (s *sqliteBackend) Mode() string            { return "sqlite" }
func (s *sqliteBackend) IsPersistentCloud() bool { return s.persistent }

func (s *sqliteBackend) Close() error {
	if s.db != nil {
		return s.db.Close()
	}
	return nil
}

func (s *sqliteBackend) LoadAccount(accountID string) (*store.Snapshot, bool, error) {
	key := accountStorageKey(accountID)
	var raw string
	err := s.db.QueryRow(`SELECT snapshot FROM ewu_accounts WHERE account_id = ?`, key).Scan(&raw)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var snap store.Snapshot
	if err := json.Unmarshal([]byte(raw), &snap); err != nil {
		return nil, false, err
	}
	return &snap, true, nil
}

func (s *sqliteBackend) SaveAccount(accountID string, snap store.Snapshot) error {
	key := accountStorageKey(accountID)
	raw, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = s.db.Exec(
		`INSERT INTO ewu_accounts (account_id, snapshot, updated_at) VALUES (?, ?, ?)
		 ON CONFLICT(account_id) DO UPDATE SET snapshot = excluded.snapshot, updated_at = excluded.updated_at`,
		key, string(raw), now,
	)
	return err
}

func (s *sqliteBackend) LoadSecret(key string) (string, bool, error) {
	var val string
	err := s.db.QueryRow(`SELECT value FROM ewu_secrets WHERE key = ?`, strings.TrimSpace(key)).Scan(&val)
	if err == sql.ErrNoRows {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return val, val != "", nil
}

func (s *sqliteBackend) SaveSecret(key, value string) error {
	_, err := s.db.Exec(
		`INSERT INTO ewu_secrets (key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		strings.TrimSpace(key), value,
	)
	return err
}
