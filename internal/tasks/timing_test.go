package tasks

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // the tests must not depend on the computer having it
)

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func TestNextTimeOfDay(t *testing.T) {
	const layout = "Mon 2006-01-02 15:04:05 MST"
	for name, c := range map[string]struct {
		zone, now, at string
		days          Days
		want          string
	}{
		"just before":            {"UTC", "2026-12-24 07:59:59", "08:00", nil, "Thu 2026-12-24 08:00:00 UTC"},
		"exactly at the time":    {"UTC", "2026-12-24 08:00:00", "08:00", nil, "Fri 2026-12-25 08:00:00 UTC"},
		"just after":             {"UTC", "2026-12-24 08:00:01", "08:00", nil, "Fri 2026-12-25 08:00:00 UTC"},
		"weekday over a weekend": {"UTC", "2026-12-25 09:00:00", "09:00", Days{"weekdays"}, "Mon 2026-12-28 09:00:00 UTC"},
		"same day next week":     {"UTC", "2026-12-24 09:00:00", "09:00", Days{"thu"}, "Thu 2026-12-31 09:00:00 UTC"},
		"later the same day":     {"UTC", "2026-12-24 08:59:00", "09:00", Days{"thu"}, "Thu 2026-12-24 09:00:00 UTC"},
		"end of a month":         {"UTC", "2027-02-28 09:00:00", "08:00", nil, "Mon 2027-03-01 08:00:00 UTC"},
		"leap day":               {"UTC", "2028-02-28 09:00:00", "08:00", nil, "Tue 2028-02-29 08:00:00 UTC"},
		"end of a year":          {"UTC", "2026-12-31 09:00:00", "08:00", nil, "Fri 2027-01-01 08:00:00 UTC"},
		"midnight":               {"UTC", "2026-12-31 23:59:00", "00:00", nil, "Fri 2027-01-01 00:00:00 UTC"},

		// New York: clocks go forward at 02:00 on 8 March 2026 and back at
		// 02:00 on 1 November.
		"over the spring change":     {"America/New_York", "2026-03-07 08:00:00", "08:00", nil, "Sun 2026-03-08 08:00:00 EDT"},
		"over the autumn change":     {"America/New_York", "2026-10-31 08:00:00", "08:00", nil, "Sun 2026-11-01 08:00:00 EST"},
		"before the spring change":   {"America/New_York", "2026-03-08 00:10:00", "01:30", nil, "Sun 2026-03-08 01:30:00 EST"},
		"skipped time moves later":   {"America/New_York", "2026-03-07 12:00:00", "02:30", nil, "Sun 2026-03-08 03:30:00 EDT"},
		"skipped time is back after": {"America/New_York", "2026-03-08 03:30:00", "02:30", nil, "Mon 2026-03-09 02:30:00 EDT"},
		"repeated time is the first": {"America/New_York", "2026-10-31 12:00:00", "01:30", nil, "Sun 2026-11-01 01:30:00 EDT"},
		"repeated time runs once":    {"America/New_York", "2026-11-01 01:30:00", "01:30", nil, "Mon 2026-11-02 01:30:00 EST"},
		"other hemisphere":           {"Australia/Sydney", "2026-10-03 12:00:00", "02:15", nil, "Sun 2026-10-04 03:15:00 AEDT"},
		"half-hour change":           {"Australia/Lord_Howe", "2026-10-03 12:00:00", "02:15", nil, "Sun 2026-10-04 02:45:00 +11"},
	} {
		now, err := time.ParseInLocation("2006-01-02 15:04:05", c.now, zone(t, c.zone))
		if err != nil {
			t.Fatal(err)
		}
		got, err := Timing{At: c.at, Days: c.days}.Next(time.Time{}, now)
		if err != nil || got.Format(layout) != c.want {
			t.Errorf("%s: got %s, %v; want %s", name, got.Format(layout), err, c.want)
		}
	}
}

func TestTimeOfDayAcrossAYear(t *testing.T) {
	// However the clocks change, there is exactly one run on every date.
	for _, name := range []string{"America/New_York", "Europe/London", "Australia/Lord_Howe", "Asia/Kolkata"} {
		for _, at := range []string{"00:00", "01:30", "02:15", "08:00", "23:59"} {
			now := time.Date(2025, 12, 31, 23, 59, 30, 0, zone(t, name))
			for day := range 365 {
				next, err := Timing{At: at}.Next(now, now)
				if err != nil {
					t.Fatal(err)
				}
				want := time.Date(2026, 1, 1+day, 0, 0, 0, 0, time.UTC).Format("2006-01-02")
				if got := next.Format("2006-01-02"); got != want {
					t.Fatalf("%s at %s: got %v, want a run on %s", name, at, next, want)
				}
				now = next
			}
		}
	}
}

