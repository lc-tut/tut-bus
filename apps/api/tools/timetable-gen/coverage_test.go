package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func day(t *testing.T, s string) time.Time {
	t.Helper()
	d, err := time.Parse("2006-01-02", s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// timetableServer serves buses for each group up to and including its last day,
// skipping Sundays the way the real API does.
func timetableServer(t *testing.T, last map[string]string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		group := strings.Split(r.URL.Path, "/")[4]
		date := r.URL.Query().Get("date")
		segments := ""
		if date <= last[group] && day(t, date).Weekday() != time.Sunday {
			segments = `{"segmentType":"fixed","times":[{"departure":"7:30","arrival":"7:48"}]}`
		}
		_, _ = fmt.Fprintf(w, `{"segments":[%s]}`, segments)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestCoverage(t *testing.T) {
	cases := []struct {
		name       string
		today      string
		last       map[string]string
		wantNotify bool
		wantText   string
	}{
		{"plenty left", "2026-12-14", map[string]string{"1": "2027-02-18", "2": "2027-02-18"}, false, "14日以上先まで"},
		{"running out, Monday", "2026-12-14", map[string]string{"1": "2026-12-21", "2": "2027-02-18"}, true, "2026-12-21(月) が最後です（あと7日）"},
		{"running out, already told this week", "2026-12-15", map[string]string{"1": "2026-12-21", "2": "2026-12-21"}, false, "あと6日"},
		{"urgent on any day", "2026-12-18", map[string]string{"1": "2026-12-21", "2": "2026-12-21"}, true, "あと3日"},
		{"already empty", "2026-12-23", map[string]string{"1": "2026-12-21", "2": "2026-12-21"}, true, "便が1本もありません"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			today := day(t, tc.today)
			coverage, err := fetchCoverage(timetableServer(t, tc.last).URL, today)
			if err != nil {
				t.Fatal(err)
			}
			message, notify := reportCoverage(coverage, today)
			if notify != tc.wantNotify {
				t.Errorf("notify = %v, want %v\n%s", notify, tc.wantNotify, message)
			}
			if !strings.Contains(message, tc.wantText) {
				t.Errorf("message does not contain %q:\n%s", tc.wantText, message)
			}
		})
	}
}

// A broken API must not be reported as "no buses".
func TestCoverage_APIFailureIsAnError(t *testing.T) {
	coverageRetryDelay = 0
	for name, handler := range map[string]http.HandlerFunc{
		"server error":       func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) },
		"unexpected payload": func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"message":"oops"}`)) },
	} {
		t.Run(name, func(t *testing.T) {
			srv := httptest.NewServer(handler)
			defer srv.Close()
			if _, err := fetchCoverage(srv.URL, day(t, "2026-12-23")); err == nil {
				t.Error("expected an error")
			}
		})
	}
}
