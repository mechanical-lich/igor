package tasks

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// A Notification is what igor-server has to send, through a notification plugin,
// about a run or about a schedule that it paused. It is on the record of what it is
// about, and gets there in the same write as the news itself. So wherever a server
// stops, the next one finds both or neither:
//
//	waiting  nothing has been sent. It will be.
//	sending  the plugin was started. If a server finds one of these when it starts,
//	         nobody can say whether it arrived. It is not sent again, and counts
//	         as failed.
//	sent, failed  that was the end of it.
//
// In all it is sent at most once, and never left out without the inbox saying so.
type Notification struct {
	To    string            `json:"to"` // the plugin
	State NotificationState `json:"state"`
	Due   time.Time         `json:"due"`         // when there was something to send
	At    time.Time         `json:"at,omitzero"` // when it was sent or had failed
	Error string            `json:"error,omitempty"`
	// Text is what to send, if that is not the result or the error of the run.
	Text string `json:"text,omitempty"`
}

// NotificationState is how far a Notification is.
type NotificationState string

const (
	NotifyWaiting NotificationState = "waiting"
	NotifySending NotificationState = "sending"
	NotifySent    NotificationState = "sent"
	NotifyFailed  NotificationState = "failed"
)

// Pending reports whether there is still something to do about it.
func (n *Notification) Pending() bool {
	return n != nil && (n.State == NotifyWaiting || n.State == NotifySending)
}

// failedSince reports whether it could not be sent and the user does not know yet.
func (n *Notification) failedSince(since time.Time) bool {
	return n != nil && n.State == NotifyFailed && n.At.After(since)
}

// ToNotify returns the finished tasks with a notification that has not been dealt
// with, oldest first.
func (s *Store) ToNotify() []*Task {
	return slices.DeleteFunc(s.unsettled(), func(t *Task) bool { return !t.Status.Finished() })
}

// notified says how a notification stands.
func (s *Store) notified(n *Notification) string {
	through := "through " + OneLine(n.To, 64)
	switch n.State {
	case NotifySent:
		return "sent " + through + " on " + s.Show(n.At)
	case NotifyFailed:
		return "could not be sent " + through + " on " + s.Show(n.At) + ": " + OneLine(n.Error, 600)
	case NotifySending:
		return "being sent " + through
	}
	return "waiting to be sent " + through
}

// notifyNews is the part of the inbox about notifications that could not be sent.
func (s *Store) notifyNews(since Seen, all []*Task, schedules []*Schedule, in *Inbox) []Entry {
	type failure struct {
		latest *Notification
		about  string // the id of the record it is on
		count  int
	}
	failures := map[string]*failure{}
	var order []string
	names := map[string]string{}
	add := func(id, about, name string, n *Notification) {
		if !n.failedSince(since.At) {
			return
		}
		f := failures[id]
		if f == nil {
			f = &failure{}
			failures[id], names[id] = f, name
			order = append(order, id)
		}
		f.count++
		if f.latest == nil || !n.At.Before(f.latest.At) {
			f.latest, f.about = n, about
		}
	}
	there := map[string]bool{}
	for _, sch := range schedules {
		there[sch.ID] = true
		add(sch.ID, sch.ID, sch.Name(), sch.Notification)
	}
	for _, t := range all {
		id := t.ID
		if t.ScheduleID != "" {
			if id = t.ScheduleID; !there[id] {
				continue // removed since
			}
		}
		add(id, t.ID, t.Name(), t.Notification)
	}
	var out []Entry
	for _, id := range order {
		f := failures[id]
		in.News++
		text := fmt.Sprintf("%s (%s): ", OneLine(names[id], 60), id)
		if f.count > 1 {
			text += fmt.Sprintf("%d of them; the latest ", f.count)
		}
		text += s.notified(f.latest) + "\n  Nothing is wrong with the work itself, and it is not sent again. To try the plugin: igor -notify-test " + OneLine(f.latest.To, 64)
		out = append(out, Entry{Heading: "Notifications that could not be sent:", ID: "notify " + id, About: f.about, Text: text})
	}
	return out
}

// SetNotify changes where the outcome of a schedule or an unfinished task is sent:
// the name of a notification plugin, "none", or "" for the default. A run that has
// not finished follows its schedule.
func (s *Store) SetNotify(id, notify string) error {
	if strings.HasPrefix(id, "s-") {
		_, err := s.UpdateSchedule(id, func(sch *Schedule) error {
			sch.Notify = notify
			for _, t := range s.Tasks() {
				if t.ScheduleID != id || t.Status.Finished() {
					continue
				}
				t.Notify = notify
				if err := s.write(t.ID, t); err != nil {
					return err
				}
			}
			return nil
		})
		return err
	}
	_, err := s.UpdateTask(id, func(t *Task) error {
		if err := t.MayChangeNotify(); err != nil {
			return err
		}
		t.Notify = notify
		return nil
	})
	return err
}

// MayChangeNotify returns why it cannot be changed where a task's outcome is sent,
// if so.
func (t *Task) MayChangeNotify() error {
	switch {
	case t.Status.Finished():
		return fmt.Errorf("task %s has already finished", t.ID)
	case t.ScheduleID != "":
		return fmt.Errorf("task %s is a run of schedule %s; change that instead", t.ID, t.ScheduleID)
	}
	return nil
}
