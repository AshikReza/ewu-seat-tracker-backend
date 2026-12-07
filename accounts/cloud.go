package accounts

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"ewu-portal/backend/store"
)

// PersistenceBackend loads and saves per-account snapshots to durable storage.
type PersistenceBackend interface {
	Mode() string
	IsPersistentCloud() bool
	LoadAccount(accountID string) (*store.Snapshot, bool, error)
	SaveAccount(accountID string, snap store.Snapshot) error
	LoadSecret(key string) (string, bool, error)
	SaveSecret(key, value string) error
}

// NewLocalPersistence creates a SQLite persistence backend inside localDir (for tests/local runs).
func NewLocalPersistence(localDir string) PersistenceBackend {
	if strings.TrimSpace(localDir) == "" {
		return newMemoryPersistence()
	}
	db, err := NewSQLitePersistence(filepath.Join(localDir, "ewu.db"), false)
	if err != nil {
		log.Printf("[storage] SQLite init failed, falling back to JSON files: %v", err)
		return &localBackend{dir: localDir}
	}
	return db
}

// NewPersistenceFromEnv selects Turso (Cloud SQLite), custom SQLITE_PATH, Upstash, Supabase, or local SQLite.
func NewPersistenceFromEnv(localDir string) PersistenceBackend {
	if tursoURL := strings.TrimSpace(os.Getenv("TURSO_DATABASE_URL")); tursoURL != "" {
		if tursoToken := strings.TrimSpace(os.Getenv("TURSO_AUTH_TOKEN")); tursoToken != "" {
			tb := newTursoBackend(tursoURL, tursoToken)
			if err := tb.ensureSchema(); err != nil {
				log.Printf("[storage] Turso schema check warning: %v", err)
			} else {
				log.Println("[storage] Using Turso Cloud SQLite for persistent multi-device sync")
			}
			return tb
		}
	}

	if customSQLite := strings.TrimSpace(os.Getenv("SQLITE_PATH")); customSQLite != "" {
		if db, err := NewSQLitePersistence(customSQLite, true); err == nil {
			log.Printf("[storage] Using SQLite database at %s", customSQLite)
			return db
		} else {
			log.Printf("[storage] Failed to open SQLITE_PATH %s: %v", customSQLite, err)
		}
	}

	if upURL := strings.TrimRight(strings.TrimSpace(os.Getenv("UPSTASH_REDIS_REST_URL")), "/"); upURL != "" {
		if upToken := strings.TrimSpace(os.Getenv("UPSTASH_REDIS_REST_TOKEN")); upToken != "" {
			log.Println("[storage] Using Upstash Redis REST for persistent multi-device sync")
			return &upstashBackend{
				baseURL:  upURL,
				token:    upToken,
				localDir: localDir,
				http:     &http.Client{Timeout: 6 * time.Second},
			}
		}
	}

	if sbURL := strings.TrimRight(strings.TrimSpace(os.Getenv("SUPABASE_URL")), "/"); sbURL != "" {
		if sbKey := strings.TrimSpace(os.Getenv("SUPABASE_SERVICE_ROLE_KEY")); sbKey != "" {
			table := strings.TrimSpace(os.Getenv("SUPABASE_TABLE"))
			if table == "" {
				table = "ewu_account_states"
			}
			log.Println("[storage] Using Supabase REST for persistent multi-device sync")
			return &supabaseBackend{
				baseURL:  sbURL,
				apiKey:   sbKey,
				table:    table,
				localDir: localDir,
				http:     &http.Client{Timeout: 6 * time.Second},
			}
		}
	}

	dbPath := filepath.Join(localDir, "ewu.db")
	if db, err := NewSQLitePersistence(dbPath, false); err == nil {
		log.Printf("[storage] Using local SQLite database (%s). Set TURSO_DATABASE_URL + TURSO_AUTH_TOKEN on Render for free cloud SQLite.", dbPath)
		return db
	}

	log.Println("[storage] Using local JSON fallback storage")
	return &localBackend{dir: localDir}
}

func accountStorageKey(accountID string) string {
	sum := sha256.Sum256([]byte(strings.ToUpper(strings.TrimSpace(accountID))))
	return "ewu_acc_" + hex.EncodeToString(sum[:12])
}

// memoryBackend keeps snapshots purely in memory (used by unit tests without touching disk).
type memoryBackend struct {
	mu      sync.Mutex
	snaps   map[string]store.Snapshot
	secrets map[string]string
}

