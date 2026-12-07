package accounts

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestAdminSetupAuthAndPersistence(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "")

	dbPath := filepath.Join(t.TempDir(), "admin-test.db")
	be1, err := NewSQLitePersistence(dbPath, false)
	if err != nil {
		t.Fatalf("NewSQLitePersistence failed: %v", err)
	}

	mgr1 := NewManager(be1, "")
	adm1 := mgr1.Admin()
	if adm1.AdminConfigured() {
		t.Fatalf("expected AdminConfigured=false on fresh DB")
	}
	if _, err := adm1.SetupAdmin("123"); !errors.Is(err, ErrAdminPasswordLength) {
		t.Fatalf("expected ErrAdminPasswordLength for short passcode, got: %v", err)
	}

	token, err := adm1.SetupAdmin("secret-admin-99")
	if err != nil || token == "" {
		t.Fatalf("SetupAdmin failed: %v", err)
	}
	if err := adm1.VerifyAdminToken(token); err != nil {
		t.Fatalf("VerifyAdminToken failed: %v", err)
	}
	if _, err := adm1.SetupAdmin("another-pass"); !errors.Is(err, ErrAdminAlreadySetup) {
		t.Fatalf("expected ErrAdminAlreadySetup on second setup, got: %v", err)
	}
	if _, err := adm1.UpdatePolicy(SitePolicy{
		AccessMode:      AccessAdminOnly,
		ScheduleEnabled: true,
		ScheduleStart:   "22:00",
		ScheduleEnd:     "06:00",
		LockMessage:     "Closed for maintenance",
		PauseOnLock:     true,
	}); err != nil {
		t.Fatalf("UpdatePolicy failed: %v", err)
	}
	_ = mgr1.Close()

	// Reopen SQLite after simulated restart
	be2, err := NewSQLitePersistence(dbPath, false)
	if err != nil {
		t.Fatalf("reopen SQLite failed: %v", err)
	}
	defer func() {
		if c, ok := be2.(interface{ Close() error }); ok {
			_ = c.Close()
		}
	}()
	mgr2 := NewManager(be2, "")
	defer mgr2.Close()

	adm2 := mgr2.Admin()
	if !adm2.AdminConfigured() {
		t.Fatalf("expected AdminConfigured=true after restart")
	}
	if err := adm2.VerifyAdminToken(token); err != nil {
		t.Fatalf("token should remain valid across SQLite restart: %v", err)
	}
	p := adm2.GetPolicy()
	if p.AccessMode != AccessAdminOnly || !p.PauseOnLock || p.LockMessage != "Closed for maintenance" {
		t.Fatalf("policy did not persist across restart: %+v", p)
	}

	// Wrong passcode triggers rate limiting after max attempts
	for i := 0; i < adminRateLimitMaxAttempts; i++ {
		if _, err := adm2.AuthenticateAdmin("wrong-pass", "10.0.0.5"); !errors.Is(err, ErrInvalidAdminAuth) {
			t.Fatalf("attempt %d: expected ErrInvalidAdminAuth, got %v", i, err)
		}
	}
	if _, err := adm2.AuthenticateAdmin("secret-admin-99", "10.0.0.5"); !errors.Is(err, ErrAdminRateLimited) {
		t.Fatalf("expected ErrAdminRateLimited after repeated failures, got: %v", err)
	}

	// Changing password invalidates old token and issues new working token
	newToken, err := adm2.ChangeAdminPassword("secret-admin-99", "updated-admin-77")
	if err != nil || newToken == "" {
		t.Fatalf("ChangeAdminPassword failed: %v", err)
	}
	if err := adm2.VerifyAdminToken(token); !errors.Is(err, ErrInvalidAdminAuth) {
		t.Fatalf("expected old token to be invalidated after password change, got: %v", err)
	}
	if err := adm2.VerifyAdminToken(newToken); err != nil {
		t.Fatalf("new token should validate: %v", err)
	}
}

