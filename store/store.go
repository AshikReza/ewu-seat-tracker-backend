package store

import (
	"encoding/json"
	"log"
	"os"
	"sync"
	"time"
)

const dataFile = "data/store.json"

// WatchedCourse is a course+section the user is monitoring.
type WatchedCourse struct {
	ID             string    `json:"id"`           // courseCode_sectionName
	CourseCode     string    `json:"courseCode"`
	SectionName    string    `json:"sectionName"`
	AddedAt        time.Time `json:"addedAt"`
	SeatCapacity   int       `json:"seatCapacity"`
	SeatTaken      int       `json:"seatTaken"`
	SeatsAvailable int       `json:"seatsAvailable"`
	Status         string    `json:"status"`
}

// Notification records a seat-open event that was emailed.
type Notification struct {
	ID          string    `json:"id"`
	CourseCode  string    `json:"courseCode"`
	CourseName  string    `json:"courseName"`
	SectionName string    `json:"sectionName"`
	SeatsTaken  int       `json:"seatsTaken"`
	SeatsCap    int       `json:"seatsCap"`
	Faculty     string    `json:"faculty"`
	Timing      string    `json:"timing"`
	Room        string    `json:"room"`
	SentAt      time.Time `json:"sentAt"`
}

// MonitorStatus holds the current polling state.
type MonitorStatus struct {
	IsRunning    bool      `json:"isRunning"`
	LastPollAt   time.Time `json:"lastPollAt"`
	NextPollAt   time.Time `json:"nextPollAt"`
	LoginStatus  string    `json:"loginStatus"`
	TotalAlerts  int       `json:"totalAlerts"`
	PollCount    int       `json:"pollCount"`
}

// storeData is the full persisted state.
type storeData struct {
	Watchlist     []WatchedCourse `json:"watchlist"`
	Notifications []Notification  `json:"notifications"`
	Settings      Settings        `json:"settings"`
}

// Settings holds user-configurable options.
type Settings struct {
	NotificationEmail   string `json:"notificationEmail"`
	PollIntervalMinutes int    `json:"pollIntervalMinutes"`
	SelectedSemesterID  int    `json:"selectedSemesterId"`
}

// Store is the thread-safe in-memory store with file persistence.
type Store struct {
	mu            sync.RWMutex
	watchlist     []WatchedCourse
	notifications []Notification
	settings      Settings
	status        MonitorStatus
}

var Global = &Store{}

func Init(defaultEmail string, defaultPollInterval, defaultSemester int) {
	Global.settings = Settings{
		NotificationEmail:   defaultEmail,
		PollIntervalMinutes: defaultPollInterval,
		SelectedSemesterID:  defaultSemester,
	}

	if err := os.MkdirAll("data", 0755); err != nil {
		log.Printf("[store] Failed to create data dir: %v", err)
	}
	Global.load()
}

