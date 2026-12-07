package api

import (
	"net/http"
	"strings"
	"time"

	"ewu-portal/backend/accounts"
	"ewu-portal/backend/monitor"
	"ewu-portal/backend/scraper"
	"ewu-portal/backend/store"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
)

// EnrichedCourse is a typed API DTO replacing map[string]any for zero-reflection-map JSON marshaling.
type EnrichedCourse struct {
	CourseCode             string `json:"courseCode"`
	CourseName             string `json:"courseName"`
	SectionName            string `json:"sectionName"`
	TimeSlotName           string `json:"timeSlotName"`
	RoomCode               string `json:"roomCode"`
	DedicateDepartmentName string `json:"dedicateDepartmentName"`
	SeatCapacity           int    `json:"seatCapacity"`
	SeatTaken              int    `json:"seatTaken"`
	SeatsAvailable         int    `json:"seatsAvailable"`
	ShortName              string `json:"shortName"`
	SemesterName           string `json:"semesterName"`
	SemesterID             int    `json:"semesterId"`
	DepartmentID           int    `json:"departmentId"`
	DepartmentName         string `json:"departmentName"`
	RoutineID              int    `json:"routineId"`
	Status                 string `json:"status"`
	IsWatched              bool   `json:"isWatched"`
}

// SetupRouter creates a single-account router (kept for backward compatibility with unit tests).
func SetupRouter(client *scraper.Client) *gin.Engine {
	mgr := accounts.NewSingleAccountManager(client, store.Global, monitor.Global)
	return SetupRouterWithManager(mgr)
}

// SetupRouterWithManager creates and configures the multi-account Gin router.
func SetupRouterWithManager(mgr *accounts.Manager) *gin.Engine {
	r := gin.New()
	r.Use(gin.LoggerWithConfig(gin.LoggerConfig{
		SkipPaths: []string{"/api/health", "/api/sync", "/api/site-status"},
	}))
	r.Use(gin.Recovery())

	r.Use(cors.New(cors.Config{
		AllowOriginFunc: func(origin string) bool {
			return true
		},
		AllowMethods: []string{"GET", "POST", "PUT", "DELETE", "OPTIONS", "HEAD", "PATCH"},
		AllowHeaders: []string{
			"Origin",
			"Content-Type",
			"Accept",
			"Authorization",
			"X-Admin-Token",
			"X-Visitor-Id",
			"ngrok-skip-browser-warning",
			"X-Requested-With",
			"User-Agent",
			"Cache-Control",
			"Pragma",
			"Bypass-Tunnel-Reminder",
			"*",
		},
		ExposeHeaders:    []string{"Content-Length"},
		AllowCredentials: true,
		MaxAge:           12 * time.Hour,
	}))

	h := &Handlers{manager: mgr}

	r.GET("/", func(c *gin.Context) {
		ctx := mgr.DefaultAccount()
		isRunning := ctx.Monitor != nil && ctx.Monitor.IsRunning()
		c.JSON(200, gin.H{
			"service":           "ewu-seat-tracker",
			"status":            "ok",
			"monitoring":        isRunning,
			"storageMode":       mgr.StorageMode(),
			"persistentStorage": mgr.IsPersistentCloud(),
		})
	})

	api := r.Group("/api")
	api.Use(h.resolveAccountMiddleware())
	api.Use(h.siteAccessMiddleware())
	{
		// Portal data
		api.GET("/departments", h.GetDepartments)
		api.GET("/semesters", h.GetSemesters)
		api.GET("/courses", h.GetCourses)
		api.GET("/search-course", h.SearchCourse)

		// Watchlist
		api.GET("/watchlist", h.GetWatchlist)
		api.GET("/watchlist/courses", h.GetWatchlistCourses)
		api.POST("/watchlist", h.AddToWatchlist)
		api.DELETE("/watchlist/:id", h.RemoveFromWatchlist)

		// Monitor control
		api.GET("/status", h.GetStatus)
		api.POST("/monitor/start", h.StartMonitor)
		api.POST("/monitor/stop", h.StopMonitor)
		api.POST("/monitor/poll", h.ForcePoll)

		// Notifications
		api.GET("/notifications", h.GetNotifications)
		api.DELETE("/notifications/:id", h.RemoveNotification)

		// Settings, Credentials & Multi-device Sync
		api.GET("/settings", h.GetSettings)
		api.PUT("/settings", h.UpdateSettings)
		api.PUT("/credentials", h.UpdateCredentials)
		api.DELETE("/credentials", h.ClearCredentials)
		api.GET("/sync", h.GetSyncState)
		api.POST("/sync/restore", h.RestoreSyncState)

		// Public site access status & visitor telemetry
		api.GET("/site-status", h.GetSiteStatus)
		api.POST("/visit", h.RecordVisit)

		// Admin auth & control panel
		adminGroup := api.Group("/admin")
		{
			adminGroup.GET("/status", h.GetAdminAuthStatus)
			adminGroup.POST("/setup", h.SetupAdmin)
			adminGroup.POST("/login", h.AdminLogin)

			protected := adminGroup.Group("")
			protected.Use(h.requireAdminMiddleware())
			{
				protected.GET("/overview", h.GetAdminOverview)
				protected.PUT("/policy", h.UpdateAdminPolicy)
				protected.POST("/lock-quick", h.AdminQuickLock)
				protected.POST("/users/:id/monitor", h.AdminToggleUserMonitor)
				protected.POST("/users/:id/block", h.AdminToggleBlockUser)
				protected.POST("/cache/flush", h.AdminFlushCaches)
				protected.POST("/analytics/reset", h.AdminResetAnalytics)
				protected.PUT("/password", h.AdminChangePassword)
			}
		}

		// Health
		api.GET("/health", func(c *gin.Context) {
			ctx := mgr.DefaultAccount()
			isRunning := ctx.Monitor != nil && ctx.Monitor.IsRunning()
			c.JSON(200, gin.H{
				"status":            "ok",
				"monitoring":        isRunning,
				"storageMode":       mgr.StorageMode(),
				"persistentStorage": mgr.IsPersistentCloud(),
			})
		})
	}

	return r
}

