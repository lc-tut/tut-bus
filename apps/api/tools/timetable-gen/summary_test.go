package main

import (
	"context"
	"strings"
	"testing"
)

func TestSummaryTable(t *testing.T) {
	extracted, err := ExtractGeo(context.Background(), "testdata/abm00007093.pdf")
	if err != nil {
		t.Fatal(err)
	}
	services, err := Map(extracted, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := summaryTable(services)
	for _, want := range []string{
		"| 2027-01-05(火)〜2027-01-18(月) | 平日 | 八王子駅 → 大学（八王子駅方面） | 7:30 | 21:31 | 80 | 4 |  |\n",
		"| 2027-01-05(火)〜2027-01-18(月) | 土曜 | 八王子みなみ野駅 → 大学（みなみ野駅方面） | 8:16 | 19:14 | 15 | 0 |  |\n",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing row %q in:\n%s", want, got)
		}
	}
	if rows := strings.Count(got, "\n") - 2; rows != len(services) {
		t.Errorf("got %d rows, want %d", rows, len(services))
	}

	if got := summaryTable(nil); !strings.Contains(got, "アーカイブのみ") {
		t.Errorf("empty summary = %q", got)
	}
}
