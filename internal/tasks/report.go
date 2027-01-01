package tasks

import (
	"fmt"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/mechanical-lich/igor/internal/commands"
)

// recentTasks is how many finished tasks a listing shows.
const recentTasks = 10

// Listing describes every schedule, every unfinished task and the most recent
// finished ones, as aligned text. The user and the model both read this form.
func (s *Store) Listing() string {
	var b strings.Builder
	now := s.now()
	fmt.Fprintf(&b, "It is now %s.\n\nSchedules:\n", s.Show(now))

	schedules := slices.DeleteFunc(s.Schedules(), func(sch *Schedule) bool { return sch.Thread != "" })
	if len(schedules) == 0 {
		b.WriteString("  none\n")
	} else {
		w := tabwriter.NewWriter(&b, 0, 0, 2, ' ', 0)
		fmt.Fprintln(w, "  ID\tKIND\tWHEN\tNEXT RUN\tRUNS\tLAST\tTITLE")
		for _, sch := range schedules {
			next := "paused"
			if !sch.Paused {
				next = s.NextRunText(sch)
			}
			last := string(sch.LastStatus)
			if last == "" {
				last = "-"
			} else if sch.LastQuiet {
				last += ", nothing to report"
			}
			fmt.Fprintf(w, "  %s\t%s\t%s\t%s\t%d\t%s\t%s\n", sch.ID, sch.kindText(), sch.InWords(), next, sch.Runs, last, OneLine(sch.Name(), 60))
		}
		w.Flush()
		for _, sch := range schedules {
			if sch.Paused {
				fmt.Fprintf(&b, "  %s is paused: %s\n", sch.ID, OneLine(sch.PausedReason, 600))
			}
			for _, a := range sch.AllAccepted() {
				fmt.Fprintf(&b, "  %s: %s\n", sch.ID, OneLine(s.AcceptedText(a), 600))
			}
		}
	}

	if threads := s.Threads(); len(threads) > 0 {
		s.threadListing(&b, threads)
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
		if t.Quiet {
			outcome = "nothing to report"
		}
		if t.Message != nil && t.Status == Done {
			outcome = "answered"
		}
		if t.AtSummary() && !t.Status.Finished() {
			outcome = t.stage()
		}
		width := 60
		if t.Waiting() {
			outcome = "to run " + s.DueText(t)
		}
		if t.HeldBack() {
			outcome, width = "held back: "+t.Held, 160
		}
		fmt.Fprintf(w, "  %s\t%s\t%s\t%s\t%s\t%s\n", t.ID, s.Show(t.Created), t.Status, t.kindShown(),
			OneLine(t.Name(), 40), OneLine(outcome, width))
	}
	w.Flush()
	if hidden > 0 {
		fmt.Fprintf(&b, "  (%d older finished tasks not shown)\n", hidden)
	}
	return b.String()
}

// stage says how far a task is that has collected something to summarize.
func (t *Task) stage() string {
	if t.Status == Running {
		return "the plugin has run, and the model is writing the summary"
	}
	return "the plugin has run, and what it returned waits for the model to summarize it"
}

// Details describes one task or schedule in full, by id.
func (s *Store) Details(id string) (string, error) { return s.details(id, true) }

// DetailsForModel is Details without what a plugin collected for a summary, only
// how much that was. Such data can hold text written by outsiders, and the point
// of a summary is that no model with tools has to read it.
func (s *Store) DetailsForModel(id string) (string, error) { return s.details(id, false) }

func (s *Store) details(id string, collected bool) (string, error) {
	if strings.HasPrefix(id, "s-") {
		sch, err := s.Schedule(id)
		if err != nil {
			return "", err
		}
		return s.scheduleDetails(sch, collected), nil
	}
	t, err := s.Task(id)
	if err != nil {
		return "", err
	}
	return s.taskDetails(t, true, collected), nil
}

func line(b *strings.Builder, label, format string, args ...any) {
	fmt.Fprintf(b, "%-11s%s\n", label+":", fmt.Sprintf(format, args...))
}

// commandsLine names the user's commands that a plugin uses, if any.
func commandsLine(b *strings.Builder, used []commands.Approved) {
	var names []string
	for _, c := range used {
		names = append(names, c.Name)
	}
	if len(names) > 0 {
		line(b, "Commands", "%s", strings.Join(names, ", "))
	}
}

func (s *Store) when(t time.Time) string {
	if t.IsZero() {
		return "unknown" // left out of a file written by hand
	}
	return t.In(s.now().Location()).Format("Mon 2006-01-02 15:04:05")
}

