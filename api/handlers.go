package api

import (
	"net/http"
	"strconv"
	"strings"

	"ewu-portal/backend/accounts"
	"ewu-portal/backend/config"
	"ewu-portal/backend/scraper"
	"ewu-portal/backend/store"

	"github.com/gin-gonic/gin"
)

// GetDepartments returns all academic departments.
func (h *Handlers) GetDepartments(c *gin.Context) {
	ctx := h.account(c)
	depts, err := ctx.Client.GetDepartments()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, depts)
}

// GetSemesters returns all semesters.
func (h *Handlers) GetSemesters(c *gin.Context) {
	ctx := h.account(c)
	sems, err := ctx.Client.GetSemesters()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, sems)
}

// GetCourses returns offered courses for a department and semester.
// Query params: deptId (int or "all"), semesterId (int)
func (h *Handlers) GetCourses(c *gin.Context) {
	ctx := h.account(c)
	deptIDStr := c.Query("deptId")
	semIDStr := c.Query("semesterId")

	semID, err := strconv.Atoi(semIDStr)
	if err != nil || semID == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid semesterId"})
		return
	}

	var courses []scraper.Course

	if deptIDStr == "all" {
		depts, err := ctx.Client.GetDepartments()
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		courses, err = ctx.Client.GetAllCoursesForSemester(semID, depts)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
	} else {
		deptID, err := strconv.Atoi(deptIDStr)
		if err != nil || deptID == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid deptId"})
			return
		}

		courses, err = ctx.Client.GetOfferedCourses(deptID, semID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
	}

	c.JSON(http.StatusOK, enrichCourses(courses, ctx.Store))
}

// SearchCourse finds a specific course+section across ALL departments.
func (h *Handlers) SearchCourse(c *gin.Context) {
	ctx := h.account(c)
	courseCode := strings.TrimSpace(c.Query("courseCode"))
	section := strings.TrimSpace(c.Query("section"))
	semIDStr := c.Query("semesterId")

	if courseCode == "" || section == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "courseCode and section are required"})
		return
	}

	semID, err := strconv.Atoi(semIDStr)
	if err != nil || semID == 0 {
		semID = ctx.Store.GetSettings().SelectedSemesterID
		if semID == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "semesterId required or set it in settings"})
			return
		}
	}

	depts, err := ctx.Client.GetDepartments()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	course, err := ctx.Client.FindCourseSection(semID, courseCode, section, depts)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, enrichCourse(course, ctx.Store))
}

// GetWatchlist returns the current watchlist with seat metrics.
func (h *Handlers) GetWatchlist(c *gin.Context) {
	ctx := h.account(c)
	c.JSON(http.StatusOK, ctx.Store.GetWatchlist())
}

// GetWatchlistCourses returns portal details only for watched sections in a semester.
func (h *Handlers) GetWatchlistCourses(c *gin.Context) {
	ctx := h.account(c)
	semesterID, err := strconv.Atoi(c.Query("semesterId"))
	if err != nil || semesterID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "valid semesterId is required"})
		return
	}

	watchlist := ctx.Store.GetWatchlist()
	if len(watchlist) == 0 {
		c.JSON(http.StatusOK, []any{})
		return
	}

	departments, err := ctx.Client.GetDepartments()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	courses, err := ctx.Client.GetAllCoursesForSemester(semesterID, departments)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	watchedCourses := filterWatchlistCourses(courses, watchlist)
	c.JSON(http.StatusOK, enrichCourses(watchedCourses, ctx.Store))
}

func filterWatchlistCourses(courses []scraper.Course, watchlist []store.WatchedCourse) []scraper.Course {
	type courseSectionKey struct {
		courseCode  string
		sectionName string
	}

	watchedKeys := make(map[courseSectionKey]struct{}, len(watchlist))
	for _, watched := range watchlist {
		watchedKeys[courseSectionKey{
			courseCode:  strings.ToUpper(strings.TrimSpace(watched.CourseCode)),
			sectionName: strings.TrimSpace(watched.SectionName),
		}] = struct{}{}
	}

	matches := make([]scraper.Course, 0, len(watchedKeys))
	for _, course := range courses {
		key := courseSectionKey{
			courseCode:  strings.ToUpper(strings.TrimSpace(course.CourseCode)),
			sectionName: strings.TrimSpace(course.SectionName),
		}
		if _, ok := watchedKeys[key]; ok {
			matches = append(matches, course)
		}
	}
	return matches
}

