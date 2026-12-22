package domain

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/rickar/cal/v2"
	"github.com/rickar/cal/v2/jp"
)

// DayType 曜日の種類を定義
type DayType string

const (
	DayTypeWeekday   DayType = "weekday"
	DayTypeSaturday  DayType = "saturday"
	DayTypeSunday    DayType = "sunday"
	DayTypeWeekend   DayType = "weekend"
	DayTypeHoliday   DayType = "holiday"
	DayTypeMonday    DayType = "monday"
	DayTypeTuesday   DayType = "tuesday"
	DayTypeWednesday DayType = "wednesday"
	DayTypeThursday  DayType = "thursday"
	DayTypeFriday    DayType = "friday"
)

// SegmentConditionType セグメント条件の種類を定義
type SegmentConditionType string

const (
	ConditionTypeDayType        SegmentConditionType = "dayType"
	ConditionTypeSpecificDate   SegmentConditionType = "specificDate"
	ConditionTypeSpecificPeriod SegmentConditionType = "specificPeriod"
)

// ServiceStopRef はバス停の参照情報を表します
type ServiceStopRef struct {
	StopID      int32  `json:"stopId"`
	DisplayName string `json:"displayName"`
}

// ServiceValidityPeriod はサービスの有効期間を表します
type ServiceValidityPeriod struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// SegmentCondition はセグメントの条件の基本情報を表します
type SegmentCondition struct {
	Type  SegmentConditionType `json:"type"`
	Value string               `json:"value,omitempty"`
	From  string               `json:"from,omitempty"`
	To    string               `json:"to,omitempty"`
}

// SegmentConditionDayType は曜日タイプ条件を表します
type SegmentConditionDayType struct {
	Type  SegmentConditionType `json:"type"`
	Value DayType              `json:"value"`
}

// SegmentConditionSpecificDate は特定日条件を表します
type SegmentConditionSpecificDate struct {
	Type  SegmentConditionType `json:"type"`
	Value string               `json:"value"` // ISO8601形式の日付文字列（YYYY-MM-DD）
}

// SegmentConditionSpecificPeriod は特定期間条件を表します
type SegmentConditionSpecificPeriod struct {
	Type SegmentConditionType `json:"type"`
	From string               `json:"from"` // ISO8601形式の日付文字列（YYYY-MM-DD）
	To   string               `json:"to"`   // ISO8601形式の日付文字列（YYYY-MM-DD）
}

// TimePair は出発と到着の時刻ペアを表します
type TimePair struct {
	Departure string `json:"departure"`
	Arrival   string `json:"arrival"`
}

// Interval は間隔の範囲を表します
type Interval struct {
	Min int `json:"min"`
	Max int `json:"max"`
}

// ServiceSegment はサービスのセグメントの基本情報を表します
type ServiceSegment struct {
	SegmentType string           `json:"segmentType"`
	Condition   SegmentCondition `json:"condition"`
}

// FixedSegment は固定時刻のセグメントを表します
type FixedSegment struct {
	ServiceSegment
	Times []TimePair `json:"times"`
}

// ShuttleSegment はシャトルバスのセグメントを表します
type ShuttleSegment struct {
	ServiceSegment
	StartTime string `json:"startTime"`
	EndTime   string `json:"endTime"`
	// nil when the source PDF gave no numeric interval; Note carries the
	// explanation instead in that case.
	IntervalRange *Interval `json:"intervalRange,omitempty"`
	Note          string    `json:"note,omitempty"`
}

// ServiceData はバスサービスのデータを表します
type ServiceData struct {
	ID              string                  `json:"id"`
	Name            string                  `json:"name"`
	From            ServiceStopRef          `json:"from"`
	To              ServiceStopRef          `json:"to"`
	Direction       string                  `json:"direction"`
	ValidityPeriods []ServiceValidityPeriod `json:"validityPeriods"`
	Segments        []json.RawMessage       `json:"segments"`
	ParsedSegments  []interface{}           `json:"-"`
}

// serviceCache はサービスデータのキャッシュ
var serviceCache []ServiceData
var serviceCacheLocked bool = false
var cacheEnabled bool = true

// 日本の祝日カレンダー（グローバル変数）
var japaneseCalendar *cal.Calendar

// init 関数で日本の祝日カレンダーを初期化
func init() {
	japaneseCalendar = &cal.Calendar{}

	// 日本の祝日を追加
	japaneseCalendar.AddHoliday(
		jp.NewYear,
		jp.ComingOfAgeDay,
		jp.NationalFoundationDay,
		jp.TheEmperorsBirthday,
		jp.VernalEquinoxDay,
		jp.ShowaDay,
		jp.ConstitutionMemorialDay,
		jp.GreeneryDay,
		jp.ChildrensDay,
		jp.MarineDay,
		jp.MountainDay,
		jp.RespectForTheAgedDay,
		jp.AutumnalEquinoxDay,
		jp.SportsDay,
		jp.CultureDay,
		jp.LaborThanksgivingDay,
	)
}