func newMemoryPersistence() *memoryBackend {
	return &memoryBackend{
		snaps:   make(map[string]store.Snapshot),
		secrets: make(map[string]string),
	}
}

func (m *memoryBackend) Mode() string            { return "memory" }
func (m *memoryBackend) IsPersistentCloud() bool { return false }

func (m *memoryBackend) LoadAccount(accountID string) (*store.Snapshot, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.snaps[NormalizeAccountID(accountID)]
	if !ok {
		return nil, false, nil
	}
	return &s, true, nil
}

func (m *memoryBackend) SaveAccount(accountID string, snap store.Snapshot) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.snaps[NormalizeAccountID(accountID)] = snap
	return nil
}

func (m *memoryBackend) LoadSecret(key string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.secrets[key]
	return v, ok, nil
}

func (m *memoryBackend) SaveSecret(key, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.secrets[key] = value
	return nil
}

// tursoBackend persists SQLite tables in Turso (libSQL Cloud SQLite) over HTTPS /v2/pipeline.
type tursoBackend struct {
	endpoint string
	token    string
	http     *http.Client
}

func newTursoBackend(rawURL, token string) *tursoBackend {
	u := strings.TrimRight(strings.TrimSpace(rawURL), "/")
	if strings.HasPrefix(u, "libsql://") {
		u = "https://" + strings.TrimPrefix(u, "libsql://")
	} else if strings.HasPrefix(u, "wss://") {
		u = "https://" + strings.TrimPrefix(u, "wss://")
	} else if strings.HasPrefix(u, "ws://") {
		u = "http://" + strings.TrimPrefix(u, "ws://")
	}
	return &tursoBackend{
		endpoint: u + "/v2/pipeline",
		token:    token,
		http:     &http.Client{Timeout: 8 * time.Second},
	}
}

func (t *tursoBackend) Mode() string            { return "turso-sqlite" }
func (t *tursoBackend) IsPersistentCloud() bool { return true }

type tursoArg struct {
	Type  string `json:"type"`
	Value string `json:"value"`
}

type tursoStmt struct {
	SQL  string     `json:"sql"`
	Args []tursoArg `json:"args,omitempty"`
}

type tursoPipelineReq struct {
	Requests []map[string]any `json:"requests"`
}

type tursoCell struct {
	Type  string  `json:"type"`
	Value *string `json:"value"`
}

type tursoPipelineResp struct {
	Results []struct {
		Type     string `json:"type"`
		Error    *struct {
			Message string `json:"message"`
		} `json:"error"`
		Response *struct {
			Result *struct {
				Rows [][]tursoCell `json:"rows"`
			} `json:"result"`
		} `json:"response"`
	} `json:"results"`
}

func (t *tursoBackend) execStatements(stmts ...tursoStmt) (*tursoPipelineResp, error) {
	reqs := make([]map[string]any, 0, len(stmts)+1)
	for _, st := range stmts {
		reqs = append(reqs, map[string]any{
			"type": "execute",
			"stmt": st,
		})
	}
	reqs = append(reqs, map[string]any{"type": "close"})

	payload, err := json.Marshal(tursoPipelineReq{Requests: reqs})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(http.MethodPost, t.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+t.token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := t.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("turso status %d: %s", resp.StatusCode, string(body))
	}

	var parsed tursoPipelineResp
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	for _, r := range parsed.Results {
		if r.Type == "error" && r.Error != nil {
			return nil, fmt.Errorf("turso sql error: %s", r.Error.Message)
		}
	}
	return &parsed, nil
}

func (t *tursoBackend) ensureSchema() error {
	_, err := t.execStatements(
		tursoStmt{SQL: `CREATE TABLE IF NOT EXISTS ewu_accounts (account_id TEXT PRIMARY KEY, snapshot TEXT NOT NULL, updated_at TEXT NOT NULL)`},
		tursoStmt{SQL: `CREATE TABLE IF NOT EXISTS ewu_secrets (key TEXT PRIMARY KEY, value TEXT NOT NULL)`},
	)
	return err
}

