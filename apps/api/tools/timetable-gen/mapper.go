package main

import (
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
)

// Map converts extracted PDF data into ServiceData pairs (outbound + inbound per table).
// Column assignment is deterministic and never delegated to AI:
//
//	outbound (大学→駅): departure=col[0], arrival=col[1]
//	inbound  (駅→大学): departure=col[1], arrival=col[2]
func Map(data *ExtractedData, periods []ValidityPeriod) ([]ServiceData, error) {
	var services []ServiceData

	for _, table := range data.Tables {
		route, err := lookupStation(table.StationName)
		if err != nil {
			return nil, fmt.Errorf("table %q: %w", table.StationName, err)
		}

		// validFrom が取れない通常スケジュールは日付なし ID になり学期をまたいで衝突する。
		// CLI --from が指定されていれば periods[0].From を ID 用に補完する（validityPeriods は
		// resolvePeriods が cli 全体から決定するため、ここでは ID 生成目的の代入のみ）。
		if table.SpecificFrom == "" && table.ValidFrom == "" {
			if len(periods) > 0 {
				table.ValidFrom = periods[0].From
			} else {
				return nil, fmt.Errorf("table %q: validFrom が空です。PDFに運行期間が見つからない場合は --from/--to を指定してください", table.StationName)
			}
		}

		vp, err := resolvePeriods(table, periods)
		if err != nil {
			return nil, fmt.Errorf("table %q: %w", table.StationName, err)
		}
		cond := buildCondition(table)

		outbound := ServiceData{
			ID:              outboundServiceID(route, table),
			Name:            outboundServiceName(route, table),
			From:            StopRef{StopID: route.SchoolStopID, DisplayName: route.SchoolName},
			To:              StopRef{StopID: route.StationStopID, DisplayName: route.StationName},
			Direction:       "outbound",
			ValidityPeriods: vp,
			Segments:        buildSegments(table.Segments, cond, 0, 1),
		}

		inbound := ServiceData{
			ID:              inboundServiceID(route, table),
			Name:            inboundServiceName(route, table),
			From:            StopRef{StopID: route.StationStopID, DisplayName: route.StationName},
			To:              StopRef{StopID: route.SchoolStopID, DisplayName: route.SchoolName},
			Direction:       "inbound",
			ValidityPeriods: vp,
			Segments:        buildSegments(table.Segments, cond, 1, 2),
		}

		services = append(services, outbound, inbound)
	}

	return services, nil
}

// buildSegments maps extracted segments to ServiceSegments using the given column indices.
// Fixed segments are split at "～" rows into (fixed, shuttle, fixed, ...) sequences.
// Shuttle segments missing startTime/endTime are filled in from adjacent fixed rows.
func buildSegments(segs []ExtractedSegment, cond SegmentCondition, depCol, arrCol int) []ServiceSegment {
	// First, expand fixed segments that contain embedded "～" rows into shuttle splits.
	expanded := expandShuttleRows(segs, depCol)

	var result []ServiceSegment
	for i, seg := range expanded {
		if seg.OnDemand {
			seg = resolveOnDemand(seg, depCol)
		}
		if seg.Type == "shuttle" && (seg.StartTime == "" || seg.EndTime == "") {
			seg.StartTime = lastDepTime(expanded, i, depCol)
			seg.EndTime = firstDepTime(expanded, i, depCol)
			if seg.StartTime == "" || seg.EndTime == "" {
				log.Printf("警告: shuttle の前後から startTime/endTime を補完できませんでした。スキップします")
				continue
			}
			log.Printf("shuttle startTime/endTime を補完: %s 〜 %s", seg.StartTime, seg.EndTime)
		}
		result = append(result, toServiceSegment(seg, cond, depCol, arrCol))
	}
	return result
}

// resolveOnDemand fills the time range from the rows the shuttle covers and
// splits "状況によりシャトル運行（約3～5分間隔）" into note and interval.
func resolveOnDemand(seg ExtractedSegment, depCol int) ExtractedSegment {
	if len(seg.Rows) > 0 {
		seg.StartTime = normalizeTime(rowCol(seg.Rows[0], depCol))
		seg.EndTime = normalizeTime(rowCol(seg.Rows[len(seg.Rows)-1], depCol))
	}
	seg.IntervalMin, seg.IntervalMax = parseInterval(seg.Note)
	note, _, _ := strings.Cut(seg.Note, "シャトル運行")
	seg.Note = strings.TrimSpace(note)
	return seg
}

// shuttleNoteCol is the column index where Gemini puts the interval note for "～" rows.
const shuttleNoteCol = 3

// expandShuttleRows splits fixed segments at "～" rows, emitting shuttle placeholders.
func expandShuttleRows(segs []ExtractedSegment, depCol int) []ExtractedSegment {
	var result []ExtractedSegment
	for _, seg := range segs {
		if seg.Type != "fixed" {
			result = append(result, seg)
			continue
		}

		var currentRows [][]string
		for _, row := range seg.Rows {
			if isShuttleRow(row) {
				if len(currentRows) > 0 {
					result = append(result, ExtractedSegment{Type: "fixed", Rows: currentRows})
					currentRows = nil
				}
				// shuttle placeholder — startTime/endTime will be filled by surrounding rows
				noteText := rowCol(row, shuttleNoteCol)
				intervalMin, intervalMax := parseInterval(noteText)
				seg := ExtractedSegment{
					Type:        "shuttle",
					IntervalMin: intervalMin,
					IntervalMax: intervalMax,
				}
				// Some PDFs state no numeric interval (e.g. "乗車状況により運行").
				// Carry the note through instead so Validate() has something
				// to accept in place of Interval.
				if intervalMin == 0 && intervalMax == 0 {
					if noteText != "" {
						seg.Note = noteText
					} else {
						seg.Note = "シャトル運行"
					}
				}
				result = append(result, seg)
			} else {
				currentRows = append(currentRows, row)
			}
		}
		if len(currentRows) > 0 {
			result = append(result, ExtractedSegment{Type: "fixed", Rows: currentRows})
		}
	}
	return result
}

