package accounts

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"ewu-portal/backend/store"
)

type AccessMode string

const (
	AccessPublic    AccessMode = "public"
	AccessAdminOnly AccessMode = "admin_only"

	adminStateSecretKey       = "admin_state_v1"
	adminPassSecretKey        = "admin_password_hash"
	adminTokenPrefix          = "adm"
	adminTokenTTL             = 7 * 24 * time.Hour
	maxVisitorRecords         = 1000
	maxRecentVisitorsOut      = 50
	maxDailyHistory           = 14
	visitPersistThrottle      = 10 * time.Second
	adminRateLimitWindow      = 5 * time.Minute
	adminRateLimitMaxAttempts = 8
	defaultLockMessage        = "Access is temporarily restricted to administrators. Please check back later."
)

var (
	ErrAdminNotConfigured  = errors.New("admin passcode has not been configured yet")
	ErrAdminAlreadySetup   = errors.New("admin passcode is already configured")
	ErrAdminEnvManaged     = errors.New("admin passcode is managed by the ADMIN_PASSWORD environment variable")
	ErrInvalidAdminAuth    = errors.New("invalid admin passcode or expired session")
	ErrAdminRateLimited    = errors.New("too many failed attempts, please wait 5 minutes")
	ErrAdminPasswordLength = errors.New("admin passcode must be at least 6 characters")
)

// SitePolicy controls who can access the application and when.
type SitePolicy struct {
	AccessMode        AccessMode `json:"accessMode"`
	ScheduleEnabled   bool       `json:"scheduleEnabled"`
	ScheduleStart     string     `json:"scheduleStart"`
	ScheduleEnd       string     `json:"scheduleEnd"`
	TimezoneOffsetMin int        `json:"timezoneOffsetMin"`
	LockUntilUnix     int64      `json:"lockUntilUnix"`
	LockMessage       string     `json:"lockMessage"`
	Announcement      string     `json:"announcement"`
	PauseOnLock       bool       `json:"pauseOnLock"`
	BlockedUsers      []string   `json:"blockedUsers"`
	UpdatedAt         string     `json:"updatedAt"`
}

// VisitorRecord summarizes a unique browser/visitor without storing full raw IP addresses.
type VisitorRecord struct {
	VisitorID     string `json:"visitorId"`
	MaskedIP      string `json:"maskedIp"`
	DeviceSummary string `json:"deviceSummary"`
	LastPath      string `json:"lastPath"`
	Role          string `json:"role"`
	Visits        int64  `json:"visits"`
	FirstSeenAt   string `json:"firstSeenAt"`
	LastSeenAt    string `json:"lastSeenAt"`
	lastSeenUnix  int64
}

// AdminAccountSummary exposes non-secret per-student runtime and watchlist stats.
type AdminAccountSummary struct {
	AccountID          string `json:"accountId"`
	DisplayID          string `json:"displayId"`
	HasCredentials     bool   `json:"hasCredentials"`
	HasEmail           bool   `json:"hasEmail"`
	WatchedCount       int    `json:"watchedCount"`
	SelectedSemesterID int    `json:"selectedSemesterId"`
	LoginStatus        string `json:"loginStatus"`
	IsRunning          bool   `json:"isRunning"`
	Blocked            bool   `json:"blocked"`
	PollCount          int    `json:"pollCount"`
	LastPollAt         string `json:"lastPollAt"`
	UpdatedAt          string `json:"updatedAt"`
}

// PublicSiteStatus is safe to expose to every browser so the UI knows whether access is locked.
type PublicSiteStatus struct {
	Locked            bool       `json:"locked"`
	AccessMode        AccessMode `json:"accessMode"`
	ScheduleEnabled   bool       `json:"scheduleEnabled"`
	ScheduleStart     string     `json:"scheduleStart"`
	ScheduleEnd       string     `json:"scheduleEnd"`
	TimezoneOffsetMin int        `json:"timezoneOffsetMin"`
	LockUntilUnix     int64      `json:"lockUntilUnix"`
	LockMessage       string     `json:"lockMessage"`
	Announcement      string     `json:"announcement"`
	AdminConfigured   bool       `json:"adminConfigured"`
	UserBlocked       bool       `json:"userBlocked"`
}

// DailyVisitStat reports visits per YYYY-MM-DD day in server local/site offset.
type DailyVisitStat struct {
	Date   string `json:"date"`
	Visits int64  `json:"visits"`
}