func (t *tursoBackend) LoadAccount(accountID string) (*store.Snapshot, bool, error) {
	key := accountStorageKey(accountID)
	res, err := t.execStatements(tursoStmt{
		SQL:  `SELECT snapshot FROM ewu_accounts WHERE account_id = ? LIMIT 1`,
		Args: []tursoArg{{Type: "text", Value: key}},
	})
	if err != nil {
		return nil, false, err
	}
	if len(res.Results) == 0 || res.Results[0].Response == nil || res.Results[0].Response.Result == nil {
		return nil, false, nil
	}
	rows := res.Results[0].Response.Result.Rows
	if len(rows) == 0 || len(rows[0]) == 0 || rows[0][0].Value == nil {
		return nil, false, nil
	}
	var snap store.Snapshot
	if err := json.Unmarshal([]byte(*rows[0][0].Value), &snap); err != nil {
		return nil, false, err
	}
	return &snap, true, nil
}

func (t *tursoBackend) SaveAccount(accountID string, snap store.Snapshot) error {
	key := accountStorageKey(accountID)
	raw, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	_, err = t.execStatements(tursoStmt{
		SQL: `INSERT INTO ewu_accounts (account_id, snapshot, updated_at) VALUES (?, ?, ?)
		      ON CONFLICT(account_id) DO UPDATE SET snapshot = excluded.snapshot, updated_at = excluded.updated_at`,
		Args: []tursoArg{
			{Type: "text", Value: key},
			{Type: "text", Value: string(raw)},
			{Type: "text", Value: now},
		},
	})
	return err
}

func (t *tursoBackend) LoadSecret(key string) (string, bool, error) {
	res, err := t.execStatements(tursoStmt{
		SQL:  `SELECT value FROM ewu_secrets WHERE key = ? LIMIT 1`,
		Args: []tursoArg{{Type: "text", Value: strings.TrimSpace(key)}},
	})
	if err != nil {
		return "", false, err
	}
	if len(res.Results) == 0 || res.Results[0].Response == nil || res.Results[0].Response.Result == nil {
		return "", false, nil
	}
	rows := res.Results[0].Response.Result.Rows
	if len(rows) == 0 || len(rows[0]) == 0 || rows[0][0].Value == nil {
		return "", false, nil
	}
	return *rows[0][0].Value, *rows[0][0].Value != "", nil
}

