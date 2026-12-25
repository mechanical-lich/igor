package tasks

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// furthestYears is how far ahead a single run may be. Anything beyond is more
// likely a slip in the year than a plan.
const furthestYears = 5

var (
	delayRE      = regexp.MustCompile(`^(?:in )?((?:(?:\d+(?:\.\d+)?|an?|half an) ?[a-z]+(?:,? and |, | )?)+?)(?: from now)?$`)
	delayPartRE  = regexp.MustCompile(`(\d+(?:\.\d+)?|half an|an?) ?([a-z]+)`)
	delayAndRE   = regexp.MustCompile(`,? and |, `)
	isoDateRE    = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})t(\d)`)
	anyClock     = `\d{1,2}:\d{2}(?::\d{2})?(?: ?[ap](?:m|\.m\.))?|\d{1,2} ?[ap](?:m|\.m\.)`
	dayClockRE   = regexp.MustCompile(`^(?:(.*?),? )??(?:at )?(` + anyClock + `)$`)
	clockDayRE   = regexp.MustCompile(`^(?:at )?(` + anyClock + `),? (?:on )?(.+)$`)
	withSecondRE = regexp.MustCompile(`^(\d{1,2}:\d{2}):(\d{2})$`)
)

var delayUnits = map[string]time.Duration{
	"s": time.Second, "sec": time.Second, "secs": time.Second, "second": time.Second, "seconds": time.Second,
	"m": time.Minute, "min": time.Minute, "mins": time.Minute, "minute": time.Minute, "minutes": time.Minute,
	"h": time.Hour, "hr": time.Hour, "hrs": time.Hour, "hour": time.Hour, "hours": time.Hour,
}

var delayDays = map[string]int{"d": 1, "day": 1, "days": 1, "w": 7, "week": 7, "weeks": 7}

// ParseMoment reads when a single run is to happen: a delay such as "in 10
// minutes", or a time of day with or without a day, such as "tomorrow at
// 09:00", "friday at 9am" or "2026-12-25 09:00". A time of day alone means the
// next time it comes round. The moment must be in the future.
func ParseMoment(text string, now time.Time) (time.Time, error) {
	at, err := parseMoment(text, now)
	if err != nil {
		return time.Time{}, err
	}
	shown := OneLine(text, 60)
	if !at.After(now) {
		return time.Time{}, fmt.Errorf(`%q has passed: it is now %s. Give a later moment, such as "in 10 minutes" or "tomorrow at 09:00"`, shown, now.Format("Mon 2006-01-02 15:04"))
	}
	if at.After(now.AddDate(furthestYears, 0, 0)) {
		return time.Time{}, fmt.Errorf(`%q is more than %d years away; give a moment such as "in 10 minutes" or "tomorrow at 09:00"`, shown, furthestYears)
	}
	return at, nil
}

func parseMoment(text string, now time.Time) (time.Time, error) {
	trimmed := strings.TrimSpace(text)
	// A time with its own zone says exactly what it means.
	if at, err := time.Parse(time.RFC3339, trimmed); err == nil {
		return at.In(now.Location()), nil
	}
	lower := strings.Join(strings.Fields(strings.ToLower(trimmed)), " ")
	if at, ok := parseDelay(lower, now); ok {
		return at, nil
	}

	bad := fmt.Errorf(`%q is not a clear moment; use a delay such as "in 10 minutes", or a day and time such as "today at 17:30", "tomorrow at 09:00", "friday at 9am" or "2026-12-25 09:00"`, OneLine(text, 60))
	lower = isoDateRE.ReplaceAllString(lower, "$1 $2")
	day, clock := "", ""
	if m := dayClockRE.FindStringSubmatch(lower); m != nil {
		day, clock = m[1], m[2]
	} else if m := clockDayRE.FindStringSubmatch(lower); m != nil {
		clock, day = m[1], m[2]
	} else {
		return time.Time{}, bad
	}
	seconds := 0
	if m := withSecondRE.FindStringSubmatch(clock); m != nil && day != "" {
		clock = m[1]
		if seconds, _ = strconv.Atoi(m[2]); seconds > 59 {
			return time.Time{}, bad
		}
	}
	hour, minute, err := parseClock(clock)
	if err != nil {
		return time.Time{}, bad
	}
	day = strings.TrimPrefix(day, "on ")
	if day == "" || day == "at" {
		return Timing{At: clock}.nextClock(now), nil
	}
	date, ok := parseDate(day, hour, minute, now)
	if !ok {
		return time.Time{}, bad
	}
	return onDate(date, hour, minute, now.Location()).Add(time.Duration(seconds) * time.Second), nil
}

// parseDelay reads "in 10 minutes", "2h", "1 hour and 30 minutes" and the like.
// Days and weeks go by the calendar, so "in 1 day" is this time tomorrow even
// if the clocks change.
func parseDelay(lower string, now time.Time) (time.Time, bool) {
	m := delayRE.FindStringSubmatch(lower)
	if m == nil {
		return time.Time{}, false
	}
	days, rest := 0, time.Duration(0)
	for _, part := range delayPartRE.FindAllStringSubmatch(delayAndRE.ReplaceAllString(m[1], " "), -1) {
		amount := 1.0
		switch part[1] {
		case "a", "an":
		case "half an":
			amount = 0.5
		default:
			amount, _ = strconv.ParseFloat(part[1], 64)
		}
		if amount > 1e6 { // years even in seconds, and it could overflow
			return time.Time{}, false
		}
		if unit, ok := delayUnits[part[2]]; ok {
			rest += time.Duration(amount * float64(unit))
		} else if n, ok := delayDays[part[2]]; ok && amount == float64(int(amount)) {
			days += int(amount) * n
		} else {
			return time.Time{}, false
		}
	}
	return now.AddDate(0, 0, days).Add(rest), true
}

// parseDate reads a day and returns its date, as midnight UTC. A day of the
// week is the next one on which the given time is still to come. "Next friday"
// is refused, because people disagree about which that is.
func parseDate(day string, hour, minute int, now time.Time) (time.Time, bool) {
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	switch day {
	case "today":
		return today, true
	case "tomorrow":
		return today.AddDate(0, 0, 1), true
	}
	// "fridays" would mean every one of them.
	if which := daySpellings[day]; len(which) == 1 && !strings.HasSuffix(day, "days") {
		at := Timing{At: fmt.Sprintf("%02d:%02d", hour, minute), Days: Days{dayNames[which[0]]}}.nextClock(now)
		return time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC), true
	}
	day = strings.ReplaceAll(day, ",", "")
	// Dates such as 03/04/2027 are left out: which is the month?
	for _, layout := range []string{"2006-01-02", "2 January 2006", "2 Jan 2006", "January 2 2006", "Jan 2 2006"} {
		if date, err := time.Parse(layout, day); err == nil {
			return date, true
		}
	}
	return time.Time{}, false
}