// isShuttleRow returns true if a row is a shuttle delimiter (contains "～" or "〜" in time cells).
func isShuttleRow(row []string) bool {
	shuttleChars := 0
	for _, cell := range row {
		s := strings.TrimSpace(cell)
		if s == "～" || s == "〜" || s == "~" {
			shuttleChars++
		}
	}
	return shuttleChars >= 2
}

// lastDepTime returns the departure time of the last valid row in the nearest fixed segment before index i.
func lastDepTime(segs []ExtractedSegment, i, depCol int) string {
	for j := i - 1; j >= 0; j-- {
		if segs[j].Type != "fixed" {
			continue
		}
		for k := len(segs[j].Rows) - 1; k >= 0; k-- {
			if t := normalizeTime(rowCol(segs[j].Rows[k], depCol)); t != "" {
				return t
			}
		}
	}
	return ""
}

// firstDepTime returns the departure time of the first valid row in the nearest fixed segment after index i.
func firstDepTime(segs []ExtractedSegment, i, depCol int) string {
	for j := i + 1; j < len(segs); j++ {
		if segs[j].Type != "fixed" {
			continue
		}
		for _, row := range segs[j].Rows {
			if t := normalizeTime(rowCol(row, depCol)); t != "" {
				return t
			}
		}
	}
	return ""
}

// parseInterval extracts min/max from strings like "約3〜5分間隔", "約5分間隔" or "10分間隔".
var reInterval = regexp.MustCompile(`(\d+)[〜~～](\d+)分|約(\d+)分|(\d+)分間隔`)

func parseInterval(s string) (min, max int) {
	m := reInterval.FindStringSubmatch(s)
	if m == nil {
		return 0, 0
	}
	if m[1] != "" && m[2] != "" {
		min, _ = strconv.Atoi(m[1])
		max, _ = strconv.Atoi(m[2])
		return min, max
	}
	if single := m[3] + m[4]; single != "" {
		v, _ := strconv.Atoi(single)
		return v, v
	}
	return 0, 0
}

func rowCol(row []string, col int) string {
	if col < len(row) {
		return row[col]
	}
	return ""
}

func toServiceSegment(seg ExtractedSegment, cond SegmentCondition, depCol, arrCol int) ServiceSegment {
	if seg.Type == "shuttle" {
		s := ServiceSegment{
			SegmentType: "shuttle",
			Condition:   cond,
			StartTime:   seg.StartTime,
			EndTime:     seg.EndTime,
			OnDemand:    seg.OnDemand,
		}
		if seg.IntervalMin > 0 || seg.IntervalMax > 0 {
			s.Interval = &Interval{Min: seg.IntervalMin, Max: seg.IntervalMax}
		}
		if seg.Note != "" {
			s.Note = seg.Note
		}
		return s
	}

	// fixed: extract the relevant two columns from each row
	var times []TimePair
	for _, row := range seg.Rows {
		if len(row) <= arrCol {
			continue
		}
		dep := normalizeTime(row[depCol])
		arr := normalizeTime(row[arrCol])
		if dep == "" || arr == "" {
			continue
		}
		times = append(times, TimePair{Departure: dep, Arrival: arr})
	}

	return ServiceSegment{
		SegmentType: "fixed",
		Condition:   cond,
		Times:       times,
	}
}

func buildCondition(table ExtractedTable) SegmentCondition {
	if table.SpecificFrom != "" {
		to := table.SpecificTo
		if to == "" {
			to = table.SpecificFrom
		}
		return SegmentCondition{Type: "specificPeriod", From: table.SpecificFrom, To: to}
	}
	return SegmentCondition{Type: "dayType", Value: table.DayType}
}

// normalizeTime converts a time string to "H:MM" (no leading zero on hour).
// Returns "" for empty or unparseable input.
func normalizeTime(s string) string {
	s = strings.TrimSpace(s)
	if s == "" || s == "-" || s == "ー" {
		return ""
	}
	parts := strings.SplitN(s, ":", 2)
	if len(parts) != 2 {
		return ""
	}
	hour := strings.TrimLeft(strings.TrimSpace(parts[0]), "0")
	if hour == "" {
		hour = "0"
	}
	min := strings.TrimSpace(parts[1])
	if len(min) != 2 {
		return ""
	}
	return hour + ":" + min
}

// resolvePeriods returns CLI-provided periods, then PDF-extracted periods.
// Returns an error if no period can be determined.
func resolvePeriods(table ExtractedTable, cli []ValidityPeriod) ([]ValidityPeriod, error) {
	if len(cli) > 0 {
		return cli, nil
	}
	if table.SpecificFrom != "" {
		to := table.SpecificTo
		if to == "" {
			to = table.SpecificFrom
		}
		return []ValidityPeriod{{From: table.SpecificFrom, To: to}}, nil
	}
	if len(table.ValidPeriods) > 0 {
		return table.ValidPeriods, nil
	}
	if table.ValidFrom != "" && table.ValidTo != "" {
		return []ValidityPeriod{{From: table.ValidFrom, To: table.ValidTo}}, nil
	}
	return nil, fmt.Errorf("有効期間が取得できませんでした。--from/--to を指定してください")
}
