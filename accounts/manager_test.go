package accounts

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	_ "modernc.org/sqlite"

	"ewu-portal/backend/store"
)

func TestMultiDeviceAuthSharesStateAndIsolatesAccounts(t *testing.T) {
	portalSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(`<input name="FirstNo" value="1" /><input name="SecondNo" value="2" />`))
				return
			}
			_ = r.ParseForm()
			u := r.FormValue("Username")
			p := r.FormValue("Password")
			if (u == "2025-3-60-062" && p == "pass-a") || (u == "2025-1-60-010" && p == "pass-b") {
				http.Redirect(w, r, "/Home/Dashboard", http.StatusFound)
				return
			}
			http.Redirect(w, r, "/Account/Login", http.StatusFound)
		case "/Home/Dashboard", "/Account/Login":
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer portalSrv.Close()

	memCloud := newMemoryCloud()
	mgr := NewManager(memCloud, portalSrv.URL)

	// Phone logs in as Student A and adds a course
	phoneCtx, phoneToken, err := mgr.Authenticate("2025-3-60-062", "pass-a")
	if err != nil {
		t.Fatalf("phone auth failed: %v", err)
	}
	_, _ = phoneCtx.Store.AddToWatchlist("CSE110", "9", 40, 38)
	phoneCtx.Monitor.Stop() // Pausing must NOT erase the course!

	if len(phoneCtx.Store.GetWatchlist()) != 1 {
		t.Fatalf("expected watchlist to remain after pause")
	}

	// Laptop logs in with the SAME Student A credentials
	laptopCtx, laptopToken, err := mgr.Authenticate("2025-3-60-062", "pass-a")
	if err != nil {
		t.Fatalf("laptop auth failed: %v", err)
	}
	if laptopCtx != phoneCtx {
		t.Fatalf("expected phone and laptop to share the same AccountContext")
	}
	if len(laptopCtx.Store.GetWatchlist()) != 1 {
		t.Fatalf("laptop should see phone's watched course, got %d", len(laptopCtx.Store.GetWatchlist()))
	}

	// Token verification works across both devices
	verified, err := mgr.VerifyToken(laptopToken)
	if err != nil || verified.ID != "2025-3-60-062" {
		t.Fatalf("VerifyToken(laptop) failed: %v", err)
	}
	verifiedPhone, err := mgr.VerifyToken(phoneToken)
	if err != nil || verifiedPhone.ID != "2025-3-60-062" {
		t.Fatalf("VerifyToken(phone) failed: %v", err)
	}

	// Student B gets a completely isolated account
	otherCtx, _, err := mgr.Authenticate("2025-1-60-010", "pass-b")
	if err != nil {
		t.Fatalf("student B auth failed: %v", err)
	}
	if len(otherCtx.Store.GetWatchlist()) != 0 {
		t.Fatalf("student B should not see student A watchlist")
	}
	otherCtx.Monitor.Stop()

	// Simulate full server restart (new Manager using same Cloud DB) -> state & tokens survive!
	mgrAfterRestart := NewManager(memCloud, portalSrv.URL)
	restoredCtx, err := mgrAfterRestart.VerifyToken(phoneToken)
	if err != nil {
		t.Fatalf("expected token and cloud state to survive server restart: %v", err)
	}
	defer restoredCtx.Monitor.Stop()
	wl := restoredCtx.Store.GetWatchlist()
	if len(wl) != 1 || wl[0].CourseCode != "CSE110" || wl[0].SectionName != "9" {
		t.Fatalf("expected CSE110 sec 9 restored from cloud DB, got %+v", wl)
	}
}