// IsHoliday は指定された日付が日本の祝日かどうかを判定します
func IsHoliday(date time.Time) bool {
	actual, observed, _ := japaneseCalendar.IsHoliday(date)
	return actual || observed
}

// IsWeekend は指定された曜日が週末（土日）かどうかを判定します
func IsWeekend(dayType DayType) bool {
	return dayType == DayTypeSaturday || dayType == DayTypeSunday
}

// SetCacheEnabled はキャッシュの有効/無効を設定します（開発環境ではfalseを推奨）
func SetCacheEnabled(enabled bool) {
	cacheEnabled = enabled
	if !enabled {
		// キャッシュを無効化する場合、既存のキャッシュもクリア
		serviceCache = nil
		serviceCacheLocked = false
	}
}

// LoadServiceData はJSONファイルからサービスデータを読み込みます
func LoadServiceData(dataDir string) ([]ServiceData, error) {

	if cacheEnabled && serviceCacheLocked && len(serviceCache) > 0 {
		return serviceCache, nil
	}

	servicesDir := filepath.Join(dataDir, "services")
	files, err := os.ReadDir(servicesDir)
	if err != nil {
		return nil, err
	}

	var services []ServiceData
	for _, file := range files {
		if file.IsDir() || !strings.HasSuffix(file.Name(), ".json") {
			continue
		}

		filePath := filepath.Join(servicesDir, file.Name())
		data, err := os.ReadFile(filePath)
		if err != nil {
			return nil, err
		}

		var service ServiceData
		if err := json.Unmarshal(data, &service); err != nil {
			return nil, err
		}

		for _, segmentRaw := range service.Segments {
			var segmentBase ServiceSegment
			if err := json.Unmarshal(segmentRaw, &segmentBase); err != nil {
				return nil, err
			}

			switch segmentBase.SegmentType {
			case "fixed":
				var fixedSegment FixedSegment
				if err := json.Unmarshal(segmentRaw, &fixedSegment); err != nil {
					return nil, err
				}
				service.ParsedSegments = append(service.ParsedSegments, &fixedSegment)
			case "shuttle":
				var shuttleSegment ShuttleSegment
				if err := json.Unmarshal(segmentRaw, &shuttleSegment); err != nil {
					return nil, err
				}
				service.ParsedSegments = append(service.ParsedSegments, &shuttleSegment)
			default:
				return nil, fmt.Errorf("未知のセグメントタイプ: %s", segmentBase.SegmentType)
			}
		}

		services = append(services, service)
	}

	if cacheEnabled {
		serviceCache = services
		serviceCacheLocked = true
	}

	return services, nil
}

// IsValidForDate は指定された日付にサービスが有効かどうかを確認します
func (s *ServiceData) IsValidForDate(date time.Time) bool {
	if len(s.ValidityPeriods) == 0 {
		return true
	}

	dateStr := date.Format("2006-01-02")
	for _, period := range s.ValidityPeriods {
		if period.From != "" && period.To != "" {
			if dateStr >= period.From && dateStr <= period.To {
				return true
			}
		} else if period.From != "" {
			if dateStr >= period.From {
				return true
			}
		} else if period.To != "" {
			if dateStr <= period.To {
				return true
			}
		}
	}
	return false
}

// GetDayType は指定された日付の曜日タイプを返します
func GetDayType(date time.Time) DayType {
	// rickar/calを使用して祝日チェックを最初に行う
	if IsHoliday(date) {
		return DayTypeHoliday
	}

	weekday := date.Weekday()

	switch weekday {
	case time.Monday:
		return DayTypeMonday
	case time.Tuesday:
		return DayTypeTuesday
	case time.Wednesday:
		return DayTypeWednesday
	case time.Thursday:
		return DayTypeThursday
	case time.Friday:
		return DayTypeFriday
	case time.Saturday:
		return DayTypeSaturday
	case time.Sunday:
		return DayTypeSunday
	default:
		return DayTypeWeekday // 念のため
	}
}

// IsWeekday は指定された曜日が平日（月〜金）かどうかを判定します
func IsWeekday(dayType DayType) bool {
	return dayType == DayTypeMonday || dayType == DayTypeTuesday ||
		dayType == DayTypeWednesday || dayType == DayTypeThursday || dayType == DayTypeFriday
}