// AdminOverview powers the Admin Panel UI with live telemetry, controls, users, and visitor logs.
type AdminOverview struct {
	Policy            SitePolicy            `json:"policy"`
	LockedNow         bool                  `json:"lockedNow"`
	EffectiveReason   string                `json:"effectiveReason"`
	LockUntilUnix     int64                 `json:"lockUntilUnix"`
	AdminConfigured   bool                  `json:"adminConfigured"`
	UsesEnvPassword   bool                  `json:"usesEnvPassword"`
	TotalVisits       int64                 `json:"totalVisits"`
	VisitsToday       int64                 `json:"visitsToday"`
	UniqueVisitors    int                   `json:"uniqueVisitors"`
	ActiveVisitors15m int                   `json:"activeVisitors15m"`
	TotalAccounts     int                   `json:"totalAccounts"`
	ActiveMonitors    int                   `json:"activeMonitors"`
	TotalWatchedItems int                   `json:"totalWatchedItems"`
	DailyVisits       []DailyVisitStat      `json:"dailyVisits"`
	Accounts          []AdminAccountSummary `json:"accounts"`
	RecentVisitors    []VisitorRecord       `json:"recentVisitors"`
	StorageMode       string                `json:"storageMode"`
	PersistentStorage bool                  `json:"persistentStorage"`
	UptimeSeconds     int64                 `json:"uptimeSeconds"`
	Goroutines        int                   `json:"goroutines"`
	MemoryMB          float64               `json:"memoryMb"`
}

type adminPersistedState struct {
	Policy      SitePolicy                      `json:"policy"`
	TotalVisits int64                           `json:"totalVisits"`
	DailyVisits map[string]int64                `json:"dailyVisits"`
	Visitors    map[string]*VisitorRecord       `json:"visitors"`
	Accounts    map[string]*AdminAccountSummary `json:"accounts"`
}

// AdminService manages admin authentication, website access control, and visitor analytics.
type AdminService struct {
	mu           sync.RWMutex
	cloud        PersistenceBackend
	tokenSecret  []byte
	passwordHash string
	state        adminPersistedState
	lastPersist  time.Time
	failedByIP   map[string][]time.Time
}

func defaultSitePolicy() SitePolicy {
	return SitePolicy{
		AccessMode:        AccessPublic,
		ScheduleEnabled:   false,
		ScheduleStart:     "23:00",
		ScheduleEnd:       "07:00",
		TimezoneOffsetMin: 360, // Asia/Dhaka (UTC+6)
		LockMessage:       defaultLockMessage,
		PauseOnLock:       false,
		BlockedUsers:      []string{},
	}
}

func newAdminService(cloud PersistenceBackend, tokenSecret []byte) *AdminService {
	svc := &AdminService{
		cloud:       cloud,
		tokenSecret: tokenSecret,
		state: adminPersistedState{
			Policy:      defaultSitePolicy(),
			DailyVisits: make(map[string]int64),
			Visitors:    make(map[string]*VisitorRecord),
			Accounts:    make(map[string]*AdminAccountSummary),
		},
		failedByIP: make(map[string][]time.Time),
	}

	if cloud != nil {
		if rawHash, ok, err := cloud.LoadSecret(adminPassSecretKey); err == nil && ok {
			svc.passwordHash = strings.TrimSpace(rawHash)
		}
		if rawState, ok, err := cloud.LoadSecret(adminStateSecretKey); err == nil && ok && rawState != "" {
			var loaded adminPersistedState
			if err := json.Unmarshal([]byte(rawState), &loaded); err != nil {
				log.Printf("[admin] Failed to decode persisted admin state: %v", err)
			} else {
				if loaded.Policy.AccessMode == "" {
					loaded.Policy.AccessMode = AccessPublic
				}
				if loaded.Policy.TimezoneOffsetMin == 0 {
					loaded.Policy.TimezoneOffsetMin = 360
				}
				if loaded.Policy.ScheduleStart == "" {
					loaded.Policy.ScheduleStart = "23:00"
				}
				if loaded.Policy.ScheduleEnd == "" {
					loaded.Policy.ScheduleEnd = "07:00"
				}
				if loaded.Policy.LockMessage == "" {
					loaded.Policy.LockMessage = defaultLockMessage
				}
				if loaded.DailyVisits == nil {
					loaded.DailyVisits = make(map[string]int64)
				}
				if loaded.Visitors == nil {
					loaded.Visitors = make(map[string]*VisitorRecord)
				}
				if loaded.Accounts == nil {
					loaded.Accounts = make(map[string]*AdminAccountSummary)
				}
				for _, v := range loaded.Visitors {
					if t, err := time.Parse(time.RFC3339, v.LastSeenAt); err == nil {
						v.lastSeenUnix = t.Unix()
					}
				}
				svc.state = loaded
			}
		}
	}
	return svc
}