func TestUpstashBackendRoundTrip(t *testing.T) {
	var mu sync.Mutex
	kv := make(map[string]string)

	upSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer test-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var args []string
		_ = json.NewDecoder(r.Body).Decode(&args)
		mu.Lock()
		defer mu.Unlock()

		switch strings.ToUpper(args[0]) {
		case "SET":
			kv[args[1]] = args[2]
			_ = json.NewEncoder(w).Encode(map[string]any{"result": "OK"})
		case "GET":
			val, ok := kv[args[1]]
			if !ok {
				_ = json.NewEncoder(w).Encode(map[string]any{"result": nil})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"result": val})
		}
	}))
	defer upSrv.Close()

	ub := &upstashBackend{
		baseURL: upSrv.URL,
		token:   "test-token",
		http:    upSrv.Client(),
	}

	snap := store.Snapshot{
		Revision: 3,
		Watchlist: []store.WatchedCourse{
			{ID: "CSE200_1", CourseCode: "CSE200", SectionName: "1"},
		},
		Settings: store.Settings{NotificationEmail: "test@example.com", PollIntervalMinutes: 4, SelectedSemesterID: 140},
	}
	if err := ub.SaveAccount("2025-3-60-062", snap); err != nil {
		t.Fatalf("SaveAccount failed: %v", err)
	}

	loaded, found, err := ub.LoadAccount("2025-3-60-062")
	if err != nil || !found {
		t.Fatalf("LoadAccount failed: found=%v err=%v", found, err)
	}
	if loaded.Revision != 3 || len(loaded.Watchlist) != 1 || loaded.Watchlist[0].CourseCode != "CSE200" {
		t.Fatalf("unexpected loaded snapshot: %+v", loaded)
	}
}

func TestSQLitePersistenceAndPasswordEncryptionAtRest(t *testing.T) {
	portalSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(`<input name="FirstNo" value="1" /><input name="SecondNo" value="2" />`))
				return
			}
			_ = r.ParseForm()
			if r.FormValue("Username") == "2025-3-60-062" && r.FormValue("Password") == "super-secret-pass" {
				http.Redirect(w, r, "/Home/Dashboard", http.StatusFound)
				return
			}
			http.Redirect(w, r, "/Account/Login", http.StatusFound)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer portalSrv.Close()

	dbPath := filepath.Join(t.TempDir(), "ewu-test.db")
	be1, err := NewSQLitePersistence(dbPath, false)
	if err != nil {
		t.Fatalf("NewSQLitePersistence failed: %v", err)
	}

	mgr1 := NewManager(be1, portalSrv.URL)
	ctx1, token, err := mgr1.Authenticate("2025-3-60-062", "super-secret-pass")
	if err != nil {
		t.Fatalf("Authenticate failed: %v", err)
	}
	ctx1.Monitor.Stop()
	if _, err := ctx1.Store.AddToWatchlist("CSE302", "2", 40, 38); err != nil {
		t.Fatalf("AddToWatchlist failed: %v", err)
	}
	if c, ok := be1.(interface{ Close() error }); ok {
		_ = c.Close()
	}

	// Verify password stored in SQLite is encrypted and not plaintext
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open failed: %v", err)
	}

	var storedJSON string
	if err := rawDB.QueryRow(`SELECT snapshot FROM ewu_accounts LIMIT 1`).Scan(&storedJSON); err != nil {
		_ = rawDB.Close()
		t.Fatalf("raw query failed: %v", err)
	}
	_ = rawDB.Close()
	if !strings.Contains(storedJSON, encSecretPrefix) {
		t.Fatalf("expected encrypted password prefix %q in SQLite row, got: %s", encSecretPrefix, storedJSON)
	}
	if strings.Contains(storedJSON, "super-secret-pass") {
		t.Fatalf("plaintext password leaked in SQLite snapshot: %s", storedJSON)
	}

	// Simulate full server restart with a fresh SQLite handle and Manager
	be2, err := NewSQLitePersistence(dbPath, false)
	if err != nil {
		t.Fatalf("NewSQLitePersistence reopen failed: %v", err)
	}
	defer func() {
		if c, ok := be2.(interface{ Close() error }); ok {
			_ = c.Close()
		}
	}()
	mgr2 := NewManager(be2, portalSrv.URL)
	ctx2, err := mgr2.VerifyToken(token)
	if err != nil {
		t.Fatalf("VerifyToken after SQLite restart failed: %v", err)
	}
	defer ctx2.Monitor.Stop()
	u, p := ctx2.Store.GetPortalCredentials()
	if u != "2025-3-60-062" || p != "super-secret-pass" {
		t.Fatalf("restored credentials mismatch: %q / %q", u, p)
	}
	wl := ctx2.Store.GetWatchlist()
	if len(wl) != 1 || wl[0].CourseCode != "CSE302" || wl[0].SectionName != "2" {
		t.Fatalf("restored watchlist mismatch: %+v", wl)
	}
}

