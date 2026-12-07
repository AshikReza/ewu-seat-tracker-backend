package api

import (
	"strings"
	"time"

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

// SetupRouter creates and configures the Gin router.
func SetupRouter(client *scraper.Client) *gin.Engine {
	r := gin.New()
	r.Use(gin.LoggerWithConfig(gin.LoggerConfig{
		SkipPaths: []string{"/api/health"},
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
		isRunning := monitor.Global != nil && monitor.Global.IsRunning()
		c.JSON(200, gin.H{"service": "ewu-seat-tracker", "status": "ok", "monitoring": isRunning})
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

		// Settings & Portal Credentials
		api.GET("/settings", h.GetSettings)
		api.PUT("/settings", h.UpdateSettings)
		api.PUT("/credentials", h.UpdateCredentials)
		api.DELETE("/credentials", h.ClearCredentials)

		// Health
		api.GET("/health", func(c *gin.Context) {
			isRunning := monitor.Global != nil && monitor.Global.IsRunning()
			c.JSON(200, gin.H{"status": "ok", "monitoring": isRunning})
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
