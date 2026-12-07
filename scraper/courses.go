package scraper

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	deptSemCacheTTL       = 30 * time.Minute
	coursesCacheTTL       = 15 * time.Second
	deptFetchConcurrency  = 8
	maxPortalResponseSize = 16 << 20 // 16 MiB safety cap
)

// Department represents an EWU academic department.
type Department struct {
	AcademicDepartmentId        int    `json:"AcademicDepartmentId"`
	AcademicDepartmentName      string `json:"AcademicDepartmentName"`
	AcademicDepartmentShortName string `json:"AcademicDepartmentShortName"`
}

// Semester represents an academic semester.
type Semester struct {
	SemesterId   int    `json:"SemesterId"`
	SemesterName string `json:"SemesterName"`
}

// Course represents a single offered course section.
type Course struct {
	CourseCode                  string `json:"CourseCode"`
	CourseName                  string `json:"CourseName"`
	SectionName                 string `json:"SectionName"`
	TimeSlotName                string `json:"TimeSlotName"`
	RoomCode                    string `json:"RoomCode"`
	DedicateDepartmentName      string `json:"DedicateDepartmentName"`
	SeatCapacity                int    `json:"SeatCapacity"`
	SeatTaken                   int    `json:"SeatTaken"`
	ShortName                   string `json:"ShortName"` // Faculty short name
	SemesterName                string `json:"SemesterName"`
	AcademicDepartmentName      string `json:"AcademicDepartmentName"`
	AcademicDepartmentShortName string `json:"AcademicDepartmentShortName"`
	RoutineId                   int    `json:"RoutineId"`
	SectionId                   int    `json:"SectionId"`
	SemesterId                  int    `json:"SemesterId"`
	AcademicDepartmentId        int    `json:"AcademicDepartmentId"`
	SeatsAvailable              int    `json:"-"` // computed: SeatCapacity - SeatTaken
}

type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || bytes.Equal(b, []byte("null")) {
		*f = ""
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*f = flexString(strings.TrimSpace(s))
		return nil
	}
	*f = flexString(b)
	return nil
}

// courseWire mirrors Course with flexString for SectionName so encoding/json decodes arrays in a single fast pass.
type courseWire struct {
	CourseCode                  string     `json:"CourseCode"`
	CourseName                  string     `json:"CourseName"`
	SectionName                 flexString `json:"SectionName"`
	TimeSlotName                string     `json:"TimeSlotName"`
	RoomCode                    string     `json:"RoomCode"`
	DedicateDepartmentName      string     `json:"DedicateDepartmentName"`
	SeatCapacity                int        `json:"SeatCapacity"`
	SeatTaken                   int        `json:"SeatTaken"`
	ShortName                   string     `json:"ShortName"`
	SemesterName                string     `json:"SemesterName"`
	AcademicDepartmentName      string     `json:"AcademicDepartmentName"`
	AcademicDepartmentShortName string     `json:"AcademicDepartmentShortName"`
	RoutineId                   int        `json:"RoutineId"`
	SectionId                   int        `json:"SectionId"`
	SemesterId                  int        `json:"SemesterId"`
	AcademicDepartmentId        int        `json:"AcademicDepartmentId"`
}

// UnmarshalCourses decodes portal course JSON without reflection boxing on SectionName.
func UnmarshalCourses(data []byte) ([]Course, error) {
	var wires []courseWire
	if err := json.Unmarshal(data, &wires); err != nil {
		return nil, err
	}
	courses := make([]Course, len(wires))
	for i := range wires {
		w := &wires[i]
		avail := w.SeatCapacity - w.SeatTaken
		if avail < 0 {
			avail = 0
		}
		courses[i] = Course{
			CourseCode:                  w.CourseCode,
			CourseName:                  w.CourseName,
			SectionName:                 string(w.SectionName),
			TimeSlotName:                w.TimeSlotName,
			RoomCode:                    w.RoomCode,
			DedicateDepartmentName:      w.DedicateDepartmentName,
			SeatCapacity:                w.SeatCapacity,
			SeatTaken:                   w.SeatTaken,
			ShortName:                   w.ShortName,
			SemesterName:                w.SemesterName,
			AcademicDepartmentName:      w.AcademicDepartmentName,
			AcademicDepartmentShortName: w.AcademicDepartmentShortName,
			RoutineId:                   w.RoutineId,
			SectionId:                   w.SectionId,
			SemesterId:                  w.SemesterId,
			AcademicDepartmentId:        w.AcademicDepartmentId,
			SeatsAvailable:              avail,
		}
	}
	return courses, nil
}

