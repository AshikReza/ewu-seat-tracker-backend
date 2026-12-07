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

// Snapshot is the serializable persisted state for an account.
type Snapshot struct {
	Revision       int64             `json:"revision"`
	MonitorRunning bool              `json:"monitorRunning"`
	Watchlist      []WatchedCourse   `json:"watchlist"`
	Notifications  []Notification    `json:"notifications"`
	Settings       Settings          `json:"settings"`
	Credentials    PortalCredentials `json:"credentials"`
	UpdatedAt      time.Time         `json:"updatedAt"`
}

// Store is a thread-safe per-account state store with monotonic revision tracking and persistence hook.
type Store struct {
	mu            sync.RWMutex
	watchlist     []WatchedCourse
	watchedIndex  map[string]int // key: UPPER(courseCode)_sectionName -> slice index
	notifications []Notification
	settings      Settings
	credentials   PortalCredentials
	status        MonitorStatus
	revision      int64
	userMutated   bool
	persistPath   string
	onSave        func(Snapshot)
}

var Global = &Store{
	watchedIndex: make(map[string]int),
	persistPath:  dataFile,
}

// NewMemoryStore creates an in-memory Store without disk persistence (for tests/benchmarks).
func NewMemoryStore() *Store {
	return &Store{
		watchedIndex: make(map[string]int),
	}
}

// NewAccountStore creates a Store initialized with defaults and an optional persistence callback.
func NewAccountStore(defaultEmail string, defaultPollInterval, defaultSemester int, persistPath string, onSave func(Snapshot)) *Store {
	if defaultPollInterval <= 0 {
		defaultPollInterval = 4
	}
	return &Store{
		watchedIndex: make(map[string]int),
		settings: Settings{
			NotificationEmail:   defaultEmail,
			PollIntervalMinutes: defaultPollInterval,
			SelectedSemesterID:  defaultSemester,
		},
		persistPath: persistPath,
		onSave:      onSave,
	}
}

func Init(defaultEmail string, defaultPollInterval, defaultSemester int) {
	if defaultPollInterval <= 0 {
		defaultPollInterval = 4
	}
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

func (s *Store) snapshotLocked() Snapshot {
	wl := make([]WatchedCourse, len(s.watchlist))
	copy(wl, s.watchlist)
	notifs := make([]Notification, len(s.notifications))
	copy(notifs, s.notifications)
	return Snapshot{
		Revision:       s.revision,
		MonitorRunning: s.status.IsRunning,
		Watchlist:      wl,
		Notifications:  notifs,
		Settings:       s.settings,
		Credentials:    s.credentials,
		UpdatedAt:      time.Now().UTC(),
	}
}

// ExportSnapshot returns a consistent copy of the account's full state.
func (s *Store) ExportSnapshot() Snapshot {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.snapshotLocked()
}

// ApplySnapshot hydrates the store from a persisted Snapshot.
func (s *Store) ApplySnapshot(snap Snapshot) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.watchlist = make([]WatchedCourse, len(snap.Watchlist))
	copy(s.watchlist, snap.Watchlist)

	s.notifications = make([]Notification, len(snap.Notifications))
	copy(s.notifications, snap.Notifications)

	if snap.Settings.NotificationEmail != "" || snap.Settings.PollIntervalMinutes > 0 || snap.Settings.SelectedSemesterID > 0 {
		if snap.Settings.NotificationEmail != "" {
			s.settings.NotificationEmail = snap.Settings.NotificationEmail
		}
		if snap.Settings.PollIntervalMinutes > 0 {
			s.settings.PollIntervalMinutes = snap.Settings.PollIntervalMinutes
		}
		if snap.Settings.SelectedSemesterID > 0 {
			s.settings.SelectedSemesterID = snap.Settings.SelectedSemesterID
		}
	}

	if strings.TrimSpace(snap.Credentials.Username) != "" && snap.Credentials.Password != "" {
		s.credentials = PortalCredentials{
			Username: strings.TrimSpace(snap.Credentials.Username),
			Password: snap.Credentials.Password,
		}
	}

	s.revision = snap.Revision
	if s.revision == 0 && (len(s.watchlist) > 0 || len(s.notifications) > 0 || s.credentials.Username != "") {
		s.revision = 1
	}
	if len(s.watchlist) > 0 || len(s.notifications) > 0 || s.revision > 1 {
		s.userMutated = true
	}
	s.status.TotalAlerts = len(s.notifications)
	s.status.IsRunning = snap.MonitorRunning
	s.rebuildWatchIndexLocked()
}

