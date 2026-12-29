package tasks

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func inbox(t *testing.T, s *Store) *Inbox {
	t.Helper()
	in, err := s.Inbox(s.Seen())
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func markSeen(t *testing.T, s *Store) {
	t.Helper()
	if err := s.MarkSeen(inbox(t, s)); err != nil {
		t.Fatal(err)
	}
}

// ran records a finished run of a schedule, as the server does.
func ran(t *testing.T, s *Store, schedule string, status Status, text string) *Task {
	t.Helper()
	task, err := s.Enqueue(pluginWork("report", ""), schedule)
	if err != nil {
		t.Fatal(err)
	}
	finish(t, s, task.ID, status, text)
	s.UpdateSchedule(schedule, func(sch *Schedule) error {
		sch.Runs++
		if status == Failed {
			sch.FailedRuns++
		}
		sch.LastRun = s.Now()
		return nil
	})
	return task
}

func finish(t *testing.T, s *Store, id string, status Status, text string) {
	t.Helper()
	setStatus(t, s, id, status)
	s.UpdateTask(id, func(task *Task) error {
		if status == Failed {
			task.Error = text
		} else {
			task.Result = text
		}
		return nil
	})
}

func TestInbox(t *testing.T) {
	s, tick := store(t)
	if in := inbox(t, s); !in.Empty() || in.Text() != "" {
		t.Errorf("nothing has happened, but the inbox says %q", in.Text())
	}

	sch, _ := s.AddSchedule(pluginWork("report", ""), Timing{Every: "1h"}, version("f"), 5)
	for i := range 40 {
		tick(time.Hour)
		status, text := Done, "fine"
		if i == 10 || i == 20 {
			status, text = Failed, fmt.Sprintf("error\nnumber %d", i)
		}
		ran(t, s, sch.ID, status, text)
	}
	good, bad, cancelled := enqueue(t, s, prompt("Summarise the logs")), enqueue(t, s, prompt("Find the bug")), enqueue(t, s, prompt("Never mind"))
	enqueue(t, s, prompt("Still waiting"))
	finish(t, s, good.ID, Done, "All quiet.\nSee summary.txt")
	finish(t, s, bad.ID, Failed, "model unreachable")
	s.Cancel(cancelled.ID)

	text := inbox(t, s).Text()
	for _, want := range []string{
		"Run report (" + sch.ID + ", every 1h): 40 runs, 2 failed, last on Sat 2026-12-26 01:00\n",
		"): error number 20\n",
		"Summarise the logs (" + good.ID + ") succeeded on Sat 2026-12-26 01:00: All quiet. See summary.txt\n",
		"Find the bug (" + bad.ID + ") FAILED on Sat 2026-12-26 01:00: model unreachable\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the inbox lacks %q", want)
		}
	}
	for _, unwanted := range []string{"number 10", "Never mind", "Still waiting", "Paused"} {
		if strings.Contains(text, unwanted) {
			t.Errorf("the inbox should not mention %q", unwanted)
		}
	}
	if n := strings.Count(text, sch.ID); n != 1 {
		t.Errorf("the schedule has %d lines", n)
	}
	if t.Failed() {
		t.Log(text)
	}

	// Reading changes nothing; marking does.
	if again := inbox(t, s).Text(); again != text {
		t.Errorf("a second look differs:\n%s", again)
	}
	before := s.Seen()
	markSeen(t, s)
	if in := inbox(t, s); !in.Empty() {
		t.Errorf("already told, but the inbox says:\n%s", in.Text())
	}
	// A chat still sees what it was opened with.
	if in, _ := s.Inbox(before); in.Text() != text {
		t.Errorf("from the earlier mark:\n%s", in.Text())
	}

	// Only what is new from here on.
	tick(time.Hour)
	ran(t, s, sch.ID, Done, "fine")
	if got := inbox(t, s).Text(); !strings.Contains(got, "1 run, none failed") || strings.Contains(got, "last failure") || strings.Contains(got, "Background") {
		t.Errorf("after one more run:\n%s", got)
	}
}

func TestPausedSchedulesStayInTheInbox(t *testing.T) {
	s, tick := store(t)
	sch, _ := s.AddSchedule(pluginWork("report", ""), Timing{At: "08:00"}, version("f"), 5)
	s.UpdateSchedule(sch.ID, func(sch *Schedule) error { sch.Paused, sch.PausedReason = true, "the plugin was changed"; return nil })
	for range 3 {
		got := inbox(t, s).Text()
		if !strings.Contains(got, "the plugin was changed") || !strings.Contains(got, "igor -unpause "+sch.ID) {
			t.Errorf("the inbox should say why and how to resume:\n%s", got)
		}
		markSeen(t, s)
		tick(time.Hour)
	}
	s.Resume(sch.ID, version("f"))
	if in := inbox(t, s); !in.Empty() {
		t.Errorf("resumed, but still listed:\n%s", in.Text())
	}
}

