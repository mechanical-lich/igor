package tasks

import (
	"fmt"
	"regexp"
	"strings"
	"time"
)

// repeat is what a value says about repeating, whichever field it is in: a
// gap, a time of day, or neither.
type repeat struct {
	gap time.Duration
	// text is the gap or the time of day in a form that Normal accepts.
	text string
	// explicit means the words themselves say how it repeats, as "every 15m"
	// and "every day at 08:00" do. "15m" alone could be a delay, and "08:00"
	// alone a gap of eight hours.
	explicit bool
}

func (r repeat) clock() bool { return r.gap == 0 && r.text != "" }

var everyDayAtRE = regexp.MustCompile(`^(?:every ?day|daily|day)(?: at)? `)

func readRepeat(value string) repeat {
	text := strings.Join(strings.Fields(strings.ToLower(value)), " ")
	clock := everyDayAtRE.ReplaceAllString(text, "")
	everyDay := clock != text
	text, every := strings.CutPrefix(text, "every ")
	if !everyDay {
		clock = strings.TrimPrefix(text, "at ")
	}
	if hour, minute, err := parseClock(clock); err == nil {
		return repeat{text: fmt.Sprintf("%02d:%02d", hour, minute), explicit: everyDay}
	}
	if gap, err := ParseInterval(text); err == nil {
		return repeat{gap: gap, text: text, explicit: every}
	}
	// Spelled out, as in "15 minutes". With "in" or "from now" it is a delay
	// before one run, not a gap. The date has no clock change near it.
	if strings.HasPrefix(text, "in ") || strings.HasSuffix(text, " from now") {
		return repeat{}
	}
	from := time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	until, ok := parseDelay(text, from)
	if !ok {
		return repeat{}
	}
	gap := until.Sub(from)
	short := intervalText(gap)
	if _, err := ParseInterval(short); err != nil {
		return repeat{}
	}
	return repeat{gap: gap, text: short, explicit: every}
}

// intervalText writes a gap the short way, such as "15m", "1h30m" or "2d".
func intervalText(gap time.Duration) string {
	if day := 24 * time.Hour; gap >= day && gap%day == 0 {
		return fmt.Sprintf("%dd", gap/day)
	}
	text := gap.String()
	if strings.HasSuffix(text, "m0s") {
		text = strings.TrimSuffix(text, "0s")
	}
	if strings.HasSuffix(text, "h0m") {
		text = strings.TrimSuffix(text, "0m")
	}
	return text
}

// Tidy returns a timing without two slips that leave no doubt about what was
// meant, for calls from a model: the same timing given in both Every and At,
// and one in the wrong field whose own words say how it repeats, such as At
// "every 15m". Anything else is left as it is for Normal to accept or refuse.
func (t Timing) Tidy() Timing {
	every, at := readRepeat(t.Every), readRepeat(t.At)
	if (every.clock() && every.explicit) || (at.clock() && at.explicit) {
		// "Every day at 08:00" and days of ["mon"] contradict each other.
		if days, err := parseDays(t.Days); err != nil || len(days) > 0 {
			return t
		}
	}
	noEvery, noAt := strings.TrimSpace(t.Every) == "", strings.TrimSpace(t.At) == ""
	switch {
	case noAt && every.gap > 0,
		noEvery && at.gap > 0 && at.explicit,
		every.gap > 0 && every.gap == at.gap:
		text := every.text
		if noEvery {
			text = at.text
		}
		return Timing{Every: text, Days: t.Days}
	case noEvery && at.clock(),
		noAt && every.clock() && every.explicit,
		every.clock() && at.clock() && every.text == at.text:
		text := at.text
		if noAt {
			text = every.text
		}
		return Timing{At: text, Days: t.Days}
	}
	return t
}

// Moment reads a timing that names a single moment, such as At "tomorrow at
// 09:00", where a repeating one belongs. If both fields are given they must
// name the same moment. A time of day is not a moment, since it comes round
// every day, and nor is a gap in Every, which is where gaps go.
func (t Timing) Moment(now time.Time) (moment time.Time, text string, ok bool) {
	for i, value := range []string{t.At, t.Every} {
		if strings.TrimSpace(value) == "" {
			continue
		}
		if r := readRepeat(value); r.clock() || (r.gap > 0 && i == 1) {
			return time.Time{}, "", false
		}
		at, err := ParseMoment(value, now)
		if err != nil || (ok && !at.Equal(moment)) {
			return time.Time{}, "", false
		}
		moment, text, ok = at, value, true
	}
	return moment, text, ok
}

// otherField is the end of an error about a value of one kind in the field for
// the other, or empty if it is not that.
func otherField(value string, wantGap bool) string {
	switch r := readRepeat(value); {
	case wantGap && r.gap > 0:
		return fmt.Sprintf(`. For a fixed gap use "every" instead, as in {"every": %q}`, r.text)
	case !wantGap && r.clock():
		return fmt.Sprintf(`. For a time of day use "at" instead, as in {"at": %q}`, r.text)
	}
	return ""
}
