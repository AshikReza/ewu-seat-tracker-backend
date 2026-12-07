package api

import (
	"net/http"
	"strconv"
	"strings"

	"ewu-portal/backend/config"
	"ewu-portal/backend/monitor"
	"ewu-portal/backend/scraper"
	"ewu-portal/backend/store"

	"github.com/gin-gonic/gin"
)

// GetDepartments returns all academic departments.
func (h *Handlers) GetDepartments(c *gin.Context) {
	depts, err := h.client.GetDepartments()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, depts)
}

// GetSemesters returns all semesters.
func (h *Handlers) GetSemesters(c *gin.Context) {
	sems, err := h.client.GetSemesters()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, sems)
}

// GetCourses returns offered courses for a department and semester.
// Query params: deptId (int or "all"), semesterId (int)
func (h *Handlers) GetCourses(c *gin.Context) {
	deptIDStr := c.Query("deptId")
	semIDStr := c.Query("semesterId")

	semID, err := strconv.Atoi(semIDStr)
	if err != nil || semID == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid semesterId"})
		return
	}

	var courses []scraper.Course

	if deptIDStr == "all" {
		depts, err := h.client.GetDepartments()
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
		courses, err = h.client.GetAllCoursesForSemester(semID, depts)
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

		courses, err = h.client.GetOfferedCourses(deptID, semID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
			return
		}
	}

	c.JSON(http.StatusOK, enrichCourses(courses, store.Global))
}

// SearchCourse finds a specific course+section across ALL departments.
// Query params: courseCode, section, semesterId
func (h *Handlers) SearchCourse(c *gin.Context) {
	courseCode := strings.TrimSpace(c.Query("courseCode"))
	section := strings.TrimSpace(c.Query("section"))
	semIDStr := c.Query("semesterId")

	if courseCode == "" || section == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "courseCode and section are required"})
		return
	}

	semID, err := strconv.Atoi(semIDStr)
	if err != nil || semID == 0 {
		// Use selected semester from settings
		semID = store.Global.GetSettings().SelectedSemesterID
		if semID == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "semesterId required or set it in settings"})
			return
		}
	}

	depts, err := h.client.GetDepartments()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	course, err := h.client.FindCourseSection(semID, courseCode, section, depts)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, enrichCourse(course, store.Global))
}

// GetWatchlist returns the current watchlist with seat metrics.
func (h *Handlers) GetWatchlist(c *gin.Context) {
	watchlist := store.Global.GetWatchlist()
	c.JSON(http.StatusOK, watchlist)
}

// GetWatchlistCourses returns portal details only for watched sections in a semester.
func (h *Handlers) GetWatchlistCourses(c *gin.Context) {
	semesterID, err := strconv.Atoi(c.Query("semesterId"))
	if err != nil || semesterID <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "valid semesterId is required"})
		return
	}

	watchlist := store.Global.GetWatchlist()
	if len(watchlist) == 0 {
		c.JSON(http.StatusOK, []any{})
		return
	}

	departments, err := h.client.GetDepartments()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	courses, err := h.client.GetAllCoursesForSemester(semesterID, departments)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	watchedCourses := filterWatchlistCourses(courses, watchlist)
	c.JSON(http.StatusOK, enrichCourses(watchedCourses, store.Global))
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
// Body: {"courseCode": "CSE110", "sectionName": "9", "seatCapacity": 35, "seatTaken": 30}
func (h *Handlers) AddToWatchlist(c *gin.Context) {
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

	// If seat capacity wasn't provided, try querying the portal if semester is set
	if req.SeatCapacity == 0 {
		semID := store.Global.GetSettings().SelectedSemesterID
		if semID > 0 {
			if depts, err := h.client.GetDepartments(); err == nil {
				if course, err := h.client.FindCourseSection(semID, req.CourseCode, req.SectionName, depts); err == nil {
					req.SeatCapacity = course.SeatCapacity
					req.SeatTaken = course.SeatTaken
				}
			}
		}
	}

	wc, err := store.Global.AddToWatchlist(req.CourseCode, req.SectionName, req.SeatCapacity, req.SeatTaken)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusCreated, wc)
}

// RemoveFromWatchlist removes a course from the watchlist by ID.
func (h *Handlers) RemoveFromWatchlist(c *gin.Context) {
	id := c.Param("id")
	store.Global.RemoveFromWatchlist(id)
	c.JSON(http.StatusOK, gin.H{"message": "removed"})
}

