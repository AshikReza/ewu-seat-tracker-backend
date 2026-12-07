package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"ewu-portal/backend/accounts"

	"github.com/gin-gonic/gin"
)

const isAdminCtxKey = "is_admin_ctx"

func (h *Handlers) isAdmin(c *gin.Context) bool {
	if v, ok := c.Get(isAdminCtxKey); ok {
		if b, ok := v.(bool); ok {
			return b
		}
	}
	return false
}

func (h *Handlers) checkAdminToken(c *gin.Context) bool {
	if h.manager == nil || h.manager.Admin() == nil {
		return false
	}
	token := strings.TrimSpace(c.GetHeader("X-Admin-Token"))
	if token == "" {
		return false
	}
	return h.manager.Admin().VerifyAdminToken(token) == nil
}

func (h *Handlers) visitorRole(c *gin.Context) string {
	if h.isAdmin(c) {
		return "admin"
	}
	ctx := h.account(c)
	if ctx != nil && ctx.ID != "" && !strings.EqualFold(ctx.ID, "default") {
		return "student"
	}
	return "guest"
}

func (h *Handlers) siteAccessMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if h.checkAdminToken(c) {
			c.Set(isAdminCtxKey, true)
		}

		path := c.FullPath()
		// Public/admin-auth paths are always reachable even while locked
		switch path {
		case "/api/health",
			"/api/site-status",
			"/api/visit",
			"/api/admin/status",
			"/api/admin/setup",
			"/api/admin/login":
			c.Next()
			return
		}

		if strings.HasPrefix(path, "/api/admin/") {
			if !h.isAdmin(c) {
				c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
					"error": "Admin authentication required",
					"code":  "ADMIN_AUTH_REQUIRED",
				})
				return
			}
			c.Next()
			return
		}

		if h.isAdmin(c) {
			c.Next()
			return
		}

		adm := h.manager.Admin()
		if adm == nil {
			c.Next()
			return
		}

		if locked, reason, untilUnix := adm.EvaluateLock(time.Now()); locked {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
				"error":         reason,
				"code":          "SITE_LOCKED",
				"locked":        true,
				"lockReason":    reason,
				"lockUntilUnix": untilUnix,
			})
			return
		}

		ctx := h.account(c)
		if ctx != nil && ctx.ID != "" && !strings.EqualFold(ctx.ID, "default") && adm.IsUserBlocked(ctx.ID) {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
				"error": "Your Student ID has been temporarily paused by the administrator.",
				"code":  "USER_BLOCKED",
			})
			return
		}

		c.Next()
	}
}

func (h *Handlers) requireAdminMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !h.isAdmin(c) {
			c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{
				"error": "Admin authentication required",
				"code":  "ADMIN_AUTH_REQUIRED",
			})
			return
		}
		c.Next()
	}
}

// GetSiteStatus reports lock status, announcement banner, and whether the caller holds a valid admin session.
func (h *Handlers) GetSiteStatus(c *gin.Context) {
	adm := h.manager.Admin()
	ctx := h.account(c)
	accountID := ""
	if ctx != nil {
		accountID = ctx.ID
	}
	st := adm.PublicStatus(accountID, time.Now())

	if c.Query("visit") == "1" {
		adm.RecordVisit(
			c.GetHeader("X-Visitor-Id"),
			c.ClientIP(),
			c.GetHeader("User-Agent"),
			"/site-status",
			h.visitorRole(c),
		)
	}

	c.JSON(http.StatusOK, gin.H{
		"locked":            st.Locked,
		"accessMode":        st.AccessMode,
		"scheduleEnabled":   st.ScheduleEnabled,
		"scheduleStart":     st.ScheduleStart,
		"scheduleEnd":       st.ScheduleEnd,
		"timezoneOffsetMin": st.TimezoneOffsetMin,
		"lockUntilUnix":     st.LockUntilUnix,
		"lockMessage":       st.LockMessage,
		"announcement":      st.Announcement,
		"adminConfigured":   st.AdminConfigured,
		"userBlocked":       st.UserBlocked,
		"isAdmin":           h.isAdmin(c),
	})
}

