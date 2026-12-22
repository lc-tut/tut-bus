package main

import (
	"context"
	"reflect"
	"testing"
)

// The PDFs published for winter 2026-27, right after the university moved its
// site. Each one broke a different date assumption.
func TestExtractGeo_WinterPeriods(t *testing.T) {
	day := func(d string) []ValidityPeriod { return []ValidityPeriod{{From: d, To: d}} }
	span := func(from, to string) []ValidityPeriod { return []ValidityPeriod{{From: from, To: to}} }

	cases := []struct {
		name string
		pdf  string
		want map[string][]ValidityPeriod // outbound service ID -> periods
	}{
		{
			name: "bare year, two dates on stacked lines across new year",
			pdf:  "testdata/abm00007091.pdf",
			want: map[string][]ValidityPeriod{
				"school-to-minamino-2026-12-22": day("2026-12-22"),
				"school-to-hachioji-2026-12-22": day("2026-12-22"),
				"school-to-minamino-2027-01-04": day("2027-01-04"),
				"school-to-hachioji-2027-01-04": day("2027-01-04"),
			},
		},
		{
			name: "suspension note is not part of the running period",
			pdf:  "testdata/abm00007092.pdf",
			want: map[string][]ValidityPeriod{
				"school-to-minamino-2026-12-23_2026-12-25": span("2026-12-23", "2026-12-25"),
				"school-to-hachioji-2026-12-23_2026-12-25": span("2026-12-23", "2026-12-25"),
			},
		},
		{
			name: "January belongs to the next calendar year of the fiscal year",
			pdf:  "testdata/abm00007093.pdf",
			want: map[string][]ValidityPeriod{
				"school-to-minamino-weekday-20270105":      span("2027-01-05", "2027-01-18"),
				"school-to-hachioji-weekday-20270105":      span("2027-01-05", "2027-01-18"),
				"school-to-gakuseikaikan-weekday-20270105": span("2027-01-05", "2027-01-18"),
				"school-to-minamino-saturday-20270105":     span("2027-01-05", "2027-01-18"),
				"school-to-hachioji-saturday-20270105":     span("2027-01-05", "2027-01-18"),
			},
		},
		{
			name: "calendar year written in the date itself",
			pdf:  "testdata/abm00007099.pdf",
			want: map[string][]ValidityPeriod{
				"school-to-minamino-2027-01-16": day("2027-01-16"),
				"school-to-minamino-2027-01-17": day("2027-01-17"),
			},
		},
		{
			name: "January to February in the fiscal year",
			pdf:  "testdata/abm00007103.pdf",
			want: map[string][]ValidityPeriod{
				"school-to-minamino-weekday-20270119":      span("2027-01-19", "2027-02-18"),
				"school-to-hachioji-weekday-20270119":      span("2027-01-19", "2027-02-18"),
				"school-to-gakuseikaikan-weekday-20270119": span("2027-01-19", "2027-02-18"),
				"school-to-minamino-saturday-20270119":     span("2027-01-19", "2027-02-18"),
				"school-to-hachioji-saturday-20270119":     span("2027-01-19", "2027-02-18"),
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			extracted, err := extractWithMode(context.Background(), tc.pdf)
			if err != nil {
				t.Fatal(err)
			}
			services, err := Map(extracted, nil)
			if err != nil {
				t.Fatal(err)
			}
			got := map[string][]ValidityPeriod{}
			for _, svc := range services {
				if errs := Validate(svc); len(errs) > 0 {
					t.Errorf("Validate(%s): %v", svc.ID, errs)
				}
				for _, seg := range svc.Segments {
					if seg.Condition.Type == "dayType" && seg.Condition.Value == "" {
						t.Errorf("%s: empty dayType never matches any day in the API", svc.ID)
					}
				}
				if svc.Direction == "outbound" {
					got[svc.ID] = svc.ValidityPeriods
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %v\nwant %v", got, tc.want)
			}
		})
	}
}

// Notes of neighbouring rows used to bleed into each other, which would turn
// "runs on demand" into a 10-minute interval.
func TestExtractGeo_ShuttleNotesStayOnTheirRow(t *testing.T) {
	extracted, err := ExtractGeo(context.Background(), "testdata/abm00007099.pdf")
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		{"10分間隔", "シャトル運行", "10分間隔", "シャトル運行", "シャトル運行", "15分間隔"},
		{"10分間隔", "シャトル運行", "10分間隔", "20分間隔", "20分間隔", "シャトル運行", "15分間隔"},
	}
	if len(extracted.Tables) != len(want) {
		t.Fatalf("got %d tables, want %d", len(extracted.Tables), len(want))
	}
	for i, table := range extracted.Tables {
		var got []string
		for _, row := range table.Segments[0].Rows {
			if isShuttleRow(row) {
				got = append(got, rowCol(row, shuttleNoteCol))
			}
		}
		if !reflect.DeepEqual(got, want[i]) {
			t.Errorf("table %d notes = %q, want %q", i, got, want[i])
		}
	}
	if min, max := parseInterval("10分間隔"); min != 10 || max != 10 {
		t.Errorf("parseInterval = %d,%d, want 10,10", min, max)
	}
}
