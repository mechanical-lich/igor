package plugin

import (
	"fmt"
	"strings"
	"time"

	"github.com/mechanical-lich/igor/internal/sandbox"
)

// Date and time functions for plugins.
//
// Scheduled work is mostly reports, and a report needs to know what day it
// is: to name its file, to stamp its contents, to ask "who has not logged in
// for 90 days". Without these, a plugin has no clock at all, and a model
// asked for a dated file resorts to fetching a web page and reading the time
// from its headers.
//
// A moment is passed around as text in ISO 8601 form, such as
// 2026-12-24T19:36:03-05:00, because that is what CSV exports and APIs
// contain and because two of them compare correctly as plain strings when
// they share a zone. Every function that takes a moment also accepts a bare
// date, a date and time without a zone (read as local time), or a number of
// seconds since 1970.

// clock is the source of the current time, replaced in tests.
var clock = time.Now

func registerDates(r sandbox.Registrar) {
	r.RegisterFunc("now", dateNow)
	r.RegisterFunc("today", dateToday)
	r.RegisterFunc("timestamp", dateTimestamp)
	r.RegisterFunc("date_format", dateFormat)
	r.RegisterFunc("date_add", dateAdd)
	r.RegisterFunc("date_diff", dateDiff)
	r.RegisterFunc("date_part", datePart)
}

var momentLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02T15:04:05",
	"2006-01-02 15:04:05",
	"2006-01-02T15:04",
	"2006-01-02 15:04",
	"2006-01-02",
}

// parseMoment reads a moment given as ISO text or as seconds since 1970.
func parseMoment(name string, arg any) (time.Time, error) {
	switch v := arg.(type) {
	case int:
		return time.Unix(int64(v), 0).In(clock().Location()), nil
	case float64:
		return time.Unix(int64(v), 0).In(clock().Location()), nil
	case string:
		text := strings.TrimSpace(v)
		for _, layout := range momentLayouts {
			// A moment written without a zone is taken as local time.
			if t, err := time.ParseInLocation(layout, text, clock().Location()); err == nil {
				return t, nil
			}
		}
		return time.Time{}, fmt.Errorf(`%s cannot read %q as a date; use a form like "2026-12-24" or "2026-12-24T19:36:03Z", or seconds since 1970`, name, v)
	}
	return time.Time{}, fmt.Errorf("%s expects a date as text or a number of seconds, got %T", name, arg)
}

func argsBetween(name string, args []any, min, max int) error {
	if len(args) < min || len(args) > max {
		if min == max {
			return fmt.Errorf("%s expects %d argument(s), got %d", name, min, len(args))
		}
		return fmt.Errorf("%s expects %d to %d arguments, got %d", name, min, max, len(args))
	}
	return nil
}

// dateNow implements now() and now("utc"): the current moment as ISO text,
// in local time unless UTC is asked for.
func dateNow(args ...any) (any, error) {
	if err := argsBetween("now", args, 0, 1); err != nil {
		return nil, err
	}
	t := clock()
	if len(args) == 1 {
		zone, _ := args[0].(string)
		if !strings.EqualFold(zone, "utc") {
			return nil, fmt.Errorf(`now takes no argument, or "utc" for UTC time; got %v`, args[0])
		}
		t = t.UTC()
	}
	return t.Format(time.RFC3339), nil
}

// dateToday implements today(): the local date as YYYY-MM-DD.
func dateToday(args ...any) (any, error) {
	if err := argsBetween("today", args, 0, 0); err != nil {
		return nil, err
	}
	return clock().Format("2006-01-02"), nil
}

// dateTimestamp implements timestamp() and timestamp(when): seconds since
// 1970, for arithmetic and for comparing moments in different zones.
func dateTimestamp(args ...any) (any, error) {
	if err := argsBetween("timestamp", args, 0, 1); err != nil {
		return nil, err
	}
	if len(args) == 0 {
		return int(clock().Unix()), nil
	}
	t, err := parseMoment("timestamp", args[0])
	if err != nil {
		return nil, err
	}
	return int(t.Unix()), nil
}

// formatTokens maps pattern tokens to Go layouts, longest first so that
// YYYY is not read as two YYs.
var formatTokens = []struct{ token, layout string }{
	{"YYYY", "2006"}, {"MMMM", "January"}, {"dddd", "Monday"},
	{"MMM", "Jan"}, {"ddd", "Mon"},
	{"YY", "06"}, {"MM", "01"}, {"DD", "02"}, {"HH", "15"}, {"mm", "04"}, {"ss", "05"},
}

// dateFormat implements date_format(when, pattern). The pattern uses
// YYYY MM DD HH mm ss (and YY, MMM, MMMM, ddd, dddd); anything else is kept
// as written. Text in [square brackets] is copied without being read as a
// pattern, for words that contain those letters.
func dateFormat(args ...any) (any, error) {
	if err := argsBetween("date_format", args, 2, 2); err != nil {
		return nil, err
	}
	t, err := parseMoment("date_format", args[0])
	if err != nil {
		return nil, err
	}
	pattern, ok := args[1].(string)
	if !ok {
		return nil, fmt.Errorf(`date_format expects a pattern such as "YYYY-MM-DD", got %T`, args[1])
	}

	var out strings.Builder
	for i := 0; i < len(pattern); {
		if pattern[i] == '[' {
			if end := strings.IndexByte(pattern[i:], ']'); end > 0 {
				out.WriteString(pattern[i+1 : i+end])
				i += end + 1
				continue
			}
		}
		matched := false
		for _, ft := range formatTokens {
			if strings.HasPrefix(pattern[i:], ft.token) {
				out.WriteString(t.Format(ft.layout))
				i += len(ft.token)
				matched = true
				break
			}
		}
		if !matched {
			out.WriteByte(pattern[i])
			i++
		}
	}
	return out.String(), nil
}