// DueText says when a one-off that is waiting for its moment will run.
func (s *Store) DueText(t *Task) string {
	if !t.NotBefore.After(s.now()) {
		if t.HeldBack() {
			return "once, due now, but held back: " + t.Held
		}
		return "once, due now"
	}
	return "once, on " + s.Show(t.NotBefore)
}

// NextRunText describes when an active schedule runs next.
func (s *Store) NextRunText(sch *Schedule) string {
	now := s.now()
	// Due already, unless it is a new file with a time of day, which waits
	// for that time to come round.
	if !sch.NextRun.After(now) && (sch.At == "" || !sch.NextRun.IsZero()) {
		return "due now"
	}
	next, err := sch.Upcoming(now)
	if err != nil {
		return "unknown"
	}
	return s.Show(next)
}

// kindText is the kind for a list, with the profile if there is one.
func (w *Work) kindText() string {
	kind := OneLine(string(w.Kind), 10)
	if w.Summarized() {
		kind += " + summary"
	}
	var in []string
	if w.InRole != "" {
		in = append(in, "as "+OneLine(w.InRole, 64))
	}
	if w.UsesModel() && w.Profile != nil {
		in = append(in, OneLine(w.Profile.Profile, 64))
	}
	if len(in) > 0 {
		kind += " (" + strings.Join(in, ", ") + ")"
	}
	return kind
}

// kindShown is kindText, or says that it is a message from outside.
func (t *Task) kindShown() string {
	if t.Message != nil {
		return strings.Replace(t.kindText(), string(KindPrompt), "message", 1)
	}
	return t.kindText()
}

// details describes the work. args is for in place of the arguments, if they are not to be
// shown.
func (w *Work) details(b *strings.Builder, args string) {
	if w.Title != "" {
		line(b, "Title", "%s", OneLine(w.Title, 200))
	}
	if w.Kind == KindPlugin {
		line(b, "Plugin", "%s", w.Plugin)
		if args == "" {
			args = w.ArgsText()
		}
		line(b, "Arguments", "%s", args)
	} else if args != "" {
		line(b, "Prompt", "%s", args)
	} else {
		line(b, "Prompt", "%s", w.Prompt)
	}
	if w.Summarized() {
		line(b, "Summarize", "%s", w.Summarize)
	}
	if w.UsesModel() && w.Profile != nil {
		line(b, "Profile", "%s", OneLine(w.Profile.Describe(), 300))
	}
	if w.InRole != "" {
		line(b, "Role", "%s", OneLine(w.InRole, 64))
	}
	if w.TimeLimit != "" {
		line(b, "Limit", "stopped after %s", OneLine(w.TimeLimit, 40))
	}
	if w.Notify != "" {
		line(b, "Notify", "%s", OneLine(w.Notify, 64))
	}
}