// IsSegmentValidForDate は指定された日付にこのセグメントが有効かどうかを判断します
func IsSegmentValidForDate(condition SegmentCondition, date time.Time) bool {
	dateStr := date.Format("2006-01-02")
	dayType := GetDayType(date)

	switch condition.Type {
	case ConditionTypeDayType:
		// 特別ケース: "weekday" は月〜金のどれかに一致するか（祝日除く）
		if condition.Value == string(DayTypeWeekday) {
			return IsWeekday(dayType) && dayType != DayTypeHoliday
		}
		// 特別ケース: "weekend" は土日のどれかに一致するか
		if condition.Value == string(DayTypeWeekend) {
			return IsWeekend(dayType)
		}
		// 特別ケース: "holiday" は祝日に一致するか
		if condition.Value == string(DayTypeHoliday) {
			return dayType == DayTypeHoliday
		}
		return condition.Value == string(dayType)

	case ConditionTypeSpecificDate:
		return dateStr == condition.Value

	case ConditionTypeSpecificPeriod:
		if condition.From != "" && condition.To != "" {
			return dateStr >= condition.From && dateStr <= condition.To
		} else if condition.From != "" {
			return dateStr >= condition.From
		} else if condition.To != "" {
			return dateStr <= condition.To
		}
	}

	// 後方互換性のため
	if condition.Type == "" && condition.Value != "" {
		if condition.Value == string(DayTypeWeekday) {
			return IsWeekday(dayType) && dayType != DayTypeHoliday
		}
		if condition.Value == string(DayTypeWeekend) {
			return IsWeekend(dayType)
		}
		if condition.Value == string(DayTypeHoliday) {
			return dayType == DayTypeHoliday
		}
		return condition.Value == string(dayType)
	}

	return true
}

// DropOverriddenServices は、同じ区間に日付指定のダイヤ（臨時運行など）がある日に
// 通常の曜日ダイヤを取り除きます。差し替えの無い区間はそのまま残します。
func DropOverriddenServices(services []ServiceData, date time.Time) []ServiceData {
	type route struct{ from, to int32 }

	overridden := make(map[route]bool)
	for i := range services {
		if services[i].hasDateSpecificSegment(date) {
			overridden[route{services[i].From.StopID, services[i].To.StopID}] = true
		}
	}
	if len(overridden) == 0 {
		return services
	}

	var result []ServiceData
	for i := range services {
		r := route{services[i].From.StopID, services[i].To.StopID}
		if overridden[r] && !services[i].hasDateSpecificSegment(date) {
			continue
		}
		result = append(result, services[i])
	}
	return result
}

// hasDateSpecificSegment は指定日に有効な日付指定セグメントを持つかどうかを返します
func (s *ServiceData) hasDateSpecificSegment(date time.Time) bool {
	for _, segment := range s.ParsedSegments {
		var condition SegmentCondition
		switch seg := segment.(type) {
		case *FixedSegment:
			condition = seg.Condition
		case *ShuttleSegment:
			condition = seg.Condition
		}
		if condition.Type != ConditionTypeSpecificDate && condition.Type != ConditionTypeSpecificPeriod {
			continue
		}
		if IsSegmentValidForDate(condition, date) {
			return true
		}
	}
	return false
}

// ErrInvalidDate は無効な日付形式エラーを表します
var ErrInvalidDate = &ServiceError{
	Code:    "InvalidDate",
	Message: "The date format is invalid.",
}

// ParseDateString は日付文字列をtime.Time型に変換します
func ParseDateString(dateStr string) (time.Time, error) {
	if dateStr == "" {
		return time.Now(), nil
	}

	t, err := time.Parse("2006-01-02", dateStr)
	if err != nil {
		return time.Time{}, ErrInvalidDate
	}
	return t, nil
}

// GetHolidaysInRange は指定された期間内の祝日一覧を取得します
func GetHolidaysInRange(startDate, endDate time.Time) []*cal.Holiday {
	var holidays []*cal.Holiday

	current := startDate
	for !current.After(endDate) {
		if actual, observed, h := japaneseCalendar.IsHoliday(current); (actual || observed) && h != nil {
			holidays = append(holidays, h)
		}
		current = current.AddDate(0, 0, 1)
	}

	return holidays
}

// GetNextHoliday は指定された日付以降の次の祝日を取得します
func GetNextHoliday(from time.Time) *cal.Holiday {
	current := from
	// 最大1年先まで検索
	endDate := from.AddDate(1, 0, 0)

	for !current.After(endDate) {
		if actual, observed, h := japaneseCalendar.IsHoliday(current); (actual || observed) && h != nil {
			return h
		}
		current = current.AddDate(0, 0, 1)
	}

	return nil
}
