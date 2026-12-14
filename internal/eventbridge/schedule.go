package eventbridge

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	rateExprRE = regexp.MustCompile(`(?i)^rate\(\s*([0-9]+)\s+(minute|minutes|hour|hours|day|days)\s*\)$`)
	cronExprRE = regexp.MustCompile(`(?i)^cron\((.+)\)$`)
	rateUnits  = map[string]time.Duration{"minute": time.Minute, "hour": time.Hour, "day": 24 * time.Hour}
	monthNames = map[string]int{
		"JAN": 1, "FEB": 2, "MAR": 3, "APR": 4, "MAY": 5, "JUN": 6,
		"JUL": 7, "AUG": 8, "SEP": 9, "OCT": 10, "NOV": 11, "DEC": 12,
	}
	dowNames = map[string]int{"SUN": 1, "MON": 2, "TUE": 3, "WED": 4, "THU": 5, "FRI": 6, "SAT": 7}
)

type dayPred func(y int, m time.Month, d int) bool

func validateScheduleExpression(expr string) error {
	_, _, err := parseScheduleExpression(expr)
	return err
}

func parseScheduleExpression(expr string) (time.Duration, func(time.Time) bool, error) {
	if expr = strings.TrimSpace(expr); expr == "" {
		return 0, nil, fmt.Errorf("parameter ScheduleExpression is required")
	}
	if m := rateExprRE.FindStringSubmatch(expr); m != nil {
		value, err := strconv.Atoi(m[1])
		if err != nil || value < 1 {
			return 0, nil, fmt.Errorf("invalid rate value %q", m[1])
		}
		unit := strings.ToLower(m[2])
		if (value == 1) == strings.HasSuffix(unit, "s") {
			return 0, nil, fmt.Errorf("rate(%d %s) singular/plural mismatch", value, m[2])
		}
		return time.Duration(value) * rateUnits[strings.TrimSuffix(unit, "s")], nil, nil
	}
	if m := cronExprRE.FindStringSubmatch(expr); m != nil {
		fn, err := parseCronFields(m[1])
		return 0, fn, err
	}
	return 0, nil, fmt.Errorf("invalid ScheduleExpression %q: expected rate(...) or cron(...)", expr)
}

func parseCronFields(raw string) (func(time.Time) bool, error) {
	parts := strings.Fields(strings.TrimSpace(raw))
	if len(parts) != 6 {
		return nil, fmt.Errorf("invalid cron expression: expected 6 fields, got %d", len(parts))
	}
	var simple [4]map[int]bool
	for i, f := range [...]struct {
		idx, lo, hi int
		lbl         string
		names       map[string]int
	}{
		{0, 0, 59, "minute", nil}, {1, 0, 23, "hour", nil},
		{3, 1, 12, "month", monthNames}, {5, 1970, 2199, "year", nil},
	} {
		anyVal, vals, _, err := parseCronList(parts[f.idx], f.lo, f.hi, f.names, false, nil)
		if err != nil {
			return nil, fmt.Errorf("invalid cron %s field: %w", f.lbl, err)
		}
		if !anyVal {
			simple[i] = vals
		}
	}
	dom, err := parseDayField(parts[2], 1, 31, nil, false, func(seg string) (dayPred, error) {
		if seg == "L" {
			return func(y int, m time.Month, d int) bool { return d == daysInMonth(y, m) }, nil
		}
		if p, ok := strings.CutSuffix(seg, "W"); ok {
			if p == "L" {
				return func(y int, m time.Month, d int) bool { return d == nearestWeekday(y, m, daysInMonth(y, m)) }, nil
			}
			if day, err := strconv.Atoi(p); err == nil && day >= 1 && day <= 31 {
				return func(y int, m time.Month, d int) bool { return d == nearestWeekday(y, m, day) }, nil
			}
			return nil, fmt.Errorf("invalid W token %q", seg)
		}
		if strings.ContainsAny(seg, "L#") {
			return nil, fmt.Errorf("unsupported day-of-month token %q", seg)
		}
		return nil, nil
	})
	if err != nil {
		return nil, fmt.Errorf("invalid cron day-of-month field: %w", err)
	}
	dow, err := parseDayField(parts[4], 1, 7, dowNames, true, func(seg string) (dayPred, error) {
		if lhs, rhs, ok := strings.Cut(seg, "#"); ok {
			w, err1 := parseNamedOrNumeric(lhs, 1, 7, dowNames, true)
			nth, err2 := strconv.Atoi(rhs)
			if err1 != nil || err2 != nil || nth < 1 || nth > 5 {
				return nil, fmt.Errorf("invalid # token %q", seg)
			}
			return func(y int, m time.Month, d int) bool {
				return d == 1+(w-int(utcWeekday(y, m, 1))-1+7)%7+(nth-1)*7
			}, nil
		}
		if p, ok := strings.CutSuffix(seg, "L"); ok {
			w, err := 7, error(nil)
			if p != "" {
				w, err = parseNamedOrNumeric(p, 1, 7, dowNames, true)
			}
			if err != nil {
				return nil, fmt.Errorf("invalid L token %q", seg)
			}
			return func(y int, m time.Month, d int) bool {
				last := daysInMonth(y, m)
				return d == last-(int(utcWeekday(y, m, last))+1-w+7)%7
			}, nil
		}
		return nil, nil
	})
	if err != nil {
		return nil, fmt.Errorf("invalid cron day-of-week field: %w", err)
	}
	if (dom == nil) == (dow == nil) {
		return nil, fmt.Errorf("day-of-month and day-of-week cannot both be specified or both be ?")
	}
	dayMatch := dom
	if dayMatch == nil {
		dayMatch = dow
	}
	return func(ts time.Time) bool {
		return (simple[0] == nil || simple[0][ts.Minute()]) && (simple[1] == nil || simple[1][ts.Hour()]) &&
			(simple[2] == nil || simple[2][int(ts.Month())]) && (simple[3] == nil || simple[3][ts.Year()]) && dayMatch(ts)
	}, nil
}

