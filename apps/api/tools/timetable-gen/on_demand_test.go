package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"reflect"
	"testing"
)

// A brace next to ordinary rows adds shuttles without replacing the times.
func TestExtractGeo_OnDemandShuttles(t *testing.T) {
	cases := []struct {
		pdf  string
		want map[string][]string // service ID -> "start-end min-max"
	}{
		{"testdata/abm00007103.pdf", map[string][]string{
			"school-to-minamino-weekday-20270119": {"8:09-8:42 3-5", "16:39-17:02 5-10"},
			"minamino-to-school-weekday-20270119": {"8:16-8:49 3-5", "16:46-17:09 5-10"},
			"school-to-hachioji-weekday-20270119": {"7:58-8:18 3-5", "16:50-17:10 5-10"},
			"hachioji-to-school-weekday-20270119": {"8:10-8:30 3-5", "17:01-17:21 5-10"},
		}},
		{"testdata/260727.pdf", map[string][]string{
			"school-to-minamino-weekday-20260727": {"8:09-8:42 5-10", "16:39-17:01 5-10"},
			"minamino-to-school-weekday-20260727": {"8:16-8:49 5-10", "16:46-17:09 5-10"},
			"school-to-hachioji-weekday-20260727": {"7:58-8:28 5-10", "16:50-17:10 5-10"},
			"hachioji-to-school-weekday-20260727": {"8:10-8:40 5-10", "17:02-17:22 5-10"},
		}},
		// Braces around "～" rows are shuttles that replace the times.
		{"testdata/abm00007099.pdf", map[string][]string{}},
		{"testdata/260927.pdf", map[string][]string{}},
	}
	for _, tc := range cases {
		t.Run(tc.pdf, func(t *testing.T) {
			t.Parallel()
			extracted, err := extractWithMode(context.Background(), tc.pdf)
			if err != nil {
				t.Fatal(err)
			}
			services, err := Map(extracted, nil)
			if err != nil {
				t.Fatal(err)
			}
			got := map[string][]string{}
			for _, svc := range services {
				if errs := Validate(svc); len(errs) > 0 {
					t.Errorf("Validate(%s): %v", svc.ID, errs)
				}
				for _, seg := range svc.Segments {
					if !seg.OnDemand {
						continue
					}
					if seg.Note != "状況により" || seg.Interval == nil {
						t.Errorf("%s: note %q, interval %v", svc.ID, seg.Note, seg.Interval)
						continue
					}
					got[svc.ID] = append(got[svc.ID], fmt.Sprintf("%s-%s %d-%d",
						seg.StartTime, seg.EndTime, seg.Interval.Min, seg.Interval.Max))
				}
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got  %v\nwant %v", got, tc.want)
			}
		})
	}
}

// Shuttle notes that cannot be turned into data must reach the reviewer, and
// PDFs whose notes were all used must stay silent.
func TestGeoExtract_NoticesUnusedShuttleNotes(t *testing.T) {
	for pdf, want := range map[string]int{
		"testdata/260803.pdf":      2, // "8/3は状況により": valid on one of the dates only
		"testdata/260727.pdf":      0,
		"testdata/260927.pdf":      0,
		"testdata/260928.pdf":      0,
		"testdata/abm00007091.pdf": 0,
		"testdata/abm00007093.pdf": 0,
		"testdata/abm00007099.pdf": 0,
		"testdata/abm00007103.pdf": 0,
	} {
		t.Run(pdf, func(t *testing.T) {
			t.Parallel()
			stdout, err := exec.Command("python3", geoExtractScript, pdf).Output()
			if err != nil {
				t.Fatal(err)
			}
			var out geoOutput
			if err := json.Unmarshal(stdout, &out); err != nil {
				t.Fatal(err)
			}
			if len(out.Notices) != want {
				t.Errorf("got %d notices, want %d: %v", len(out.Notices), want, out.Notices)
			}
		})
	}
}
