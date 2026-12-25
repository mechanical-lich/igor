package tasks

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Timing says when a schedule runs: either Every, a fixed gap between runs, or
// At, a time of day, with Days if it is not every day.
type Timing struct {
	// Every is the gap between runs, such as "12h", "30m" or "1d".
	Every string `json:"every,omitempty"`
	// At is a 24-hour local time, such as "08:00".
	At string `json:"at,omitempty"`
	// Days limits At to some days of the week, such as "mon" and "wed". Empty
	// means every day.
	Days Days `json:"days,omitempty"`
}

// Days is a list of days of the week. In JSON it may also be a single string,
// such as "weekdays", because both people and models write it that way.
type Days []string

// UnmarshalJSON accepts a list of strings or one string.
func (d *Days) UnmarshalJSON(data []byte) error {
	var one string
	if json.Unmarshal(data, &one) == nil {
		*d = nil
		if one != "" {
			*d = Days{one}
		}
		return nil
	}
	var list []string
	if err := json.Unmarshal(data, &list); err != nil {
		return errors.New(`"days" must be a list of day names, such as ["mon", "wed"]`)
	}
	*d = list
	return nil
}

// Normal checks a timing and returns it in its standard spelling: At as
// "HH:MM", and Days as three-letter names from Monday on, or empty for all of
// them. Files written by hand and calls from a model both spell these freely.
func (t Timing) Normal() (Timing, error) {
	every, at := strings.TrimSpace(t.Every), strings.TrimSpace(t.At)
	switch {
	case every != "" && at != "":
		return t, errors.New(`give either "every" or "at", not both: for a time of day keep "at" and remove "every", as in {"at": "08:00"}; for a fixed gap keep "every", as in {"every": "12h"}`)
	case every == "" && at == "":
		return t, errors.New(`say when to run: give "at" for a time of day, as in {"at": "08:00", "days": ["weekdays"]}, or "every" for a fixed gap, as in {"every": "12h"}`)
	case every != "":
		if len(t.Days) > 0 {
			return t, errors.New(`"days" only works with "at": give a time of day, as in {"at": "08:00", "days": ["mon"]}, or remove "days"`)
		}
		if _, err := ParseInterval(every); err != nil {
			return t, fmt.Errorf("%w%s", err, otherField(every, false))
		}
		return Timing{Every: every}, nil
	}
	hour, minute, err := parseClock(at)
	if err != nil {
		return t, fmt.Errorf("%w%s", err, otherField(at, true))
	}
	days, err := parseDays(t.Days)
	if err != nil {
		return t, err
	}
	return Timing{At: fmt.Sprintf("%02d:%02d", hour, minute), Days: days}, nil
}

// Next returns the first time to run after now. planned is when the schedule
// was last due to run, which keeps an interval to its original times; a time
// of day does not need it.
//
// Either way the answer is in the future however long ago planned was, so a
// server that was off for days does one run on its return, not all it missed.
func (t Timing) Next(planned, now time.Time) (time.Time, error) {
	t, err := t.Normal()
	if err != nil {
		return time.Time{}, err
	}
	if t.At != "" {
		return t.nextClock(now), nil
	}
	gap, err := ParseInterval(t.Every)
	if err != nil {
		return time.Time{}, err
	}
	return NextRun(planned, gap, now), nil
}

// nextClock works for a timing in its standard form that has a time of day.
func (t Timing) nextClock(now time.Time) time.Time {
	hour, minute, _ := parseClock(t.At)
	wanted := map[string]bool{}
	for _, d := range t.Days {
		wanted[d] = true
	}
	year, month, day := now.Date()
	for i := 0; ; i++ {
		// The calendar date alone, in UTC so that nothing can shift it.
		date := time.Date(year, month, day+i, 0, 0, 0, 0, time.UTC)
		if len(wanted) > 0 && !wanted[dayNames[(int(date.Weekday())+6)%7]] {
			continue
		}
		if at := onDate(date, hour, minute, now.Location()); at.After(now) {
			return at
		}
	}
}

// onDate returns the moment a clock in loc shows a time on a date. It gives
// exactly one answer on the days the clocks change too: a time that comes
// round twice means the first of them, and one that is skipped is moved later
// by as much as the clocks were, so 02:30 becomes 03:30. time.Date alone does
// not promise which it picks.
func onDate(date time.Time, hour, minute int, loc *time.Location) time.Time {
	asked := date.Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute)
	near := time.Date(date.Year(), date.Month(), date.Day(), hour, minute, 0, 0, loc)
	with := func(other time.Time) time.Time {
		_, offset := other.Zone()
		return asked.Add(-time.Duration(offset) * time.Second).In(loc)
	}
	before, after := with(near.Add(-12*time.Hour)), with(near.Add(12*time.Hour))
	right := func(t time.Time) bool {
		return t.Day() == asked.Day() && t.Hour() == hour && t.Minute() == minute
	}
	if !right(before) && right(after) {
		return after
	}
	return before
}

