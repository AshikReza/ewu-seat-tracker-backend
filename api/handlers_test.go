package api

import (
	"testing"

	"ewu-portal/backend/scraper"
	"ewu-portal/backend/store"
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