func TestTursoBackendRoundTrip(t *testing.T) {
	var mu sync.Mutex
	accountsTable := make(map[string]string)

	tursoSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v2/pipeline" || r.Method != http.MethodPost {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer turso-test-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req struct {
			Requests []struct {
				Type string `json:"type"`
				Stmt *struct {
					SQL  string `json:"sql"`
					Args []struct {
						Type  string `json:"type"`
						Value string `json:"value"`
					} `json:"args"`
				} `json:"stmt"`
			} `json:"requests"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		var results []map[string]any
		mu.Lock()
		defer mu.Unlock()

		for _, item := range req.Requests {
			if item.Type == "close" {
				results = append(results, map[string]any{"type": "ok"})
				continue
			}
			sqlText := ""
			if item.Stmt != nil {
				sqlText = strings.TrimSpace(item.Stmt.SQL)
			}
			switch {
			case strings.HasPrefix(sqlText, "CREATE TABLE"):
				results = append(results, map[string]any{
					"type":     "ok",
					"response": map[string]any{"result": map[string]any{"rows": [][]any{}}},
				})
			case strings.HasPrefix(sqlText, "INSERT INTO ewu_accounts"):
				accountsTable[item.Stmt.Args[0].Value] = item.Stmt.Args[1].Value
				results = append(results, map[string]any{
					"type":     "ok",
					"response": map[string]any{"result": map[string]any{"rows": [][]any{}}},
				})
			case strings.HasPrefix(sqlText, "SELECT snapshot FROM ewu_accounts"):
				val, ok := accountsTable[item.Stmt.Args[0].Value]
				rows := [][]any{}
				if ok {
					rows = append(rows, []any{map[string]any{"type": "text", "value": val}})
				}
				results = append(results, map[string]any{
					"type":     "ok",
					"response": map[string]any{"result": map[string]any{"rows": rows}},
				})
			default:
				results = append(results, map[string]any{
					"type":     "ok",
					"response": map[string]any{"result": map[string]any{"rows": [][]any{}}},
				})
			}
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": results})
	}))
	defer tursoSrv.Close()

	tb := newTursoBackend(tursoSrv.URL, "turso-test-token")
	snap := store.Snapshot{
		Revision: 5,
		Watchlist: []store.WatchedCourse{
			{ID: "CSE405_1", CourseCode: "CSE405", SectionName: "1"},
		},
		Settings: store.Settings{NotificationEmail: "turso@example.com", PollIntervalMinutes: 3, SelectedSemesterID: 140},
	}
	if err := tb.SaveAccount("2025-3-60-062", snap); err != nil {
		t.Fatalf("Turso SaveAccount failed: %v", err)
	}
	loaded, found, err := tb.LoadAccount("2025-3-60-062")
	if err != nil || !found {
		t.Fatalf("Turso LoadAccount failed: found=%v err=%v", found, err)
	}
	if loaded.Revision != 5 || len(loaded.Watchlist) != 1 || loaded.Watchlist[0].CourseCode != "CSE405" {
		t.Fatalf("unexpected Turso loaded snapshot: %+v", loaded)
	}
}

type memoryCloud struct {
	mu      sync.Mutex
	snaps   map[string]store.Snapshot
	secrets map[string]string
}

func newMemoryCloud() *memoryCloud {
	return &memoryCloud{
		snaps:   make(map[string]store.Snapshot),
		secrets: make(map[string]string),
	}
}

func (m *memoryCloud) Mode() string            { return "memory-cloud" }
func (m *memoryCloud) IsPersistentCloud() bool { return true }

func (m *memoryCloud) LoadAccount(accountID string) (*store.Snapshot, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.snaps[NormalizeAccountID(accountID)]
	if !ok {
		return nil, false, nil
	}
	return &s, true, nil
}

func (m *memoryCloud) SaveAccount(accountID string, snap store.Snapshot) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.snaps[NormalizeAccountID(accountID)] = snap
	return nil
}

func (m *memoryCloud) LoadSecret(key string) (string, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.secrets[key]
	return v, ok, nil
}

func (m *memoryCloud) SaveSecret(key, value string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.secrets[key] = value
	return nil
}
