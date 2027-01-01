package tasks

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	// Records the user has not been told about are kept beyond the usual
	// number, but not without end: a chat may never be opened again.
	unseenTasksKept    = 500 // background tasks
	unseenFailuresKept = 20  // failed runs, for each schedule

	// HistoryKept is how many runs of each scheduled prompt are kept, however
	// busy other schedules are, for later runs to look back on.
	HistoryKept = 20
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
	Entries []Entry // those with the same heading are together
	upTo    Seen
	// News is how many things happened: schedules that ran and background
	// tasks that finished. Paused is how many schedules are paused, which are
	// listed however long ago the user was told.
	News, Paused int
	// Unapproved is how many plugins wait for approval to use a secret. They
	// too are listed until that is settled. NewUnapproved of them are counted in
	// News.
	Unapproved, NewUnapproved int
	// WaitingThreads is the same for threads that do not run until the user has looked
	// at them.
	WaitingThreads, NewWaitingThreads int
}

// Entry is one thing the inbox tells the user.
type Entry struct {
	Heading string // of the section it belongs to
	ID      string // tells it from the others
	// About is the id of the task or schedule to look at for the whole story.
	About string
	// Text is one line, and perhaps more that are indented below it. It is
	// safe to show in a terminal.
	Text string
	// Approve is the name of a plugin that waits for the user to approve its use
	// of secrets, if that is what this is about.
	Approve string
}

// Empty reports whether there is nothing to tell the user.
func (i *Inbox) Empty() bool { return len(i.Entries) == 0 }

// Text is the inbox for a person, or for the model as the result of a tool it
// called. It quotes results and errors, which can hold text from the web, so
// it must never go into the model's instructions.
func (i *Inbox) Text() string {
	var b strings.Builder
	for n, e := range i.Entries {
		if n == 0 || e.Heading != i.Entries[n-1].Heading {
			if n > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(e.Heading + "\n")
		}
		b.WriteString("  " + strings.ReplaceAll(e.Text, "\n", "\n  ") + "\n")
	}
	return b.String()
}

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
	var background []Entry
	lastFailure, lastLate := map[string]*Task{}, map[string]*Task{}
	finished, schedules := s.byFinish(), s.Schedules()
	for _, t := range finished {
		if !unseen(t, since) || t.Message != nil { // for those see messageNews
			continue
		}
		if t.ScheduleID == "" {
			in.News++
			background = append(background, Entry{Heading: "Background tasks that finished:", ID: t.ID, About: t.ID, Text: s.backgroundLine(t)})
			continue
		}
		if t.Status == Failed {
			lastFailure[t.ScheduleID] = t
		}
		if t.Late() != "" {
			lastLate[t.ScheduleID] = t
		}
	}

	var ran, accepted, paused []Entry
	for _, sch := range schedules {
		count := RunCount{Total: sch.Runs, Failed: sch.FailedRuns}
		in.upTo.Runs[sch.ID] = count
		if before := since.Runs[sch.ID]; before.Total <= count.Total && before.Failed <= count.Failed {
			count.Total -= before.Total
			count.Failed -= before.Failed
		} // otherwise the file was edited and its counts started again
		if count.Total > 0 {
			in.News++
			about, text := sch.LastTaskID, s.runsLine(sch, count)
			if t := lastFailure[sch.ID]; t != nil {
				about = t.ID
				text += fmt.Sprintf("\n  last failure %s (%s): %s", s.Show(t.Finished), t.ID, OneLine(t.Error, 200))
			}
			if t := lastLate[sch.ID]; t != nil {
				text += fmt.Sprintf("\n  the run of %s (%s) %s", s.Show(t.Created), t.ID, OneLine(t.Late(), 300))
			}
			if out := sch.LastOutput; out != nil && out.At.After(since.At) {
				if lines, more := out.Excerpt(); len(lines) > 0 {
					about = out.TaskID
					text += fmt.Sprintf("\n  latest output (%s):\n    ", OneLine(out.TaskID, 40)) + strings.Join(lines, "\n    ")
					if more {
						text += "\n    (there is more; igor -task " + OneLine(out.TaskID, 40) + " shows all of it)"
					}
				}
			}
			if about == "" {
				about = sch.ID
			}
			ran = append(ran, Entry{Heading: "Schedules that ran:", ID: sch.ID, About: about, Text: text})
		}
		if a := sch.Profiled(); a != nil && a.Was != nil && a.At.After(since.At) {
			in.News++
			text := fmt.Sprintf("%s (%s): the change was accepted on %s and applies from now on\n", OneLine(sch.Name(), 60), sch.ID, s.Show(a.At))
			for _, c := range a.ProfileChanges {
				text += "  " + OneLine(c, 300) + "\n"
			}
			accepted = append(accepted, Entry{Heading: "Changed model profiles that were accepted automatically:", ID: "accepted profile " + sch.ID, About: sch.ID,
				Text: text + "  To approve it yourself: igor -unpause " + sch.ID + "\n  To use another profile: igor -task " + sch.ID + " -set-profile <name>"})
		}
		if a := sch.Accepted; a != nil && a.Was == nil && a.At.After(since.At) {
			in.News++
			accepted = append(accepted, Entry{Heading: "Changed plugins that were accepted automatically:", ID: "accepted " + sch.ID, About: sch.ID,
				Text: fmt.Sprintf("%s (%s): the new version was accepted on %s and runs from now on\n%s  To see what is different: igor -task %s\n  To put back the version you approved: igor -unpause %s",
					OneLine(sch.Name(), 60), sch.ID, s.Show(a.At), s.Summary(a.Changes), sch.ID, sch.ID)})
		}
		if sch.Paused && sch.Thread == "" { // for the others see threadNews
			reason := OneLine(sch.PausedReason, 600)
			if reason == "" {
				reason = "no reason was recorded"
			}
			in.Paused++
			paused = append(paused, Entry{Heading: "Paused schedules, which will not run until you resume them:", ID: "paused " + sch.ID, About: sch.ID,
				Text: fmt.Sprintf("%s (%s): %s\n  Once that is dealt with, ask igor to resume it, or run: igor -unpause %s", OneLine(sch.Name(), 60), sch.ID, reason, sch.ID)})
		}
	}

	// Both kinds of change can be there, and each has its own heading.
	sort.SliceStable(accepted, func(a, b int) bool { return accepted[a].Heading < accepted[b].Heading })

	// Not news, as nothing has happened yet, but the user may be looking here for
	// what the run should have produced.
	var held []Entry
	for _, t := range s.Tasks() {
		if t.HeldBack() {
			held = append(held, Entry{Heading: "Held back, and will be looked at again once the task named has ended:", ID: "held " + t.ID, About: t.ID,
				Text: fmt.Sprintf("%s (%s): %s", OneLine(t.Name(), 60), t.ID, OneLine(t.Held, 300))})
		}
	}

	unsent := s.notifyNews(since, finished, schedules, in)
	allowed, waiting := s.secretNews(since, in)
	in.Entries = slices.Concat(ran, background, s.messageNews(since, finished, in), unsent, accepted, allowed, held, paused, s.threadNews(since, in), waiting)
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
		if sch.LastQuiet {
			last += " with nothing to report"
		}
	}
	return fmt.Sprintf("%s (%s, %s): %s, %s%s", OneLine(sch.Name(), 60), sch.ID, sch.InWords(), runs, failed, last)
}