// UnmarshalJSON handles dynamic typing for fields like SectionName when Course is unmarshaled directly.
func (c *Course) UnmarshalJSON(b []byte) error {
	type Alias Course
	aux := struct {
		SectionName flexString `json:"SectionName"`
		*Alias
	}{
		Alias: (*Alias)(c),
	}
	if err := json.Unmarshal(b, &aux); err != nil {
		return err
	}
	c.SectionName = string(aux.SectionName)
	return nil
}

// GetDepartments fetches all academic departments (cached with singleflight coalescing).
func (c *Client) GetDepartments() ([]Department, error) {
	now := time.Now()
	c.cacheMu.RLock()
	if c.deptCache.value != nil && now.Before(c.deptCache.expiresAt) {
		out := make([]Department, len(c.deptCache.value))
		copy(out, c.deptCache.value)
		c.cacheMu.RUnlock()
		return out, nil
	}
	c.cacheMu.RUnlock()

	c.flightMu.Lock()
	if call := c.deptFlight; call != nil {
		c.flightMu.Unlock()
		call.wg.Wait()
		if call.err != nil {
			return nil, call.err
		}
		out := make([]Department, len(call.val))
		copy(out, call.val)
		return out, nil
	}
	call := &flightCall[[]Department]{}
	call.wg.Add(1)
	c.deptFlight = call
	c.flightMu.Unlock()

	defer func() {
		call.wg.Done()
		c.flightMu.Lock()
		c.deptFlight = nil
		c.flightMu.Unlock()
	}()

	if err := c.EnsureLoggedIn(); err != nil {
		call.err = err
		return nil, err
	}
	data, err := c.getJSON("/api/utility/GetAllAcademicDepartments")
	if err != nil {
		call.err = err
		return nil, err
	}
	var depts []Department
	if err := json.Unmarshal(data, &depts); err != nil {
		call.err = fmt.Errorf("failed to parse departments: %w", err)
		return nil, call.err
	}

	c.cacheMu.Lock()
	c.deptCache = cacheEntry[[]Department]{value: depts, expiresAt: time.Now().Add(deptSemCacheTTL)}
	c.cacheMu.Unlock()

	call.val = depts
	out := make([]Department, len(depts))
	copy(out, depts)
	return out, nil
}

// GetSemesters fetches all available semesters (cached with singleflight coalescing).
func (c *Client) GetSemesters() ([]Semester, error) {
	now := time.Now()
	c.cacheMu.RLock()
	if c.semCache.value != nil && now.Before(c.semCache.expiresAt) {
		out := make([]Semester, len(c.semCache.value))
		copy(out, c.semCache.value)
		c.cacheMu.RUnlock()
		return out, nil
	}
	c.cacheMu.RUnlock()

	c.flightMu.Lock()
	if call := c.semFlight; call != nil {
		c.flightMu.Unlock()
		call.wg.Wait()
		if call.err != nil {
			return nil, call.err
		}
		out := make([]Semester, len(call.val))
		copy(out, call.val)
		return out, nil
	}
	call := &flightCall[[]Semester]{}
	call.wg.Add(1)
	c.semFlight = call
	c.flightMu.Unlock()

	defer func() {
		call.wg.Done()
		c.flightMu.Lock()
		c.semFlight = nil
		c.flightMu.Unlock()
	}()

	if err := c.EnsureLoggedIn(); err != nil {
		call.err = err
		return nil, err
	}
	data, err := c.getJSON("/api/utility/GetSemesterForDropDown")
	if err != nil {
		call.err = err
		return nil, err
	}
	var sems []Semester
	if err := json.Unmarshal(data, &sems); err != nil {
		call.err = fmt.Errorf("failed to parse semesters: %w", err)
		return nil, call.err
	}

	c.cacheMu.Lock()
	c.semCache = cacheEntry[[]Semester]{value: sems, expiresAt: time.Now().Add(deptSemCacheTTL)}
	c.cacheMu.Unlock()

	call.val = sems
	out := make([]Semester, len(sems))
	copy(out, sems)
	return out, nil
}