func TestSitePolicyLockAndOvernightSchedule(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "env-admin-pass")
	mgr := NewManager(newMemoryPersistence(), "")
	adm := mgr.Admin()

	if !adm.UsesEnvPassword() || !adm.AdminConfigured() {
		t.Fatalf("expected env-managed password to be detected")
	}
	if _, err := adm.SetupAdmin("override"); !errors.Is(err, ErrAdminEnvManaged) {
		t.Fatalf("expected ErrAdminEnvManaged when ADMIN_PASSWORD is set, got: %v", err)
	}

	// Overnight schedule: 23:00 -> 07:00 UTC+6 (Asia/Dhaka)
	_, err := adm.UpdatePolicy(SitePolicy{
		AccessMode:        AccessPublic,
		ScheduleEnabled:   true,
		ScheduleStart:     "23:00",
		ScheduleEnd:       "07:00",
		TimezoneOffsetMin: 360,
		LockMessage:       "Nightly admin window",
	})
	if err != nil {
		t.Fatalf("UpdatePolicy failed: %v", err)
	}

	dhaka := time.FixedZone("Asia/Dhaka", 360*60)
	atMidnight30 := time.Date(2026, 12, 7, 0, 30, 0, 0, dhaka)
	if locked, _, _ := adm.EvaluateLock(atMidnight30); !locked {
		t.Fatalf("expected site locked at 00:30 Dhaka time inside 23:00-07:00 window")
	}
	atNoon := time.Date(2026, 12, 7, 12, 0, 0, 0, dhaka)
	if locked, _, _ := adm.EvaluateLock(atNoon); locked {
		t.Fatalf("expected site unlocked at 12:00 Dhaka time outside 23:00-07:00 window")
	}

	// Block & unblock student ID
	adm.ToggleBlockUser("2025-3-60-062", true)
	if !adm.IsUserBlocked("2025-3-60-062") {
		t.Fatalf("expected student ID to be blocked")
	}
	adm.ToggleBlockUser("2025-3-60-062", false)
	if adm.IsUserBlocked("2025-3-60-062") {
		t.Fatalf("expected student ID to be unblocked")
	}
}

func TestVisitorAnalyticsAndAccountDirectory(t *testing.T) {
	portalSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(`<input name="FirstNo" value="1" /><input name="SecondNo" value="2" />`))
				return
			}
			http.Redirect(w, r, "/Home/Dashboard", http.StatusFound)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer portalSrv.Close()

	mgr := NewManager(newMemoryPersistence(), portalSrv.URL)
	adm := mgr.Admin()

	adm.RecordVisit("v-phone-1", "103.108.14.9", "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0) Safari/604.1", "/api/sync", "student")
	adm.RecordVisit("v-phone-1", "103.108.14.9", "Mozilla/5.0 (iPhone; CPU iPhone OS 18_0) Safari/604.1", "/api/courses", "student")
	adm.RecordVisit("v-laptop-2", "192.168.1.44", "Mozilla/5.0 (Windows NT 10.0) Chrome/130.0.0.0", "/api/site-status", "guest")

	ctx, _, err := mgr.Authenticate("2025-3-60-062", "pass-ok")
	if err != nil {
		t.Fatalf("Authenticate failed: %v", err)
	}
	defer ctx.Monitor.Stop()
	_, _ = ctx.Store.AddToWatchlist("CSE110", "3", 40, 39)

	ov := mgr.AdminOverview()
	if ov.TotalVisits != 3 {
		t.Fatalf("expected TotalVisits=3, got %d", ov.TotalVisits)
	}
	if ov.UniqueVisitors != 2 {
		t.Fatalf("expected UniqueVisitors=2, got %d", ov.UniqueVisitors)
	}
	if ov.ActiveVisitors15m != 2 {
		t.Fatalf("expected ActiveVisitors15m=2, got %d", ov.ActiveVisitors15m)
	}
	if ov.TotalAccounts != 1 || ov.TotalWatchedItems != 1 {
		t.Fatalf("expected 1 account and 1 watched item, got %d / %d", ov.TotalAccounts, ov.TotalWatchedItems)
	}
	if len(ov.RecentVisitors) != 2 || ov.RecentVisitors[0].MaskedIP == "103.108.14.9" || ov.RecentVisitors[0].MaskedIP == "192.168.1.44" {
		t.Fatalf("expected masked IPs in RecentVisitors, got: %+v", ov.RecentVisitors)
	}
}
