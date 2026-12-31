package tasks

import (
	"errors"
	"strings"
	"time"
)

// A plugin task can have a second step, in which the model words a summary of
// what the plugin returned. Both steps are one task with one record:
//
//	queued                 the plugin has not run
//	running                the plugin is running
//	queued, Collected set  its output waits for the model
//	running, Collected set the model is writing the summary
//
// The output goes on the record in the same write that puts the task back in
// the queue. So wherever a server stops, the next one finds either a plugin that
// may have been interrupted, which is not run again, or output that needs only
// the model. That step changes nothing outside the record, so it can be started
// again however far it had come.

// Collected is what a plugin returned for the model to summarize.
type Collected struct {
	At   time.Time `json:"at"`
	Text string    `json:"text"`
	// Began is when the summary was last started.
	Began time.Time `json:"began,omitzero"`
	// Given is how much of Text the model was given, in bytes, if it was not all.
	Given int `json:"given,omitempty"`
}

// Summarized reports whether the work is a plugin with a summary after it.
func (w *Work) Summarized() bool {
	return w.Kind == KindPlugin && strings.TrimSpace(w.Summarize) != ""
}

// UsesModel reports whether any part of the work needs the model.
func (w *Work) UsesModel() bool { return w.Kind == KindPrompt || w.Summarized() }

// AtSummary reports whether the plugin of a task with a summary has run, so that
// what remains of it, or was its last step, is the summary.
func (t *Task) AtSummary() bool { return t.Summarized() && t.Collected != nil }

// ErrCancelled is why a task that was to go on to its next step did not.
var ErrCancelled = errors.New("cancelled by the user")

// AwaitSummary puts a running task back in the queue for the model to write its
// summary, or to start on it again. It is for use in UpdateTask.
func (t *Task) AwaitSummary() error {
	if t.CancelRequested {
		return ErrCancelled
	}
	t.Status, t.Collected.Began, t.Collected.Given = Queued, time.Time{}, 0
	return nil
}

// Previous returns the summary before this one, or "" if there is none, and
// when it was made.
func (s *Store) Previous(scheduleID string) (text string, at time.Time) {
	sch, err := s.Schedule(scheduleID)
	if err != nil || sch.LastOutput == nil {
		return "", time.Time{}
	}
	out := sch.LastOutput
	if t, err := s.Task(out.TaskID); err == nil {
		if !t.AtSummary() {
			return "", time.Time{} // from before the schedule had a summary
		}
		return t.Result, out.At
	}
	return out.Text, out.At
}

// Profiled is the record of a changed profile that was accepted automatically.
// A prompt has no plugin, so it is in Accepted there. A plugin with a summary can
// have both.
func (s *Schedule) Profiled() *Accepted {
	if s.Kind == KindPrompt {
		return s.Accepted
	}
	return s.AcceptedProfile
}

// SetProfiled replaces that record, or removes it if given nil.
func (s *Schedule) SetProfiled(a *Accepted) {
	if s.Kind == KindPrompt {
		s.Accepted = a
	} else {
		s.AcceptedProfile = a
	}
}

// AllAccepted is every change that was accepted automatically.
func (s *Schedule) AllAccepted() []*Accepted { return present(s.Accepted, s.AcceptedProfile) }

// AllAccepted is the same for a one-off.
func (t *Task) AllAccepted() []*Accepted { return present(t.Accepted, t.AcceptedProfile) }

func present(all ...*Accepted) (out []*Accepted) {
	for _, a := range all {
		if a != nil {
			out = append(out, a)
		}
	}
	return out
}
