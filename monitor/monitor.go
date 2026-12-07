package monitor

import (
	"errors"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"ewu-portal/backend/notifier"
	"ewu-portal/backend/scraper"
	"ewu-portal/backend/store"
)

// Monitor is the background polling engine bound to a specific Store and Scraper client.
type Monitor struct {
	client    *scraper.Client
	store     *store.Store
	mu        sync.Mutex
	stopCh    chan struct{}
	triggerCh chan struct{}
	running   bool
	// previousState holds the last known seat status for watched courses
	// key: UPPER(courseCode)_sectionName, value: SeatTaken count
	previousState map[string]int
}

var Global *Monitor

func New(client *scraper.Client) *Monitor {
	return NewWithStore(client, store.Global)
}

func NewWithStore(client *scraper.Client, st *store.Store) *Monitor {
	if st == nil {
		st = store.Global
	}
	return &Monitor{
		client:        client,
		store:         st,
		triggerCh:     make(chan struct{}, 1),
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
	m.triggerCh = make(chan struct{}, 1)
	m.running = true
	m.store.SetMonitorRunning(true)
	m.store.SetLoginStatus("Connecting...")

	go m.pollLoop(m.stopCh, m.triggerCh)
	log.Println("[monitor] Started polling every", m.store.GetSettings().PollIntervalMinutes, "minutes")
}

// Stop halts the polling loop without erasing any saved courses or settings.
func (m *Monitor) Stop() {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.running {
		return
	}

	close(m.stopCh)
	m.running = false
	m.store.SetMonitorRunning(false)
	log.Println("[monitor] Stopped")
}

// TriggerPoll schedules an immediate poll without tearing down the monitor loop.
func (m *Monitor) TriggerPoll() bool {
	m.mu.Lock()
	running := m.running
	ch := m.triggerCh
	m.mu.Unlock()

	if !running || ch == nil {
		return false
	}
	select {
	case ch <- struct{}{}:
	default:
	}
	return true
}

func (m *Monitor) IsRunning() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.running
}

func (m *Monitor) pollLoop(stopCh <-chan struct{}, triggerCh <-chan struct{}) {
	m.poll()

	for {
		mins := m.store.GetSettings().PollIntervalMinutes
		if mins <= 0 {
			mins = 4
		}
		interval := time.Duration(mins) * time.Minute
		nextPoll := time.Now().Add(interval)
		m.store.UpdatePollTimes(time.Now(), nextPoll)

		timer := time.NewTimer(interval)
		select {
		case <-stopCh:
			timer.Stop()
			return
		case <-triggerCh:
			timer.Stop()
			m.poll()
		case <-timer.C:
			m.poll()
		}
	}
}

func (m *Monitor) poll() {
	log.Println("[monitor] Polling EWU portal...")
	settings := m.store.GetSettings()

	if err := m.client.EnsureLoggedIn(); err != nil {
		if errors.Is(err, scraper.ErrMissingCredentials) {
			m.store.SetLoginStatus("Credentials required")
			return
		}
		log.Printf("[monitor] Login check failed: %v", err)
		m.store.SetLoginStatus("Login Error: " + err.Error())
		return
	}
	m.store.SetLoginStatus("Connected ✓")

	watchlist := m.store.GetWatchlist()
	if len(watchlist) == 0 {
		log.Println("[monitor] Watchlist is empty — session verified, waiting for courses to watch")
		m.mu.Lock()
		clear(m.previousState)
		m.mu.Unlock()
		return
	}

	semesterID := settings.SelectedSemesterID
	if semesterID == 0 {
		log.Println("[monitor] No semester selected — go to Settings to pick a semester")
		return
	}

	depts, err := m.client.GetDepartments()
	if err != nil {
		log.Printf("[monitor] Failed to get departments: %v", err)
		m.store.SetLoginStatus("Error: " + err.Error())
		return
	}

	allCourses, err := m.client.GetAllCoursesForSemesterFresh(semesterID, depts)
	if err != nil {
		log.Printf("[monitor] Failed to fetch semester courses: %v", err)
		m.store.SetLoginStatus("Error: " + err.Error())
		return
	}

	courseIndex := make(map[string]*scraper.Course, len(allCourses))
	for i := range allCourses {
		c := &allCourses[i]
		key := strings.ToUpper(strings.TrimSpace(c.CourseCode)) + "_" + strings.TrimSpace(c.SectionName)
		courseIndex[key] = c
	}

	activeKeys := make(map[string]struct{}, len(watchlist))

	for _, watched := range watchlist {
		key := strings.ToUpper(strings.TrimSpace(watched.CourseCode)) + "_" + strings.TrimSpace(watched.SectionName)
		activeKeys[key] = struct{}{}

		course, found := courseIndex[key]
		if !found {
			log.Printf("[monitor] Could not find %s sec %s in semester %d", watched.CourseCode, watched.SectionName, semesterID)
			continue
		}

		m.store.UpdateWatchlistSeats(watched.ID, course.SeatCapacity, course.SeatTaken)

		m.mu.Lock()
		prevTaken, hasPrev := m.previousState[key]
		m.previousState[key] = course.SeatTaken
		m.mu.Unlock()

		wasFullBefore := hasPrev && prevTaken >= course.SeatCapacity
		isOpenNow := course.SeatTaken < course.SeatCapacity

		log.Printf("[monitor] %s sec %s: %d/%d seats taken (prev: %d)",
			course.CourseCode, course.SectionName, course.SeatTaken, course.SeatCapacity, prevTaken)

		if isOpenNow && wasFullBefore {
			log.Printf("[monitor] 🎉 SEAT OPENED: %s section %s!", course.CourseCode, course.SectionName)
			m.sendAlert(course, settings.NotificationEmail)
		} else if isOpenNow && !hasPrev {
			log.Printf("[monitor] First check: %s sec %s has %d seats available",
				course.CourseCode, course.SectionName, course.SeatCapacity-course.SeatTaken)
		}
	}

	m.mu.Lock()
	for k := range m.previousState {
		if _, ok := activeKeys[k]; !ok {
			delete(m.previousState, k)
		}
	}
	m.mu.Unlock()
}

func (m *Monitor) sendAlert(course *scraper.Course, toEmail string) {
	if err := notifier.SendSeatAlert(toEmail, course); err != nil {
		log.Printf("[monitor] Failed to send email: %v", err)
	} else {
		log.Printf("[monitor] Email sent to %s for %s sec %s", toEmail, course.CourseCode, course.SectionName)
	}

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
		SentAt:      time.Now().UTC(),
	}
	m.store.AddNotification(n)
}