// AddToWatchlist adds a course+section to the watchlist.
func (h *Handlers) AddToWatchlist(c *gin.Context) {
	ctx := h.account(c)
	var req struct {
		CourseCode   string `json:"courseCode" binding:"required"`
		SectionName  string `json:"sectionName" binding:"required"`
		SeatCapacity int    `json:"seatCapacity"`
		SeatTaken    int    `json:"seatTaken"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	req.CourseCode = strings.ToUpper(strings.TrimSpace(req.CourseCode))
	req.SectionName = strings.TrimSpace(req.SectionName)

	if req.SeatCapacity == 0 {
		semID := ctx.Store.GetSettings().SelectedSemesterID
		if semID > 0 {
			if depts, err := ctx.Client.GetDepartments(); err == nil {
				if course, err := ctx.Client.FindCourseSection(semID, req.CourseCode, req.SectionName, depts); err == nil {
					req.SeatCapacity = course.SeatCapacity
					req.SeatTaken = course.SeatTaken
				}
			}
		}
	}

	wc, err := ctx.Store.AddToWatchlist(req.CourseCode, req.SectionName, req.SeatCapacity, req.SeatTaken)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusCreated, wc)
}

// RemoveFromWatchlist removes a course from the watchlist by ID.
func (h *Handlers) RemoveFromWatchlist(c *gin.Context) {
	ctx := h.account(c)
	id := c.Param("id")
	ctx.Store.RemoveFromWatchlist(id)
	c.JSON(http.StatusOK, gin.H{"message": "removed"})
}

// GetStatus returns current monitor status.
func (h *Handlers) GetStatus(c *gin.Context) {
	ctx := h.account(c)
	c.JSON(http.StatusOK, ctx.Store.GetStatus())
}

// StartMonitor starts the polling loop.
func (h *Handlers) StartMonitor(c *gin.Context) {
	ctx := h.account(c)
	if ctx.Monitor == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "monitor not initialized"})
		return
	}
	ctx.Monitor.Start()
	c.JSON(http.StatusOK, gin.H{"message": "monitoring started"})
}

// StopMonitor stops the polling loop without erasing saved state.
func (h *Handlers) StopMonitor(c *gin.Context) {
	ctx := h.account(c)
	if ctx.Monitor == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "monitor not initialized"})
		return
	}
	ctx.Monitor.Stop()
	c.JSON(http.StatusOK, gin.H{"message": "monitoring stopped"})
}

// ForcePoll triggers an immediate poll.
func (h *Handlers) ForcePoll(c *gin.Context) {
	ctx := h.account(c)
	if ctx.Monitor == nil || !ctx.Monitor.IsRunning() {
		c.JSON(http.StatusBadRequest, gin.H{"error": "monitor is not running"})
		return
	}
	ctx.Client.InvalidateCaches()
	ctx.Monitor.TriggerPoll()
	c.JSON(http.StatusOK, gin.H{"message": "manual poll triggered"})
}

// GetNotifications returns notification history.
func (h *Handlers) GetNotifications(c *gin.Context) {
	ctx := h.account(c)
	c.JSON(http.StatusOK, ctx.Store.GetNotifications())
}

// RemoveNotification deletes a notification from history by ID.
func (h *Handlers) RemoveNotification(c *gin.Context) {
	ctx := h.account(c)
	id := c.Param("id")
	ctx.Store.RemoveNotification(id)
	c.JSON(http.StatusOK, gin.H{"message": "removed"})
}

type settingsResponse struct {
	store.Settings
	EWUUsername          string `json:"ewuUsername"`
	HasPortalCredentials bool   `json:"hasPortalCredentials"`
	Revision             int64  `json:"revision"`
	StorageMode          string `json:"storageMode"`
	PersistentStorage    bool   `json:"persistentStorage"`
}

func (h *Handlers) buildSettingsResponse(ctx *accounts.AccountContext) settingsResponse {
	s := ctx.Store.GetSettings()
	username, _ := ctx.Store.GetPortalCredentials()
	hasCreds := ctx.Store.HasPortalCredentials()
	if !hasCreds && strings.EqualFold(ctx.ID, "default") && config.App != nil && strings.TrimSpace(config.App.EWUUsername) != "" && config.App.EWUPassword != "" {
		username = strings.TrimSpace(config.App.EWUUsername)
		hasCreds = true
	}
	return settingsResponse{
		Settings:             s,
		EWUUsername:          username,
		HasPortalCredentials: hasCreds,
		Revision:             ctx.Store.Revision(),
		StorageMode:          h.manager.StorageMode(),
		PersistentStorage:    h.manager.IsPersistentCloud(),
	}
}

// GetSettings returns current settings without exposing the portal password.
func (h *Handlers) GetSettings(c *gin.Context) {
	ctx := h.account(c)
	c.JSON(http.StatusOK, h.buildSettingsResponse(ctx))
}

// UpdateSettings updates user settings.
func (h *Handlers) UpdateSettings(c *gin.Context) {
	ctx := h.account(c)
	var req store.Settings
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	ctx.Store.UpdateSettings(req)
	c.JSON(http.StatusOK, h.buildSettingsResponse(ctx))
}

// UpdateCredentials signs into a per-student account, returns a multi-device session token, and syncs state.
func (h *Handlers) UpdateCredentials(c *gin.Context) {
	var req struct {
		EWUUsername string `json:"ewuUsername" binding:"required"`
		EWUPassword string `json:"ewuPassword" binding:"required"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Student Portal ID and password are required"})
		return
	}

	username := strings.TrimSpace(req.EWUUsername)
	if username == "" || req.EWUPassword == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Student Portal ID and password are required"})
		return
	}
	if !h.isAdmin(c) && h.manager != nil && h.manager.Admin() != nil && h.manager.Admin().IsUserBlocked(username) {
		c.JSON(http.StatusForbidden, gin.H{
			"error": "Your Student ID has been temporarily paused by the administrator.",
			"code":  "USER_BLOCKED",
		})
		return
	}

	ctx, token, err := h.manager.Authenticate(username, req.EWUPassword)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{
			"error":                err.Error(),
			"ewuUsername":          username,
			"hasPortalCredentials": false,
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"message":              "Portal credentials saved and verified",
		"token":                token,
		"ewuUsername":          username,
		"hasPortalCredentials": true,
		"loginStatus":          ctx.Store.GetStatus().LoginStatus,
		"revision":             ctx.Store.Revision(),
		"watchlist":            ctx.Store.GetWatchlist(),
		"notifications":        ctx.Store.GetNotifications(),
		"settings":             h.buildSettingsResponse(ctx),
		"status":               ctx.Store.GetStatus(),
	})
}

