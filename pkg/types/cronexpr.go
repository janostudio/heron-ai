package types

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// CronSchedule is a parsed six-field cron expression:
// second minute hour day-of-month month day-of-week.
//
// Six fields are required: a five-field expression is refused rather than read
// as "seconds = 0" because the two shapes look too similar to tell apart by
// eye. Day-of-week follows 0-6 with Sunday = 0; a single 7 is accepted as
// Sunday.
type CronSchedule struct {
	second uint64
	minute uint64
	hour   uint64
	dom    uint64
	month  uint64
	dow    uint64

	domAny bool
	dowAny bool
}

// cronFieldNames labels each field position in an error, so a typo is named by
// both its index and its meaning.
var cronFieldNames = [6]string{"秒", "分", "时", "日", "月", "周"}

// ParseCronExpr parses a six-field cron expression.
func ParseCronExpr(expr string) (CronSchedule, error) {
	fields := strings.Fields(expr)
	if len(fields) != 6 {
		return CronSchedule{}, fmt.Errorf("cron expression %q must have 6 fields (秒 分 时 日 月 周), got %d", expr, len(fields))
	}
	bounds := [6][2]int{
		{0, 59}, // second
		{0, 59}, // minute
		{0, 23}, // hour
		{1, 31}, // day of month
		{1, 12}, // month
		{0, 6},  // day of week
	}
	var masks [6]uint64
	for i, field := range fields {
		mask, err := parseCronField(field, bounds[i][0], bounds[i][1], i == 5)
		if err != nil {
			return CronSchedule{}, fmt.Errorf("cron expression %q: field %d (%s): %w", expr, i+1, cronFieldNames[i], err)
		}
		masks[i] = mask
	}
	return CronSchedule{
		second: masks[0],
		minute: masks[1],
		hour:   masks[2],
		dom:    masks[3],
		month:  masks[4],
		dow:    masks[5],
		domAny: strings.TrimSpace(fields[3]) == "*",
		dowAny: strings.TrimSpace(fields[5]) == "*",
	}, nil
}

func parseCronField(field string, lo, hi int, isDow bool) (uint64, error) {
	var mask uint64
	parts := strings.Split(field, ",")
	if len(parts) == 0 {
		return 0, fmt.Errorf("empty field")
	}
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return 0, fmt.Errorf("empty list item")
		}
		step := 1
		base := part
		if strings.Contains(part, "/") {
			pieces := strings.Split(part, "/")
			if len(pieces) != 2 || pieces[1] == "" {
				return 0, fmt.Errorf("invalid step in %q", part)
			}
			parsedStep, err := strconv.Atoi(pieces[1])
			if err != nil || parsedStep <= 0 {
				return 0, fmt.Errorf("invalid step in %q", part)
			}
			step = parsedStep
			base = pieces[0]
		}
		var start, end int
		switch {
		case base == "*":
			start, end = lo, hi
		case strings.Contains(base, "-"):
			pieces := strings.Split(base, "-")
			if len(pieces) != 2 {
				return 0, fmt.Errorf("invalid range %q", base)
			}
			a, err := strconv.Atoi(pieces[0])
			if err != nil {
				return 0, fmt.Errorf("invalid range start in %q", base)
			}
			b, err := strconv.Atoi(pieces[1])
			if err != nil {
				return 0, fmt.Errorf("invalid range end in %q", base)
			}
			if a > b {
				return 0, fmt.Errorf("range start %d is after end %d", a, b)
			}
			start, end = a, b
		default:
			value, err := strconv.Atoi(base)
			if err != nil {
				return 0, fmt.Errorf("invalid value %q", base)
			}
			if isDow && value == 7 {
				value = 0
			}
			start, end = value, value
		}
		if start < lo || end > hi {
			return 0, fmt.Errorf("value out of range %d-%d in %q", lo, hi, part)
		}
		for value := start; value <= end; value += step {
			mask |= 1 << uint(value)
		}
	}
	if mask == 0 {
		return 0, fmt.Errorf("field matches nothing")
	}
	return mask, nil
}

// Next returns the first instant strictly after `after` that matches the
// schedule, evaluated in `after`'s location.
//
// The search walks days first and hours/minutes/seconds inside a matching day,
// rather than scanning every second, so a once-a-year expression costs a few
// hundred day checks instead of tens of millions of ticks. A DST gap is
// skipped naturally: a constructed time whose wall-clock fields were shifted by
// the zone is rejected by the field check. The bool is false when nothing
// matches within five years.
func (s CronSchedule) Next(after time.Time) (time.Time, bool) {
	loc := after.Location()
	start := after.Truncate(time.Second).Add(time.Second)
	limit := start.AddDate(5, 0, 0)

	day := time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, loc)
	for !day.After(limit) {
		y, mo, d := day.Date()
		if s.month&(1<<uint(mo)) != 0 && s.matchDay(day) {
			h0, m0, sec0 := 0, 0, 0
			if y == start.Year() && mo == start.Month() && d == start.Day() {
				h0, m0, sec0 = start.Hour(), start.Minute(), start.Second()
			}
			for h := h0; h < 24; h++ {
				if s.hour&(1<<uint(h)) == 0 {
					continue
				}
				mStart := 0
				if h == h0 {
					mStart = m0
				}
				for m := mStart; m < 60; m++ {
					if s.minute&(1<<uint(m)) == 0 {
						continue
					}
					secStart := 0
					if h == h0 && m == m0 {
						secStart = sec0
					}
					for sec := secStart; sec < 60; sec++ {
						if s.second&(1<<uint(sec)) == 0 {
							continue
						}
						candidate := time.Date(y, mo, d, h, m, sec, 0, loc)
						// A DST gap shifts the wall clock: reject a normalized
						// time instead of firing at the wrong clock reading.
						if candidate.Year() != y || candidate.Month() != mo || candidate.Day() != d ||
							candidate.Hour() != h || candidate.Minute() != m || candidate.Second() != sec {
							continue
						}
						if !candidate.After(after) {
							continue
						}
						return candidate, true
					}
				}
			}
		}
		day = day.AddDate(0, 0, 1)
	}
	return time.Time{}, false
}

func (s CronSchedule) matchDay(day time.Time) bool {
	domMatch := s.dom&(1<<uint(day.Day())) != 0
	dowMatch := s.dow&(1<<uint(int(day.Weekday()))) != 0
	switch {
	case s.domAny && s.dowAny:
		return true
	case s.domAny:
		return dowMatch
	case s.dowAny:
		return domMatch
	default:
		// The common cron reading: when both are restricted, either may match.
		return domMatch || dowMatch
	}
}
