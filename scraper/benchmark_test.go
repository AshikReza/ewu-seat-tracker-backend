package scraper

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
)

func sampleCoursePayload(count int) []byte {
	items := make([]map[string]any, count)
	for i := range count {
		var sec any = fmt.Sprintf("%d", (i%12)+1)
		if i%3 == 0 {
			sec = (i % 12) + 1
		}
		items[i] = map[string]any{
			"CourseCode":                  fmt.Sprintf("CSE%03d", 100+(i%50)),
			"CourseName":                  "Data Structures and Algorithms",
			"SectionName":                 sec,
			"TimeSlotName":                "ST 10:10 AM - 11:40 AM",
			"RoomCode":                    "AB3-502",
			"DedicateDepartmentName":      "CSE",
			"SeatCapacity":                40,
			"SeatTaken":                   35,
			"ShortName":                   "TBA",
			"SemesterName":                "Summer-2026",
			"AcademicDepartmentName":      "Computer Science and Engineering",
			"AcademicDepartmentShortName": "CSE",
			"RoutineId":                   1000 + i,
			"SectionId":                   2000 + i,
			"SemesterId":                  140,
			"AcademicDepartmentId":        1,
		}
	}
	b, _ := json.Marshal(items)
	return b
}

func TestUnmarshalCoursesHandlesStringAndNumericSections(t *testing.T) {
	payload := sampleCoursePayload(6)
	courses, err := UnmarshalCourses(payload)
	if err != nil {
		t.Fatalf("UnmarshalCourses failed: %v", err)
	}
	if len(courses) != 6 {
		t.Fatalf("got %d courses, want 6", len(courses))
	}
	if courses[0].SectionName != "1" || courses[1].SectionName != "2" {
		t.Fatalf("unexpected section names: %q, %q", courses[0].SectionName, courses[1].SectionName)
	}
	if courses[0].SeatsAvailable != 5 {
		t.Fatalf("got SeatsAvailable=%d, want 5", courses[0].SeatsAvailable)
	}
}

func TestClientCachesAndCoalescesRequests(t *testing.T) {
	var loginHits atomic.Int32
	var deptHits atomic.Int32
	var courseHits atomic.Int32
	coursesJSON := sampleCoursePayload(20)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(`<input name="FirstNo" value="3" /><input name="SecondNo" value="4" />`))
				return
			}
			loginHits.Add(1)
			http.Redirect(w, r, "/Home/Dashboard", http.StatusFound)
		case "/Home/Dashboard":
			w.WriteHeader(http.StatusOK)
		case "/api/utility/GetAllAcademicDepartments":
			deptHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"AcademicDepartmentId":1,"AcademicDepartmentName":"CSE","AcademicDepartmentShortName":"CSE"}]`))
		case "/api/utility/GetAllOfferedCoursesBySemAndDept":
			courseHits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(coursesJSON)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := NewClientWithBaseURL(srv.URL)
	client.SetCredentialsProvider(func() (string, string) { return "test-user", "test-pass" })

	// Run 10 concurrent GetDepartments calls -> should coalesce into 1 login + 1 dept fetch
	var wg sync.WaitGroup
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			depts, err := client.GetDepartments()
			if err != nil || len(depts) != 1 {
				t.Errorf("GetDepartments failed: %v, len=%d", err, len(depts))
			}
		}()
	}
	wg.Wait()

	if loginHits.Load() != 1 {
		t.Fatalf("got %d logins, want 1", loginHits.Load())
	}
	if deptHits.Load() != 1 {
		t.Fatalf("got %d dept fetches, want 1", deptHits.Load())
	}

	// Next GetAllCoursesForSemester call populates cache; second call must hit cache (0 extra HTTP calls)
	depts, _ := client.GetDepartments()
	c1, err := client.GetAllCoursesForSemester(140, depts)
	if err != nil || len(c1) != 20 {
		t.Fatalf("first GetAllCoursesForSemester failed: %v, len=%d", err, len(c1))
	}
	c2, err := client.GetAllCoursesForSemester(140, depts)
	if err != nil || len(c2) != 20 {
		t.Fatalf("second GetAllCoursesForSemester failed: %v, len=%d", err, len(c2))
	}
	if courseHits.Load() != 1 {
		t.Fatalf("expected 1 upstream course fetch due to cache, got %d", courseHits.Load())
	}
}

func BenchmarkUnmarshalCourses(b *testing.B) {
	payload := sampleCoursePayload(600)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		courses, err := UnmarshalCourses(payload)
		if err != nil || len(courses) != 600 {
			b.Fatal(err)
		}
	}
}

func BenchmarkCachedGetAllCourses(b *testing.B) {
	coursesJSON := sampleCoursePayload(600)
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
			_, _ = w.Write([]byte(`[{"AcademicDepartmentId":1,"AcademicDepartmentName":"CSE","AcademicDepartmentShortName":"CSE"}]`))
		case "/api/utility/GetAllOfferedCoursesBySemAndDept":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(coursesJSON)
		}
	}))
	defer srv.Close()

	client := NewClientWithBaseURL(srv.URL)
	client.SetCredentialsProvider(func() (string, string) { return "test-user", "test-pass" })
	depts, err := client.GetDepartments()
	if err != nil {
		b.Fatal(err)
	}
	if _, err := client.GetAllCoursesForSemester(140, depts); err != nil {
		b.Fatal(err)
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := client.GetAllCoursesForSemester(140, depts); err != nil {
			b.Fatal(err)
		}
	}
}
