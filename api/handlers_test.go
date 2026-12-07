package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ewu-portal/backend/scraper"
	"ewu-portal/backend/store"

	"github.com/gin-gonic/gin"
)

func TestFilterWatchlistCoursesMatchesCourseAndSection(t *testing.T) {
	courses := []scraper.Course{
		{CourseCode: "CSE101", SectionName: "1"},
		{CourseCode: "CSE101", SectionName: "2"},
		{CourseCode: "MAT101", SectionName: "1"},
	}
	watchlist := []store.WatchedCourse{
		{CourseCode: " cse101 ", SectionName: "1"},
	}

	got := filterWatchlistCourses(courses, watchlist)
	if len(got) != 1 {
		t.Fatalf("got %d courses, want 1", len(got))
	}
	if got[0].CourseCode != "CSE101" || got[0].SectionName != "1" {
		t.Fatalf("got course %s section %s, want CSE101 section 1", got[0].CourseCode, got[0].SectionName)
	}
}

func TestHealthAndCachedCoursesEndpoints(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(`<input name="FirstNo" value="2" /><input name="SecondNo" value="3" />`))
				return
			}
			http.Redirect(w, r, "/Home/Dashboard", http.StatusFound)
		case "/Home/Dashboard":
			w.WriteHeader(http.StatusOK)
		case "/api/utility/GetAllOfferedCoursesBySemAndDept":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"CourseCode":"CSE110","CourseName":"Programming","SectionName":9,"SeatCapacity":40,"SeatTaken":35}]`))
		}
	}))
	defer srv.Close()

	client := scraper.NewClientWithBaseURL(srv.URL)
	client.SetCredentialsProvider(func() (string, string) { return "test-user", "test-pass" })
	router := SetupRouter(client)

	wHealth := httptest.NewRecorder()
	router.ServeHTTP(wHealth, httptest.NewRequest(http.MethodGet, "/api/health", nil))
	if wHealth.Code != http.StatusOK {
		t.Fatalf("/api/health status=%d, want 200", wHealth.Code)
	}

	wCourses := httptest.NewRecorder()
	router.ServeHTTP(wCourses, httptest.NewRequest(http.MethodGet, "/api/courses?deptId=1&semesterId=140", nil))
	if wCourses.Code != http.StatusOK {
		t.Fatalf("/api/courses status=%d, want 200, body=%s", wCourses.Code, wCourses.Body.String())
	}

	var got []EnrichedCourse
	if err := json.Unmarshal(wCourses.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(got) != 1 || got[0].CourseCode != "CSE110" || got[0].SectionName != "9" || got[0].SeatsAvailable != 5 {
		t.Fatalf("unexpected course response: %+v", got)
	}
}

func TestPortalCredentialsLifecycleNeverExposesPassword(t *testing.T) {
	gin.SetMode(gin.ReleaseMode)
	prevWriter := gin.DefaultWriter
	gin.DefaultWriter = io.Discard
	defer func() { gin.DefaultWriter = prevWriter }()

	prevGlobal := store.Global
	store.Global = store.NewMemoryStore()
	defer func() { store.Global = prevGlobal }()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(`<input name="FirstNo" value="2" /><input name="SecondNo" value="5" />`))
				return
			}
			_ = r.ParseForm()
			if r.FormValue("Username") == "2025-3-60-062" && r.FormValue("Password") == "secret-pass" {
				http.Redirect(w, r, "/Home/Dashboard", http.StatusFound)
				return
			}
			http.Redirect(w, r, "/Account/Login", http.StatusFound)
		case "/Home/Dashboard", "/Account/Login":
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	client := scraper.NewClientWithBaseURL(srv.URL)
	client.SetCredentialsProvider(store.Global.GetPortalCredentials)
	router := SetupRouter(client)

	// 1. Initially missing credentials
	wInit := httptest.NewRecorder()
	router.ServeHTTP(wInit, httptest.NewRequest(http.MethodGet, "/api/settings", nil))
	if wInit.Code != http.StatusOK || strings.Contains(wInit.Body.String(), "secret-pass") {
		t.Fatalf("unexpected initial settings: code=%d body=%s", wInit.Code, wInit.Body.String())
	}

	// 2. Save valid credentials via PUT /api/credentials
	body := bytes.NewBufferString(`{"ewuUsername":"2025-3-60-062","ewuPassword":"secret-pass"}`)
	req := httptest.NewRequest(http.MethodPut, "/api/credentials", body)
	req.Header.Set("Content-Type", "application/json")
	wPut := httptest.NewRecorder()
	router.ServeHTTP(wPut, req)
	if wPut.Code != http.StatusOK {
		t.Fatalf("PUT /api/credentials status=%d, want 200, body=%s", wPut.Code, wPut.Body.String())
	}

	// 3. GET /api/settings reports hasPortalCredentials=true and ewuUsername, NEVER password
	wAfter := httptest.NewRecorder()
	router.ServeHTTP(wAfter, httptest.NewRequest(http.MethodGet, "/api/settings", nil))
	if strings.Contains(wAfter.Body.String(), "secret-pass") {
		t.Fatalf("GET /api/settings leaked password!")
	}
	var sr settingsResponse
	if err := json.Unmarshal(wAfter.Body.Bytes(), &sr); err != nil {
		t.Fatalf("decode settings: %v", err)
	}
	if !sr.HasPortalCredentials || sr.EWUUsername != "2025-3-60-062" {
		t.Fatalf("unexpected settings after save: %+v", sr)
	}

	// 4. DELETE /api/credentials clears credentials
	wDel := httptest.NewRecorder()
	router.ServeHTTP(wDel, httptest.NewRequest(http.MethodDelete, "/api/credentials", nil))
	if wDel.Code != http.StatusOK {
		t.Fatalf("DELETE /api/credentials status=%d, want 200", wDel.Code)
	}
	if store.Global.HasPortalCredentials() {
		t.Fatalf("expected credentials to be cleared")
	}
}

func BenchmarkEnrichAndMarshalCourses(b *testing.B) {
	st := store.NewMemoryStore()
	for i := range 10 {
		_, _ = st.AddToWatchlist(fmt.Sprintf("CSE%03d", 100+i), "1", 40, 35)
	}
	courses := make([]scraper.Course, 600)
	for i := range courses {
		courses[i] = scraper.Course{
			CourseCode:             fmt.Sprintf("CSE%03d", 100+(i%50)),
			CourseName:             "Data Structures",
			SectionName:            fmt.Sprintf("%d", (i%10)+1),
			TimeSlotName:           "ST 10:10 AM - 11:40 AM",
			RoomCode:               "AB3-502",
			DedicateDepartmentName: "CSE",
			SeatCapacity:           40,
			SeatTaken:              35,
			ShortName:              "TBA",
			SemesterName:           "Summer-2026",
			SemesterId:             140,
			AcademicDepartmentId:   1,
			AcademicDepartmentName: "CSE",
			RoutineId:              1000 + i,
		}
	}

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		enriched := enrichCourses(courses, st)
		if _, err := json.Marshal(enriched); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkCachedAPICoursesRoute(b *testing.B) {
	gin.SetMode(gin.ReleaseMode)
	prevWriter := gin.DefaultWriter
	gin.DefaultWriter = io.Discard
	defer func() { gin.DefaultWriter = prevWriter }()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			if r.Method == http.MethodGet {
				w.Header().Set("Content-Type", "text/html")
				_, _ = w.Write([]byte(`<input name="FirstNo" value="2" /><input name="SecondNo" value="3" />`))
				return
			}
			http.Redirect(w, r, "/Home/Dashboard", http.StatusFound)
		case "/Home/Dashboard":
			w.WriteHeader(http.StatusOK)
		case "/api/utility/GetAllOfferedCoursesBySemAndDept":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`[{"CourseCode":"CSE110","CourseName":"Programming","SectionName":9,"SeatCapacity":40,"SeatTaken":35}]`))
		}
	}))
	defer srv.Close()

	client := scraper.NewClientWithBaseURL(srv.URL)
	client.SetCredentialsProvider(func() (string, string) { return "test-user", "test-pass" })
	router := SetupRouter(client)

	// Warm the cache once
	wWarm := httptest.NewRecorder()
	router.ServeHTTP(wWarm, httptest.NewRequest(http.MethodGet, "/api/courses?deptId=1&semesterId=140", nil))
	if wWarm.Code != http.StatusOK {
		b.Fatal(wWarm.Code)
	}

	req := httptest.NewRequest(http.MethodGet, "/api/courses?deptId=1&semesterId=140", nil)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			b.Fatal(w.Code)
		}
	}
}