func (s *Store) backgroundLine(t *Task) string {
	outcome, text := "succeeded", t.Result
	if t.Status == Failed {
		outcome, text = "FAILED", t.Error
	} else if t.Quiet {
		text = "nothing to report"
	}
	if text = OneLine(text, 200); text != "" {
		text = ": " + text
	}
	if late := t.Late(); late != "" {
		text += "\n  " + OneLine(late, 300)
	}
	for _, a := range t.AllAccepted() {
		text += "\n  " + OneLine(s.AcceptedText(a), 600) + " To see what is different: igor -task " + t.ID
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

// PreviousRuns returns up to n finished runs of a schedule, newest first. Runs
// that were cancelled are left out.
func (s *Store) PreviousRuns(scheduleID string, n int) []*Task {
	var runs []*Task
	for _, t := range slices.Backward(s.byFinish()) {
		if len(runs) < n && isRunOf(t, scheduleID) {
			runs = append(runs, t)
		}
	}
	return runs
}

func isRunOf(t *Task, scheduleID string) bool {
	return t.ScheduleID == scheduleID && (t.Status == Done || t.Status == Failed)
}

// Prune deletes the records of the longest-finished tasks beyond keep. A busy
// schedule would soon push everything else out, so background tasks and failed
// runs the user has not been told about stay, up to a limit. So do the latest
// runs of a scheduled prompt, which later ones can look back on, and the latest
// summaries of a scheduled plugin that has them. Of another plugin's successful
// runs only the latest does: the schedule counts the others.
func (s *Store) Prune(keep int) {
	seen := s.Seen()
	// The inbox and the schedule point the user to these for the whole of what
	// they show the start of.
	pointedTo := map[string]bool{}
	history := map[string]int{} // how many more runs to keep, by schedule
	for _, sch := range s.Schedules() {
		if sch.UsesModel() {
			history[sch.ID] = HistoryKept
		}
		pointedTo[sch.LastTaskID] = true
		if sch.LastOutput != nil {
			pointedTo[sch.LastOutput.TaskID] = true
		}
	}
	finished := s.byFinish()
	kept, keptUnsent := map[string]int{}, map[string]int{}
	for i := len(finished) - 1; i >= 0; i-- {
		t := finished[i]
		news, limit := unseen(t, seen), unseenTasksKept
		if t.ScheduleID != "" {
			news, limit = news && t.Status == Failed, unseenFailuresKept
		}
		key := t.ScheduleID
		if t.Message != nil { // that one was answered is no news
			key, news, limit = "message", news && t.Status == Failed, unseenFailuresKept
		}
		if news {
			kept[key]++
			news = kept[key] <= limit
		}
		remembered := history[t.ScheduleID] > 0 && isRunOf(t, t.ScheduleID) && !t.Quiet
		if remembered {
			history[t.ScheduleID]--
		}
		// The record is where the inbox finds that something could not be sent.
		unsent := t.Notification.failedSince(seen.At) || t.progressFailedSince(seen.At)
		if unsent {
			keptUnsent[key]++
			unsent = keptUnsent[key] <= limit
		}
		if news || unsent || t.Notification.Pending() || remembered || pointedTo[t.ID] || len(finished)-i <= keep {
			continue
		}
		if path, err := s.path(t.ID); err == nil {
			os.Remove(path)
		}
	}
	s.tidyCopies()
}
