package tasks

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	// Records the user has not been told about are kept beyond the usual
	// number, but not without end: a chat may never be opened again.
	unseenTasksKept    = 500 // background tasks
	unseenFailuresKept = 20  // failed runs, for each schedule
)

// Seen is how far the user has been told what happened.
type Seen struct {
	At time.Time `json:"at"`
	// Runs holds each schedule's counts at that moment. The schedule keeps
	// totals, and the difference is what is new. Counting the records of the
	// runs instead would go wrong once old ones had been deleted.
	Runs map[string]RunCount `json:"runs"`
}

// RunCount is how many times a schedule has run and how many of those failed.
type RunCount struct {
	Total  int `json:"total"`
	Failed int `json:"failed"`
}

// Inbox is what happened since the user was last told, and what needs them.
type Inbox struct {
	sections []string
	upTo     Seen
	// News is how many things happened: schedules that ran and background
	// tasks that finished. Paused is how many schedules are paused, which are
	// listed however long ago the user was told.
	News, Paused int
}

// Empty reports whether there is nothing to tell the user.
func (i *Inbox) Empty() bool { return len(i.sections) == 0 }

// Text is the inbox for a person, or for the model as the result of a tool it
// called. It quotes results and errors, which can hold text from the web, so
// it must never go into the model's instructions.
func (i *Inbox) Text() string { return strings.Join(i.sections, "\n") }

func (s *Store) seenPath() string { return filepath.Join(s.dir, "inbox-seen.json") }

// Seen returns how far the user has been told. Before the first time, or if
// the record is damaged, that is nothing at all, so that they are told too
// much and not too little.
func (s *Store) Seen() Seen {
	var seen Seen
	data, err := os.ReadFile(s.seenPath())
	if err != nil || json.Unmarshal(data, &seen) != nil {
		return Seen{}
	}
	// The clock has been put back since. Going by this would hide everything
	// until it caught up.
	if seen.At.After(s.now()) {
		return Seen{}
	}
	return seen
}

// MarkSeen records that the user has been shown an inbox.
func (s *Store) MarkSeen(i *Inbox) error {
	release, err := s.lock()
	if err != nil {
		return err
	}
	defer release()
	if s.Seen().At.After(i.upTo.At) {
		return nil // another chat has shown a later one
	}
	return writeFile(s.seenPath(), i.upTo)
}

// Inbox reports what happened since an earlier moment, and the schedules that
// are paused now whenever that happened.
//
// Leaving out: tasks that were cancelled, because the user asked for that, and
// runs of schedules that have been removed.
func (s *Store) Inbox(since Seen) (*Inbox, error) {
	// With the lock held, every task that finished before now has been
	// written, so none can fall between this inbox and the next.
	release, err := s.lock()
	if err != nil {
		return nil, err
	}
	defer release()

	in := &Inbox{upTo: Seen{At: s.now(), Runs: map[string]RunCount{}}}
	var background []string
	lastFailure := map[string]*Task{}
	for _, t := range s.byFinish() {
		if !unseen(t, since) {
			continue
		}
		if t.ScheduleID == "" {
			in.News++
			background = append(background, "  "+s.backgroundLine(t))
		} else if t.Status == Failed {
			lastFailure[t.ScheduleID] = t
		}
	}

	var ran, paused []string
	for _, sch := range s.Schedules() {
		count := RunCount{Total: sch.Runs, Failed: sch.FailedRuns}
		in.upTo.Runs[sch.ID] = count
		if before := since.Runs[sch.ID]; before.Total <= count.Total && before.Failed <= count.Failed {
			count.Total -= before.Total
			count.Failed -= before.Failed
		} // otherwise the file was edited and its counts started again
		if count.Total > 0 {
			in.News++
			ran = append(ran, "  "+s.runsLine(sch, count))
			if t := lastFailure[sch.ID]; t != nil {
				ran = append(ran, fmt.Sprintf("    last failure %s (%s): %s", s.Show(t.Finished), t.ID, OneLine(t.Error, 200)))
			}
		}
		if sch.Paused {
			reason := OneLine(sch.PausedReason, 300)
			if reason == "" {
				reason = "no reason was recorded"
			}
			in.Paused++
			paused = append(paused, fmt.Sprintf("  %s (%s): %s\n    Once that is dealt with, ask igor to resume it, or run: igor -unpause %s", OneLine(sch.Name(), 60), sch.ID, reason, sch.ID))
		}
	}

	for _, section := range []struct {
		heading string
		lines   []string
	}{
		{"Schedules that ran:", ran},
		{"Background tasks that finished:", background},
		{"Paused schedules, which will not run until you resume them:", paused},
	} {
		if len(section.lines) > 0 {
			in.sections = append(in.sections, section.heading+"\n"+strings.Join(section.lines, "\n")+"\n")
		}
	}
	return in, nil
}

func (s *Store) runsLine(sch *Schedule, count RunCount) string {
	runs := "1 run"
	if count.Total > 1 {
		runs = fmt.Sprintf("%d runs", count.Total)
	}
	failed := "none failed"
	if count.Failed > 0 {
		failed = fmt.Sprintf("%d failed", count.Failed)
	}
	last := ""
	if !sch.LastRun.IsZero() {
		last = ", last on " + s.Show(sch.LastRun)
	}
	return fmt.Sprintf("%s (%s, %s): %s, %s%s", OneLine(sch.Name(), 60), sch.ID, sch.InWords(), runs, failed, last)
}

func (s *Store) backgroundLine(t *Task) string {
	outcome, text := "succeeded", t.Result
	if t.Status == Failed {
		outcome, text = "FAILED", t.Error
	}
	if text = OneLine(text, 200); text != "" {
		text = ": " + text
	}
	return fmt.Sprintf("%s (%s) %s on %s%s", OneLine(t.Name(), 60), t.ID, outcome, s.Show(t.Finished), text)
}

// unseen reports whether a task's outcome is news to the user.
func unseen(t *Task, since Seen) bool {
	return (t.Status == Done || t.Status == Failed) && t.Finished.After(since.At)
}

// byFinish returns the finished tasks, the first to finish first.
func (s *Store) byFinish() []*Task {
	var finished []*Task
	for _, t := range s.Tasks() {
		if t.Status.Finished() {
			finished = append(finished, t)
		}
	}
	sort.SliceStable(finished, func(a, b int) bool { return finished[a].Finished.Before(finished[b].Finished) })
	return finished
}

// Prune deletes the records of the longest-finished tasks beyond keep. A busy
// schedule would soon push everything else out, so background tasks and failed
// runs the user has not been told about stay, up to a limit. Successful runs
// do not need to: the schedule counts them.
func (s *Store) Prune(keep int) {
	seen := s.Seen()
	finished := s.byFinish()
	kept := map[string]int{}
	for i := len(finished) - 1; i >= 0; i-- {
		t := finished[i]
		news, limit := unseen(t, seen), unseenTasksKept
		if t.ScheduleID != "" {
			news, limit = news && t.Status == Failed, unseenFailuresKept
		}
		if news {
			kept[t.ScheduleID]++
			news = kept[t.ScheduleID] <= limit
		}
		if news || len(finished)-i <= keep {
			continue
		}
		if path, err := s.path(t.ID); err == nil {
			os.Remove(path)
		}
	}
}