func deptCourseKey(deptID, semesterID int) string {
	return strconv.Itoa(semesterID) + "_" + strconv.Itoa(deptID)
}

// GetOfferedCourses fetches offered courses for a department and semester (15s TTL + singleflight).
func (c *Client) GetOfferedCourses(deptID, semesterID int) ([]Course, error) {
	key := deptCourseKey(deptID, semesterID)
	now := time.Now()
	c.cacheMu.RLock()
	if entry, ok := c.deptCourse[key]; ok && now.Before(entry.expiresAt) {
		out := make([]Course, len(entry.value))
		copy(out, entry.value)
		c.cacheMu.RUnlock()
		return out, nil
	}
	c.cacheMu.RUnlock()

	c.flightMu.Lock()
	if call, ok := c.offeredFlight[key]; ok {
		c.flightMu.Unlock()
		call.wg.Wait()
		if call.err != nil {
			return nil, call.err
		}
		out := make([]Course, len(call.val))
		copy(out, call.val)
		return out, nil
	}
	call := &flightCall[[]Course]{}
	call.wg.Add(1)
	c.offeredFlight[key] = call
	c.flightMu.Unlock()

	defer func() {
		call.wg.Done()
		c.flightMu.Lock()
		delete(c.offeredFlight, key)
		c.flightMu.Unlock()
	}()

	courses, err := c.fetchOfferedCoursesUncached(deptID, semesterID)
	if err != nil {
		call.err = err
		return nil, err
	}

	c.cacheMu.Lock()
	c.deptCourse[key] = cacheEntry[[]Course]{value: courses, expiresAt: time.Now().Add(coursesCacheTTL)}
	c.cacheMu.Unlock()

	call.val = courses
	out := make([]Course, len(courses))
	copy(out, courses)
	return out, nil
}

func (c *Client) fetchOfferedCoursesUncached(deptID, semesterID int) ([]Course, error) {
	if err := c.EnsureLoggedIn(); err != nil {
		return nil, err
	}

	path := fmt.Sprintf("/api/utility/GetAllOfferedCoursesBySemAndDept?deptid=%d&semesterid=%d", deptID, semesterID)
	data, err := c.getJSONWithRetry(path)
	if err != nil {
		return nil, err
	}

	courses, err := UnmarshalCourses(data)
	if err != nil {
		return nil, fmt.Errorf("failed to parse courses for dept %d, sem %d: %w", deptID, semesterID, err)
	}
	return courses, nil
}

// GetAllCoursesForSemester returns all courses across departments for a semester (15s TTL + singleflight).
func (c *Client) GetAllCoursesForSemester(semesterID int, depts []Department) ([]Course, error) {
	now := time.Now()
	c.cacheMu.RLock()
	if entry, ok := c.semCourses[semesterID]; ok && now.Before(entry.expiresAt) {
		out := make([]Course, len(entry.value))
		copy(out, entry.value)
		c.cacheMu.RUnlock()
		return out, nil
	}
	c.cacheMu.RUnlock()

	c.flightMu.Lock()
	if call, ok := c.allSemFlight[semesterID]; ok {
		c.flightMu.Unlock()
		call.wg.Wait()
		if call.err != nil {
			return nil, call.err
		}
		out := make([]Course, len(call.val))
		copy(out, call.val)
		return out, nil
	}
	call := &flightCall[[]Course]{}
	call.wg.Add(1)
	c.allSemFlight[semesterID] = call
	c.flightMu.Unlock()

	defer func() {
		call.wg.Done()
		c.flightMu.Lock()
		delete(c.allSemFlight, semesterID)
		c.flightMu.Unlock()
	}()

	all, err := c.fetchAllCoursesForSemesterUncached(semesterID, depts)
	if err != nil {
		call.err = err
		return nil, err
	}
	call.val = all
	out := make([]Course, len(all))
	copy(out, all)
	return out, nil
}