// RecordVisit handles an explicit browser page-load visit ping.
func (h *Handlers) RecordVisit(c *gin.Context) {
	var body struct {
		Path string `json:"path"`
	}
	_ = c.ShouldBindJSON(&body)
	cleanPath := strings.TrimSpace(body.Path)
	if cleanPath == "" {
		cleanPath = "/"
	}
	h.manager.Admin().RecordVisit(
		c.GetHeader("X-Visitor-Id"),
		c.ClientIP(),
		c.GetHeader("User-Agent"),
		cleanPath,
		h.visitorRole(c),
	)
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// GetAdminAuthStatus reports whether an admin passcode exists and if the caller is signed in as admin.
func (h *Handlers) GetAdminAuthStatus(c *gin.Context) {
	adm := h.manager.Admin()
	c.JSON(http.StatusOK, gin.H{
		"adminConfigured": adm.AdminConfigured(),
		"usesEnvPassword": adm.UsesEnvPassword(),
		"authenticated":   h.isAdmin(c),
	})
}

// SetupAdmin configures the initial admin passcode once (when ADMIN_PASSWORD is not set).
func (h *Handlers) SetupAdmin(c *gin.Context) {
	var req struct {
		Passcode string `json:"passcode" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Passcode is required (min 6 characters)"})
		return
	}

	token, err := h.manager.Admin().SetupAdmin(req.Passcode)
	if err != nil {
		status := http.StatusBadRequest
		switch {
		case errors.Is(err, accounts.ErrAdminEnvManaged):
			status = http.StatusForbidden
		case errors.Is(err, accounts.ErrAdminAlreadySetup):
			status = http.StatusConflict
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"token":    token,
		"overview": h.manager.AdminOverview(),
	})
}

// AdminLogin authenticates the admin and returns an admin session token + live overview.
func (h *Handlers) AdminLogin(c *gin.Context) {
	var req struct {
		Passcode string `json:"passcode" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Passcode is required"})
		return
	}

	token, err := h.manager.Admin().AuthenticateAdmin(req.Passcode, c.ClientIP())
	if err != nil {
		status := http.StatusUnauthorized
		switch {
		case errors.Is(err, accounts.ErrAdminRateLimited):
			status = http.StatusTooManyRequests
		case errors.Is(err, accounts.ErrAdminNotConfigured):
			status = http.StatusPreconditionRequired
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"token":    token,
		"overview": h.manager.AdminOverview(),
	})
}

// GetAdminOverview returns visitor counts, active accounts, runtime metrics, and lock controls.
func (h *Handlers) GetAdminOverview(c *gin.Context) {
	c.JSON(http.StatusOK, h.manager.AdminOverview())
}

// UpdateAdminPolicy updates site access mode, time schedule, lock notice, banner, or monitor pause setting.
func (h *Handlers) UpdateAdminPolicy(c *gin.Context) {
	var req accounts.SitePolicy
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	updated, err := h.manager.Admin().UpdatePolicy(req)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	pausedMonitors := 0
	if locked, _, _ := h.manager.Admin().EvaluateLock(time.Now()); locked && updated.PauseOnLock {
		exempt := ""
		if ctx := h.account(c); ctx != nil {
			exempt = ctx.ID
		}
		pausedMonitors = h.manager.PauseNonAdminMonitors(exempt)
	}

	c.JSON(http.StatusOK, gin.H{
		"policy":         updated,
		"pausedMonitors": pausedMonitors,
		"overview":       h.manager.AdminOverview(),
	})
}

// AdminQuickLock applies or clears a temporary admin-only lock window in minutes.
func (h *Handlers) AdminQuickLock(c *gin.Context) {
	var req struct {
		Minutes int `json:"minutes"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "minutes is required"})
		return
	}

	policy := h.manager.Admin().GetPolicy()
	if req.Minutes <= 0 {
		policy.AccessMode = accounts.AccessPublic
		policy.LockUntilUnix = 0
	} else {
		if req.Minutes > 1440 {
			req.Minutes = 1440
		}
		policy.AccessMode = accounts.AccessPublic
		policy.LockUntilUnix = time.Now().Add(time.Duration(req.Minutes) * time.Minute).Unix()
	}

	updated, err := h.manager.Admin().UpdatePolicy(policy)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if locked, _, _ := h.manager.Admin().EvaluateLock(time.Now()); locked && updated.PauseOnLock {
		exempt := ""
		if ctx := h.account(c); ctx != nil {
			exempt = ctx.ID
		}
		h.manager.PauseNonAdminMonitors(exempt)
	}

	c.JSON(http.StatusOK, gin.H{
		"policy":   updated,
		"overview": h.manager.AdminOverview(),
	})
}

// AdminToggleUserMonitor pauses or resumes background monitoring for a specific student account.
func (h *Handlers) AdminToggleUserMonitor(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	var req struct {
		Running bool `json:"running"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "running boolean is required"})
		return
	}
	running, err := h.manager.SetAccountMonitor(id, req.Running)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"accountId": id,
		"running":   running,
		"overview":  h.manager.AdminOverview(),
	})
}

// AdminToggleBlockUser blocks or unblocks a student ID from using the site.
func (h *Handlers) AdminToggleBlockUser(c *gin.Context) {
	id := strings.TrimSpace(c.Param("id"))
	var req struct {
		Blocked bool `json:"blocked"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "blocked boolean is required"})
		return
	}
	policy := h.manager.Admin().ToggleBlockUser(id, req.Blocked)
	if req.Blocked {
		_, _ = h.manager.SetAccountMonitor(id, false)
	}
	c.JSON(http.StatusOK, gin.H{
		"accountId": id,
		"blocked":   req.Blocked,
		"policy":    policy,
		"overview":  h.manager.AdminOverview(),
	})
}

// AdminFlushCaches clears cached EWU portal course/department data across active sessions.
func (h *Handlers) AdminFlushCaches(c *gin.Context) {
	flushed := h.manager.FlushAllPortalCaches()
	c.JSON(http.StatusOK, gin.H{
		"flushedSessions": flushed,
		"overview":        h.manager.AdminOverview(),
	})
}

// AdminResetAnalytics clears visitor counters and logs while retaining site access controls.
func (h *Handlers) AdminResetAnalytics(c *gin.Context) {
	h.manager.Admin().ResetAnalytics()
	c.JSON(http.StatusOK, gin.H{
		"overview": h.manager.AdminOverview(),
	})
}

// AdminChangePassword rotates the stored admin passcode (when not managed by ADMIN_PASSWORD env var).
func (h *Handlers) AdminChangePassword(c *gin.Context) {
	var req struct {
		CurrentPasscode string `json:"currentPasscode" binding:"required"`
		NewPasscode     string `json:"newPasscode" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "currentPasscode and newPasscode are required"})
		return
	}
	token, err := h.manager.Admin().ChangeAdminPassword(req.CurrentPasscode, req.NewPasscode)
	if err != nil {
		status := http.StatusBadRequest
		if errors.Is(err, accounts.ErrInvalidAdminAuth) {
			status = http.StatusUnauthorized
		} else if errors.Is(err, accounts.ErrAdminEnvManaged) {
			status = http.StatusForbidden
		}
		c.JSON(status, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"token": token})
}
