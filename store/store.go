package store

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const dataFile = "data/store.json"

// WatchedCourse is a course+section the user is monitoring.
type WatchedCourse struct {
	ID             string    `json:"id"` // courseCode_sectionName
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
	IsRunning   bool      `json:"isRunning"`
	LastPollAt  time.Time `json:"lastPollAt"`
	NextPollAt  time.Time `json:"nextPollAt"`
	LoginStatus string    `json:"loginStatus"`
	TotalAlerts int       `json:"totalAlerts"`
	PollCount   int       `json:"pollCount"`
}

// storeData is the full persisted state.
type storeData struct {
	Watchlist     []WatchedCourse   `json:"watchlist"`
	Notifications []Notification    `json:"notifications"`
	Settings      Settings          `json:"settings"`
	Credentials   PortalCredentials `json:"credentials"`
}

// PortalCredentials holds user-provided EWU portal login credentials.
type PortalCredentials struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// Settings holds user-configurable options.
type Settings struct {
	NotificationEmail   string `json:"notificationEmail"`
	PollIntervalMinutes int    `json:"pollIntervalMinutes"`
	SelectedSemesterID  int    `json:"selectedSemesterId"`
}

// Store is the thread-safe in-memory store with optional file persistence.
type Store struct {
	mu            sync.RWMutex
	watchlist     []WatchedCourse
	watchedIndex  map[string]int // key: UPPER(courseCode)_sectionName -> slice index
	notifications []Notification
	settings      Settings
	credentials   PortalCredentials
	status        MonitorStatus
	persistPath   string
}

var Global = &Store{persistPath: dataFile}

// NewMemoryStore creates an in-memory Store without disk persistence (for tests/benchmarks).
func NewMemoryStore() *Store {
	return &Store{
		watchedIndex: make(map[string]int),
	}
}

func Init(defaultEmail string, defaultPollInterval, defaultSemester int) {
	Global.mu.Lock()
	Global.persistPath = dataFile
	Global.settings = Settings{
		NotificationEmail:   defaultEmail,
		PollIntervalMinutes: defaultPollInterval,
		SelectedSemesterID:  defaultSemester,
	}
	Global.mu.Unlock()

	if err := os.MkdirAll(filepath.Dir(dataFile), 0755); err != nil {
		log.Printf("[store] Failed to create data dir: %v", err)
	}
	Global.load()
}

func watchKey(courseCode, sectionName string) string {
	return strings.ToUpper(strings.TrimSpace(courseCode)) + "_" + strings.TrimSpace(sectionName)
}

func (s *Store) rebuildWatchIndexLocked() {
	if s.watchedIndex == nil {
		s.watchedIndex = make(map[string]int, len(s.watchlist))
	} else {
		clear(s.watchedIndex)
	}
	for i, w := range s.watchlist {
		s.watchedIndex[watchKey(w.CourseCode, w.SectionName)] = i
	}
}

func (s *Store) load() {
	if s.persistPath == "" {
		return
	}
	data, err := os.ReadFile(s.persistPath)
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
	if strings.TrimSpace(sd.Credentials.Username) != "" && sd.Credentials.Password != "" {
		s.credentials = PortalCredentials{
			Username: strings.TrimSpace(sd.Credentials.Username),
			Password: sd.Credentials.Password,
		}
	}
	s.rebuildWatchIndexLocked()
	log.Printf("[store] Loaded %d watched courses, %d notifications", len(s.watchlist), len(s.notifications))
}

