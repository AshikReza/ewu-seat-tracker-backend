package api

import (
	"time"

	"ewu-portal/backend/monitor"
	"ewu-portal/backend/scraper"
	"ewu-portal/backend/store"

	"github.com/gin-contrib/cors"
	"github.com/gin-gonic/gin"
)

// SetupRouter creates and configures the Gin router.
func SetupRouter(client *scraper.Client) *gin.Engine {
	r := gin.Default()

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

	h := &Handlers{client: client}

	r.GET("/", func(c *gin.Context) {
		c.JSON(200, gin.H{"service": "ewu-seat-tracker", "status": "ok", "monitoring": monitor.Global.IsRunning()})
	})

	api := r.Group("/api")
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

		// Settings
		api.GET("/settings", h.GetSettings)
		api.PUT("/settings", h.UpdateSettings)

		// Health
		api.GET("/health", func(c *gin.Context) {
			c.JSON(200, gin.H{"status": "ok", "monitoring": monitor.Global.IsRunning()})
		})
	}

	return r
}

// Handlers holds the scraper client reference.
type Handlers struct {
	client *scraper.Client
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

// courseWithMeta adds computed fields to a course.
func enrichCourse(c *scraper.Course, st *store.Store) map[string]any {
	status := seatStatus(c.SeatTaken, c.SeatCapacity)
	available := c.SeatCapacity - c.SeatTaken
	if available < 0 {
		available = 0
	}
	return map[string]any{
		"courseCode":             c.CourseCode,
		"courseName":             c.CourseName,
		"sectionName":            c.SectionName,
		"timeSlotName":           c.TimeSlotName,
		"roomCode":               c.RoomCode,
		"dedicateDepartmentName": c.DedicateDepartmentName,
		"seatCapacity":           c.SeatCapacity,
		"seatTaken":              c.SeatTaken,
		"seatsAvailable":         available,
		"shortName":              c.ShortName,
		"semesterName":           c.SemesterName,
		"semesterId":             c.SemesterId,
		"departmentId":           c.AcademicDepartmentId,
		"departmentName":         c.AcademicDepartmentName,
		"routineId":              c.RoutineId,
		"status":                 status,
		"isWatched":              st.IsWatched(c.CourseCode, c.SectionName),
	}
}