func TestSeenMark(t *testing.T) {
	s, tick := store(t)
	finish(t, s, enqueue(t, s, prompt("one")).ID, Done, "x")
	older := inbox(t, s)
	tick(time.Hour)
	markSeen(t, s)
	latest := s.Seen().At
	if err := s.MarkSeen(older); err != nil || !s.Seen().At.Equal(latest) {
		t.Errorf("a chat opened earlier moved the mark back to %v, %v", s.Seen().At, err)
	}
	tick(-24 * time.Hour) // the clock is put back
	if inbox(t, s).Empty() {
		t.Error("a mark in the future should not hide everything")
	}
	tick(48 * time.Hour)
	os.WriteFile(s.seenPath(), []byte("{oops"), 0o600)
	if inbox(t, s).Empty() {
		t.Error("a damaged mark should count as nothing seen")
	}
}

func TestInboxWhenAFileStartsItsCountsAgain(t *testing.T) {
	s, _ := store(t)
	sch, _ := s.AddSchedule(pluginWork("report", ""), Timing{Every: "1h"}, version("f"), 5)
	s.UpdateSchedule(sch.ID, func(sch *Schedule) error { sch.Runs = 9; return nil })
	markSeen(t, s)
	s.UpdateSchedule(sch.ID, func(sch *Schedule) error { sch.Runs = 2; return nil })
	if got := inbox(t, s).Text(); !strings.Contains(got, "2 runs") {
		t.Errorf("got:\n%s", got)
	}
}

func TestPruneKeepsWhatTheUserHasNotSeen(t *testing.T) {
	s, tick := store(t)
	busy, _ := s.AddSchedule(pluginWork("report", ""), Timing{Every: "1h"}, version("f"), 5)
	other, _ := s.AddSchedule(pluginWork("backup", ""), Timing{Every: "1h"}, version("f"), 5)
	failure := ran(t, s, other.ID, Failed, "disk full")
	job := enqueue(t, s, prompt("Summarise the logs"))
	finish(t, s, job.ID, Done, "all quiet")
	for i := range 60 {
		tick(time.Minute)
		status := Done
		if i%2 == 0 {
			status = Failed
		}
		ran(t, s, busy.ID, status, "x")
		s.Prune(3)
	}
	text := inbox(t, s).Text()
	for _, want := range []string{"60 runs, 30 failed", "disk full", "all quiet"} {
		if !strings.Contains(text, want) {
			t.Errorf("the inbox lacks %q:\n%s", want, text)
		}
	}
	for _, id := range []string{failure.ID, job.ID} {
		if _, err := s.Task(id); err != nil {
			t.Error(err)
		}
	}
	// The other failure, the job, 20 of the 30 failures here and at most 3
	// successful runs.
	if n := len(s.Tasks()); n > 25 {
		t.Errorf("%d records kept", n)
	}
	markSeen(t, s)
	s.Prune(3)
	if n := len(s.Tasks()); n != 3 {
		t.Errorf("%d records left once seen, want 3", n)
	}
}

func TestLatestOutputInTheInbox(t *testing.T) {
	s, tick := store(t)
	sch, _ := s.AddSchedule(pluginWork("report", ""), Timing{Every: "1h"}, version("f"), 5)
	produce := func(text string) *Task {
		t.Helper()
		tick(time.Hour)
		task := ran(t, s, sch.ID, Done, text)
		s.UpdateSchedule(sch.ID, func(sch *Schedule) error {
			sch.LastTaskID = task.ID
			sch.KeepOutput(task.ID, s.Now(), text)
			return nil
		})
		return task
	}
	produce("first")
	last := produce("\n  second\x1b[2J\n\n\x07line\t\u202etwo\n")
	in := inbox(t, s)
	text := in.Text()
	if !strings.Contains(text, "2 runs") || strings.Contains(text, "first") ||
		!strings.Contains(text, "    latest output ("+last.ID+"):\n      second␛[2J\n      ␇line    \ufffdtwo\n") {
		t.Errorf("inbox:\n%q", text)
	}
	if len(in.Entries) != 1 || in.Entries[0].About != last.ID {
		t.Errorf("entries: %+v", in.Entries)
	}

	// Long output is cut, and says where the rest is.
	last = produce(strings.Repeat("word ", 100) + strings.Repeat("\nline", 500))
	text = inbox(t, s).Text()
	if n := strings.Count(text, "\n"); n > 12 || !strings.Contains(text, "igor -task "+last.ID+" shows all of it") {
		t.Errorf("%d lines:\n%s", n, text)
	}
	if kept, _ := s.Schedule(sch.ID); len(kept.LastOutput.Text) > maxKeptOutput || !kept.LastOutput.Cut {
		t.Errorf("kept %d characters", len(kept.LastOutput.Text))
	}

	// What was shown once is not news again when a later run fails.
	markSeen(t, s)
	tick(time.Hour)
	bad := ran(t, s, sch.ID, Failed, "disk full")
	in = inbox(t, s)
	if text = in.Text(); strings.Contains(text, "latest output") || !strings.Contains(text, "disk full") || in.Entries[0].About != bad.ID {
		t.Errorf("after a failure:\n%s", text)
	}
	markSeen(t, s)
	produce("") // nothing to show
	if text = inbox(t, s).Text(); !strings.Contains(text, "1 run,") || strings.Contains(text, "latest output") {
		t.Errorf("after a run without output:\n%s", text)
	}
}