func (s *Store) load() {
	data, err := os.ReadFile(dataFile)
	if err != nil {
		return // Fresh start
	}
	var sd storeData
	if err := json.Unmarshal(data, &sd); err != nil {
		log.Printf("[store] Failed to parse store file: %v", err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.watchlist = sd.Watchlist
	s.notifications = sd.Notifications
	if sd.Settings.NotificationEmail != "" {
		s.settings = sd.Settings
	}
	log.Printf("[store] Loaded %d watched courses, %d notifications", len(s.watchlist), len(s.notifications))
}

func (s *Store) save() {
	sd := storeData{
		Watchlist:     s.watchlist,
		Notifications: s.notifications,
		Settings:      s.settings,
	}
	data, err := json.MarshalIndent(sd, "", "  ")
	if err != nil {
		log.Printf("[store] Failed to serialize: %v", err)
		return
	}
	if err := os.WriteFile(dataFile, data, 0644); err != nil {
		log.Printf("[store] Failed to write store: %v", err)
	}
}

func ComputeSeatStatus(taken, cap int) string {
	if cap == 0 {
		return "full"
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

func (s *Store) AddToWatchlist(courseCode, sectionName string, seatCapacity, seatTaken int) (*WatchedCourse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	id := courseCode + "_" + sectionName
	avail := seatCapacity - seatTaken
	if avail < 0 {
		avail = 0
	}
	st := ""
	if seatCapacity > 0 {
		st = ComputeSeatStatus(seatTaken, seatCapacity)
	}

	for i, w := range s.watchlist {
		if w.ID == id {
			if seatCapacity > 0 {
				s.watchlist[i].SeatCapacity = seatCapacity
				s.watchlist[i].SeatTaken = seatTaken
				s.watchlist[i].SeatsAvailable = avail
				s.watchlist[i].Status = st
				s.save()
			}
			return &s.watchlist[i], nil // Already watching
		}
	}
	wc := WatchedCourse{
		ID:             id,
		CourseCode:     courseCode,
		SectionName:    sectionName,
		AddedAt:        time.Now(),
		SeatCapacity:   seatCapacity,
		SeatTaken:      seatTaken,
		SeatsAvailable: avail,
		Status:         st,
	}
	s.watchlist = append(s.watchlist, wc)
	s.save()
	return &wc, nil
}

func (s *Store) UpdateWatchlistSeats(id string, cap, taken int) {
	s.mu.Lock()
	defer s.mu.Unlock()

	avail := cap - taken
	if avail < 0 {
		avail = 0
	}
	st := ComputeSeatStatus(taken, cap)

	for i := range s.watchlist {
		if s.watchlist[i].ID == id {
			s.watchlist[i].SeatCapacity = cap
			s.watchlist[i].SeatTaken = taken
			s.watchlist[i].SeatsAvailable = avail
			s.watchlist[i].Status = st
			s.save()
			return
		}
	}
}

func (s *Store) RemoveFromWatchlist(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	filtered := s.watchlist[:0]
	for _, w := range s.watchlist {
		if w.ID != id {
			filtered = append(filtered, w)
		}
	}
	s.watchlist = filtered
	s.save()
}

func (s *Store) GetWatchlist() []WatchedCourse {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp := make([]WatchedCourse, len(s.watchlist))
	copy(cp, s.watchlist)
	return cp
}

func (s *Store) IsWatched(courseCode, sectionName string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	id := courseCode + "_" + sectionName
	for _, w := range s.watchlist {
		if w.ID == id {
			return true
		}
	}
	return false
}

// Notification operations

func (s *Store) AddNotification(n Notification) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Keep max 100 notifications
	if len(s.notifications) >= 100 {
		s.notifications = s.notifications[1:]
	}
	s.notifications = append(s.notifications, n)
	s.status.TotalAlerts++
	s.save()
}

func (s *Store) GetNotifications() []Notification {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp := make([]Notification, len(s.notifications))
	copy(cp, s.notifications)
	// Return newest first
	for i, j := 0, len(cp)-1; i < j; i, j = i+1, j-1 {
		cp[i], cp[j] = cp[j], cp[i]
	}
	return cp
}

func (s *Store) RemoveNotification(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	filtered := make([]Notification, 0, len(s.notifications))
	for _, n := range s.notifications {
		if n.ID != id {
			filtered = append(filtered, n)
		}
	}
	s.notifications = filtered
	s.save()
}

// Settings operations

func (s *Store) GetSettings() Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.settings
}

func (s *Store) UpdateSettings(updated Settings) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if updated.NotificationEmail != "" {
		s.settings.NotificationEmail = updated.NotificationEmail
	}
	if updated.PollIntervalMinutes > 0 {
		s.settings.PollIntervalMinutes = updated.PollIntervalMinutes
	}
	if updated.SelectedSemesterID > 0 {
		s.settings.SelectedSemesterID = updated.SelectedSemesterID
	}
	s.save()
}

// Status operations

func (s *Store) SetStatus(status MonitorStatus) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = status
}

func (s *Store) GetStatus() MonitorStatus {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.status
}

func (s *Store) UpdatePollTimes(last, next time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status.LastPollAt = last
	s.status.NextPollAt = next
	s.status.PollCount++
}

func (s *Store) SetLoginStatus(status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status.LoginStatus = status
}

func (s *Store) SetMonitorRunning(running bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status.IsRunning = running
}
