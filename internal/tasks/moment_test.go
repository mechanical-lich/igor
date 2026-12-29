package tasks

import (
	"strings"
	"testing"
	"time"
)

func TestParseMoment(t *testing.T) {
	const layout = "Mon 2006-01-02 15:04:05 -0700"
	// Thursday 24 December 2026, 10:00:30, in New York.
	now := time.Date(2026, 12, 24, 10, 0, 30, 0, zone(t, "America/New_York"))
	for in, want := range map[string]string{
		"in 10 minutes": "Thu 2026-12-24 10:10:30", "10 minutes": "Thu 2026-12-24 10:10:30", "10m": "Thu 2026-12-24 10:10:30",
		"In 10 Minutes": "Thu 2026-12-24 10:10:30", "10 mins from now": "Thu 2026-12-24 10:10:30", "in 2h": "Thu 2026-12-24 12:00:30",
		"in 1h30m": "Thu 2026-12-24 11:30:30", "in 1 hour and 30 minutes": "Thu 2026-12-24 11:30:30", "in 1.5 hours": "Thu 2026-12-24 11:30:30",
		"in an hour": "Thu 2026-12-24 11:00:30", "in half an hour": "Thu 2026-12-24 10:30:30", "in 90 seconds": "Thu 2026-12-24 10:02:00",
		"in 2 days": "Sat 2026-12-26 10:00:30", "in a week": "Thu 2026-12-31 10:00:30", "in 1 day, 2 hours": "Fri 2026-12-25 12:00:30",

		"at 11am": "Thu 2026-12-24 11:00:00", "11:00": "Thu 2026-12-24 11:00:00", "at 9am": "Fri 2026-12-25 09:00:00", "8:30 pm": "Thu 2026-12-24 20:30:00",
		"today at 17:30": "Thu 2026-12-24 17:30:00", "tomorrow at 09:00": "Fri 2026-12-25 09:00:00", "tomorrow 9am": "Fri 2026-12-25 09:00:00",
		"9am tomorrow": "Fri 2026-12-25 09:00:00", "at 9:15 a.m. on Monday": "Mon 2026-12-28 09:15:00", "Friday at 9am": "Fri 2026-12-25 09:00:00",
		"thursday at 11:00": "Thu 2026-12-24 11:00:00", "on thu at 9am": "Thu 2026-12-31 09:00:00",

		"2026-12-25 09:00": "Fri 2026-12-25 09:00:00", "2026-12-25T09:00": "Fri 2026-12-25 09:00:00", "2026-12-25T09:00:15": "Fri 2026-12-25 09:00:15",
		"2026-12-25 at 9am": "Fri 2026-12-25 09:00:00", "2026-12-25T14:00:00Z": "Fri 2026-12-25 09:00:00", "2026-12-25T09:00:00-05:00": "Fri 2026-12-25 09:00:00",
		"December 25, 2026 at 9am": "Fri 2026-12-25 09:00:00", "25 dec 2026, 09:00": "Fri 2026-12-25 09:00:00", "2027-01-01 00:00": "Fri 2027-01-01 00:00:00",
	} {
		got, err := ParseMoment(in, now)
		if err != nil || got.Format(layout) != want+" -0500" {
			t.Errorf("%q: got %s, %v; want %s", in, got.Format(layout), err, want)
		}
	}
	for _, bad := range []string{
		"", "soon", "now", "tomorrow", "friday", "9", "at 9", "tomorrow at 9", "tonight at 8pm", "next friday at 9am", "fridays at 9am", "weekdays at 9am",
		"in 10", "in -5 minutes", "in 1 month", "in 1.5 days", "in 99999999 days", "in ten minutes", "in 5 bananas", "03/04/2027 09:00", "2027-02-30 09:00",
		"december 25 at 9am", "2026-12-25", "25:00", "tomorrow at 24:00", "13:00 pm", "tomorrow at 13pm", "every day at 09:00", "today at 09:00\x1b[2J",
	} {
		if got, err := ParseMoment(bad, now); err == nil || !strings.Contains(err.Error(), `is not a clear moment`) || !strings.Contains(err.Error(), `"in 10 minutes"`) || strings.Contains(err.Error(), "\x1b") {
			t.Errorf("%q should be refused with an example, got %v, %v", bad, got, err)
		}
	}
	for in, want := range map[string]string{
		"today at 09:00": "it is now Thu 2026-12-24 10:00", "2026-12-24 10:00": "has passed", "2020-01-01 09:00": "has passed",
		"in 0 minutes": "has passed", "2099-12-25 09:00": "more than 5 years away",
	} {
		if _, err := ParseMoment(in, now); err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), `"tomorrow at 09:00"`) {
			t.Errorf("%q: got %v, want %q", in, err, want)
		}
	}

	// The clocks go forward at 02:00 on 8 March 2026.
	now = time.Date(2026, 3, 7, 12, 0, 0, 0, now.Location())
	for in, want := range map[string]string{
		"tomorrow at 08:00": "Sun 2026-03-08 08:00:00 -0400", "tomorrow at 02:30": "Sun 2026-03-08 03:30:00 -0400",
		"in 1 day": "Sun 2026-03-08 12:00:00 -0400", "in 24 hours": "Sun 2026-03-08 13:00:00 -0400",
	} {
		if got, err := ParseMoment(in, now); err != nil || got.Format(layout) != want {
			t.Errorf("%q: got %s, %v; want %s", in, got.Format(layout), err, want)
		}
	}
}

func TestOneOffsCountAsSchedules(t *testing.T) {
	s, tick := store(t)
	once, err := s.AddOnce(pluginWork("report", ""), start.Add(time.Hour), version("f00d"), 2)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Task(once.ID); !got.Waiting() || !got.NotBefore.Equal(start.Add(time.Hour)) || got.Fingerprint != "f00d" {
		t.Errorf("came back as %+v", got)
	}
	if _, err := s.AddSchedule(pluginWork("report", ""), Timing{Every: "1h"}, version(""), 2); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddOnce(prompt("x"), start.Add(time.Hour), version(""), 2); err == nil || !strings.Contains(err.Error(), "limit is 2") {
		t.Errorf("a third: %v", err)
	}
	// It does not take up the queue for background work.
	if _, err := s.EnqueueBackground(prompt("x"), 1); err != nil {
		t.Error(err)
	}

	details, _ := s.Details(once.ID)
	if !strings.Contains(s.Listing(), "to run once, on Thu 2026-12-24 10:00") || !strings.Contains(details, "Runs:      once, on Thu 2026-12-24 10:00") {
		t.Errorf("described as:\n%s\n%s", s.Listing(), details)
	}
	tick(2 * time.Hour)
	if !strings.Contains(s.Listing(), "once, due now") {
		t.Errorf("overdue:\n%s", s.Listing())
	}
	if said, err := s.Cancel(once.ID); err != nil || !strings.Contains(said, "before it started") || s.Pending() != 1 {
		t.Errorf("cancel: %q, %v; %d pending", said, err, s.Pending())
	}
}
