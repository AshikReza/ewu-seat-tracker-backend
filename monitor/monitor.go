package monitor

import (
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"ewu-portal/backend/notifier"
	"ewu-portal/backend/scraper"
	"ewu-portal/backend/store"
)

// Monitor is the background polling engine.
type Monitor struct {
	client     *scraper.Client
	mu         sync.Mutex
	stopCh     chan struct{}
	running    bool
	// previousState holds the last known seat status for watched courses
	// key: courseCode_sectionName, value: SeatTaken count
	previousState map[string]int
}

var Global *Monitor

func New(client *scraper.Client) *Monitor {
	return &Monitor{
		client:        client,
		previousState: make(map[string]int),
	}
}

func Init(client *scraper.Client) {
	Global = New(client)
}

// Start begins the polling loop.
func (m *Monitor) Start() {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.running {
		return
	}

	m.stopCh = make(chan struct{})
	m.running = true
	store.Global.SetMonitorRunning(true)
	store.Global.SetLoginStatus("Connecting...")

	go m.pollLoop()
	log.Println("[monitor] Started polling every", store.Global.GetSettings().PollIntervalMinutes, "minutes")
}

// Stop halts the polling loop.
func (m *Monitor) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.running {
		return
	}

	close(m.stopCh)
	m.running = false
	store.Global.SetMonitorRunning(false)
	log.Println("[monitor] Stopped")
}

func (m *Monitor) IsRunning() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.running
}

func (m *Monitor) pollLoop() {
	// Poll immediately on start
	m.poll()

	for {
		interval := time.Duration(store.Global.GetSettings().PollIntervalMinutes) * time.Minute
		nextPoll := time.Now().Add(interval)
		store.Global.UpdatePollTimes(time.Now(), nextPoll)

		select {
		case <-m.stopCh:
			return
		case <-time.After(interval):
			m.poll()
		}
	}
}

func (m *Monitor) poll() {
	log.Println("[monitor] Polling EWU portal...")
	now := time.Now()

	settings := store.Global.GetSettings()

	// Always verify the portal session is alive, regardless of watchlist state.
	// This keeps the UI status indicator accurate at all times.
	if err := m.client.EnsureLoggedIn(); err != nil {
		log.Printf("[monitor] Login check failed: %v", err)
		store.Global.SetLoginStatus("Login Error: " + err.Error())
		store.Global.UpdatePollTimes(now, now.Add(time.Duration(settings.PollIntervalMinutes)*time.Minute))
		return
	}
	store.Global.SetLoginStatus("Connected ✓")

	watchlist := store.Global.GetWatchlist()

	if len(watchlist) == 0 {
		log.Println("[monitor] Watchlist is empty — session verified, waiting for courses to watch")
		store.Global.UpdatePollTimes(now, now.Add(time.Duration(settings.PollIntervalMinutes)*time.Minute))
		return
	}

	semesterID := settings.SelectedSemesterID
	if semesterID == 0 {
		log.Println("[monitor] No semester selected — go to Settings to pick a semester")
		return
	}

	// Fetch all departments to search across
	depts, err := m.client.GetDepartments()
	if err != nil {
		log.Printf("[monitor] Failed to get departments: %v", err)
		store.Global.SetLoginStatus("Error: " + err.Error())
		return
	}

	// For each watched course, fetch and check
	for _, watched := range watchlist {
		course, err := m.client.FindCourseSection(semesterID, watched.CourseCode, watched.SectionName, depts)
		if err != nil {
			log.Printf("[monitor] Could not find %s sec %s: %v", watched.CourseCode, watched.SectionName, err)
			continue
		}

		// Update store with latest seat info
		store.Global.UpdateWatchlistSeats(watched.ID, course.SeatCapacity, course.SeatTaken)

		key := strings.ToUpper(watched.CourseCode) + "_" + watched.SectionName
		prevTaken, hasPrev := m.previousState[key]

		wasFullBefore := hasPrev && prevTaken >= course.SeatCapacity
		isOpenNow := course.SeatTaken < course.SeatCapacity

		log.Printf("[monitor] %s sec %s: %d/%d seats taken (prev: %d)",
			course.CourseCode, course.SectionName, course.SeatTaken, course.SeatCapacity, prevTaken)

		if isOpenNow && wasFullBefore {
			log.Printf("[monitor] 🎉 SEAT OPENED: %s section %s!", course.CourseCode, course.SectionName)
			m.sendAlert(course, settings.NotificationEmail)
		} else if isOpenNow && !hasPrev {
			// First time checking — log but don't alert (it might have been open all along)
			log.Printf("[monitor] First check: %s sec %s has %d seats available",
				course.CourseCode, course.SectionName, course.SeatCapacity-course.SeatTaken)
		}

		m.previousState[key] = course.SeatTaken
	}

	store.Global.UpdatePollTimes(now, now.Add(time.Duration(settings.PollIntervalMinutes)*time.Minute))
}

func (m *Monitor) sendAlert(course *scraper.Course, toEmail string) {
	// Send email notification
	if err := notifier.SendSeatAlert(toEmail, course); err != nil {
		log.Printf("[monitor] Failed to send email: %v", err)
	} else {
		log.Printf("[monitor] Email sent to %s for %s sec %s", toEmail, course.CourseCode, course.SectionName)
	}

	// Log the notification
	n := store.Notification{
		ID:          fmt.Sprintf("%s_%s_%d", course.CourseCode, course.SectionName, time.Now().Unix()),
		CourseCode:  course.CourseCode,
		CourseName:  course.CourseName,
		SectionName: course.SectionName,
		SeatsTaken:  course.SeatTaken,
		SeatsCap:    course.SeatCapacity,
		Faculty:     course.ShortName,
		Timing:      course.TimeSlotName,
		Room:        course.RoomCode,
		SentAt:      time.Now(),
	}
	store.Global.AddNotification(n)
}