// InWords describes a timing for a person, such as "every 12h", "every day at
// 08:00" or "Mon to Fri at 09:00".
func (t Timing) InWords() string {
	normal, err := t.Normal()
	switch {
	case err != nil:
		return "not valid"
	case normal.Every != "":
		return "every " + normal.Every
	case len(normal.Days) == 0:
		return "every day at " + normal.At
	}
	names := make([]string, len(normal.Days))
	for i, d := range normal.Days {
		names[i] = strings.ToUpper(d[:1]) + d[1:]
	}
	last := len(names) - 1
	days := ""
	switch {
	case last == 0:
		days = "every " + names[0]
	case last >= 2 && dayIndex(normal.Days[last])-dayIndex(normal.Days[0]) == last:
		days = names[0] + " to " + names[last]
	default:
		days = strings.Join(names[:last], ", ") + " and " + names[last]
	}
	return days + " at " + normal.At
}

var (
	clock24RE = regexp.MustCompile(`^(\d{1,2}):(\d{2})(?::00)?$`)
	clock12RE = regexp.MustCompile(`^(\d{1,2})(?::(\d{2}))? ?(am|pm|a\.m\.|p\.m\.)$`)
)

// parseClock reads a time of day such as "08:00", "8:00", "8am" or "8:30 pm".
// Without am or pm it is a 24-hour time. A bare "8" is refused, because it
// could be either half of the day.
func parseClock(text string) (hour, minute int, err error) {
	bad := fmt.Errorf(`%q is not a clear time of day; use 24-hour time such as "08:00" or "20:30", or "8am" or "8:30 pm"`, OneLine(text, 40))
	lower := strings.Join(strings.Fields(strings.ToLower(text)), " ")
	if m := clock24RE.FindStringSubmatch(lower); m != nil {
		hour, _ = strconv.Atoi(m[1])
		minute, _ = strconv.Atoi(m[2])
		if hour > 23 || minute > 59 {
			return 0, 0, bad
		}
		return hour, minute, nil
	}
	m := clock12RE.FindStringSubmatch(lower)
	if m == nil {
		return 0, 0, bad
	}
	hour, _ = strconv.Atoi(m[1])
	minute, _ = strconv.Atoi(m[2]) // "" is 0
	if hour < 1 || hour > 12 || minute > 59 {
		return 0, 0, bad
	}
	hour %= 12 // 12am is midnight and 12pm is noon
	if m[3][0] == 'p' {
		hour += 12
	}
	return hour, minute, nil
}

var dayNames = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}

var daySpellings = map[string][]int{
	"mon": {0}, "monday": {0}, "mondays": {0},
	"tue": {1}, "tues": {1}, "tuesday": {1}, "tuesdays": {1},
	"wed": {2}, "weds": {2}, "wednesday": {2}, "wednesdays": {2},
	"thu": {3}, "thur": {3}, "thurs": {3}, "thursday": {3}, "thursdays": {3},
	"fri": {4}, "friday": {4}, "fridays": {4},
	"sat": {5}, "saturday": {5}, "saturdays": {5},
	"sun": {6}, "sunday": {6}, "sundays": {6},
	"weekday": {0, 1, 2, 3, 4}, "weekdays": {0, 1, 2, 3, 4},
	"weekend": {5, 6}, "weekends": {5, 6},
	"daily": {0, 1, 2, 3, 4, 5, 6}, "everyday": {0, 1, 2, 3, 4, 5, 6},
}

func dayIndex(name string) int { return daySpellings[name][0] }

var (
	everyDayRE = regexp.MustCompile(`\bevery day\b`)
	dayRangeRE = regexp.MustCompile(`\s*(?:-|–|\bto\b|\bthrough\b)\s*`)
)

// parseDays reads day names, "weekdays", "weekends", "daily" and ranges such
// as "mon-fri", in any mixture, into the standard names. All seven days, or
// none given, come back as an empty list.
func parseDays(given Days) (Days, error) {
	var on [7]bool
	any := false
	for _, entry := range given {
		bad := fmt.Errorf(`%q is not a day; use names such as ["mon", "wed", "fri"], or "weekdays", "weekends" or "daily"`, OneLine(entry, 40))
		text := everyDayRE.ReplaceAllString(strings.ToLower(entry), "daily")
		text = dayRangeRE.ReplaceAllString(text, "-")
		found := false
		for _, word := range strings.FieldsFunc(text, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
			if word == "and" || word == "every" {
				continue
			}
			first, last, isRange := strings.Cut(word, "-")
			days, ok := daySpellings[first]
			if isRange && ok {
				end, endOK := daySpellings[last]
				if !endOK || len(days) != 1 || len(end) != 1 {
					return nil, bad
				}
				from := days[0]
				days = nil
				for d := from; ; d = (d + 1) % 7 { // "sat-mon" goes past Sunday
					days = append(days, d)
					if d == end[0] {
						break
					}
				}
			}
			if !ok {
				return nil, bad
			}
			for _, d := range days {
				on[d] = true
			}
			found = true
		}
		if !found {
			return nil, bad
		}
		any = true
	}
	var out Days
	for i, name := range dayNames {
		if on[i] {
			out = append(out, name)
		}
	}
	if !any || len(out) == 7 {
		return nil, nil
	}
	return out, nil
}