func TestTimingSpellings(t *testing.T) {
	for in, want := range map[string]string{
		"8:00": "08:00", "08:00": "08:00", "8am": "08:00", "8 AM": "08:00", "8:30 pm": "20:30", "8:30PM": "20:30",
		" 20:05 ": "20:05", "12am": "00:00", "12pm": "12:00", "12:15 a.m.": "00:15", "0:00": "00:00", "08:00:00": "08:00",
	} {
		if got, err := (Timing{At: in}).Normal(); err != nil || got.At != want {
			t.Errorf("at %q: got %q, %v; want %q", in, got.At, err, want)
		}
	}
	for _, bad := range []string{"8", "0800", "24:00", "8:60", "8:5", "13pm", "0am", "13:00 pm", "noonish", "morning", "8.30", "-8:00", "08:00 UTC", "08:00:30"} {
		if _, err := (Timing{At: bad}).Normal(); err == nil || !strings.Contains(err.Error(), `"08:00"`) {
			t.Errorf("at %q should be refused with an example, got %v", bad, err)
		}
	}

	for in, want := range map[string]string{
		`["mon"]`: "mon", `["Monday", "WED"]`: "mon wed", `["fri", "mon", "Mondays"]`: "mon fri",
		`"weekdays"`: "mon tue wed thu fri", `["Weekends"]`: "sat sun", `"daily"`: "", `"every day"`: "", `[]`: "", `null`: "", `""`: "",
		`"mon, thurs and sat"`: "mon thu sat", `"mon-fri"`: "mon tue wed thu fri", `"Monday to Wednesday"`: "mon tue wed",
		`"sat - mon"`: "mon sat sun", `["weekdays", "sat", "sun"]`: "", `"every Tuesday"`: "tue",
	} {
		var days Days
		if err := json.Unmarshal([]byte(in), &days); err != nil {
			t.Errorf("days %s: %v", in, err)
			continue
		}
		if got, err := (Timing{At: "08:00", Days: days}).Normal(); err != nil || strings.Join(got.Days, " ") != want {
			t.Errorf("days %s: got %v, %v; want %q", in, got.Days, err, want)
		}
	}
	for _, bad := range []string{"t", "someday", "every other monday", "first monday", "mon-", "-fri", "mon-weekend", "every", "1", " ", "mon-wed-fri"} {
		if _, err := (Timing{At: "08:00", Days: Days{bad}}).Normal(); err == nil || !strings.Contains(err.Error(), `["mon", "wed", "fri"]`) {
			t.Errorf("days %q should be refused with an example, got %v", bad, err)
		}
	}
	var days Days
	if err := json.Unmarshal([]byte(`[1, 2]`), &days); err == nil || !strings.Contains(err.Error(), "day names") {
		t.Errorf("numbers should be refused: %v", err)
	}
}

func TestTimingNeedsExactlyOneForm(t *testing.T) {
	for want, timing := range map[string]Timing{
		`not both`:                    {Every: "12h", At: "08:00"},
		`say when to run`:             {},
		`"days" only works with "at"`: {Every: "12h", Days: Days{"mon"}},
	} {
		if _, err := timing.Normal(); err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), `"at": "08:00"`) {
			t.Errorf("%+v: got %v", timing, err)
		}
	}
}

func TestTimingInWords(t *testing.T) {
	for want, timing := range map[string]Timing{
		"every 12h":                 {Every: "12h"},
		"every day at 08:00":        {At: "8am"},
		"Mon to Fri at 09:00":       {At: "09:00", Days: Days{"weekdays"}},
		"Sat and Sun at 10:00":      {At: "10:00", Days: Days{"weekends"}},
		"every Mon at 09:00":        {At: "09:00", Days: Days{"monday"}},
		"Mon, Wed and Fri at 09:00": {At: "09:00", Days: Days{"fri", "wed", "mon"}},
		"Mon, Tue and Thu at 09:00": {At: "09:00", Days: Days{"mon", "tue", "thu"}},
		"Thu to Sat at 09:00":       {At: "09:00", Days: Days{"thu-sat"}},
		"not valid":                 {At: "\x1b[2J"},
	} {
		if got := timing.InWords(); got != want {
			t.Errorf("%+v: got %q, want %q", timing, got, want)
		}
	}
}

func TestTimeOfDaySchedule(t *testing.T) {
	s, tick := store(t) // Thursday 24 December, 09:00
	sch, err := s.AddSchedule(pluginWork("report", ""), Timing{At: "8am", Days: Days{"Weekdays"}}, version("f"), 5)
	if err != nil {
		t.Fatal(err)
	}
	if want := start.Add(23 * time.Hour); !sch.NextRun.Equal(want) || sch.At != "08:00" || len(sch.Days) != 5 {
		t.Errorf("saved %+v, want a first run at %v", sch, want)
	}
	path, _ := s.path(sch.ID)
	if text := readFile(t, path); !strings.Contains(text, `"at": "08:00"`) || strings.Contains(text, `"every"`) {
		t.Errorf("file:\n%s", text)
	}
	for _, get := range []func() string{s.Listing, func() string { d, _ := s.Details(sch.ID); return d }} {
		if got := get(); !strings.Contains(got, "Mon to Fri at 08:00") || !strings.Contains(got, "Fri 2026-12-25 08:00") {
			t.Errorf("description lacks the times:\n%s", got)
		}
	}

	// Paused over the weekend and Monday morning, then resumed.
	s.UpdateSchedule(sch.ID, func(sch *Schedule) error { sch.Paused = true; return nil })
	tick(4 * 24 * time.Hour) // Monday 28 December, 09:00
	got, err := s.Resume(sch.ID, version("f"))
	if err != nil || got.Paused || got.NextRun.Format("Mon 2006-01-02 15:04") != "Tue 2026-12-29 08:00" {
		t.Errorf("resumed: %+v, %v", got, err)
	}
}
