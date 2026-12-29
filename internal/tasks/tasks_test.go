package tasks

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

var start = time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)

// store returns an empty store and a function that moves its clock on.
func store(t *testing.T) (*Store, func(time.Duration)) {
	t.Helper()
	now := start
	s := Open(filepath.Join(t.TempDir(), "tasks"))
	s.SetClock(func() time.Time { return now })
	return s, func(d time.Duration) { now = now.Add(d) }
}

func pluginWork(name, args string) Work {
	return Work{Kind: KindPlugin, Title: "Run " + name, Plugin: name, Args: json.RawMessage(args)}
}

func prompt(text string) Work { return Work{Kind: KindPrompt, Prompt: text} }

func enqueue(t *testing.T, s *Store, w Work) *Task {
	t.Helper()
	task, err := s.Enqueue(w, "")
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func setStatus(t *testing.T, s *Store, id string, status Status) {
	t.Helper()
	if _, err := s.UpdateTask(id, func(task *Task) error {
		task.Status = status
		if status.Finished() {
			task.Finished = s.Now()
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestTaskRoundTrip(t *testing.T) {
	s, _ := store(t)
	made, err := s.Enqueue(pluginWork("report", `{"id": 1234567890123456789, "tag": "<a&b>"}`), "s-20261224-090000-abcd")
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Task(made.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != Queued || !got.Created.Equal(start) || got.Plugin != "report" || got.ScheduleID != made.ScheduleID {
		t.Errorf("task came back different: %+v", got)
	}
	// A long whole number must not be rounded by a trip through a float.
	if want := `{"id":1234567890123456789,"tag":"<a&b>"}`; got.ArgsText() != want {
		t.Errorf("arguments are %s, want %s", got.ArgsText(), want)
	}
	if info, _ := os.Stat(filepath.Join(s.dir, "queue", made.ID+".json")); info.Mode().Perm() != 0o600 {
		t.Errorf("task files should be private, got %v", info.Mode())
	}
}

func TestScheduleRoundTrip(t *testing.T) {
	s, _ := store(t)
	made, err := s.AddSchedule(pluginWork("report", ""), Timing{Every: "12h"}, version("f00d"), 5)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.Schedule(made.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.NextRun.Equal(start.Add(12*time.Hour)) || got.Fingerprint != "f00d" || got.Plugin != "report" || got.ArgsText() != "{}" {
		t.Errorf("schedule came back different: %+v", got)
	}
	if gap, err := ParseInterval(got.Every); err != nil || gap != 12*time.Hour {
		t.Errorf("interval %v, %v", gap, err)
	}
}

func TestParseInterval(t *testing.T) {
	for text, want := range map[string]time.Duration{
		"90s": 90 * time.Second, "30m": 30 * time.Minute, "12h": 12 * time.Hour, "1h30m": 90 * time.Minute,
		"1d": 24 * time.Hour, " 2D ": 48 * time.Hour,
	} {
		if got, err := ParseInterval(text); err != nil || got != want {
			t.Errorf("ParseInterval(%q) = %v, %v; want %v", text, got, err, want)
		}
	}
	for _, bad := range []string{"", "12", "-5m", "0s", "0d", "-1d", "daily", "every 12h", "1.5d", "99999999d", "99999999999999999999d", "9999999999h"} {
		if got, err := ParseInterval(bad); err == nil {
			t.Errorf("ParseInterval(%q) = %v, want an error", bad, got)
		}
	}
}

func TestInvalidWorkIsRefused(t *testing.T) {
	s, _ := store(t)
	for _, w := range []Work{{}, {Kind: "shell"}, {Kind: KindPlugin}, {Kind: KindPrompt, Prompt: " \n"}, pluginWork("x", `[1]`), pluginWork("x", `{`)} {
		if _, err := s.Enqueue(w, ""); err == nil {
			t.Errorf("task %+v should be refused", w)
		}
		if _, err := s.AddSchedule(w, Timing{Every: "1h"}, version(""), 5); err == nil {
			t.Errorf("schedule %+v should be refused", w)
		}
	}
	if _, err := s.AddSchedule(pluginWork("x", ""), Timing{Every: "soon"}, version(""), 5); err == nil {
		t.Error("a bad interval should be refused")
	}
	if len(s.Tasks())+len(s.Schedules()) != 0 {
		t.Error("nothing should have been written")
	}
}

func TestIDsCannotEscapeTheFolder(t *testing.T) {
	s, _ := store(t)
	outside := filepath.Join(filepath.Dir(s.dir), "x.json")
	if err := os.WriteFile(outside, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"", "../x", "t-../../x", "s-../../x", "/etc/passwd", "t-", "t-20261224-090000-abcd/../../../x", "t-20261224-090000-ABCD", "x-20261224-090000-abcd"} {
		if _, err := s.Task(id); err == nil {
			t.Errorf("Task(%q) should fail", id)
		}
		if _, err := s.Schedule(id); err == nil {
			t.Errorf("Schedule(%q) should fail", id)
		}
		if _, err := s.Cancel(id); err == nil {
			t.Errorf("Cancel(%q) should fail", id)
		}
		if _, err := s.Details(id); err == nil {
			t.Errorf("Details(%q) should fail", id)
		}
	}
	if _, err := os.Stat(outside); err != nil {
		t.Error("a file outside the folder was touched")
	}
}

func TestIDInsideTheFileIsIgnored(t *testing.T) {
	s, _ := store(t)
	id := "s-20261224-090000-abcd"
	os.MkdirAll(filepath.Join(s.dir, "schedules"), 0o700)
	body := `{"id": "s-20200101-000000-0000", "kind": "plugin", "plugin": "x", "every": "1h"}`
	if err := os.WriteFile(filepath.Join(s.dir, "schedules", id+".json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.UpdateSchedule(id, func(sch *Schedule) error { sch.Runs = 7; return nil }); err != nil {
		t.Fatal(err)
	}
	all := s.Schedules()
	if len(all) != 1 || all[0].ID != id || all[0].Runs != 7 {
		t.Errorf("the change should be saved under the file's own name: %+v", all)
	}
}

func TestCancelInEachState(t *testing.T) {
	s, _ := store(t)

	queued := enqueue(t, s, prompt("one"))
	if _, err := s.Cancel(queued.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Task(queued.ID); got.Status != Cancelled || got.Finished.IsZero() {
		t.Errorf("a queued task should be cancelled at once: %+v", got)
	}

	running := enqueue(t, s, prompt("two"))
	setStatus(t, s, running.ID, Running)
	if _, err := s.Cancel(running.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Task(running.ID); got.Status != Running || !got.CancelRequested {
		t.Errorf("a running task should be flagged for the server: %+v", got)
	}

	for _, status := range []Status{Done, Failed, Cancelled} {
		task := enqueue(t, s, prompt("three"))
		setStatus(t, s, task.ID, status)
		if _, err := s.Cancel(task.ID); err == nil || !strings.Contains(err.Error(), "already finished") {
			t.Errorf("cancelling a %s task: %v", status, err)
		}
	}

	sch, _ := s.AddSchedule(pluginWork("report", ""), Timing{Every: "1h"}, version(""), 5)
	waiting, _ := s.Enqueue(sch.Work, sch.ID)
	inProgress, _ := s.Enqueue(sch.Work, sch.ID)
	setStatus(t, s, inProgress.ID, Running)
	said, err := s.Cancel(sch.ID)
	if err != nil || !strings.Contains(said, inProgress.ID) {
		t.Errorf("got %q, %v; the run in progress should be mentioned", said, err)
	}
	if len(s.Schedules()) != 0 {
		t.Error("the schedule should be gone")
	}
	if got, _ := s.Task(waiting.ID); got.Status != Cancelled {
		t.Errorf("a run still waiting should not happen after its schedule is removed: %+v", got)
	}
	if got, _ := s.Task(inProgress.ID); got.Status != Running || got.CancelRequested {
		t.Errorf("a run in progress should be left alone: %+v", got)
	}
	if _, err := s.Cancel(sch.ID); !errors.Is(err, ErrNotFound) {
		t.Errorf("removing it twice: %v", err)
	}
}

func TestRemovedScheduleIsNotBroughtBack(t *testing.T) {
	s, _ := store(t)
	sch, _ := s.AddSchedule(pluginWork("report", ""), Timing{Every: "1h"}, version(""), 5)
	s.Cancel(sch.ID)
	// What the server does when a run it started earlier finishes.
	if _, err := s.UpdateSchedule(sch.ID, func(sch *Schedule) error { sch.Runs++; return nil }); !errors.Is(err, ErrNotFound) {
		t.Errorf("got %v", err)
	}
	if len(s.Schedules()) != 0 {
		t.Error("the update brought the schedule back")
	}
}

// Two stores on one folder stand in for the two programs.
func TestUpdatesFromTwoProgramsAreNotLost(t *testing.T) {
	s, _ := store(t)
	other := Open(s.dir)
	sch, _ := s.AddSchedule(pluginWork("report", ""), Timing{Every: "1h"}, version(""), 5)
	var wg sync.WaitGroup
	for _, st := range []*Store{s, other} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				if _, err := st.UpdateSchedule(sch.ID, func(sch *Schedule) error { sch.Runs++; return nil }); err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	if got, _ := s.Schedule(sch.ID); got.Runs != 100 {
		t.Errorf("100 updates left %d", got.Runs)
	}
}

func TestScheduleLimit(t *testing.T) {
	s, _ := store(t)
	for range 2 {
		if _, err := s.AddSchedule(pluginWork("report", ""), Timing{Every: "1h"}, version(""), 2); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.AddSchedule(pluginWork("report", ""), Timing{Every: "1h"}, version(""), 2); err == nil || !strings.Contains(err.Error(), "limit is 2") {
		t.Errorf("got %v", err)
	}
}

func TestTasksAreOrderedByCreationNotID(t *testing.T) {
	s, tick := store(t)
	var want []string
	for range 20 { // all within one second, so the ids sort at random
		want = append(want, enqueue(t, s, prompt("x")).ID)
		tick(time.Millisecond)
	}
	for i, task := range s.Unfinished() {
		if task.ID != want[i] {
			t.Fatalf("task %d is %s, want %s", i, task.ID, want[i])
		}
	}
}

func TestUnfinishedLeavesOutFinishedTasks(t *testing.T) {
	s, _ := store(t)
	a, b := enqueue(t, s, prompt("a")), enqueue(t, s, prompt("b"))
	for range 2 { // the second time round uses what the first remembered
		setStatus(t, s, a.ID, Done)
		if got := s.Unfinished(); len(got) != 1 || got[0].ID != b.ID {
			t.Errorf("got %+v", got)
		}
	}
	if len(s.Tasks()) != 2 {
		t.Error("Tasks should still list both")
	}
}

func TestPruneKeepsTheNewestAndAllUnfinished(t *testing.T) {
	s, tick := store(t)
	queued := enqueue(t, s, prompt("waiting since the start"))
	var ids []string
	for range 5 {
		tick(time.Minute)
		task := enqueue(t, s, prompt("x"))
		setStatus(t, s, task.ID, Done)
		ids = append(ids, task.ID)
	}
	markSeen(t, s)
	s.Prune(2)
	var left []string
	for _, task := range s.Tasks() {
		left = append(left, task.ID)
	}
	if want := []string{queued.ID, ids[3], ids[4]}; strings.Join(left, " ") != strings.Join(want, " ") {
		t.Errorf("left %v, want %v", left, want)
	}
	s.Prune(-1)
	if got := s.Tasks(); len(got) != 1 || got[0].ID != queued.ID {
		t.Errorf("pruning to nothing should leave the queued task: %v", got)
	}
}

func TestUnreadableFilesAreSkipped(t *testing.T) {
	s, _ := store(t)
	task := enqueue(t, s, prompt("fine"))
	sch, _ := s.AddSchedule(pluginWork("report", ""), Timing{Every: "1h"}, version(""), 5)
	broken := "20200101-000000-0000.json"
	for folder, prefix := range map[string]string{"queue": "t-", "schedules": "s-"} {
		dir := filepath.Join(s.dir, folder)
		os.WriteFile(filepath.Join(dir, prefix+broken), []byte(`{"id": `), 0o600)
		os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("hello"), 0o600)
		os.Mkdir(filepath.Join(dir, prefix+"20200101-000000-0001.json"), 0o700)
	}
	if got := s.Tasks(); len(got) != 1 || got[0].ID != task.ID {
		t.Errorf("tasks: %+v", got)
	}
	if got := s.Schedules(); len(got) != 1 || got[0].ID != sch.ID {
		t.Errorf("schedules: %+v", got)
	}
	if _, err := s.Task("t-20200101-000000-0000"); err == nil || errors.Is(err, ErrNotFound) {
		t.Errorf("a damaged record should say so: %v", err)
	}
	if _, err := s.Cancel("s-20200101-000000-0000"); err != nil {
		t.Errorf("a damaged schedule should be removable: %v", err)
	}
}

func TestListingAndDetails(t *testing.T) {
	s, tick := store(t)
	if got := s.Listing(); strings.Count(got, "none") != 2 {
		t.Errorf("empty listing: %s", got)
	}
	sch, _ := s.AddSchedule(pluginWork("report", `{"n": 1}`), Timing{Every: "12h"}, version(""), 5)
	s.UpdateSchedule(sch.ID, func(sch *Schedule) error { sch.Paused, sch.PausedReason = true, "the plugin changed"; return nil })
	for range recentTasks + 3 {
		tick(time.Minute)
		task := enqueue(t, s, prompt("sum\x1b[2J up"))
		s.UpdateTask(task.ID, func(task *Task) error {
			task.Status, task.Result = Done, "first line\nsecond line"
			return nil
		})
	}
	got := s.Listing()
	for _, want := range []string{sch.ID, "is paused: the plugin changed", "(3 older finished tasks not shown)", "first line second line"} {
		if !strings.Contains(got, want) {
			t.Errorf("listing lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "\x1b") {
		t.Error("terminal control characters should not reach the listing")
	}

	task := s.Tasks()[0]
	detail, err := s.Details(task.ID)
	if err != nil || !strings.Contains(detail, "Result:\nfirst line\nsecond line") {
		t.Errorf("%v\n%s", err, detail)
	}
	detail, err = s.Details(sch.ID)
	if err != nil || !strings.Contains(detail, `Arguments: {"n":1}`) || !strings.Contains(detail, "the plugin changed") {
		t.Errorf("%v\n%s", err, detail)
	}
}

func TestArgsTextEscapesWhatDoesNotPrint(t *testing.T) {
	// A right-to-left override could make the arguments read as something else.
	w := pluginWork("x", "{\"a\": \"\u202e\u009bK\U000e0001\"}")
	if got, want := w.ArgsText(), `{"a":"\u202e\u009bK\udb40\udc01"}`; got != want {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestBackgroundTaskLimit(t *testing.T) {
	s, _ := store(t)
	s.Enqueue(pluginWork("report", ""), "s-20261224-090000-abcd") // a schedule's run takes no place
	first, err := s.EnqueueBackground(prompt("one"), 2)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.EnqueueBackground(prompt("two"), 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnqueueBackground(prompt("three"), 2); err == nil || !strings.Contains(err.Error(), "limit is 2") {
		t.Errorf("got %v", err)
	}
	if len(s.Tasks()) != 3 {
		t.Error("a refused task should not be saved")
	}
	if _, err := s.Enqueue(pluginWork("report", ""), "s-20261224-090000-ef01"); err != nil {
		t.Errorf("a full queue should not stop a schedule: %v", err)
	}

	// Starting one frees a place, and so does cancelling one.
	setStatus(t, s, first.ID, Running)
	if _, err := s.EnqueueBackground(prompt("three"), 2); err != nil {
		t.Error(err)
	}
	s.Cancel(second.ID)
	if _, err := s.EnqueueBackground(prompt("four"), 2); err != nil {
		t.Error(err)
	}
}

// Two chats at once must not both take the last place.
func TestBackgroundTaskLimitHoldsAcrossPrograms(t *testing.T) {
	s, _ := store(t)
	var wg sync.WaitGroup
	for range 4 {
		st := Open(s.dir)
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 5 {
				st.EnqueueBackground(prompt("x"), 7)
			}
		}()
	}
	wg.Wait()
	if n := len(s.Tasks()); n != 7 {
		t.Errorf("%d tasks queued, want 7", n)
	}
}

func TestChatActivity(t *testing.T) {
	s, tick := store(t)
	if s.ChatUsedWithin(time.Hour) {
		t.Error("no chat has been used yet")
	}
	s.ChatTurn()()
	tick(59 * time.Second)
	if !s.ChatUsedWithin(time.Minute) {
		t.Error("a chat was used 59 seconds ago")
	}
	tick(time.Second)
	if s.ChatUsedWithin(time.Minute) {
		t.Error("the chat has been quiet for a minute")
	}
	tick(-time.Hour) // the clock is put back
	if s.ChatUsedWithin(time.Minute) {
		t.Error("a mark from the future should not hold tasks up")
	}
}

func TestLongTurnStaysMarked(t *testing.T) {
	s := Open(filepath.Join(t.TempDir(), "tasks"))
	done := s.ChatTurn()
	time.Sleep(3 * activityBeat)
	if !s.ChatUsedWithin(2 * activityBeat) {
		t.Error("the mark should be renewed while the turn runs")
	}
	done()
}
