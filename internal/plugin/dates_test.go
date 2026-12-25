package plugin

import (
	"strings"
	"testing"
	"time"
)

// fixClock sets the plugin clock to a known moment in a zone five hours
// behind UTC, so local and UTC results differ visibly.
func fixClock(t *testing.T) {
	t.Helper()
	zone := time.FixedZone("TEST", -5*3600)
	clock = func() time.Time { return time.Date(2026, 12, 24, 19, 36, 3, 0, zone) }
	t.Cleanup(func() { clock = time.Now })
}

func must(t *testing.T, fn func(...any) (any, error), args ...any) any {
	t.Helper()
	got, err := fn(args...)
	if err != nil {
		t.Fatalf("unexpected error for %v: %v", args, err)
	}
	return got
}

func TestNowTodayTimestamp(t *testing.T) {
	fixClock(t)
	if got := must(t, dateNow); got != "2026-12-24T19:36:03-05:00" {
		t.Errorf("now() = %v", got)
	}
	if got := must(t, dateNow, "UTC"); got != "2026-12-25T00:36:03Z" {
		t.Errorf(`now("utc") = %v`, got)
	}
	if got := must(t, dateToday); got != "2026-12-24" {
		t.Errorf("today() = %v", got)
	}
	want := int(clock().Unix())
	if got := must(t, dateTimestamp); got != want {
		t.Errorf("timestamp() = %v, want %d", got, want)
	}
	// The same moment written two ways has the same timestamp.
	if a, b := must(t, dateTimestamp, "2026-12-24T19:36:03-05:00"), must(t, dateTimestamp, "2026-12-25T00:36:03Z"); a != want || b != want {
		t.Errorf("timestamps %v and %v, want %d", a, b, want)
	}
	if _, err := dateNow("mars"); err == nil {
		t.Error(`now("mars") should be refused`)
	}
}

func TestDateFormat(t *testing.T) {
	fixClock(t)
	cases := map[string]string{
		"YYYY-MM-DD":             "2026-12-24",
		"YYYY-MM-DD_HH-mm-ss":    "2026-12-24_19-36-03",
		"DD/MM/YY HH:mm":         "24/12/26 19:36",
		"ddd D MMM YYYY":         "Thu D Dec 2026",
		"dddd, MMMM DD":          "Thursday, December 24",
		"[summary-]YYYYMMDD.csv": "summary-20261224.csv",
		"report.txt":             "report.txt",
	}
	for pattern, want := range cases {
		if got := must(t, dateFormat, "2026-12-24T19:36:03-05:00", pattern); got != want {
			t.Errorf("date_format(%q) = %q, want %q", pattern, got, want)
		}
	}
	// A bare date, a zoneless time and a number of seconds are all accepted.
	if got := must(t, dateFormat, "2026-03-09", "DD MMM YYYY HH:mm"); got != "09 Mar 2026 00:00" {
		t.Errorf("bare date formatted as %q", got)
	}
	if got := must(t, dateFormat, "2026-03-09 08:05:00", "HH:mm"); got != "08:05" {
		t.Errorf("zoneless time formatted as %q", got)
	}
	if got := must(t, dateFormat, int(clock().Unix()), "YYYY-MM-DD HH:mm"); got != "2026-12-24 19:36" {
		t.Errorf("seconds formatted as %q", got)
	}
	if _, err := dateFormat("next tuesday", "YYYY"); err == nil || !strings.Contains(err.Error(), "cannot read") {
		t.Errorf("an unreadable date should be reported clearly, got %v", err)
	}
}

func TestDateAdd(t *testing.T) {
	fixClock(t)
	cases := []struct {
		when   string
		amount int
		unit   string
		want   string
	}{
		{"2026-12-24T19:36:03-05:00", 90, "seconds", "2026-12-24T19:37:33-05:00"},
		{"2026-12-24T19:36:03-05:00", -30, "minutes", "2026-12-24T19:06:03-05:00"},
		{"2026-12-24T19:36:03-05:00", 12, "hours", "2026-12-25T07:36:03-05:00"},
		{"2026-12-24", -90, "days", "2026-09-25T00:00:00-05:00"},
		{"2026-12-24", 1, "week", "2026-12-31T00:00:00-05:00"},
		{"2026-01-31", 1, "month", "2026-02-28T00:00:00-05:00"}, // clamps, no spill into March
		{"2024-01-31", 1, "month", "2024-02-29T00:00:00-05:00"}, // leap year
		{"2026-03-31", -1, "month", "2026-02-28T00:00:00-05:00"},
		{"2024-02-29", 1, "year", "2025-02-28T00:00:00-05:00"},
		{"2026-12-24", 1, "Months", "2027-01-24T00:00:00-05:00"},
	}
	for _, c := range cases {
		if got := must(t, dateAdd, c.when, c.amount, c.unit); got != c.want {
			t.Errorf("date_add(%s, %d, %s) = %v, want %s", c.when, c.amount, c.unit, got, c.want)
		}
	}
	if _, err := dateAdd("2026-12-24", 1.5, "days"); err == nil {
		t.Error("a fractional amount should be refused")
	}
	if _, err := dateAdd("2026-12-24", 1, "fortnights"); err == nil || !strings.Contains(err.Error(), "weeks") {
		t.Errorf("an unknown unit should list the valid ones, got %v", err)
	}
}

func TestDateDiff(t *testing.T) {
	fixClock(t)
	cases := []struct {
		from, to, unit string
		want           int
	}{
		{"2026-12-24T19:00:00Z", "2026-12-24T19:01:30Z", "seconds", 90},
		{"2026-12-24T19:00:00Z", "2026-12-24T21:59:00Z", "hours", 2},
		{"2026-09-01", "2026-12-24", "days", 114},
		{"2026-12-24", "2026-09-01", "days", -114},
		{"2026-12-01", "2026-12-24", "weeks", 3},
		{"2026-01-31", "2026-02-28", "months", 1},
		{"2026-01-15", "2026-03-14", "months", 1},
		{"2026-01-15", "2026-03-15", "months", 2},
		{"2026-03-15", "2026-01-15", "months", -2},
		{"2020-06-01", "2026-05-31", "years", 5},
		{"2020-06-01", "2026-06-01", "years", 6},
		// Moments in different zones are compared as moments, not as text.
		{"2026-12-24T19:36:03-05:00", "2026-12-25T00:36:03Z", "seconds", 0},
	}
	for _, c := range cases {
		if got := must(t, dateDiff, c.from, c.to, c.unit); got != c.want {
			t.Errorf("date_diff(%s, %s, %s) = %v, want %d", c.from, c.to, c.unit, got, c.want)
		}
	}
}

func TestDatePart(t *testing.T) {
	fixClock(t)
	when := "2026-12-24T19:36:03-05:00" // a Thursday
	want := map[string]int{"year": 2026, "month": 12, "day": 24, "hour": 19, "minute": 36, "second": 3, "weekday": 4}
	for part, n := range want {
		if got := must(t, datePart, when, part); got != n {
			t.Errorf("date_part(%s) = %v, want %d", part, got, n)
		}
	}
	if got := must(t, datePart, "2026-12-27", "weekday"); got != 7 {
		t.Errorf("Sunday should be weekday 7, got %v", got)
	}
	if _, err := datePart(when, "century"); err == nil {
		t.Error("an unknown part should be refused")
	}
}