func (a *AdminService) envPassword() string {
	return strings.TrimSpace(os.Getenv("ADMIN_PASSWORD"))
}

// UsesEnvPassword reports whether ADMIN_PASSWORD is configured via environment variable.
func (a *AdminService) UsesEnvPassword() bool {
	return a.envPassword() != ""
}

// AdminConfigured reports whether an admin passcode is ready (env var or persisted hash).
func (a *AdminService) AdminConfigured() bool {
	if a.UsesEnvPassword() {
		return true
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.passwordHash != ""
}

func hashPasscodeWithSalt(saltHex, passcode string) string {
	mac := hmac.New(sha256.New, []byte(saltHex))
	mac.Write([]byte(passcode))
	return saltHex + ":" + hex.EncodeToString(mac.Sum(nil))
}

func makeSaltedPasscodeHash(passcode string) (string, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	return hashPasscodeWithSalt(hex.EncodeToString(salt), passcode), nil
}

func verifySaltedPasscodeHash(stored, candidate string) bool {
	parts := strings.Split(stored, ":")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return false
	}
	expected := hashPasscodeWithSalt(parts[0], candidate)
	return subtle.ConstantTimeCompare([]byte(stored), []byte(expected)) == 1
}

// SetupAdmin sets the initial admin passcode once when neither env nor stored passcode exists.
func (a *AdminService) SetupAdmin(passcode string) (string, error) {
	if a.UsesEnvPassword() {
		return "", ErrAdminEnvManaged
	}
	clean := strings.TrimSpace(passcode)
	if len(clean) < 6 {
		return "", ErrAdminPasswordLength
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.passwordHash != "" {
		return "", ErrAdminAlreadySetup
	}

	hashed, err := makeSaltedPasscodeHash(clean)
	if err != nil {
		return "", err
	}
	if a.cloud != nil {
		if err := a.cloud.SaveSecret(adminPassSecretKey, hashed); err != nil {
			return "", err
		}
	}
	a.passwordHash = hashed
	return a.issueAdminTokenLocked(), nil
}

// ChangeAdminPassword updates the stored admin passcode after verifying the current one.
func (a *AdminService) ChangeAdminPassword(currentPasscode, newPasscode string) (string, error) {
	if a.UsesEnvPassword() {
		return "", ErrAdminEnvManaged
	}
	cleanNew := strings.TrimSpace(newPasscode)
	if len(cleanNew) < 6 {
		return "", ErrAdminPasswordLength
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.passwordHash == "" {
		return "", ErrAdminNotConfigured
	}
	if !verifySaltedPasscodeHash(a.passwordHash, strings.TrimSpace(currentPasscode)) {
		return "", ErrInvalidAdminAuth
	}

	hashed, err := makeSaltedPasscodeHash(cleanNew)
	if err != nil {
		return "", err
	}
	if a.cloud != nil {
		if err := a.cloud.SaveSecret(adminPassSecretKey, hashed); err != nil {
			return "", err
		}
	}
	a.passwordHash = hashed
	return a.issueAdminTokenLocked(), nil
}

// AuthenticateAdmin validates the admin passcode (with IP rate limiting) and returns a signed token.
func (a *AdminService) AuthenticateAdmin(passcode, clientIP string) (string, error) {
	now := time.Now()
	ipKey := strings.TrimSpace(clientIP)
	if ipKey == "" {
		ipKey = "unknown"
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	if a.isRateLimitedLocked(ipKey, now) {
		return "", ErrAdminRateLimited
	}

	envPass := a.envPassword()
	if envPass == "" && a.passwordHash == "" {
		return "", ErrAdminNotConfigured
	}

	var matched bool
	if envPass != "" {
		candSum := sha256.Sum256([]byte(strings.TrimSpace(passcode)))
		envSum := sha256.Sum256([]byte(envPass))
		matched = subtle.ConstantTimeCompare(candSum[:], envSum[:]) == 1
	} else {
		matched = verifySaltedPasscodeHash(a.passwordHash, strings.TrimSpace(passcode))
	}

	if !matched {
		a.recordFailureLocked(ipKey, now)
		return "", ErrInvalidAdminAuth
	}

	delete(a.failedByIP, ipKey)
	return a.issueAdminTokenLocked(), nil
}

func (a *AdminService) isRateLimitedLocked(ip string, now time.Time) bool {
	attempts := a.failedByIP[ip]
	if len(attempts) == 0 {
		return false
	}
	cutoff := now.Add(-adminRateLimitWindow)
	kept := attempts[:0]
	for _, ts := range attempts {
		if ts.After(cutoff) {
			kept = append(kept, ts)
		}
	}
	a.failedByIP[ip] = kept
	return len(kept) >= adminRateLimitMaxAttempts
}

func (a *AdminService) recordFailureLocked(ip string, now time.Time) {
	a.failedByIP[ip] = append(a.failedByIP[ip], now)
}

func (a *AdminService) activePasswordDigestLocked() string {
	src := a.passwordHash
	if envPass := a.envPassword(); envPass != "" {
		src = "env:" + envPass
	}
	sum := sha256.Sum256([]byte(src))
	return hex.EncodeToString(sum[:8])
}

func (a *AdminService) signAdmin(payload string) string {
	mac := hmac.New(sha256.New, a.tokenSecret)
	mac.Write([]byte("admin:" + payload))
	return hex.EncodeToString(mac.Sum(nil))
}

func (a *AdminService) issueAdminTokenLocked() string {
	exp := time.Now().Add(adminTokenTTL).Unix()
	digest := a.activePasswordDigestLocked()
	payload := fmt.Sprintf("%s.%d.%s", adminTokenPrefix, exp, digest)
	return payload + "." + a.signAdmin(payload)
}

// VerifyAdminToken verifies an X-Admin-Token header value.
func (a *AdminService) VerifyAdminToken(token string) error {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 4 || parts[0] != adminTokenPrefix {
		return ErrInvalidAdminAuth
	}

	payload := parts[0] + "." + parts[1] + "." + parts[2]
	expectedSig := a.signAdmin(payload)
	if !hmac.Equal([]byte(parts[3]), []byte(expectedSig)) {
		return ErrInvalidAdminAuth
	}

	expUnix, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil || time.Now().Unix() > expUnix {
		return ErrInvalidAdminAuth
	}

	a.mu.RLock()
	defer a.mu.RUnlock()
	if !a.UsesEnvPassword() && a.passwordHash == "" {
		return ErrInvalidAdminAuth
	}
	if !hmac.Equal([]byte(parts[2]), []byte(a.activePasswordDigestLocked())) {
		return ErrInvalidAdminAuth
	}
	return nil
}

// GetPolicy returns a copy of the current site access policy.
func (a *AdminService) GetPolicy() SitePolicy {
	a.mu.RLock()
	defer a.mu.RUnlock()
	cp := a.state.Policy
	cp.BlockedUsers = append([]string(nil), a.state.Policy.BlockedUsers...)
	return cp
}

// UpdatePolicy validates and persists changes to the site access policy.
func (a *AdminService) UpdatePolicy(next SitePolicy) (SitePolicy, error) {
	if next.AccessMode != AccessAdminOnly {
		next.AccessMode = AccessPublic
	}
	if next.ScheduleEnabled {
		if _, ok := parseClockMinutes(next.ScheduleStart); !ok {
			return SitePolicy{}, errors.New("invalid scheduleStart (use HH:MM 24-hour format)")
		}
		if _, ok := parseClockMinutes(next.ScheduleEnd); !ok {
			return SitePolicy{}, errors.New("invalid scheduleEnd (use HH:MM 24-hour format)")
		}
	}
	if next.ScheduleStart == "" {
		next.ScheduleStart = "23:00"
	}
	if next.ScheduleEnd == "" {
		next.ScheduleEnd = "07:00"
	}
	if next.TimezoneOffsetMin < -720 || next.TimezoneOffsetMin > 840 {
		next.TimezoneOffsetMin = 360
	}
	if strings.TrimSpace(next.LockMessage) == "" {
		next.LockMessage = defaultLockMessage
	} else {
		next.LockMessage = strings.TrimSpace(next.LockMessage)
	}
	next.Announcement = strings.TrimSpace(next.Announcement)

	seenBlocked := make(map[string]struct{}, len(next.BlockedUsers))
	cleanBlocked := make([]string, 0, len(next.BlockedUsers))
	for _, raw := range next.BlockedUsers {
		norm := NormalizeAccountID(raw)
		if strings.EqualFold(norm, "default") || norm == "" {
			continue
		}
		if _, ok := seenBlocked[norm]; !ok {
			seenBlocked[norm] = struct{}{}
			cleanBlocked = append(cleanBlocked, norm)
		}
	}
	sort.Strings(cleanBlocked)
	next.BlockedUsers = cleanBlocked
	next.UpdatedAt = time.Now().UTC().Format(time.RFC3339)

	a.mu.Lock()
	a.state.Policy = next
	a.persistStateLocked(true)
	a.mu.Unlock()

	return a.GetPolicy(), nil
}

// ToggleBlockUser adds or removes a student ID from BlockedUsers.
func (a *AdminService) ToggleBlockUser(accountID string, blocked bool) SitePolicy {
	norm := NormalizeAccountID(accountID)
	if norm == "" || strings.EqualFold(norm, "default") {
		return a.GetPolicy()
	}

	a.mu.Lock()
	filtered := make([]string, 0, len(a.state.Policy.BlockedUsers)+1)
	found := false
	for _, id := range a.state.Policy.BlockedUsers {
		if id == norm {
			found = true
			if !blocked {
				continue
			}
		}
		filtered = append(filtered, id)
	}
	if blocked && !found {
		filtered = append(filtered, norm)
	}
	sort.Strings(filtered)
	a.state.Policy.BlockedUsers = filtered
	a.state.Policy.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	a.persistStateLocked(true)
	a.mu.Unlock()

	return a.GetPolicy()
}

// IsUserBlocked reports whether a specific student ID is blocked by the admin.
func (a *AdminService) IsUserBlocked(accountID string) bool {
	norm := NormalizeAccountID(accountID)
	if norm == "" || strings.EqualFold(norm, "default") {
		return false
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	for _, id := range a.state.Policy.BlockedUsers {
		if id == norm {
			return true
		}
	}
	return false
}

func parseClockMinutes(hhmm string) (int, bool) {
	parts := strings.Split(strings.TrimSpace(hhmm), ":")
	if len(parts) != 2 {
		return 0, false
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}

// EvaluateLock determines whether non-admin users are locked out at `now`.
func (a *AdminService) EvaluateLock(now time.Time) (locked bool, reason string, untilUnix int64) {
	a.mu.RLock()
	p := a.state.Policy
	a.mu.RUnlock()

	msg := strings.TrimSpace(p.LockMessage)
	if msg == "" {
		msg = defaultLockMessage
	}

	if p.AccessMode == AccessAdminOnly {
		return true, msg, p.LockUntilUnix
	}

	if p.LockUntilUnix > 0 && now.Unix() < p.LockUntilUnix {
		return true, msg, p.LockUntilUnix
	}

	if p.ScheduleEnabled {
		startMin, ok1 := parseClockMinutes(p.ScheduleStart)
		endMin, ok2 := parseClockMinutes(p.ScheduleEnd)
		if ok1 && ok2 && startMin != endMin {
			loc := time.FixedZone("SITE", p.TimezoneOffsetMin*60)
			localNow := now.In(loc)
			curMin := localNow.Hour()*60 + localNow.Minute()

			var inWindow bool
			if startMin < endMin {
				inWindow = curMin >= startMin && curMin < endMin
			} else {
				// Overnight schedule (e.g. 23:00 -> 07:00)
				inWindow = curMin >= startMin || curMin < endMin
			}
			if inWindow {
				return true, fmt.Sprintf("%s (Scheduled lock: %s to %s)", msg, p.ScheduleStart, p.ScheduleEnd), 0
			}
		}
	}

	return false, "", 0
}

// PublicStatus builds the non-sensitive site status returned to any client.
func (a *AdminService) PublicStatus(accountID string, now time.Time) PublicSiteStatus {
	p := a.GetPolicy()
	locked, reason, untilUnix := a.EvaluateLock(now)
	msg := reason
	if !locked {
		msg = p.LockMessage
	}
	return PublicSiteStatus{
		Locked:            locked,
		AccessMode:        p.AccessMode,
		ScheduleEnabled:   p.ScheduleEnabled,
		ScheduleStart:     p.ScheduleStart,
		ScheduleEnd:       p.ScheduleEnd,
		TimezoneOffsetMin: p.TimezoneOffsetMin,
		LockUntilUnix:     untilUnix,
		LockMessage:       msg,
		Announcement:      p.Announcement,
		AdminConfigured:   a.AdminConfigured(),
		UserBlocked:       a.IsUserBlocked(accountID),
	}
}

func maskIP(raw string) string {
	ip := net.ParseIP(strings.TrimSpace(raw))
	if ip == nil {
		if raw == "" {
			return "unknown"
		}
		return "client"
	}
	if v4 := ip.To4(); v4 != nil {
		return fmt.Sprintf("%d.%d.%d.*", v4[0], v4[1], v4[2])
	}
	s := ip.String()
	if idx := strings.LastIndex(s, ":"); idx > 0 {
		return s[:idx] + ":*"
	}
	return s
}

func summarizeDevice(ua string) string {
	lower := strings.ToLower(ua)
	osName := "Desktop"
	switch {
	case strings.Contains(lower, "iphone") || strings.Contains(lower, "ipad") || strings.Contains(lower, "ios"):
		osName = "iOS"
	case strings.Contains(lower, "android"):
		osName = "Android"
	case strings.Contains(lower, "windows"):
		osName = "Windows"
	case strings.Contains(lower, "mac os") || strings.Contains(lower, "macintosh"):
		osName = "macOS"
	case strings.Contains(lower, "linux"):
		osName = "Linux"
	}

	browser := "Browser"
	switch {
	case strings.Contains(lower, "edg/"):
		browser = "Edge"
	case strings.Contains(lower, "chrome/") && !strings.Contains(lower, "edg/"):
		browser = "Chrome"
	case strings.Contains(lower, "firefox/"):
		browser = "Firefox"
	case strings.Contains(lower, "safari/") && !strings.Contains(lower, "chrome/"):
		browser = "Safari"
	}
	return osName + " / " + browser
}

// RecordVisit increments visit totals and updates the bounded unique visitor log.
func (a *AdminService) RecordVisit(visitorID, clientIP, userAgent, path, role string) {
	now := time.Now()
	cleanID := strings.TrimSpace(visitorID)
	if cleanID == "" {
		sum := sha256.Sum256([]byte(clientIP + "|" + userAgent))
		cleanID = "anon-" + hex.EncodeToString(sum[:6])
	} else if len(cleanID) > 48 {
		cleanID = cleanID[:48]
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	loc := time.FixedZone("SITE", a.state.Policy.TimezoneOffsetMin*60)
	dayKey := now.In(loc).Format("2006-01-02")
	nowISO := now.UTC().Format(time.RFC3339)

	a.state.TotalVisits++
	a.state.DailyVisits[dayKey]++
	a.pruneOldDailyLocked(now.In(loc))

	rec, exists := a.state.Visitors[cleanID]
	if !exists {
		if len(a.state.Visitors) >= maxVisitorRecords {
			a.evictOldestVisitorLocked()
		}
		rec = &VisitorRecord{
			VisitorID:   cleanID,
			FirstSeenAt: nowISO,
		}
		a.state.Visitors[cleanID] = rec
	}

	rec.MaskedIP = maskIP(clientIP)
	rec.DeviceSummary = summarizeDevice(userAgent)
	rec.LastPath = path
	if role == "admin" || rec.Role == "" || (role == "student" && rec.Role == "guest") {
		rec.Role = role
	}
	rec.Visits++
	rec.LastSeenAt = nowISO
	rec.lastSeenUnix = now.Unix()

	a.persistStateLocked(false)
}

func (a *AdminService) pruneOldDailyLocked(localNow time.Time) {
	if len(a.state.DailyVisits) <= maxDailyHistory {
		return
	}
	cutoff := localNow.AddDate(0, 0, -maxDailyHistory).Format("2006-01-02")
	for day := range a.state.DailyVisits {
		if day < cutoff {
			delete(a.state.DailyVisits, day)
		}
	}
}

func (a *AdminService) evictOldestVisitorLocked() {
	var oldestKey string
	var oldestTime int64 = 1<<62 - 1
	for k, v := range a.state.Visitors {
		if v.lastSeenUnix < oldestTime {
			oldestTime = v.lastSeenUnix
			oldestKey = k
		}
	}
	if oldestKey != "" {
		delete(a.state.Visitors, oldestKey)
	}
}

// RecordAccountActivity indexes non-secret account summary metadata so the admin sees all users across restarts.
func (a *AdminService) RecordAccountActivity(accountID, displayID string, snap store.Snapshot) {
	norm := NormalizeAccountID(accountID)
	if norm == "" || strings.EqualFold(norm, "default") {
		return
	}
	cleanDisplay := strings.TrimSpace(displayID)
	if cleanDisplay == "" {
		cleanDisplay = norm
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	existing, ok := a.state.Accounts[norm]
	createdNew := !ok
	if !ok {
		existing = &AdminAccountSummary{
			AccountID: norm,
			DisplayID: cleanDisplay,
		}
		a.state.Accounts[norm] = existing
	}

	existing.DisplayID = cleanDisplay
	existing.HasCredentials = strings.TrimSpace(snap.Credentials.Username) != "" && strings.TrimSpace(snap.Credentials.Password) != ""
	existing.HasEmail = strings.TrimSpace(snap.Settings.NotificationEmail) != ""
	existing.WatchedCount = len(snap.Watchlist)
	existing.SelectedSemesterID = snap.Settings.SelectedSemesterID
	existing.IsRunning = snap.MonitorRunning
	existing.UpdatedAt = time.Now().UTC().Format(time.RFC3339)

	a.persistStateLocked(createdNew)
}

// ResetAnalytics clears stored visitor counters and visitor logs while keeping policy and account directory.
func (a *AdminService) ResetAnalytics() {
	a.mu.Lock()
	a.state.TotalVisits = 0
	a.state.DailyVisits = make(map[string]int64)
	a.state.Visitors = make(map[string]*VisitorRecord)
	a.persistStateLocked(true)
	a.mu.Unlock()
}

func (a *AdminService) persistStateLocked(force bool) {
	if a.cloud == nil {
		return
	}
	now := time.Now()
	if !force && now.Sub(a.lastPersist) < visitPersistThrottle {
		return
	}
	raw, err := json.Marshal(a.state)
	if err != nil {
		return
	}
	a.lastPersist = now
	if err := a.cloud.SaveSecret(adminStateSecretKey, string(raw)); err != nil {
		log.Printf("[admin] Failed to save admin state: %v", err)
	}
}

// Overview compiles complete admin metrics, controls, accounts, and visitor sessions.
func (a *AdminService) Overview(
	activeAccounts map[string]*AccountContext,
	storageMode string,
	persistent bool,
	startedAt time.Time,
) AdminOverview {
	now := time.Now()
	locked, reason, untilUnix := a.EvaluateLock(now)

	a.mu.RLock()
	policyCopy := a.state.Policy
	policyCopy.BlockedUsers = append([]string(nil), a.state.Policy.BlockedUsers...)

	blockedSet := make(map[string]struct{}, len(policyCopy.BlockedUsers))
	for _, b := range policyCopy.BlockedUsers {
		blockedSet[b] = struct{}{}
	}

	loc := time.FixedZone("SITE", policyCopy.TimezoneOffsetMin*60)
	todayKey := now.In(loc).Format("2006-01-02")
	visitsToday := a.state.DailyVisits[todayKey]

	dailyList := make([]DailyVisitStat, 0, len(a.state.DailyVisits))
	for d, c := range a.state.DailyVisits {
		dailyList = append(dailyList, DailyVisitStat{Date: d, Visits: c})
	}
	sort.Slice(dailyList, func(i, j int) bool {
		return dailyList[i].Date < dailyList[j].Date
	})

	cutoff15m := now.Add(-15 * time.Minute).Unix()
	activeVisitors15m := 0
	visitorsOut := make([]VisitorRecord, 0, len(a.state.Visitors))
	for _, v := range a.state.Visitors {
		if v.lastSeenUnix >= cutoff15m {
			activeVisitors15m++
		}
		visitorsOut = append(visitorsOut, *v)
	}
	sort.Slice(visitorsOut, func(i, j int) bool {
		return visitorsOut[i].lastSeenUnix > visitorsOut[j].lastSeenUnix
	})
	if len(visitorsOut) > maxRecentVisitorsOut {
		visitorsOut = visitorsOut[:maxRecentVisitorsOut]
	}

	mergedAccounts := make(map[string]AdminAccountSummary, len(a.state.Accounts)+len(activeAccounts))
	for id, summary := range a.state.Accounts {
		cp := *summary
		_, cp.Blocked = blockedSet[id]
		mergedAccounts[id] = cp
	}
	totalVisits := a.state.TotalVisits
	uniqueVisitors := len(a.state.Visitors)
	adminConfigured := a.UsesEnvPassword() || a.passwordHash != ""
	usesEnv := a.UsesEnvPassword()
	a.mu.RUnlock()

	// Merge live in-memory AccountContexts for real-time IsRunning / PollCount / Watchlist counts
	for id, ctx := range activeAccounts {
		if strings.EqualFold(id, "default") && !ctx.Store.HasPortalCredentials() && len(ctx.Store.GetWatchlist()) == 0 {
			continue
		}
		u, _ := ctx.Store.GetPortalCredentials()
		stSettings := ctx.Store.GetSettings()
		stStatus := ctx.Store.GetStatus()
		wl := ctx.Store.GetWatchlist()
		_, isBlocked := blockedSet[id]

		disp := strings.TrimSpace(u)
		if disp == "" {
			if existing, ok := mergedAccounts[id]; ok && existing.DisplayID != "" {
				disp = existing.DisplayID
			} else {
				disp = id
			}
		}

		var lastPollISO string
		if !stStatus.LastPollAt.IsZero() {
			lastPollISO = stStatus.LastPollAt.UTC().Format(time.RFC3339)
		}
		updated := lastPollISO
		if existing, ok := mergedAccounts[id]; ok && existing.UpdatedAt != "" {
			updated = existing.UpdatedAt
		}

		mergedAccounts[id] = AdminAccountSummary{
			AccountID:          id,
			DisplayID:          disp,
			HasCredentials:     ctx.Store.HasPortalCredentials(),
			HasEmail:           strings.TrimSpace(stSettings.NotificationEmail) != "",
			WatchedCount:       len(wl),
			SelectedSemesterID: stSettings.SelectedSemesterID,
			LoginStatus:        stStatus.LoginStatus,
			IsRunning:          ctx.Monitor != nil && ctx.Monitor.IsRunning(),
			Blocked:            isBlocked,
			PollCount:          stStatus.PollCount,
			LastPollAt:         lastPollISO,
			UpdatedAt:          updated,
		}
	}

	accountsOut := make([]AdminAccountSummary, 0, len(mergedAccounts))
	activeMonitors := 0
	totalWatched := 0
	for _, acc := range mergedAccounts {
		if acc.IsRunning {
			activeMonitors++
		}
		totalWatched += acc.WatchedCount
		accountsOut = append(accountsOut, acc)
	}
	sort.Slice(accountsOut, func(i, j int) bool {
		if accountsOut[i].IsRunning != accountsOut[j].IsRunning {
			return accountsOut[i].IsRunning
		}
		if accountsOut[i].UpdatedAt != accountsOut[j].UpdatedAt {
			return accountsOut[i].UpdatedAt > accountsOut[j].UpdatedAt
		}
		return accountsOut[i].DisplayID < accountsOut[j].DisplayID
	})

	var mem runtime.MemStats
	runtime.ReadMemStats(&mem)

	return AdminOverview{
		Policy:            policyCopy,
		LockedNow:         locked,
		EffectiveReason:   reason,
		LockUntilUnix:     untilUnix,
		AdminConfigured:   adminConfigured,
		UsesEnvPassword:   usesEnv,
		TotalVisits:       totalVisits,
		VisitsToday:       visitsToday,
		UniqueVisitors:    uniqueVisitors,
		ActiveVisitors15m: activeVisitors15m,
		TotalAccounts:     len(accountsOut),
		ActiveMonitors:    activeMonitors,
		TotalWatchedItems: totalWatched,
		DailyVisits:       dailyList,
		Accounts:          accountsOut,
		RecentVisitors:    visitorsOut,
		StorageMode:       storageMode,
		PersistentStorage: persistent,
		UptimeSeconds:     int64(time.Since(startedAt).Seconds()),
		Goroutines:        runtime.NumGoroutine(),
		MemoryMB:          float64(mem.Alloc) / (1024 * 1024),
	}
}