func parseDayField(raw string, lo, hi int, names map[string]int, dow bool, special func(string) (dayPred, error)) (func(time.Time) bool, error) {
	if strings.TrimSpace(raw) == "?" {
		return nil, nil
	}
	anyVal, vals, extras, err := parseCronList(raw, lo, hi, names, dow, special)
	if err != nil {
		return nil, err
	}
	return func(ts time.Time) bool {
		y, m, d, wd := ts.Year(), ts.Month(), ts.Day(), int(ts.Weekday())+1
		if anyVal || (dow && vals[wd]) || (!dow && vals[d]) {
			return true
		}
		return slices.ContainsFunc(extras, func(fn dayPred) bool { return fn(y, m, d) })
	}, nil
}

func parseCronList(raw string, lo, hi int, names map[string]int, dow bool, special func(string) (dayPred, error)) (bool, map[int]bool, []dayPred, error) {
	if raw = strings.ToUpper(strings.TrimSpace(raw)); raw == "" {
		return false, nil, nil, fmt.Errorf("empty field")
	}
	var extras []dayPred
	anyVal, vals := false, map[int]bool{}
	for _, seg := range strings.Split(raw, ",") {
		if seg = strings.TrimSpace(seg); seg == "" {
			return false, nil, nil, fmt.Errorf("invalid list token")
		}
		if seg == "*" {
			anyVal = true
			continue
		}
		if special != nil {
			if pred, err := special(seg); err != nil {
				return false, nil, nil, err
			} else if pred != nil {
				extras = append(extras, pred)
				continue
			}
		}
		if err := addExpanded(vals, seg, lo, hi, names, dow); err != nil {
			return false, nil, nil, err
		}
	}
	return anyVal, vals, extras, nil
}

func addExpanded(dst map[int]bool, token string, lo, hi int, names map[string]int, dow bool) error {
	base, stepRaw, hasStep := strings.Cut(token, "/")
	step := 1
	if hasStep {
		s, err := strconv.Atoi(stepRaw)
		if err != nil || s <= 0 {
			return fmt.Errorf("invalid increment value in %q", token)
		}
		step = s
	}
	start, end := lo, hi
	if !hasStep || base != "*" {
		lhs, rhs, hasRange := strings.Cut(base, "-")
		var err error
		if start, err = parseNamedOrNumeric(lhs, lo, hi, names, dow); err != nil {
			return err
		}
		if hasRange {
			if end, err = parseNamedOrNumeric(rhs, lo, hi, names, dow); err != nil {
				return err
			}
			if end < start {
				return fmt.Errorf("invalid descending range %q", base)
			}
		} else if !hasStep {
			end = start
		}
	}
	for v := start; v <= end; v += step {
		dst[v] = true
	}
	return nil
}

func parseNamedOrNumeric(raw string, lo, hi int, names map[string]int, normalizeDow bool) (int, error) {
	raw = strings.ToUpper(strings.TrimSpace(raw))
	if v, ok := names[raw]; ok {
		return v, nil
	}
	v, err := strconv.Atoi(raw)
	if err != nil {
		return 0, fmt.Errorf("invalid value %q", raw)
	}
	if normalizeDow && v == 0 {
		v = 1
	}
	if v < lo || v > hi {
		return 0, fmt.Errorf("value %d out of range [%d,%d]", v, lo, hi)
	}
	return v, nil
}

func computeNextRun(expr string, anchor, after time.Time) (time.Time, error) {
	interval, cronMatch, err := parseScheduleExpression(expr)
	if err != nil {
		return time.Time{}, err
	}
	afterUTC := after.UTC().Truncate(time.Minute)
	if cronMatch == nil {
		if interval <= 0 {
			return afterUTC.Add(time.Minute), nil
		}
		if anchorUTC := anchor.UTC().Truncate(time.Minute); anchorUTC.After(afterUTC) {
			return anchorUTC, nil
		} else {
			return anchorUTC.Add((afterUTC.Sub(anchorUTC)/interval + 1) * interval), nil
		}
	}
	for cand := afterUTC.Add(time.Minute); cand.Year() <= 2199; cand = cand.Add(time.Minute) {
		if cronMatch(cand) {
			return cand, nil
		}
	}
	return time.Time{}, fmt.Errorf("no next execution time found")
}

func daysInMonth(y int, m time.Month) int { return time.Date(y, m+1, 0, 0, 0, 0, 0, time.UTC).Day() }
func utcWeekday(y int, m time.Month, d int) time.Weekday {
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Weekday()
}

func nearestWeekday(y int, m time.Month, day int) int {
	last := daysInMonth(y, m)
	if day < 1 || day > last {
		return -1
	}
	switch utcWeekday(y, m, day) {
	case time.Saturday:
		if day == 1 {
			return 3
		}
		return day - 1
	case time.Sunday:
		if day == last {
			return day - 2
		}
		return day + 1
	}
	return day
}
