package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/mechanical-lich/igor/internal/agent"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/safetext"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// This file sends the outcome of runs through notification plugins. What there is to
// send is on the record of the run or schedule; see tasks.Notification for what
// happens to it if the server stops. It is sent from there in the plugin lane, as
// something of its own, so the run it is about is over and cannot be changed by it.

const (
	// maxNoticeError is how much is sent of an error or of the reason for a pause, in
	// characters. Of anything else it is plugin.MaxNotice.
	maxNoticeError = 1000
)

// errUnsure is for what was being sent when a server was killed.
var errUnsure = errors.New("igor-server stopped while this was being sent, so it may or may not have arrived. It was not sent again")

// notification is what to put on a record that has news, or nil if the work is not
// to be sent anywhere.
func (s *Server) notification(work *tasks.Work) *tasks.Notification {
	to := s.cfg.Tasks.NotifyThrough(work.Notify)
	if to == "" {
		return nil
	}
	return &tasks.Notification{To: to, Plugin: s.serves(to), State: tasks.NotifyWaiting, Due: s.store.Now()}
}

// serves returns the plugin that sends to a destination, or "" if that is no destination.
func (s *Server) serves(to string) string {
	d, _ := s.cfg.Destinations.Find(to)
	return d.Plugin
}

// outcomeNotification is that for a task that has just ended, whose record is filled
// in but for this.
func (s *Server) outcomeNotification(t *tasks.Task, out outcome) *tasks.Notification {
	if t.Message != nil { // whoever wrote it waits to hear, whatever came of it
		return t.Answered(s.store.Now())
	}
	if t.Status != tasks.Failed && (t.Status != tasks.Done || out.quiet || out.silent || strings.TrimSpace(t.Result) == "") {
		return nil
	}
	return s.notification(&t.Work)
}

// setPaused pauses a schedule. It is for use in updateSchedule, on one that is not
// paused, so that the user is told once.
func (s *Server) setPaused(sch *tasks.Schedule, reason string) {
	sch.Paused, sch.PausedReason = true, reason
	if sch.Thread != "" {
		sch.PausedAt = s.store.Now()
	}
	sch.Notification = s.notification(&sch.Work)
}

// notice is one notification to send.
type notice struct {
	plugin.Notice
	sending tasks.Notification // as it is on its record
	taskID  string             // that it is about, if it is a task
	about   string             // for the server's lines
	// update changes the notification on its record, if it is still this one.
	update func(change func(*tasks.Notification)) error
}

func (s *Server) taskNotice(t *tasks.Task) *notice {
	n := &notice{sending: *t.Notification, taskID: t.ID, about: called(t)}
	job := t.Name()
	n.Notice = plugin.Notice{Title: job, Text: t.Result, Status: plugin.NoticeDone, ID: t.ID, Job: job, Time: t.Finished}
	if t.Status == tasks.Failed {
		n.Title, n.Text, n.Status = job+" failed", t.Error, plugin.NoticeFailed
	}
	n.update = func(change func(*tasks.Notification)) error {
		_, err := s.store.UpdateTask(t.ID, func(now *tasks.Task) error {
			return changeNotification(now.Notification, n, change)
		})
		return err
	}
	return n
}

func (s *Server) pauseNotice(sch *tasks.Schedule) *notice {
	n := &notice{sending: *sch.Notification, about: "the pause of schedule " + sch.ID}
	job := sch.Name()
	n.Notice = plugin.Notice{Title: job + " is paused", Text: sch.PausedReason, Status: plugin.NoticePaused, ID: sch.ID, Job: job, Time: n.sending.Due}
	n.update = func(change func(*tasks.Notification)) error {
		_, err := s.store.UpdateSchedule(sch.ID, func(now *tasks.Schedule) error {
			return changeNotification(now.Notification, n, change)
		})
		return err
	}
	return n
}

// key is what it is held back by; see edits.
func (n *notice) key() string { return "notification " + n.ID }

// changeNotification changes a notification unless another has taken its place, or
// the user has resumed the schedule.
func changeNotification(now *tasks.Notification, was *notice, change func(*tasks.Notification)) error {
	if now == nil || now.State != was.sending.State || !now.Due.Equal(was.sending.Due) {
		return errSkip
	}
	change(now)
	was.sending = *now
	return nil
}

// notices returns what has not been dealt with, oldest first.
func (s *Server) notices() []*notice {
	var out []*notice
	for _, t := range s.store.ToNotify() {
		if t.Message != nil {
			continue // it goes by its thread; see ask.go
		}
		out = append(out, s.taskNotice(t))
	}
	for _, sch := range s.store.Schedules() {
		if sch.Notification.Pending() {
			out = append(out, s.pauseNotice(sch))
		}
	}
	slices.SortStableFunc(out, func(a, b *notice) int { return a.sending.Due.Compare(b.sending.Due) })
	return out
}

// recoverNotices deals with what an earlier server was sending when it stopped.
func (s *Server) recoverNotices() {
	for _, n := range s.notices() {
		if n.sending.State == tasks.NotifySending {
			s.noticeOver(n, errUnsure)
		}
	}
}

