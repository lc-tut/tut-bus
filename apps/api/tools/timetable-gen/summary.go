package main

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"
)

// runSummary prints a Markdown table of the given service files, so a reviewer
// can compare the generated periods with the PDF titles without opening JSON.
func runSummary(args []string) {
	var services []ServiceData
	for _, path := range args {
		data, err := os.ReadFile(path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "読み込み失敗 %s: %v\n", path, err)
			os.Exit(1)
		}
		var svc ServiceData
		if err := json.Unmarshal(data, &svc); err != nil {
			fmt.Fprintf(os.Stderr, "パース失敗 %s: %v\n", path, err)
			os.Exit(1)
		}
		services = append(services, svc)
	}
	fmt.Print(summaryTable(services))
}

func summaryTable(services []ServiceData) string {
	if len(services) == 0 {
		return "追加・更新された時刻表はありません（期限切れのアーカイブのみ）。\n"
	}

	type row struct{ key, text string }
	rows := make([]row, 0, len(services))
	for _, svc := range services {
		var periods []string
		for _, p := range svc.ValidityPeriods {
			periods = append(periods, formatPeriod(p))
		}
		first, last, fixed, shuttle, onDemand := serviceSpan(svc)
		period := strings.Join(periods, "<br>")
		days := summaryDays(svc)
		rows = append(rows, row{
			key: period + days + svc.ID,
			text: fmt.Sprintf("| %s | %s | %s → %s | %s | %s | %d | %d | %s |\n",
				period, days, svc.From.DisplayName, svc.To.DisplayName, first, last, fixed, shuttle,
				strings.Join(onDemand, "<br>")),
		})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].key < rows[j].key })

	var b strings.Builder
	b.WriteString("| 期間 | 運行日 | 区間 | 始発 | 終発 | 固定便 | シャトル区間 | 状況により増便 |\n")
	b.WriteString("|---|---|---|---|---|---|---|---|\n")
	for _, r := range rows {
		b.WriteString(r.text)
	}
	return b.String()
}

func formatPeriod(p ValidityPeriod) string {
	from, to := weekdayLabel(p.From), weekdayLabel(p.To)
	if from == to {
		return from
	}
	return from + "〜" + to
}

func weekdayLabel(date string) string {
	t, err := time.Parse("2006-01-02", date)
	if err != nil {
		return date
	}
	return dateWithWeekday(t)
}

func summaryDays(svc ServiceData) string {
	if len(svc.Segments) == 0 {
		return ""
	}
	if c := svc.Segments[0].Condition; c.Type == "dayType" {
		return formatCondition(c)
	}
	return "期間中の毎日"
}

func serviceSpan(svc ServiceData) (first, last string, fixed, shuttle int, onDemand []string) {
	for _, seg := range svc.Segments {
		if seg.OnDemand {
			onDemand = append(onDemand, seg.StartTime+"〜"+seg.EndTime)
			continue
		}
		if seg.SegmentType == "shuttle" {
			shuttle++
			continue
		}
		for _, tp := range seg.Times {
			if first == "" {
				first = tp.Departure
			}
			last = tp.Departure
			fixed++
		}
	}
	return first, last, fixed, shuttle, onDemand
}