func (s *Store) load() {
	if s.persistPath == "" {
		return
	}
	data, err := os.ReadFile(s.persistPath)
	if err != nil {
		return // Fresh start
	}
	var snap Snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		log.Printf("[store] Failed to parse store file: %v", err)
		return
	}
	s.ApplySnapshot(snap)
	log.Printf("[store] Loaded %d watched courses, %d notifications", len(snap.Watchlist), len(snap.Notifications))
}

func (s *Store) saveLocked() {
	snap := s.snapshotLocked()
	if s.persistPath != "" {
		if dir := filepath.Dir(s.persistPath); dir != "" && dir != "." {
			_ = os.MkdirAll(dir, 0755)
		}
		if data, err := json.MarshalIndent(snap, "", "  "); err == nil {
			tmpPath := s.persistPath + ".tmp"
			if writeErr := os.WriteFile(tmpPath, data, 0644); writeErr == nil {
				if renameErr := os.Rename(tmpPath, s.persistPath); renameErr != nil {
					_ = os.WriteFile(s.persistPath, data, 0644)
					_ = os.Remove(tmpPath)
				}
			}
		}
	}
	if s.onSave != nil {
		cb := s.onSave
		go cb(snap)
	}
}

// saveSyncLocked writes synchronously via both local file and callback (used when caller wants immediate persistence).
func (s *Store) saveSyncLocked() Snapshot {
	snap := s.snapshotLocked()
	if s.persistPath != "" {
		if dir := filepath.Dir(s.persistPath); dir != "" && dir != "." {
			_ = os.MkdirAll(dir, 0755)
		}
		if data, err := json.MarshalIndent(snap, "", "  "); err == nil {
			tmpPath := s.persistPath + ".tmp"
			if writeErr := os.WriteFile(tmpPath, data, 0644); writeErr == nil {
				if renameErr := os.Rename(tmpPath, s.persistPath); renameErr != nil {
					_ = os.WriteFile(s.persistPath, data, 0644)
					_ = os.Remove(tmpPath)
				}
			}
		}
	}
	return snap
}

func (s *Store) persistSync(snap Snapshot) {
	if s.onSave != nil {
		s.onSave(snap)
	}
}

func (s *Store) Revision() int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.revision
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
		var snap *Snapshot
		if seatCapacity > 0 && (s.watchlist[idx].SeatCapacity != seatCapacity || s.watchlist[idx].SeatTaken != seatTaken) {
			s.watchlist[idx].SeatCapacity = seatCapacity
			s.watchlist[idx].SeatTaken = seatTaken
			s.watchlist[idx].SeatsAvailable = avail
			s.watchlist[idx].Status = st
			s.revision++
			exported := s.saveSyncLocked()
			snap = &exported
		}
		wc := s.watchlist[idx]
		s.mu.Unlock()
		if snap != nil {
			s.persistSync(*snap)
		}
		return &wc, nil
	}

	wc := WatchedCourse{
		ID:             id,
		CourseCode:     courseCode,
		SectionName:    sectionName,
		AddedAt:        time.Now().UTC(),
		SeatCapacity:   seatCapacity,
		SeatTaken:      seatTaken,
		SeatsAvailable: avail,
		Status:         st,
	}
	s.watchlist = append(s.watchlist, wc)
	s.watchedIndex[id] = len(s.watchlist) - 1
	s.userMutated = true
	s.revision++
	snap := s.saveSyncLocked()
	s.mu.Unlock()

	s.persistSync(snap)
	return &wc, nil
}

func (s *Store) UpdateWatchlistSeats(id string, cap, taken int) {
	s.mu.Lock()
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
		s.mu.Unlock()
		return
	}

	cur := &s.watchlist[idx]
	if cur.SeatCapacity == cap && cur.SeatTaken == taken && cur.SeatsAvailable == avail && cur.Status == st {
		s.mu.Unlock()
		return
	}
	cur.SeatCapacity = cap
	cur.SeatTaken = taken
	cur.SeatsAvailable = avail
	cur.Status = st
	s.revision++
	snap := s.saveSyncLocked()
	s.mu.Unlock()

	s.persistSync(snap)
}