// GetAllCoursesForSemesterFresh bypasses the 15s cache to read live seats for the monitor,
// and updates both per-dept and full-semester caches so subsequent UI reads are sub-millisecond.
func (c *Client) GetAllCoursesForSemesterFresh(semesterID int, depts []Department) ([]Course, error) {
	return c.fetchAllCoursesForSemesterUncached(semesterID, depts)
}

func (c *Client) fetchAllCoursesForSemesterUncached(semesterID int, depts []Department) ([]Course, error) {
	if err := c.EnsureLoggedIn(); err != nil {
		return nil, err
	}

	type result struct {
		deptID  int
		courses []Course
		err     error
	}

	results := make([]result, len(depts))
	var wg sync.WaitGroup
	sem := make(chan struct{}, deptFetchConcurrency)

	for i, dept := range depts {
		wg.Add(1)
		go func(idx int, d Department) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			courses, err := c.fetchOfferedCoursesUncached(d.AcademicDepartmentId, semesterID)
			results[idx] = result{deptID: d.AcademicDepartmentId, courses: courses, err: err}
		}(i, dept)
	}
	wg.Wait()

	total := 0
	for i := range results {
		if results[i].err == nil {
			total += len(results[i].courses)
		}
	}

	all := make([]Course, 0, total)
	expiry := time.Now().Add(coursesCacheTTL)

	c.cacheMu.Lock()
	for i := range results {
		if results[i].err != nil {
			continue
		}
		all = append(all, results[i].courses...)
		c.deptCourse[deptCourseKey(results[i].deptID, semesterID)] = cacheEntry[[]Course]{
			value:     results[i].courses,
			expiresAt: expiry,
		}
	}
	c.semCourses[semesterID] = cacheEntry[[]Course]{
		value:     all,
		expiresAt: expiry,
	}
	c.cacheMu.Unlock()

	return all, nil
}

// FindCourseSection searches ALL departments for a specific course+section combo.
func (c *Client) FindCourseSection(semesterID int, courseCode, sectionName string, depts []Department) (*Course, error) {
	courseCode = strings.ToUpper(strings.TrimSpace(courseCode))
	sectionName = strings.TrimSpace(sectionName)

	all, err := c.GetAllCoursesForSemester(semesterID, depts)
	if err != nil {
		return nil, err
	}

	for i := range all {
		if strings.EqualFold(all[i].CourseCode, courseCode) && all[i].SectionName == sectionName {
			found := all[i]
			return &found, nil
		}
	}
	return nil, fmt.Errorf("course %s section %s not found in semester %d", courseCode, sectionName, semesterID)
}

// getJSON performs a GET request and returns the raw JSON body.
func (c *Client) getJSON(path string) ([]byte, error) {
	return c.getJSONWithRetry(path)
}

func (c *Client) getJSONWithRetry(path string) ([]byte, error) {
	for attempt := 0; attempt < 2; attempt++ {
		seenGen, err := c.ensureLoggedInGen()
		if err != nil {
			return nil, err
		}

		req, err := http.NewRequest("GET", c.baseURL+path, nil)
		if err != nil {
			return nil, err
		}

		resp, err := c.doRequest(req)
		if err != nil {
			return nil, err
		}

		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxPortalResponseSize))
		resp.Body.Close()
		if readErr != nil {
			return nil, readErr
		}

		finalPath := ""
		if resp.Request != nil && resp.Request.URL != nil {
			finalPath = resp.Request.URL.Path
		}
		isLoginRedirect := finalPath == "/" || strings.EqualFold(finalPath, "/Account/Login")
		isHTML := strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "text/html")

		if resp.StatusCode == 401 || isLoginRedirect || isHTML || bytes.Contains(body, []byte(`"Unauthorized"`)) {
			if attempt == 0 {
				if loginErr := c.reloginIfStale(seenGen); loginErr != nil {
					return nil, loginErr
				}
				continue
			}
			return nil, fmt.Errorf("unauthorized or expired portal session for path: %s", path)
		}

		return body, nil
	}
	return nil, fmt.Errorf("failed after retry for path: %s", path)
}