func (s *Store) save() {
	if s.persistPath == "" {
		return
	}
	sd := storeData{
		Watchlist:     s.watchlist,
		Notifications: s.notifications,
		Settings:      s.settings,
		Credentials:   s.credentials,
	}
	data, err := json.MarshalIndent(sd, "", "  ")
	if err != nil {
		log.Printf("[store] Failed to serialize: %v", err)
		return
	}
	tmpPath := s.persistPath + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0644); err != nil {
		log.Printf("[store] Failed to write temp store: %v", err)
		return
	}
	if err := os.Rename(tmpPath, s.persistPath); err != nil {
		// Fallback on platforms where atomic rename over existing fails
		if writeErr := os.WriteFile(s.persistPath, data, 0644); writeErr != nil {
			log.Printf("[store] Failed to write store: %v", writeErr)
		}
		_ = os.Remove(tmpPath)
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

	courseCode = strings.ToUpper(strings.TrimSpace(courseCode))
	sectionName = strings.TrimSpace(sectionName)
	id := courseCode + "_" + sectionName
	avail := seatCapacity - seatTaken
	if avail < 0 {
		avail = 0
	}
	st := ""
	if seatCapacity > 0 {
		st = ComputeSeatStatus(seatTaken, seatCapacity)
	}

	if s.watchedIndex == nil {
		s.rebuildWatchIndexLocked()
	}
	if idx, ok := s.watchedIndex[id]; ok && idx < len(s.watchlist) {
		if seatCapacity > 0 && (s.watchlist[idx].SeatCapacity != seatCapacity || s.watchlist[idx].SeatTaken != seatTaken) {
			s.watchlist[idx].SeatCapacity = seatCapacity
			s.watchlist[idx].SeatTaken = seatTaken
			s.watchlist[idx].SeatsAvailable = avail
			s.watchlist[idx].Status = st
			s.save()
		}
		wc := s.watchlist[idx]
		return &wc, nil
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
	s.watchedIndex[id] = len(s.watchlist) - 1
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

	if s.watchedIndex == nil {
		s.rebuildWatchIndexLocked()
	}
	idx, ok := s.watchedIndex[strings.ToUpper(id)]
	if !ok {
		for i := range s.watchlist {
			if s.watchlist[i].ID == id {
				idx = i
				ok = true
				break
			}
		}
	}
	if !ok || idx >= len(s.watchlist) {
		return
	}

	cur := &s.watchlist[idx]
	if cur.SeatCapacity == cap && cur.SeatTaken == taken && cur.SeatsAvailable == avail && cur.Status == st {
		return // Unchanged: avoid unnecessary JSON serialization and disk write
	}
	cur.SeatCapacity = cap
	cur.SeatTaken = taken
	cur.SeatsAvailable = avail
	cur.Status = st
	s.save()
}

func (s *Store) RemoveFromWatchlist(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	filtered := make([]WatchedCourse, 0, len(s.watchlist))
	removed := false
	for _, w := range s.watchlist {
		if w.ID != id {
			filtered = append(filtered, w)
		} else {
			removed = true
		}
	}
	if !removed {
		return
	}
	s.watchlist = filtered
	s.rebuildWatchIndexLocked()
	s.save()
}

func (s *Store) GetWatchlist() []WatchedCourse {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp := make([]WatchedCourse, len(s.watchlist))
	copy(cp, s.watchlist)
	return cp
}

// WatchedSet returns an O(1) lookup set of watched courseCode_sectionName keys using one lock acquisition.
func (s *Store) WatchedSet() map[string]struct{} {
	s.mu.RLock()
	defer s.mu.RUnlock()
	set := make(map[string]struct{}, len(s.watchlist))
	for _, w := range s.watchlist {
		set[watchKey(w.CourseCode, w.SectionName)] = struct{}{}
	}
	return set
}

func (s *Store) IsWatched(courseCode, sectionName string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.watchedIndex != nil {
		_, ok := s.watchedIndex[watchKey(courseCode, sectionName)]
		return ok
	}
	id := watchKey(courseCode, sectionName)
	for _, w := range s.watchlist {
		if watchKey(w.CourseCode, w.SectionName) == id {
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
	removed := false
	for _, n := range s.notifications {
		if n.ID != id {
			filtered = append(filtered, n)
		} else {
			removed = true
		}
	}
	if !removed {
		return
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

// Portal credential operations

func (s *Store) SetPortalCredentials(username, password string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.credentials = PortalCredentials{
		Username: strings.TrimSpace(username),
		Password: password,
	}
	s.save()
}

func (s *Store) ClearPortalCredentials() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.credentials = PortalCredentials{}
	s.save()
}

func (s *Store) GetPortalCredentials() (string, string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.credentials.Username, s.credentials.Password
}

func (s *Store) HasPortalCredentials() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return strings.TrimSpace(s.credentials.Username) != "" && s.credentials.Password != ""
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
