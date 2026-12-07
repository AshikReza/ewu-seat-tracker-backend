package monitor

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"ewu-portal/backend/scraper"
	"ewu-portal/backend/store"
)

func TestPollFetchesSemesterOnceForMultipleWatchedCourses(t *testing.T) {
	var deptCourseFetches atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(`<input name="FirstNo" value="1" /><input name="SecondNo" value="2" />`))
				return
			}
			http.Redirect(w, r, "/Home/Dashboard", http.StatusFound)
		case "/Home/Dashboard":
			w.WriteHeader(http.StatusOK)
		case "/api/utility/GetAllAcademicDepartments":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[
				{"AcademicDepartmentId":1,"AcademicDepartmentName":"CSE","AcademicDepartmentShortName":"CSE"},
				{"AcademicDepartmentId":2,"AcademicDepartmentName":"EEE","AcademicDepartmentShortName":"EEE"},
				{"AcademicDepartmentId":3,"AcademicDepartmentName":"MAT","AcademicDepartmentShortName":"MAT"}
			]`))
		case "/api/utility/GetAllOfferedCoursesBySemAndDept":
			deptCourseFetches.Add(1)
			dept := r.URL.Query().Get("deptid")
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(fmt.Sprintf(
				`[{"CourseCode":"CSE10%s","CourseName":"Course %s","SectionName":"1","SeatCapacity":40,"SeatTaken":40}]`,
				dept, dept,
			)))
		}
	}))
	defer srv.Close()

	prevGlobal := store.Global
	store.Global = store.NewMemoryStore()
	defer func() { store.Global = prevGlobal }()

	store.Global.UpdateSettings(store.Settings{SelectedSemesterID: 140, PollIntervalMinutes: 4})
	for i := 1; i <= 3; i++ {
		_, _ = store.Global.AddToWatchlist(fmt.Sprintf("CSE10%d", i), "1", 40, 40)
	}

	client := scraper.NewClientWithBaseURL(srv.URL)
	client.SetCredentialsProvider(func() (string, string) { return "test-user", "test-pass" })
	mon := New(client)
	mon.poll()

	// 3 departments * 1 scan = 3 requests total (NOT 3 watched * 3 depts = 9 requests!)
	if got := deptCourseFetches.Load(); got != 3 {
		t.Fatalf("got %d upstream dept requests for 3 watched courses across 3 depts, want 3", got)
	}
}