// ClearCredentials removes saved portal credentials from the current account.
func (h *Handlers) ClearCredentials(c *gin.Context) {
	ctx := h.account(c)
	if ctx.Monitor != nil && ctx.Monitor.IsRunning() {
		ctx.Monitor.Stop()
	}
	ctx.Store.ClearPortalCredentials()
	ctx.Client.InvalidateSession()
	ctx.Client.InvalidateCaches()
	ctx.Store.SetLoginStatus("Credentials required")
	c.JSON(http.StatusOK, gin.H{
		"message":              "Portal credentials cleared",
		"ewuUsername":          "",
		"hasPortalCredentials": false,
		"loginStatus":          "Credentials required",
	})
}

// GetSyncState returns lightweight status when unchanged, or full account state when revision changed.
func (h *Handlers) GetSyncState(c *gin.Context) {
	ctx := h.account(c)
	clientRev, _ := strconv.ParseInt(c.Query("rev"), 10, 64)
	serverRev := ctx.Store.Revision()
	status := ctx.Store.GetStatus()

	if c.Query("rev") != "" && clientRev == serverRev {
		c.JSON(http.StatusOK, gin.H{
			"changed":  false,
			"revision": serverRev,
			"status":   status,
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"changed":       true,
		"revision":      serverRev,
		"watchlist":     ctx.Store.GetWatchlist(),
		"notifications": ctx.Store.GetNotifications(),
		"settings":      h.buildSettingsResponse(ctx),
		"status":        status,
	})
}

// RestoreSyncState restores an account's watchlist & settings from a client backup ONLY if the server
// woke up blank (e.g. Render ephemeral restart with no cloud DB configured).
func (h *Handlers) RestoreSyncState(c *gin.Context) {
	var req struct {
		EWUUsername string                `json:"ewuUsername" binding:"required"`
		EWUPassword string                `json:"ewuPassword" binding:"required"`
		Watchlist   []store.WatchedCourse `json:"watchlist"`
		Settings    store.Settings        `json:"settings"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "ewuUsername and ewuPassword are required"})
		return
	}

	if !h.isAdmin(c) && h.manager != nil && h.manager.Admin() != nil && h.manager.Admin().IsUserBlocked(req.EWUUsername) {
		c.JSON(http.StatusForbidden, gin.H{
			"error": "Your Student ID has been temporarily paused by the administrator.",
			"code":  "USER_BLOCKED",
		})
		return
	}

	ctx, token, err := h.manager.Authenticate(req.EWUUsername, req.EWUPassword)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	restored := ctx.Store.RestoreFromClient(req.Watchlist, req.Settings)
	c.JSON(http.StatusOK, gin.H{
		"restored":      restored,
		"token":         token,
		"revision":      ctx.Store.Revision(),
		"watchlist":     ctx.Store.GetWatchlist(),
		"notifications": ctx.Store.GetNotifications(),
		"settings":      h.buildSettingsResponse(ctx),
		"status":        ctx.Store.GetStatus(),
	})
}