// GetStatus returns current monitor status.
func (h *Handlers) GetStatus(c *gin.Context) {
	status := store.Global.GetStatus()
	c.JSON(http.StatusOK, status)
}

// StartMonitor starts the polling loop.
func (h *Handlers) StartMonitor(c *gin.Context) {
	if monitor.Global == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "monitor not initialized"})
		return
	}
	monitor.Global.Start()
	c.JSON(http.StatusOK, gin.H{"message": "monitoring started"})
}

// StopMonitor stops the polling loop.
func (h *Handlers) StopMonitor(c *gin.Context) {
	if monitor.Global == nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "monitor not initialized"})
		return
	}
	monitor.Global.Stop()
	c.JSON(http.StatusOK, gin.H{"message": "monitoring stopped"})
}

// ForcePoll triggers an immediate poll.
func (h *Handlers) ForcePoll(c *gin.Context) {
	if monitor.Global == nil || !monitor.Global.IsRunning() {
		c.JSON(http.StatusBadRequest, gin.H{"error": "monitor is not running"})
		return
	}
	h.client.InvalidateCaches()
	monitor.Global.TriggerPoll()
	c.JSON(http.StatusOK, gin.H{"message": "manual poll triggered"})
}

// GetNotifications returns notification history.
func (h *Handlers) GetNotifications(c *gin.Context) {
	notifications := store.Global.GetNotifications()
	c.JSON(http.StatusOK, notifications)
}

// RemoveNotification deletes a notification from history by ID.
func (h *Handlers) RemoveNotification(c *gin.Context) {
	id := c.Param("id")
	store.Global.RemoveNotification(id)
	c.JSON(http.StatusOK, gin.H{"message": "removed"})
}

type settingsResponse struct {
	store.Settings
	EWUUsername          string `json:"ewuUsername"`
	HasPortalCredentials bool   `json:"hasPortalCredentials"`
}

func buildSettingsResponse() settingsResponse {
	s := store.Global.GetSettings()
	username, _ := store.Global.GetPortalCredentials()
	hasCreds := store.Global.HasPortalCredentials()
	if !hasCreds && config.App != nil && strings.TrimSpace(config.App.EWUUsername) != "" && config.App.EWUPassword != "" {
		username = strings.TrimSpace(config.App.EWUUsername)
		hasCreds = true
	}
	return settingsResponse{
		Settings:             s,
		EWUUsername:          username,
		HasPortalCredentials: hasCreds,
	}
}

// GetSettings returns current settings without exposing the portal password.
func (h *Handlers) GetSettings(c *gin.Context) {
	c.JSON(http.StatusOK, buildSettingsResponse())
}

// UpdateSettings updates user settings.
func (h *Handlers) UpdateSettings(c *gin.Context) {
	var req store.Settings
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	store.Global.UpdateSettings(req)
	c.JSON(http.StatusOK, buildSettingsResponse())
}

// UpdateCredentials saves EWU portal credentials sent by the frontend and tests login.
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

	store.Global.SetPortalCredentials(username, req.EWUPassword)
	h.client.InvalidateSession()
	h.client.InvalidateCaches()

	if err := h.client.Login(); err != nil {
		store.Global.SetLoginStatus("Login Error: " + err.Error())
		c.JSON(http.StatusBadRequest, gin.H{
			"error":                err.Error(),
			"ewuUsername":          username,
			"hasPortalCredentials": true,
		})
		return
	}

	store.Global.SetLoginStatus("Connected ✓")
	if monitor.Global != nil && monitor.Global.IsRunning() {
		monitor.Global.TriggerPoll()
	}

	c.JSON(http.StatusOK, gin.H{
		"message":              "Portal credentials saved and verified",
		"ewuUsername":          username,
		"hasPortalCredentials": true,
		"loginStatus":          "Connected ✓",
	})
}

// ClearCredentials removes saved portal credentials from the backend store.
func (h *Handlers) ClearCredentials(c *gin.Context) {
	store.Global.ClearPortalCredentials()
	h.client.InvalidateSession()
	h.client.InvalidateCaches()
	store.Global.SetLoginStatus("Credentials required")
	c.JSON(http.StatusOK, gin.H{
		"message":              "Portal credentials cleared",
		"ewuUsername":          "",
		"hasPortalCredentials": false,
		"loginStatus":          "Credentials required",
	})
}
