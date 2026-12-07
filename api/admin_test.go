package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"ewu-portal/backend/accounts"

	"github.com/gin-gonic/gin"
)

func TestAdminLockEnforcesAccessControlAndAllowsAdminBypass(t *testing.T) {
	t.Setenv("ADMIN_PASSWORD", "")
	gin.SetMode(gin.ReleaseMode)
	prevWriter := gin.DefaultWriter
	gin.DefaultWriter = io.Discard
	defer func() { gin.DefaultWriter = prevWriter }()

	portalSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(`<input name="FirstNo" value="2" /><input name="SecondNo" value="3" />`))
				return
			}
			http.Redirect(w, r, "/Home/Dashboard", http.StatusFound)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer portalSrv.Close()

	mgr := accounts.NewManager(accounts.NewLocalPersistence(t.TempDir()), portalSrv.URL)
	defer mgr.Close()
	defer mgr.GetOrLoad("2025-3-60-062").Monitor.Stop()
	router := SetupRouterWithManager(mgr)

	// 1. Admin overview requires auth
	wUnauth := httptest.NewRecorder()
	router.ServeHTTP(wUnauth, httptest.NewRequest(http.MethodGet, "/api/admin/overview", nil))
	if wUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on unauthenticated /api/admin/overview, got %d", wUnauth.Code)
	}

	// 2. Setup admin passcode once
	wSetup := httptest.NewRecorder()
	setupReq := httptest.NewRequest(http.MethodPost, "/api/admin/setup", bytes.NewBufferString(`{"passcode":"master-admin-2026"}`))
	setupReq.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(wSetup, setupReq)
	if wSetup.Code != http.StatusOK {
		t.Fatalf("admin setup failed: status=%d body=%s", wSetup.Code, wSetup.Body.String())
	}
	var setupResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(wSetup.Body.Bytes(), &setupResp)
	if setupResp.Token == "" {
		t.Fatalf("expected non-empty admin token")
	}

	// 3. Regular student authenticates and tracks a course while site is public
	wCred := httptest.NewRecorder()
	credReq := httptest.NewRequest(http.MethodPut, "/api/credentials", bytes.NewBufferString(`{"ewuUsername":"2025-3-60-062","ewuPassword":"pw"}`))
	credReq.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(wCred, credReq)
	if wCred.Code != http.StatusOK {
		t.Fatalf("student login failed: %d %s", wCred.Code, wCred.Body.String())
	}
	var credResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(wCred.Body.Bytes(), &credResp)

	// Record a browser visit
	wVisit := httptest.NewRecorder()
	visitReq := httptest.NewRequest(http.MethodPost, "/api/visit", bytes.NewBufferString(`{"path":"/"}`))
	visitReq.Header.Set("Content-Type", "application/json")
	visitReq.Header.Set("X-Visitor-Id", "browser-visit-1")
	router.ServeHTTP(wVisit, visitReq)
	if wVisit.Code != http.StatusOK {
		t.Fatalf("visit ping failed: %d", wVisit.Code)
	}

	// 4. Admin turns on Admin-Only lock + pauseOnLock
	wLock := httptest.NewRecorder()
	lockReq := httptest.NewRequest(http.MethodPut, "/api/admin/policy", bytes.NewBufferString(`{
		"accessMode":"admin_only",
		"lockMessage":"Only admin allowed right now",
		"pauseOnLock":true
	}`))
	lockReq.Header.Set("Content-Type", "application/json")
	lockReq.Header.Set("X-Admin-Token", setupResp.Token)
	router.ServeHTTP(wLock, lockReq)
	if wLock.Code != http.StatusOK {
		t.Fatalf("policy update failed: %d %s", wLock.Code, wLock.Body.String())
	}

	// Student's background monitor should be paused by pauseOnLock
	if mgr.GetOrLoad("2025-3-60-062").Monitor.IsRunning() {
		t.Fatalf("expected student monitor to be paused when pauseOnLock is enabled")
	}

	// 5. Non-admin student request is blocked (403 SITE_LOCKED)
	wBlocked := httptest.NewRecorder()
	stuReq := httptest.NewRequest(http.MethodGet, "/api/watchlist", nil)
	stuReq.Header.Set("Authorization", "Bearer "+credResp.Token)
	router.ServeHTTP(wBlocked, stuReq)
	if wBlocked.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin while locked, got %d (%s)", wBlocked.Code, wBlocked.Body.String())
	}

	// 6. Admin with valid X-Admin-Token CAN still access /api/watchlist and /api/admin/overview while locked
	wAdminWatch := httptest.NewRecorder()
	admWatchReq := httptest.NewRequest(http.MethodGet, "/api/watchlist", nil)
	admWatchReq.Header.Set("Authorization", "Bearer "+credResp.Token)
	admWatchReq.Header.Set("X-Admin-Token", setupResp.Token)
	router.ServeHTTP(wAdminWatch, admWatchReq)
	if wAdminWatch.Code != http.StatusOK {
		t.Fatalf("expected admin to bypass site lock, got %d (%s)", wAdminWatch.Code, wAdminWatch.Body.String())
	}

	wOverview := httptest.NewRecorder()
	ovReq := httptest.NewRequest(http.MethodGet, "/api/admin/overview", nil)
	ovReq.Header.Set("X-Admin-Token", setupResp.Token)
	router.ServeHTTP(wOverview, ovReq)
	if wOverview.Code != http.StatusOK {
		t.Fatalf("expected 200 on /api/admin/overview, got %d", wOverview.Code)
	}
	var ov accounts.AdminOverview
	_ = json.Unmarshal(wOverview.Body.Bytes(), &ov)
	if !ov.LockedNow || ov.TotalVisits != 1 || ov.UniqueVisitors != 1 || ov.TotalAccounts != 1 {
		t.Fatalf("unexpected admin overview metrics: %+v", ov)
	}

	// 7. Re-open site to public and verify per-user block works independently
	wUnlock := httptest.NewRecorder()
	unlockReq := httptest.NewRequest(http.MethodPut, "/api/admin/policy", bytes.NewBufferString(`{"accessMode":"public"}`))
	unlockReq.Header.Set("Content-Type", "application/json")
	unlockReq.Header.Set("X-Admin-Token", setupResp.Token)
	router.ServeHTTP(wUnlock, unlockReq)
	if wUnlock.Code != http.StatusOK {
		t.Fatalf("unlock failed: %d", wUnlock.Code)
	}

	wBlockUser := httptest.NewRecorder()
	blockUserReq := httptest.NewRequest(http.MethodPost, "/api/admin/users/2025-3-60-062/block", bytes.NewBufferString(`{"blocked":true}`))
	blockUserReq.Header.Set("Content-Type", "application/json")
	blockUserReq.Header.Set("X-Admin-Token", setupResp.Token)
	router.ServeHTTP(wBlockUser, blockUserReq)
	if wBlockUser.Code != http.StatusOK {
		t.Fatalf("block user failed: %d", wBlockUser.Code)
	}

	wUserBlocked := httptest.NewRecorder()
	stuReq2 := httptest.NewRequest(http.MethodGet, "/api/watchlist", nil)
	stuReq2.Header.Set("Authorization", "Bearer "+credResp.Token)
	router.ServeHTTP(wUserBlocked, stuReq2)
	if wUserBlocked.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for individually blocked student, got %d", wUserBlocked.Code)
	}
}