func (t *tursoBackend) SaveSecret(key, value string) error {
	_, err := t.execStatements(tursoStmt{
		SQL: `INSERT INTO ewu_secrets (key, value) VALUES (?, ?)
		      ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		Args: []tursoArg{
			{Type: "text", Value: strings.TrimSpace(key)},
			{Type: "text", Value: value},
		},
	})
	return err
}

// localBackend stores snapshots under data/accounts/<hash>.json (fallback when SQLite cannot open).
type localBackend struct {
	dir string
}

func (l *localBackend) Mode() string            { return "local" }
func (l *localBackend) IsPersistentCloud() bool { return false }

func (l *localBackend) filePath(accountID string) string {
	if l.dir == "" {
		return ""
	}
	if strings.EqualFold(accountID, "default") {
		return filepath.Join(l.dir, "store.json")
	}
	return filepath.Join(l.dir, "accounts", accountStorageKey(accountID)+".json")
}

func (l *localBackend) LoadAccount(accountID string) (*store.Snapshot, bool, error) {
	p := l.filePath(accountID)
	if p == "" {
		return nil, false, nil
	}
	data, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		return nil, false, err
	}
	var snap store.Snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return nil, false, err
	}
	return &snap, true, nil
}

func (l *localBackend) SaveAccount(accountID string, snap store.Snapshot) error {
	p := l.filePath(accountID)
	if p == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return err
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return os.WriteFile(p, data, 0644)
	}
	return nil
}

func (l *localBackend) LoadSecret(key string) (string, bool, error) {
	if l.dir == "" {
		return "", false, nil
	}
	p := filepath.Join(l.dir, key+".key")
	b, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, err
	}
	return strings.TrimSpace(string(b)), true, nil
}

func (l *localBackend) SaveSecret(key, value string) error {
	if l.dir == "" {
		return nil
	}
	p := filepath.Join(l.dir, key+".key")
	if err := os.MkdirAll(filepath.Dir(p), 0755); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(value), 0600)
}

// upstashBackend persists account snapshots via Upstash Redis REST API.
type upstashBackend struct {
	baseURL  string
	token    string
	localDir string
	http     *http.Client
}

func (u *upstashBackend) Mode() string            { return "upstash" }
func (u *upstashBackend) IsPersistentCloud() bool { return true }

func (u *upstashBackend) doCommand(args ...string) (json.RawMessage, error) {
	payload, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(http.MethodPost, u.baseURL, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+u.token)
	req.Header.Set("Content-Type", "application/json")

	resp, err := u.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("upstash status %d: %s", resp.StatusCode, string(body))
	}

	var res struct {
		Result json.RawMessage `json:"result"`
		Error  string          `json:"error"`
	}
	if err := json.Unmarshal(body, &res); err != nil {
		return nil, err
	}
	if res.Error != "" {
		return nil, fmt.Errorf("upstash error: %s", res.Error)
	}
	return res.Result, nil
}

func (u *upstashBackend) LoadAccount(accountID string) (*store.Snapshot, bool, error) {
	res, err := u.doCommand("GET", accountStorageKey(accountID))
	if err != nil {
		return nil, false, err
	}
	if len(res) == 0 || bytes.Equal(bytes.TrimSpace(res), []byte("null")) {
		return nil, false, nil
	}
	var encoded string
	if err := json.Unmarshal(res, &encoded); err != nil {
		return nil, false, err
	}
	var snap store.Snapshot
	if err := json.Unmarshal([]byte(encoded), &snap); err != nil {
		return nil, false, err
	}
	return &snap, true, nil
}

func (u *upstashBackend) SaveAccount(accountID string, snap store.Snapshot) error {
	raw, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	_, err = u.doCommand("SET", accountStorageKey(accountID), string(raw))
	return err
}

func (u *upstashBackend) LoadSecret(key string) (string, bool, error) {
	res, err := u.doCommand("GET", "ewu_sec_"+key)
	if err != nil || len(res) == 0 || bytes.Equal(bytes.TrimSpace(res), []byte("null")) {
		return "", false, err
	}
	var val string
	if err := json.Unmarshal(res, &val); err != nil {
		return "", false, err
	}
	return val, val != "", nil
}

func (u *upstashBackend) SaveSecret(key, value string) error {
	_, err := u.doCommand("SET", "ewu_sec_"+key, value)
	return err
}

// supabaseBackend persists account snapshots via Supabase PostgREST API.
type supabaseBackend struct {
	baseURL  string
	apiKey   string
	table    string
	localDir string
	http     *http.Client
}

func (s *supabaseBackend) Mode() string            { return "supabase" }
func (s *supabaseBackend) IsPersistentCloud() bool { return true }

func (s *supabaseBackend) LoadAccount(accountID string) (*store.Snapshot, bool, error) {
	key := accountStorageKey(accountID)
	endpoint := fmt.Sprintf("%s/rest/v1/%s?account_id=eq.%s&select=snapshot&limit=1",
		s.baseURL, url.PathEscape(s.table), url.QueryEscape(key))

	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("apikey", s.apiKey)
	req.Header.Set("Authorization", "Bearer "+s.apiKey)

	resp, err := s.http.Do(req)
	if err != nil {
		return nil, false, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, false, err
	}
	if resp.StatusCode >= 300 {
		return nil, false, fmt.Errorf("supabase status %d: %s", resp.StatusCode, string(body))
	}

	var rows []struct {
		Snapshot store.Snapshot `json:"snapshot"`
	}
	if err := json.Unmarshal(body, &rows); err != nil {
		return nil, false, err
	}
	if len(rows) == 0 {
		return nil, false, nil
	}
	return &rows[0].Snapshot, true, nil
}

func (s *supabaseBackend) SaveAccount(accountID string, snap store.Snapshot) error {
	key := accountStorageKey(accountID)
	endpoint := fmt.Sprintf("%s/rest/v1/%s?on_conflict=account_id", s.baseURL, url.PathEscape(s.table))

	row := struct {
		AccountID string         `json:"account_id"`
		Snapshot  store.Snapshot `json:"snapshot"`
		UpdatedAt time.Time      `json:"updated_at"`
	}{
		AccountID: key,
		Snapshot:  snap,
		UpdatedAt: time.Now().UTC(),
	}
	payload, err := json.Marshal([]any{row})
	if err != nil {
		return err
	}

	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("apikey", s.apiKey)
	req.Header.Set("Authorization", "Bearer "+s.apiKey)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Prefer", "resolution=merge-duplicates,return=minimal")

	resp, err := s.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("supabase save status %d: %s", resp.StatusCode, string(body))
	}
	return nil
}

func (s *supabaseBackend) LoadSecret(key string) (string, bool, error) {
	lb := &localBackend{dir: s.localDir}
	return lb.LoadSecret(key)
}

func (s *supabaseBackend) SaveSecret(key, value string) error {
	lb := &localBackend{dir: s.localDir}
	return lb.SaveSecret(key, value)
}