// unitName reduces a unit to its singular form, accepting plurals and case.
func unitName(name string, arg any) (string, error) {
	unit, ok := arg.(string)
	if !ok {
		return "", fmt.Errorf(`%s expects a unit such as "days", got %T`, name, arg)
	}
	unit = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(unit)), "s")
	switch unit {
	case "second", "minute", "hour", "day", "week", "month", "year":
		return unit, nil
	}
	return "", fmt.Errorf(`%s does not know the unit %q; use seconds, minutes, hours, days, weeks, months or years`, name, arg)
}

func wholeNumber(name string, arg any) (int, error) {
	switch v := arg.(type) {
	case int:
		return v, nil
	case float64:
		if v == float64(int(v)) {
			return int(v), nil
		}
	}
	return 0, fmt.Errorf("%s expects a whole number, got %v", name, arg)
}

// dateAdd implements date_add(when, amount, unit): the moment that many
// units later, or earlier for a negative amount, as ISO text. Months and
// years move by the calendar, so adding a month to the 31st gives the last
// day of a shorter month rather than spilling into the next.
func dateAdd(args ...any) (any, error) {
	if err := argsBetween("date_add", args, 3, 3); err != nil {
		return nil, err
	}
	t, err := parseMoment("date_add", args[0])
	if err != nil {
		return nil, err
	}
	n, err := wholeNumber("date_add", args[1])
	if err != nil {
		return nil, err
	}
	unit, err := unitName("date_add", args[2])
	if err != nil {
		return nil, err
	}

	switch unit {
	case "second":
		t = t.Add(time.Duration(n) * time.Second)
	case "minute":
		t = t.Add(time.Duration(n) * time.Minute)
	case "hour":
		t = t.Add(time.Duration(n) * time.Hour)
	case "day":
		t = t.AddDate(0, 0, n)
	case "week":
		t = t.AddDate(0, 0, 7*n)
	case "month":
		t = addMonths(t, n)
	case "year":
		t = addMonths(t, 12*n)
	}
	return t.Format(time.RFC3339), nil
}

// addMonths moves t by whole months, clamping to the last day of the target
// month. Go's AddDate would turn 31 January plus one month into 3 March.
func addMonths(t time.Time, months int) time.Time {
	first := time.Date(t.Year(), t.Month(), 1, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), t.Location())
	target := first.AddDate(0, months, 0)
	lastDay := target.AddDate(0, 1, -1).Day()
	day := t.Day()
	if day > lastDay {
		day = lastDay
	}
	return target.AddDate(0, 0, day-1)
}

// dateDiff implements date_diff(from, to, unit): how many whole units lie
// between two moments, positive when to is later. date_diff(last_login,
// now(), "days") is the number of full days since the login.
func dateDiff(args ...any) (any, error) {
	if err := argsBetween("date_diff", args, 3, 3); err != nil {
		return nil, err
	}
	from, err := parseMoment("date_diff", args[0])
	if err != nil {
		return nil, err
	}
	to, err := parseMoment("date_diff", args[1])
	if err != nil {
		return nil, err
	}
	unit, err := unitName("date_diff", args[2])
	if err != nil {
		return nil, err
	}

	gap := to.Sub(from)
	switch unit {
	case "second":
		return int(gap / time.Second), nil
	case "minute":
		return int(gap / time.Minute), nil
	case "hour":
		return int(gap / time.Hour), nil
	case "day":
		return int(gap / (24 * time.Hour)), nil
	case "week":
		return int(gap / (7 * 24 * time.Hour)), nil
	}

	// Months and years are counted on the calendar: whole months that have
	// fully passed.
	sign := 1
	if to.Before(from) {
		from, to, sign = to, from, -1
	}
	months := (to.Year()-from.Year())*12 + int(to.Month()) - int(from.Month())
	if addMonths(from, months).After(to) {
		months--
	}
	if unit == "year" {
		months /= 12
	}
	return sign * months, nil
}

// datePart implements date_part(when, part): one field of a moment as a
// number. part is year, month, day, hour, minute, second, or weekday, where
// Monday is 1 and Sunday is 7.
func datePart(args ...any) (any, error) {
	if err := argsBetween("date_part", args, 2, 2); err != nil {
		return nil, err
	}
	t, err := parseMoment("date_part", args[0])
	if err != nil {
		return nil, err
	}
	part, _ := args[1].(string)
	switch strings.ToLower(strings.TrimSpace(part)) {
	case "year":
		return t.Year(), nil
	case "month":
		return int(t.Month()), nil
	case "day":
		return t.Day(), nil
	case "hour":
		return t.Hour(), nil
	case "minute":
		return t.Minute(), nil
	case "second":
		return t.Second(), nil
	case "weekday":
		if t.Weekday() == time.Sunday {
			return 7, nil
		}
		return int(t.Weekday()), nil
	}
	return nil, fmt.Errorf(`date_part does not know the part %v; use year, month, day, hour, minute, second or weekday`, args[1])
}