func (s *Server) noticeOver(n *notice, failure error) {
	err := n.update(func(now *tasks.Notification) {
		now.State, now.At = tasks.NotifySent, s.store.Now()
		if failure != nil {
			now.State, now.Error = tasks.NotifyFailed, clip(failure.Error(), maxNoticeError)
		}
	})
	if err != nil && !errors.Is(err, errSkip) && !errors.Is(err, tasks.ErrNotFound) {
		s.sayf("%s: how sending its notification went could not be recorded: %v", n.about, err)
	}
	if failure != nil {
		s.sayf("%s: its notification could not be sent %s: %s", n.about, tasks.Through(n.sending.To, n.sending.Plugin), tasks.OneLine(failure.Error(), 300))
		return
	}
	s.sayf("%s: its notification was sent %s", n.about, tasks.Through(n.sending.To, n.sending.Plugin))
}

// send sends one notification, and reports whether it dealt with it. It does not if
// the plugin is being changed at this moment: then it is tried again later.
func (s *Server) send(ctx context.Context, n *notice) bool {
	b, err := s.prepareNotice(n)
	defer b.close()
	if ctx.Err() != nil {
		return false
	}
	if err == nil && b.held != "" {
		s.edits.hold(n.key(), b.heldBy) // until that prompt task is over
		return false
	}
	// Before anything can have been sent, so that it cannot be sent twice.
	if writeErr := n.update(func(now *tasks.Notification) {
		// The config can have changed since this was put on the record.
		now.State, now.Plugin = tasks.NotifySending, s.serves(now.To)
	}); writeErr != nil {
		if !errors.Is(writeErr, errSkip) && !errors.Is(writeErr, tasks.ErrNotFound) {
			s.sayf("%s: its notification was not sent, as that could not be recorded: %v", n.about, writeErr)
		}
		return false
	}
	if err == nil {
		// Like a plugin task, it is short and allowed to finish.
		err = s.callNotifier(context.WithoutCancel(ctx), b, n)
	}
	s.noticeOver(n, err)
	return true
}

// prepareNotice loads the notification plugin as it is now, and no other. A change
// to it needs no approval but that for the secrets it uses.
func (s *Server) prepareNotice(n *notice) (b *bench, err error) {
	defer caught(&err)
	b = &bench{cfg: s.cfg}
	plugins, err := agent.OpenNotifier(s.cfg, s.store, n.sending.To, n.taskID, func(sb *sandbox.Sandbox, src plugin.Source) bool {
		b.present = true
		if why, by := s.edits.changing(sb, src.Paths); why != "" {
			b.held, b.heldBy = why, by
			return false
		}
		return true
	})
	if err != nil {
		return b, err
	}
	b.plugins, b.sandbox = plugins, plugins.Sandbox()
	if _, ok := b.plugins.Lookup(s.cfg.Destinations.PluginOf(n.sending.To)); ok {
		b.held = "" // what is being changed is another that mentions its name
	} else if !b.present {
		b.held, b.heldBy = s.edits.changingAny()
	}
	return b, nil
}

func (s *Server) callNotifier(ctx context.Context, b *bench, n *notice) (err error) {
	defer caught(&err)
	most, full := plugin.MaxNotice, "igor -task "+n.ID
	switch n.Status {
	case plugin.NoticeFailed, plugin.NoticePaused:
		most = maxNoticeError
	case plugin.NoticeProgress, plugin.NoticeEvent, plugin.NoticeMessage:
		full = "" // it is kept nowhere
	}
	blank := b.sandbox.Secrets().Blank
	// Blanked again at the end, as cleaning takes out characters that do not show,
	// which could have been in the middle of a secret.
	safe := func(text string) string { return blank(safetext.Clean(blank(text))) }
	out := n.Notice
	out.Title, out.Job = tasks.OneLine(safe(out.Title), 200), tasks.OneLine(safe(out.Job), 200)
	out.Text = plugin.CutNotice(strings.TrimSpace(safe(out.Text)), most, full)
	if n.Status == plugin.NoticePaused {
		if sch, err := s.store.Schedule(n.ID); err == nil && sch.Thread != "" {
			out.Text += "\n\nThe thread " + sch.Thread + " will not run until you start it. Once this is dealt with, run: " + sch.ToResume()
		} else {
			out.Text += "\n\nIt will not run until you resume it. Once this is dealt with, ask igor to, or run: igor -unpause " + n.ID
		}
	}
	out.Time = out.Time.In(s.store.Now().Location())
	_, err = b.plugins.Notify(ctx, n.sending.To, out)
	if err != nil && !b.present && s.serves(n.sending.To) == "" {
		// It is neither, so it may be a destination that was removed or is too new.
		return fmt.Errorf("%w. If %s was a destination, it is not in the config as igor-server read it when it started. If you have added it since, restart igor-server. To send a schedule's results elsewhere: igor -task <id> -set-notify <name>", err, n.sending.To)
	}
	return err
}