// taskDetails describes a task. Under its schedule, what it was to do has been
// said already. collected says whether to show what there was to summarize.
func (s *Store) taskDetails(t *Task, work, collected bool) string {
	var b strings.Builder
	line(&b, "Task", "%s", t.ID)
	if work {
		args := ""
		if t.Event != nil && !collected {
			args = "one event of the thread " + t.Event.Thread + ", which is not shown to you because it can hold text from outsiders. The user can read it with: igor -task " + t.ID
		}
		if t.Message != nil && !collected {
			args = "a message that came in through the thread " + t.Event.Thread + ", which is not shown to you, nor is the answer, because outsiders can read and write there. The user can read both with: igor -task " + t.ID
		}
		t.Work.details(&b, args)
	}
	if m := t.Message; m != nil {
		line(&b, "Thread", "%s, by its rule %s", t.Event.Thread, OneLine(m.Rule, 100))
		if collected {
			line(&b, "From", "%s", OneLine(named(m.Sender, m.SenderName), 300))
			line(&b, "Place", "%s", OneLine(named(m.Place, m.PlaceName), 300))
			line(&b, "Talk", "%s", OneLine(m.Conversation, 300))
			line(&b, "Reply to", "%s, through %s", OneLine((&Work{Args: m.Reply}).ArgsText(), 4000), OneLine(m.Through, 64))
		}
	}
	status := string(t.Status)
	if t.CancelRequested && t.Status == Running {
		status += " (asked to stop)"
	} else if t.AtSummary() && !t.Status.Finished() {
		status += " (" + t.stage() + ")"
	} else if t.Quiet {
		status += ", with nothing to report"
	}
	line(&b, "Status", "%s", status)
	if t.ScheduleID != "" {
		line(&b, "Schedule", "%s", t.ScheduleID)
	}
	commandsLine(&b, t.Commands)
	if t.Waiting() {
		line(&b, "Runs", "%s", s.DueText(t))
	} else if !t.NotBefore.IsZero() {
		line(&b, "Set for", "%s", s.when(t.NotBefore))
	}
	if t.HeldBack() {
		line(&b, "Held back", "%s. It will start, or be checked again, once that task has ended.", t.Held)
	}
	line(&b, "Created", "%s", s.when(t.Created))
	if !t.Started.IsZero() {
		line(&b, "Started", "%s", s.when(t.Started))
	}
	if late := t.Late(); late != "" {
		line(&b, "Late", "%s", late)
	}
	if !t.Finished.IsZero() {
		took := ""
		if !t.Started.IsZero() {
			took = fmt.Sprintf(" (took %s)", t.Finished.Sub(t.Started).Round(10*time.Millisecond))
		}
		line(&b, "Finished", "%s%s", s.when(t.Finished), took)
	}
	for _, a := range t.AllAccepted() {
		line(&b, "Changed", "%s", s.AcceptedText(a))
	}
	if t.Progress != nil {
		line(&b, "Messages", "%s", t.Progress.text())
	}
	if t.Notification != nil {
		line(&b, "Notified", "%s", s.notified(t.Notification))
	}
	if t.Log != "" {
		line(&b, "Log", "%s", t.Log)
	}
	if t.Error != "" {
		line(&b, "Error", "%s", t.Error)
	}
	if t.Result != "" && (t.Message == nil || collected) {
		fmt.Fprintf(&b, "Result:\n%s\n", t.Result)
	}
	if c := t.Collected; c != nil && collected {
		given := ""
		if c.Given > 0 {
			given = fmt.Sprintf(" The model was given the first %d of these %d characters.", c.Given, len(c.Text))
		}
		fmt.Fprintf(&b, "\nWhat the plugin returned on %s:%s\n%s\n", s.when(c.At), given, c.Text)
	} else if c != nil {
		line(&b, "Collected", "%d characters, which are not shown to you because they can hold text from outsiders. The user can read them with: igor -task %s", len(c.Text), t.ID)
	}
	return b.String()
}

func (s *Store) scheduleDetails(sch *Schedule, collected bool) string {
	var b strings.Builder
	line(&b, "Schedule", "%s", sch.ID)
	sch.Work.details(&b, "")
	line(&b, "Runs", "%s", sch.InWords())
	if sch.Thread != "" {
		s.threadDetails(&b, sch)
	}
	commandsLine(&b, sch.Commands)
	if sch.Paused {
		line(&b, "Paused", "%s", sch.PausedReason)
		if sch.Notification != nil {
			line(&b, "Notified", "that it was paused: %s", s.notified(sch.Notification))
		}
	} else if sch.Thread == "" {
		line(&b, "Next run", "%s", s.NextRunText(sch))
	}
	for _, a := range sch.AllAccepted() {
		line(&b, "Changed", "%s", s.AcceptedText(a))
	}
	line(&b, "Created", "%s", s.when(sch.Created))
	inARow := ""
	if sch.Failures > 0 {
		inARow = fmt.Sprintf(" (%d in a row, most recently)", sch.Failures)
	}
	if sch.Role == RoleThread || sch.Role == RoleReply {
		return b.String() // it has no runs that end up as tasks
	}
	line(&b, "So far", "%d finished, %d failed%s", sch.Runs, sch.FailedRuns, inARow)
	for _, t := range s.Unfinished() {
		if t.ScheduleID == sch.ID && t.HeldBack() {
			line(&b, "Waiting", "task %s, held back: %s", t.ID, t.Held)
		}
	}
	if sch.LastTaskID == "" {
		return b.String()
	}
	t, err := s.Task(sch.LastTaskID)
	if err == nil {
		b.WriteString("\nMost recent run:\n" + s.taskDetails(t, false, collected))
	} else {
		line(&b, "Last run", "%s (task %s, whose record has been deleted)", sch.LastStatus, sch.LastTaskID)
	}
	if out := sch.LastOutput; out != nil && (err != nil || out.TaskID != sch.LastTaskID) {
		fmt.Fprintf(&b, "\nLatest output, from task %s on %s:\n%s\n", out.TaskID, s.when(out.At), out.Text)
		if out.Cut {
			b.WriteString("(there is more in the task's record)\n")
		}
	}
	return b.String()
}

// named is an id with the name that goes with it, if there is one.
func named(id, name string) string {
	if name == "" {
		return id
	}
	return id + " (" + name + ")"
}
