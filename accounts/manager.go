package accounts

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"time"

	"ewu-portal/backend/config"
	"ewu-portal/backend/monitor"
	"ewu-portal/backend/scraper"
	"ewu-portal/backend/store"
)

var (
	ErrInvalidToken = errors.New("session expired, please sign in again")
	ErrBadPassword  = errors.New("invalid EWU Student ID or password")
)

// AccountContext bundles an isolated student's store, scraper session, and monitor loop.
type AccountContext struct {
	ID      string
	Store   *store.Store
	Client  *scraper.Client
	Monitor *monitor.Monitor
}

// Manager orchestrates per-account runtimes, persistence, and HMAC session tokens.
type Manager struct {
	mu            sync.RWMutex
	accounts      map[string]*AccountContext
	cloud         PersistenceBackend
	tokenSecret   []byte
	portalBaseURL string
	admin         *AdminService
	startedAt     time.Time
}

// NewManager creates an AccountManager backed by the given PersistenceBackend.
func NewManager(cloud PersistenceBackend, portalBaseURL string) *Manager {
	if cloud == nil {
		cloud = &localBackend{dir: "data"}
	}
	secret := resolveSessionSecret(cloud)
	return &Manager{
		accounts:      make(map[string]*AccountContext),
		cloud:         cloud,
		tokenSecret:   secret,
		portalBaseURL: portalBaseURL,
		admin:         newAdminService(cloud, secret),
		startedAt:     time.Now(),
	}
}

// NewSingleAccountManager wraps an existing client/store/monitor as the default account (for legacy tests).
func NewSingleAccountManager(client *scraper.Client, st *store.Store, mon *monitor.Monitor) *Manager {
	if st == nil {
		st = store.Global
	}
	if mon == nil {
		mon = monitor.NewWithStore(client, st)
	}
	cloud := newMemoryPersistence()
	secret := make([]byte, 32)
	_, _ = rand.Read(secret)

	defID := NormalizeAccountID("default")
	ctx := &AccountContext{
		ID:      defID,
		Store:   st,
		Client:  client,
		Monitor: mon,
	}
	return &Manager{
		accounts:    map[string]*AccountContext{defID: ctx},
		cloud:       cloud,
		tokenSecret: secret,
		admin:       newAdminService(cloud, secret),
		startedAt:   time.Now(),
	}
}

func resolveSessionSecret(cloud PersistenceBackend) []byte {
	if envSec := strings.TrimSpace(os.Getenv("SESSION_SECRET")); envSec != "" {
		sum := sha256.Sum256([]byte(envSec))
		return sum[:]
	}
	if saved, ok, err := cloud.LoadSecret("session_secret"); err == nil && ok && saved != "" {
		if decoded, decErr := hex.DecodeString(saved); decErr == nil && len(decoded) >= 16 {
			return decoded
		}
	}
	buf := make([]byte, 32)
	_, _ = rand.Read(buf)
	_ = cloud.SaveSecret("session_secret", hex.EncodeToString(buf))
	return buf
}

func NormalizeAccountID(username string) string {
	clean := strings.ToUpper(strings.TrimSpace(username))
	if clean == "" {
		return "default"
	}
	return clean
}

func (m *Manager) StorageMode() string {
	return m.cloud.Mode()
}

func (m *Manager) IsPersistentCloud() bool {
	return m.cloud.IsPersistentCloud()
}

// Admin returns the AdminService managing site access, admin auth, and analytics.
func (m *Manager) Admin() *AdminService {
	return m.admin
}

// AdminOverview returns live + persisted telemetry, access controls, accounts, and visitor sessions.
func (m *Manager) AdminOverview() AdminOverview {
	m.mu.RLock()
	active := make(map[string]*AccountContext, len(m.accounts))
	for k, v := range m.accounts {
		active[k] = v
	}
	m.mu.RUnlock()
	return m.admin.Overview(active, m.StorageMode(), m.IsPersistentCloud(), m.startedAt)
}

// FlushAllPortalCaches clears cached course/department responses across all active accounts.
func (m *Manager) FlushAllPortalCaches() int {
	m.mu.RLock()
	clients := make([]*scraper.Client, 0, len(m.accounts))
	for _, ctx := range m.accounts {
		if ctx != nil && ctx.Client != nil {
			clients = append(clients, ctx.Client)
		}
	}
	m.mu.RUnlock()

	for _, c := range clients {
		c.InvalidateCaches()
	}
	return len(clients)
}

