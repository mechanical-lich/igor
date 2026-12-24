package tasks

import (
	"fmt"
	"strings"
	"text/tabwriter"
	"time"
)

// recentTasks is how many finished tasks a listing shows.
const recentTasks = 10

const timeFormat = "2006-01-02 15:04"

// Listing describes every schedule, every unfinished task and the most recent
// finished ones, as aligned text. The user and the model both read this form.
func (s *Store) Listing() string {
	var b strings.Builder
	now := s.now()
	fmt.Fprintf(&b, "It is now %s.\n\nSchedules:\n", now.Local().Format(timeFormat))

	schedules := s.Schedules()
	if len(schedules) == 0 {
		b.WriteString("  none\n")
	} else {
		w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "  ID\tEVERY\tNEXT RUN\tRUNS\tLAST\tTITLE")
		for _, sch := range schedules {
			next := sch.NextRun.Local().Format(timeFormat)
			if sch.Paused {
				next = "paused"
			} else if !sch.NextRun.After(now) {
				next = "due now"
			}
			last := string(sch.LastStatus)
			if last == "" {
				last = "-"
			}
			fmt.Fprintf(w, "  %s\t%s\t%s\t%d\t%s\t%s\n", sch.ID, OneLine(sch.Every, 20), next, sch.Runs, last, OneLine(sch.name(), 60))
		}
		w.Flush()
		for _, sch := range schedules {
			if sch.Paused {
				fmt.Fprintf(&b, "  %s is paused: %s\n", sch.ID, OneLine(sch.PausedReason, 300))
			}
		}
	}

	b.WriteString("\nTasks, newest first:\n")
	all := s.Tasks()
	shown, hidden := []*Task{}, 0
	finished := 0
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].Status.Finished() {
			if finished++; finished > recentTasks {
				hidden++
				continue
			}
		}
		shown = append(shown, all[i])
	}
	if len(shown) == 0 {
		b.WriteString("  none\n")
		return b.String()
	}
	w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
	fmt.Fprintln(w, "  ID\tCREATED\tSTATUS\tKIND\tTITLE\tOUTCOME")
	for _, t := range shown {
		outcome := t.Error
		if outcome == "" {
			outcome = t.Result
		}
		fmt.Fprintf(w, "  %s\t%s\t%s\t%s\t%s\t%s\n", t.ID, t.Created.Local().Format(timeFormat), t.Status, t.Kind,
			OneLine(t.name(), 40), OneLine(outcome, 60))
	}
	w.Flush()
	if hidden > 0 {
		fmt.Fprintf(&b, "  (%d older finished tasks not shown)\n", hidden)
	}
	return b.String()
}

// Details describes one task or schedule in full, by id.
func (s *Store) Details(id string) (string, error) {
	if strings.HasPrefix(id, "s-") {
		sch, err := s.Schedule(id)
		if err != nil {
			return "", err
		}
		return s.scheduleDetails(sch), nil
	}
	t, err := s.Task(id)
	if err != nil {
		return "", err
	}
	return t.details(), nil
}

func line(b *strings.Builder, label, format string, args ...any) {
	fmt.Fprintf(b, "%-11s%s\n", label+":", fmt.Sprintf(format, args...))
}

func when(t time.Time) string {
	if t.IsZero() {
		return "unknown" // left out of a file written by hand
	}
	return t.Local().Format("2006-01-02 15:04:05")
}

func (w *Work) details(b *strings.Builder) {
	if w.Title != "" {
		line(b, "Title", "%s", OneLine(w.Title, 200))
	}
	if w.Kind == KindPlugin {
		line(b, "Plugin", "%s", w.Plugin)
		line(b, "Arguments", "%s", w.ArgsText())
	} else {
		line(b, "Prompt", "%s", w.Prompt)
	}
}

func (t *Task) details() string {
	var b strings.Builder
	line(&b, "Task", "%s", t.ID)
	t.Work.details(&b)
	status := string(t.Status)
	if t.CancelRequested && t.Status == Running {
		status += " (asked to stop)"
	}
	line(&b, "Status", "%s", status)
	if t.ScheduleID != "" {
		line(&b, "Schedule", "%s", t.ScheduleID)
	}
	line(&b, "Created", "%s", when(t.Created))
	if !t.Started.IsZero() {
		line(&b, "Started", "%s", when(t.Started))
	}
	if !t.Finished.IsZero() {
		took := ""
		if !t.Started.IsZero() {
			took = fmt.Sprintf(" (took %s)", t.Finished.Sub(t.Started).Round(10*time.Millisecond))
		}
		line(&b, "Finished", "%s%s", when(t.Finished), took)
	}
	if t.Log != "" {
		line(&b, "Log", "%s", t.Log)
	}
	if t.Error != "" {
		line(&b, "Error", "%s", t.Error)
	}
	if t.Result != "" {
		fmt.Fprintf(&b, "Result:\n%s\n", t.Result)
	}
	return b.String()
}

func (s *Store) scheduleDetails(sch *Schedule) string {
	var b strings.Builder
	line(&b, "Schedule", "%s", sch.ID)
	sch.Work.details(&b)
	line(&b, "Every", "%s", sch.Every)
	if sch.Paused {
		line(&b, "Paused", "%s", sch.PausedReason)
	} else {
		line(&b, "Next run", "%s", when(sch.NextRun))
	}
	line(&b, "Created", "%s", when(sch.Created))
	line(&b, "Runs", "%d finished, %d failed in a row", sch.Runs, sch.Failures)
	if sch.LastTaskID == "" {
		return b.String()
	}
	if t, err := s.Task(sch.LastTaskID); err == nil {
		b.WriteString("\nMost recent run:\n" + t.details())
	} else {
		line(&b, "Last run", "%s (task %s, whose record has been deleted)", sch.LastStatus, sch.LastTaskID)
	}
	return b.String()
}
