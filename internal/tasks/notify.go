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
	To string `json:"to"` // the destination or plugin that the work named
	// Plugin is the one that sends to it, if To is a destination.
	Plugin string            `json:"plugin,omitempty"`
	State  NotificationState `json:"state"`
	Due    time.Time         `json:"due"`         // when there was something to send
	At     time.Time         `json:"at,omitzero"` // when it was sent or had failed
	Error  string            `json:"error,omitempty"`
}

// Progress is what became of the messages that the plugins of a run sent with
// notify() while it went on. Each is tried once, when the plugin sends it.
type Progress struct {
	Sent   int `json:"sent,omitempty"`
	Failed int `json:"failed,omitempty"`
	// Dropped were over the limit for one run.
	Dropped int `json:"dropped,omitempty"`
	// Sending is set while one is on its way. If it still is when a server starts,
	// nobody can say whether that arrived.
	Sending bool `json:"sending,omitempty"`
	// Destination is where the latest that was sent went, if that was one of the config's.
	Destination string `json:"destination,omitempty"`
	// To, Plugin, At and Error are about the latest that failed, as in a Notification.
	To     string    `json:"to,omitempty"`
	Plugin string    `json:"plugin,omitempty"`
	At     time.Time `json:"at,omitzero"`
	Error  string    `json:"error,omitempty"`
}

// Fail records that the message being sent did not get through.
func (p *Progress) Fail(to, plugin string, at time.Time, why string) {
	p.Sending, p.To, p.Plugin, p.At, p.Error = false, to, plugin, at, why
	p.Failed++
}

func (p *Progress) text() string {
	parts := []string{fmt.Sprintf("%d sent", p.Sent)}
	if p.Destination != "" {
		parts[0] += " (the latest to " + OneLine(p.Destination, 64) + ")"
	}
	if p.Sending {
		parts = append(parts, "1 being sent")
	}
	if p.Failed > 0 {
		parts = append(parts, fmt.Sprintf("%d could not be sent", p.Failed))
	}
	if p.Dropped > 0 {
		parts = append(parts, fmt.Sprintf("%d dropped, over the limit for one run", p.Dropped))
	}
	text := strings.Join(parts, ", ")
	if p.Failed > 0 {
		text += ". The latest failure, " + Through(p.To, p.Plugin) + ": " + OneLine(p.Error, 600)
	}
	return text
}

// progressFailedSince reports whether a run that has ended has messages which could
// not be sent, and the user does not know yet. One they cancelled does not count. They are told once it has ended.
func (t *Task) progressFailedSince(since time.Time) bool {
	return t.Progress != nil && t.Progress.Failed > 0 && t.Status != Cancelled && t.Finished.After(since)
}

// Through says where something is sent: to a destination through a plugin, or, if plugin
// is empty, through the plugin that is named in to.
func Through(to, plugin string) string {
	if plugin == "" {
		return "through " + OneLine(to, 64)
	}
	return "to " + OneLine(to, 64) + " through " + OneLine(plugin, 64)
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
	through := Through(n.To, n.Plugin)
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
	add := func(id, about, name string, n *Notification, count int) {
		f := failures[id]
		if f == nil {
			f = &failure{}
			failures[id], names[id] = f, name
			order = append(order, id)
		}
		f.count += count
		if f.latest == nil || !n.At.Before(f.latest.At) {
			f.latest, f.about = n, about
		}
	}
	there := map[string]bool{}
	for _, sch := range schedules {
		there[sch.ID] = true
		if sch.Notification.failedSince(since.At) {
			add(sch.ID, sch.ID, sch.Name(), sch.Notification, 1)
		}
	}
	for _, t := range all {
		if t.Message != nil {
			continue // see messageNews
		}
		id := t.ID
		if t.ScheduleID != "" {
			if id = t.ScheduleID; !there[id] {
				continue // removed since
			}
		}
		if t.progressFailedSince(since.At) {
			p := t.Progress
			add(id, t.ID, t.Name(), &Notification{To: p.To, Plugin: p.Plugin, State: NotifyFailed, At: p.At, Error: p.Error}, p.Failed)
		}
		if t.Notification.failedSince(since.At) {
			add(id, t.ID, t.Name(), t.Notification, 1)
		}
	}
	var out []Entry
	for _, id := range order {
		f := failures[id]
		in.News++
		text := fmt.Sprintf("%s (%s): ", OneLine(names[id], 60), id)
		if f.count > 1 {
			text += fmt.Sprintf("%d of them; the latest ", f.count)
		}
		it := "the plugin"
		if f.latest.Plugin != "" {
			it = "the destination"
		}
		text += s.notified(f.latest) + "\n  Nothing is wrong with the work itself, and it is not sent again. To try " + it + ": igor -notify-test " + OneLine(f.latest.To, 64)
		out = append(out, Entry{Heading: "Notifications that could not be sent:", ID: "notify " + id, About: f.about, Text: text})
	}
	return out
}

// SetNotify changes where the outcome of a schedule or an unfinished task is sent:
// the name of a destination or a notification plugin, "none", or "" for the default. A run that has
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
	case t.Message != nil:
		return fmt.Errorf("task %s answers a message, and the answer goes back to where that came from", t.ID)
	case t.Status.Finished():
		return fmt.Errorf("task %s has already finished", t.ID)
	case t.ScheduleID != "":
		return fmt.Errorf("task %s is a run of schedule %s; change that instead", t.ID, t.ScheduleID)
	}
	return nil
}