func (s *Store) RemoveFromWatchlist(id string) {
	s.mu.Lock()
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
		s.mu.Unlock()
		return
	}
	s.watchlist = filtered
	s.rebuildWatchIndexLocked()
	s.userMutated = true
	s.revision++
	snap := s.saveSyncLocked()
	s.mu.Unlock()

	s.persistSync(snap)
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
	if len(s.notifications) >= 100 {
		s.notifications = s.notifications[1:]
	}
	s.notifications = append(s.notifications, n)
	s.status.TotalAlerts++
	s.userMutated = true
	s.revision++
	snap := s.saveSyncLocked()
	s.mu.Unlock()

	s.persistSync(snap)
}

func (s *Store) GetNotifications() []Notification {
	s.mu.RLock()
	defer s.mu.RUnlock()
	cp := make([]Notification, len(s.notifications))
	copy(cp, s.notifications)
	for i, j := 0, len(cp)-1; i < j; i, j = i+1, j-1 {
		cp[i], cp[j] = cp[j], cp[i]
	}
	return cp
}

func (s *Store) RemoveNotification(id string) {
	s.mu.Lock()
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
		s.mu.Unlock()
		return
	}
	s.notifications = filtered
	s.userMutated = true
	s.revision++
	snap := s.saveSyncLocked()
	s.mu.Unlock()

	s.persistSync(snap)
}

// Settings operations

func (s *Store) GetSettings() Settings {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.settings
}

func (s *Store) UpdateSettings(updated Settings) {
	s.mu.Lock()
	if updated.NotificationEmail != "" {
		s.settings.NotificationEmail = updated.NotificationEmail
	}
	if updated.PollIntervalMinutes > 0 {
		s.settings.PollIntervalMinutes = updated.PollIntervalMinutes
	}
	if updated.SelectedSemesterID > 0 {
		s.settings.SelectedSemesterID = updated.SelectedSemesterID
	}
	s.userMutated = true
	s.revision++
	snap := s.saveSyncLocked()
	s.mu.Unlock()

	s.persistSync(snap)
}

// RestoreFromClient hydrates state ONLY when server has not yet had user mutations and watchlist/alerts are empty.
// Returns true if restored, false if server already has newer state.
func (s *Store) RestoreFromClient(watchlist []WatchedCourse, settings Settings) bool {
	s.mu.Lock()
	if s.userMutated || len(s.watchlist) > 0 || len(s.notifications) > 0 {
		s.mu.Unlock()
		return false
	}

	if len(watchlist) > 0 {
		clean := make([]WatchedCourse, 0, len(watchlist))
		seen := make(map[string]struct{}, len(watchlist))
		for _, w := range watchlist {
			code := strings.ToUpper(strings.TrimSpace(w.CourseCode))
			sec := strings.TrimSpace(w.SectionName)
			if code == "" || sec == "" {
				continue
			}
			key := code + "_" + sec
			if _, dup := seen[key]; dup {
				continue
			}
			seen[key] = struct{}{}
			if w.AddedAt.IsZero() {
				w.AddedAt = time.Now().UTC()
			}
			w.ID = key
			w.CourseCode = code
			w.SectionName = sec
			clean = append(clean, w)
		}
		s.watchlist = clean
		s.rebuildWatchIndexLocked()
	}

	if settings.NotificationEmail != "" {
		s.settings.NotificationEmail = settings.NotificationEmail
	}
	if settings.PollIntervalMinutes > 0 {
		s.settings.PollIntervalMinutes = settings.PollIntervalMinutes
	}
	if settings.SelectedSemesterID > 0 {
		s.settings.SelectedSemesterID = settings.SelectedSemesterID
	}

	if s.revision == 0 {
		s.revision = 1
	} else {
		s.revision++
	}
	s.userMutated = true
	snap := s.saveSyncLocked()
	s.mu.Unlock()

	s.persistSync(snap)
	return true
}

// Portal credential operations

func (s *Store) SetPortalCredentials(username, password string) {
	s.mu.Lock()
	s.credentials = PortalCredentials{
		Username: strings.TrimSpace(username),
		Password: password,
	}
	if s.revision == 0 {
		s.revision = 1
	} else {
		s.revision++
	}
	snap := s.saveSyncLocked()
	s.mu.Unlock()

	s.persistSync(snap)
}

func (s *Store) ClearPortalCredentials() {
	s.mu.Lock()
	s.credentials = PortalCredentials{}
	s.revision++
	snap := s.saveSyncLocked()
	s.mu.Unlock()

	s.persistSync(snap)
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
	changed := s.status.IsRunning != running
	s.status.IsRunning = running
	if !changed {
		s.mu.Unlock()
		return
	}
	s.revision++
	snap := s.saveSyncLocked()
	s.mu.Unlock()

	s.persistSync(snap)
}