// SetAccountMonitor starts or pauses the background monitor for a loaded or persisted student account.
func (m *Manager) SetAccountMonitor(accountID string, running bool) (bool, error) {
	id := NormalizeAccountID(accountID)
	if id == "" || strings.EqualFold(id, "default") {
		return false, errors.New("invalid accountId")
	}
	ctx := m.GetOrLoad(id)
	if ctx.Monitor == nil {
		return false, errors.New("monitor unavailable")
	}
	if running {
		if !ctx.Store.HasPortalCredentials() {
			return false, errors.New("student account has no saved portal credentials")
		}
		ctx.Monitor.Start()
	} else {
		ctx.Monitor.Stop()
	}
	return ctx.Monitor.IsRunning(), nil
}

// PauseNonAdminMonitors stops running monitors for all active accounts except exemptAccountID.
func (m *Manager) PauseNonAdminMonitors(exemptAccountID string) int {
	exempt := NormalizeAccountID(exemptAccountID)
	m.mu.RLock()
	targets := make([]*AccountContext, 0, len(m.accounts))
	for id, ctx := range m.accounts {
		if id != exempt && ctx != nil && ctx.Monitor != nil && ctx.Monitor.IsRunning() {
			targets = append(targets, ctx)
		}
	}
	m.mu.RUnlock()

	for _, ctx := range targets {
		ctx.Monitor.Stop()
	}
	return len(targets)
}

// Close releases underlying persistence resources (such as a local SQLite connection).
func (m *Manager) Close() error {
	if c, ok := m.cloud.(interface{ Close() error }); ok {
		return c.Close()
	}
	return nil
}

// DefaultAccount returns or initializes the fallback "default" account (for unauthenticated local/.env setups).
func (m *Manager) DefaultAccount() *AccountContext {
	return m.GetOrLoad("default")
}

// GetOrLoad returns an active AccountContext from memory, or hydrates it from persistent storage.
func (m *Manager) GetOrLoad(accountID string) *AccountContext {
	id := NormalizeAccountID(accountID)

	m.mu.RLock()
	if ctx, ok := m.accounts[id]; ok {
		m.mu.RUnlock()
		return ctx
	}
	m.mu.RUnlock()

	m.mu.Lock()
	defer m.mu.Unlock()
	if ctx, ok := m.accounts[id]; ok {
		return ctx
	}

	var defaultEmail string
	var defaultPoll int = 4
	if config.App != nil {
		defaultEmail = config.App.NotificationEmail
		if config.App.PollIntervalMinutes > 0 {
			defaultPoll = config.App.PollIntervalMinutes
		}
	}

	var st *store.Store
	onSave := func(snap store.Snapshot) {
		if m.admin != nil {
			m.admin.RecordAccountActivity(id, snap.Credentials.Username, snap)
		}
		if snap.Credentials.Password != "" {
			if enc, err := encryptSecret(m.tokenSecret, snap.Credentials.Password); err != nil {
				log.Printf("[accounts] Failed to encrypt password for %s: %v", id, err)
			} else {
				snap.Credentials.Password = enc
			}
		}
		if err := m.cloud.SaveAccount(id, snap); err != nil {
			log.Printf("[accounts] Failed to persist account %s: %v", id, err)
		}
	}
	st = store.NewAccountStore(defaultEmail, defaultPoll, 140, "", onSave)

	// Load existing state from cloud/local storage if available
	if snap, found, err := m.cloud.LoadAccount(id); err != nil {
		log.Printf("[accounts] Failed to load account %s: %v", id, err)
	} else if found && snap != nil {
		if snap.Credentials.Password != "" {
			if dec, err := decryptSecret(m.tokenSecret, snap.Credentials.Password); err != nil {
				log.Printf("[accounts] Failed to decrypt password for %s (clear and re-login if secret changed): %v", id, err)
				snap.Credentials.Password = ""
			} else {
				snap.Credentials.Password = dec
			}
		}
		st.ApplySnapshot(*snap)
		log.Printf("[accounts] Restored account %s (rev %d, %d watched)", id, snap.Revision, len(snap.Watchlist))
	}

	var client *scraper.Client
	if m.portalBaseURL != "" {
		client = scraper.NewClientWithBaseURL(m.portalBaseURL)
	} else {
		client = scraper.NewClient()
	}
	client.SetCredentialsProvider(st.GetPortalCredentials)

	mon := monitor.NewWithStore(client, st)
	ctx := &AccountContext{
		ID:      id,
		Store:   st,
		Client:  client,
		Monitor: mon,
	}
	m.accounts[id] = ctx

	if st.GetStatus().IsRunning {
		mon.Start()
	}
	return ctx
}

