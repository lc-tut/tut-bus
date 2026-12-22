package domain

import (
	"reflect"
	"testing"
	"time"
)

func TestServicesForDate(t *testing.T) {
	const school, minamino, hachioji, schoolHachioji = 5, 2, 1, 3
	service := func(id string, from, to int32, cond SegmentCondition) ServiceData {
		validity := ServiceValidityPeriod{From: "2027-01-05", To: "2027-01-18"}
		if cond.Type != ConditionTypeDayType {
			validity = ServiceValidityPeriod{From: "2027-01-16", To: "2027-01-16"}
		}
		return ServiceData{
			ID:              id,
			ValidityPeriods: []ServiceValidityPeriod{validity},
			From:            ServiceStopRef{StopID: from},
			To:              ServiceStopRef{StopID: to},
			ParsedSegments:  []interface{}{&FixedSegment{ServiceSegment: ServiceSegment{SegmentType: "fixed", Condition: cond}}},
		}
	}
	saturday := SegmentCondition{Type: ConditionTypeDayType, Value: "saturday"}
	period := SegmentCondition{Type: ConditionTypeSpecificPeriod, From: "2027-01-16", To: "2027-01-16"}
	date := SegmentCondition{Type: ConditionTypeSpecificDate, Value: "2027-01-16"}

	regular := []ServiceData{
		service("out-saturday", school, minamino, saturday),
		service("in-saturday", minamino, school, saturday),
		service("hachioji-saturday", hachioji, schoolHachioji, saturday),
	}

	cases := []struct {
		name  string
		extra []ServiceData
		date  string
		want  []string
	}{
		{"special day replaces every regular service, including unlisted routes",
			[]ServiceData{service("out-special", school, minamino, period)}, "2027-01-16",
			[]string{"out-special"}},
		{"specificDate replaces as well",
			[]ServiceData{service("in-special", minamino, school, date)}, "2027-01-16",
			[]string{"in-special"}},
		{"other days keep the regular timetable",
			[]ServiceData{service("out-special", school, minamino, period)}, "2027-01-09",
			[]string{"out-saturday", "in-saturday", "hachioji-saturday"}},
		{"no special timetable", nil, "2027-01-16",
			[]string{"out-saturday", "in-saturday", "hachioji-saturday"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			day, err := time.Parse("2006-01-02", tc.date)
			if err != nil {
				t.Fatal(err)
			}
			services := append(append([]ServiceData{}, regular...), tc.extra...)
			var got []string
			for _, s := range ServicesForDate(services, day) {
				got = append(got, s.ID)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}