// Handlers holds the multi-account manager.
type Handlers struct {
	manager *accounts.Manager
}

const accountCtxKey = "account_ctx"

func (h *Handlers) resolveAccountMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		path := c.FullPath()
		// Public endpoints that authenticate or don't require an existing session token
		if path == "/api/credentials" && c.Request.Method == http.MethodPut ||
			path == "/api/sync/restore" ||
			path == "/api/health" ||
			path == "/api/site-status" ||
			path == "/api/visit" ||
			strings.HasPrefix(path, "/api/admin/") {
			c.Next()
			return
		}

		authHeader := strings.TrimSpace(c.GetHeader("Authorization"))
		if strings.HasPrefix(strings.ToLower(authHeader), "bearer ") {
			token := strings.TrimSpace(authHeader[7:])
			if token != "" {
				ctx, err := h.manager.VerifyToken(token)
				if err != nil {
					c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": err.Error()})
					return
				}
				c.Set(accountCtxKey, ctx)
				c.Next()
				return
			}
		}

		c.Set(accountCtxKey, h.manager.DefaultAccount())
		c.Next()
	}
}

func (h *Handlers) account(c *gin.Context) *accounts.AccountContext {
	if val, ok := c.Get(accountCtxKey); ok {
		if ctx, ok := val.(*accounts.AccountContext); ok && ctx != nil {
			return ctx
		}
	}
	return h.manager.DefaultAccount()
}

// SeatStatus converts seat numbers into a color label.
func seatStatus(taken, cap int) string {
	if cap == 0 {
		return "unknown"
	}
	pct := float64(taken) / float64(cap)
	switch {
	case taken >= cap:
		return "full"
	case pct >= 0.9:
		return "critical"
	case pct >= 0.7:
		return "warning"
	default:
		return "available"
	}
}

func enrichCourses(courses []scraper.Course, st *store.Store) []EnrichedCourse {
	watchedSet := st.WatchedSet()
	enriched := make([]EnrichedCourse, len(courses))
	for i := range courses {
		c := &courses[i]
		key := strings.ToUpper(strings.TrimSpace(c.CourseCode)) + "_" + strings.TrimSpace(c.SectionName)
		_, isWatched := watchedSet[key]
		enriched[i] = enrichCourseWithSet(c, isWatched)
	}
	return enriched
}

func enrichCourse(c *scraper.Course, st *store.Store) EnrichedCourse {
	return enrichCourseWithSet(c, st.IsWatched(c.CourseCode, c.SectionName))
}

func enrichCourseWithSet(c *scraper.Course, isWatched bool) EnrichedCourse {
	available := c.SeatCapacity - c.SeatTaken
	if available < 0 {
		available = 0
	}
	return EnrichedCourse{
		CourseCode:             c.CourseCode,
		CourseName:             c.CourseName,
		SectionName:            c.SectionName,
		TimeSlotName:           c.TimeSlotName,
		RoomCode:               c.RoomCode,
		DedicateDepartmentName: c.DedicateDepartmentName,
		SeatCapacity:           c.SeatCapacity,
		SeatTaken:              c.SeatTaken,
		SeatsAvailable:         available,
		ShortName:              c.ShortName,
		SemesterName:           c.SemesterName,
		SemesterID:             c.SemesterId,
		DepartmentID:           c.AcademicDepartmentId,
		DepartmentName:         c.AcademicDepartmentName,
		RoutineID:              c.RoutineId,
		Status:                 seatStatus(c.SeatTaken, c.SeatCapacity),
		IsWatched:              isWatched,
	}
}