// Authenticate verifies a student's EWU portal ID + password, loads/creates their isolated AccountContext,
// and returns a signed multi-device session token.
func (m *Manager) Authenticate(username, password string) (*AccountContext, string, error) {
	cleanUser := strings.TrimSpace(username)
	if cleanUser == "" || password == "" {
		return nil, "", ErrBadPassword
	}

	ctx := m.GetOrLoad(cleanUser)
	storedUser, storedPass := ctx.Store.GetPortalCredentials()

	// Fast path: if this account already has matching credentials stored (e.g. second device logging in),
	// preserve its active EWU session and caches while ensuring login is still valid.
	if strings.EqualFold(storedUser, cleanUser) && subtle.ConstantTimeCompare([]byte(storedPass), []byte(password)) == 1 {
		if err := ctx.Client.EnsureLoggedIn(); err != nil {
			ctx.Store.SetLoginStatus("Login Error: " + err.Error())
			return nil, "", err
		}
		ctx.Store.SetLoginStatus("Connected ✓")
		if !ctx.Monitor.IsRunning() && ctx.Store.Revision() == 0 {
			ctx.Monitor.Start()
		}
		return ctx, m.issueToken(ctx.ID, password), nil
	}

	wasNew := !ctx.Store.HasPortalCredentials()
	if !wasNew {
		// Probe with a temporary client so a typo doesn't break an active session on another device
		var probeClient *scraper.Client
		if m.portalBaseURL != "" {
			probeClient = scraper.NewClientWithBaseURL(m.portalBaseURL)
		} else {
			probeClient = scraper.NewClient()
		}
		probeClient.SetCredentialsProvider(func() (string, string) {
			return cleanUser, password
		})
		if err := probeClient.Login(); err != nil {
			return nil, "", err
		}
	}

	ctx.Store.SetPortalCredentials(cleanUser, password)
	ctx.Client.InvalidateSession()
	ctx.Client.InvalidateCaches()

	if err := ctx.Client.Login(); err != nil {
		if wasNew {
			ctx.Store.ClearPortalCredentials()
		}
		ctx.Store.SetLoginStatus("Login Error: " + err.Error())
		return nil, "", err
	}

	ctx.Store.SetLoginStatus("Connected ✓")
	if !ctx.Monitor.IsRunning() {
		ctx.Monitor.Start()
	} else {
		ctx.Monitor.TriggerPoll()
	}

	return ctx, m.issueToken(ctx.ID, password), nil
}

func passwordFingerprint(password string) string {
	sum := sha256.Sum256([]byte(password))
	return hex.EncodeToString(sum[:8])
}

func (m *Manager) sign(payload string) string {
	mac := hmac.New(sha256.New, m.tokenSecret)
	mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}

func (m *Manager) issueToken(accountID, password string) string {
	b64ID := base64.RawURLEncoding.EncodeToString([]byte(accountID))
	fp := passwordFingerprint(password)
	payload := b64ID + "." + fp
	return payload + "." + m.sign(payload)
}

// VerifyToken validates a Bearer session token and returns the corresponding AccountContext.
func (m *Manager) VerifyToken(token string) (*AccountContext, error) {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 {
		return nil, ErrInvalidToken
	}
	payload := parts[0] + "." + parts[1]
	expectedSig := m.sign(payload)
	if !hmac.Equal([]byte(parts[2]), []byte(expectedSig)) {
		return nil, ErrInvalidToken
	}
	rawID, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil || len(rawID) == 0 {
		return nil, ErrInvalidToken
	}
	ctx := m.GetOrLoad(string(rawID))
	_, storedPass := ctx.Store.GetPortalCredentials()
	if storedPass == "" {
		return nil, ErrInvalidToken
	}
	if !hmac.Equal([]byte(parts[1]), []byte(passwordFingerprint(storedPass))) {
		return nil, ErrInvalidToken
	}
	return ctx, nil
}

const encSecretPrefix = "enc:v1:"

func deriveEncryptionKey(secret []byte) []byte {
	sum := sha256.Sum256(secret)
	return sum[:]
}

func encryptSecret(secret []byte, plaintext string) (string, error) {
	if plaintext == "" || strings.HasPrefix(plaintext, encSecretPrefix) {
		return plaintext, nil
	}
	block, err := aes.NewCipher(deriveEncryptionKey(secret))
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return encSecretPrefix + base64.StdEncoding.EncodeToString(sealed), nil
}

func decryptSecret(secret []byte, stored string) (string, error) {
	if stored == "" || !strings.HasPrefix(stored, encSecretPrefix) {
		return stored, nil
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(stored, encSecretPrefix))
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(deriveEncryptionKey(secret))
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(raw) < gcm.NonceSize() {
		return "", errors.New("ciphertext too short")
	}
	nonce, ciphertext := raw[:gcm.NonceSize()], raw[gcm.NonceSize():]
	plaintext, err := gcm.Open(nil, nonce, ciphertext, nil)
	if err != nil {
		return "", err
	}
	return string(plaintext), nil
}
