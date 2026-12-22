package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	coverageWarnDays = 14 // warn when buses run out within this many days
	coverageScanDays = 28 // long enough to see past the ~9-day New Year gap
	coverageUrgent   = 3  // from here on, notify every day instead of weekly

	exitCoverageExpiring = 2
)

// 学生会館 is left out: it legitimately has no buses during school holidays.
var coverageGroups = []struct {
	ID   int
	Name string
}{
	{1, "八王子駅"},
	{2, "八王子みなみ野駅"},
}

type groupCoverage struct {
	Name string
	Last time.Time // last day with buses in the scanned range; zero if none
}

// runCoverage asks the deployed API how far its timetables reach. It checks
// production rather than the repository so that data nobody merged or deployed
// is noticed as well (issue #205). Exit code: 0 nothing to report, 2 notify,
// 1 the check itself failed.
func runCoverage(args []string) {
	apiURL := ""
	for i, a := range args {
		if a == "--api" && i+1 < len(args) {
			apiURL = strings.TrimRight(args[i+1], "/")
		}
	}
	if apiURL == "" {
		fmt.Fprintln(os.Stderr, "usage: timetable-gen coverage --api <API の URL>")
		os.Exit(1)
	}

	today := todayJST()
	coverage, err := fetchCoverage(apiURL, today)
	if err != nil {
		fmt.Printf("本番APIの時刻表を確認できませんでした: %v\n", err)
		os.Exit(1)
	}
	message, notify := reportCoverage(coverage, today)
	fmt.Println(message)
	if notify {
		os.Exit(exitCoverageExpiring)
	}
}

func todayJST() time.Time {
	now := time.Now().In(time.FixedZone("JST", 9*60*60))
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
}

func fetchCoverage(apiURL string, today time.Time) ([]groupCoverage, error) {
	var result []groupCoverage
	for _, group := range coverageGroups {
		c := groupCoverage{Name: group.Name}
		// Newest first: a healthy timetable is settled by the first few requests.
		for offset := coverageScanDays; offset >= 0; offset-- {
			day := today.AddDate(0, 0, offset)
			running, err := hasBuses(apiURL, group.ID, day)
			if err != nil {
				return nil, fmt.Errorf("%s %s: %w", group.Name, day.Format("2006-01-02"), err)
			}
			if running {
				c.Last = day
				break
			}
		}
		result = append(result, c)
	}
	return result, nil
}

var coverageRetryDelay = 3 * time.Second

func hasBuses(apiURL string, groupID int, day time.Time) (bool, error) {
	target := fmt.Sprintf("%s/api/bus-stops/groups/%d/timetable?date=%s",
		apiURL, groupID, url.QueryEscape(day.Format("2006-01-02")))

	var body []byte
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			time.Sleep(coverageRetryDelay)
		}
		if body, err = downloadFile(target); err == nil {
			break
		}
	}
	if err != nil {
		return false, err
	}

	var timetable struct {
		Segments *[]struct {
			SegmentType string            `json:"segmentType"`
			Times       []json.RawMessage `json:"times"`
		} `json:"segments"`
	}
	if err := json.Unmarshal(body, &timetable); err != nil {
		return false, fmt.Errorf("レスポンスのパース失敗: %w", err)
	}
	if timetable.Segments == nil {
		return false, fmt.Errorf("レスポンスに segments がありません")
	}
	for _, s := range *timetable.Segments {
		if s.SegmentType == "shuttle" || len(s.Times) > 0 {
			return true, nil
		}
	}
	return false, nil
}

// reportCoverage describes the coverage and decides whether it is worth a
// notification: weekly (Monday) while there is time, daily once it is urgent.
func reportCoverage(coverage []groupCoverage, today time.Time) (message string, notify bool) {
	var lines []string
	shortest := coverageScanDays
	for _, c := range coverage {
		if c.Last.IsZero() {
			lines = append(lines, fmt.Sprintf("%s: 今後%d日間、便が1本もありません", c.Name, coverageScanDays))
			shortest = -1
			continue
		}
		remaining := int(c.Last.Sub(today).Hours() / 24)
		shortest = min(shortest, remaining)
		if remaining >= coverageWarnDays {
			lines = append(lines, fmt.Sprintf("%s: %d日以上先まであります", c.Name, coverageWarnDays))
		} else {
			lines = append(lines, fmt.Sprintf("%s: %s が最後です（あと%d日）", c.Name, dateWithWeekday(c.Last), remaining))
		}
	}

	if shortest < coverageWarnDays {
		notify = shortest <= coverageUrgent || today.Weekday() == time.Monday
		lines = append(lines, "", "未マージの時刻表PRがないか、大学サイトに次の時刻表が出ているかを確認してください。", timetablePageURL)
	}
	return strings.Join(lines, "\n"), notify
}

func dateWithWeekday(t time.Time) string {
	return t.Format("2006-01-02") + "(" + string([]rune("日月火水木金土")[t.Weekday()]) + ")"
}
