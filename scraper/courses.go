package scraper

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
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
	CourseCode                  string  `json:"CourseCode"`
	CourseName                  string  `json:"CourseName"`
	SectionName                 string  `json:"SectionName"`
	TimeSlotName                string  `json:"TimeSlotName"`
	RoomCode                    string  `json:"RoomCode"`
	DedicateDepartmentName      string  `json:"DedicateDepartmentName"`
	SeatCapacity                int     `json:"SeatCapacity"`
	SeatTaken                   int     `json:"SeatTaken"`
	ShortName                   string  `json:"ShortName"` // Faculty short name
	SemesterName                string  `json:"SemesterName"`
	AcademicDepartmentName      string  `json:"AcademicDepartmentName"`
	AcademicDepartmentShortName string  `json:"AcademicDepartmentShortName"`
	RoutineId                   int     `json:"RoutineId"`
	SectionId                   int     `json:"SectionId"`
	SemesterId                  int     `json:"SemesterId"`
	AcademicDepartmentId        int     `json:"AcademicDepartmentId"`
	SeatsAvailable              int     `json:"-"` // computed: SeatCapacity - SeatTaken
}

// UnmarshalJSON handles dynamic typing for fields like SectionName which can be string or int.
func (c *Course) UnmarshalJSON(b []byte) error {
	type Alias Course
	aux := &struct {
		SectionName interface{} `json:"SectionName"`
		*Alias
	}{
		Alias: (*Alias)(c),
	}
	if err := json.Unmarshal(b, &aux); err != nil {
		return err
	}
	if aux.SectionName != nil {
		switch v := aux.SectionName.(type) {
		case string:
			c.SectionName = strings.TrimSpace(v)
		case float64:
			c.SectionName = fmt.Sprintf("%g", v)
		default:
			c.SectionName = strings.TrimSpace(fmt.Sprintf("%v", v))
		}
	}
	return nil
}

// GetDepartments fetches all academic departments.
func (c *Client) GetDepartments() ([]Department, error) {
	if err := c.EnsureLoggedIn(); err != nil {
		return nil, err
	}

	data, err := c.getJSON("/api/utility/GetAllAcademicDepartments")
	if err != nil {
		return nil, err
	}

	var depts []Department
	if err := json.Unmarshal(data, &depts); err != nil {
		return nil, fmt.Errorf("failed to parse departments: %w", err)
	}
	return depts, nil
}

// GetSemesters fetches all available semesters.
func (c *Client) GetSemesters() ([]Semester, error) {
	if err := c.EnsureLoggedIn(); err != nil {
		return nil, err
	}

	data, err := c.getJSON("/api/utility/GetSemesterForDropDown")
	if err != nil {
		return nil, err
	}

	var sems []Semester
	if err := json.Unmarshal(data, &sems); err != nil {
		return nil, fmt.Errorf("failed to parse semesters: %w", err)
	}
	return sems, nil
}

// GetOfferedCourses fetches all offered courses for a given department and semester.
func (c *Client) GetOfferedCourses(deptID, semesterID int) ([]Course, error) {
	if err := c.EnsureLoggedIn(); err != nil {
		return nil, err
	}

	path := fmt.Sprintf("/api/utility/GetAllOfferedCoursesBySemAndDept?deptid=%d&semesterid=%d", deptID, semesterID)
	data, err := c.getJSONWithRetry(path)
	if err != nil {
		return nil, err
	}

	var courses []Course
	if err := json.Unmarshal(data, &courses); err != nil {
		return nil, fmt.Errorf("failed to parse courses for dept %d, sem %d: %w", deptID, semesterID, err)
	}

	// Compute seats available
	for i := range courses {
		courses[i].SeatsAvailable = courses[i].SeatCapacity - courses[i].SeatTaken
	}

	return courses, nil
}

// GetAllCoursesForSemester fetches all courses across ALL departments for a semester in parallel.
func (c *Client) GetAllCoursesForSemester(semesterID int, depts []Department) ([]Course, error) {
	type result struct {
		courses []Course
		err     error
	}

	results := make(chan result, len(depts))
	var wg sync.WaitGroup

	// Semaphore to avoid hammering the server (max 5 concurrent requests)
	sem := make(chan struct{}, 5)

	for _, dept := range depts {
		wg.Add(1)
		go func(d Department) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			courses, err := c.GetOfferedCourses(d.AcademicDepartmentId, semesterID)
			results <- result{courses, err}
		}(dept)
	}

	go func() {
		wg.Wait()
		close(results)
	}()

	var all []Course
	for r := range results {
		if r.err != nil {
			// Log but continue — some depts may have no courses
			continue
		}
		all = append(all, r.courses...)
	}
	return all, nil
}

// FindCourseSection searches ALL departments for a specific course+section combo.
// This is the core logic: user only inputs course code + section, we find it anywhere.
func (c *Client) FindCourseSection(semesterID int, courseCode, sectionName string, depts []Department) (*Course, error) {
	courseCode = strings.ToUpper(strings.TrimSpace(courseCode))
	sectionName = strings.TrimSpace(sectionName)

	all, err := c.GetAllCoursesForSemester(semesterID, depts)
	if err != nil {
		return nil, err
	}

	for _, course := range all {
		if strings.ToUpper(course.CourseCode) == courseCode && course.SectionName == sectionName {
			c := course
			return &c, nil
		}
	}
	return nil, fmt.Errorf("course %s section %s not found in semester %d", courseCode, sectionName, semesterID)
}

// getJSON performs a GET request and returns the raw JSON body.
// Auto re-logs in on 401/unauthorized.
func (c *Client) getJSON(path string) ([]byte, error) {
	return c.getJSONWithRetry(path)
}

func (c *Client) getJSONWithRetry(path string) ([]byte, error) {
	for attempt := 0; attempt < 2; attempt++ {
		req, err := http.NewRequest("GET", portalBase+path, nil)
		if err != nil {
			return nil, err
		}

		resp, err := c.doRequest(req)
		if err != nil {
			return nil, err
		}

		body, readErr := io.ReadAll(resp.Body)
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

		// Check for expired/unauthorized session
		if resp.StatusCode == 401 || isLoginRedirect || isHTML || strings.Contains(string(body), `"Unauthorized"`) {
			if attempt == 0 {
				if loginErr := c.Relogin(); loginErr != nil {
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
