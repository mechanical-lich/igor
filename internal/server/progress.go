package server

import (
	"context"
	"errors"

	"github.com/mechanical-lich/igor/internal/agent"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// This file sends the messages of a plugin that calls notify() while its run goes on.
// They do not go through the plugin lane, as that run may well be what occupies it.
// The script waits while its message is sent, so the notification plugin does not run
// beside it, and it can be told whether that worked.
//
// Each message is tried once. That one is on its way is on the record first, so that
// a server which is killed meanwhile leaves behind that it may not have arrived.

// progress is the messages of one run.
type progress struct {
	server  *Server
	task    *tasks.Task
	tried   int
	dropped int
}

// sendProgress has what the plugins of a task send go to where its outcome goes.
func (s *Server) sendProgress(t *tasks.Task, b *bench) *progress {
	p := &progress{server: s, task: t}
	b.plugins.OnNotify(p.send)
	return p
}

func (p *progress) send(ctx context.Context, message plugin.Progress) error {
	s := p.server
	if p.dropped > 0 { // without looking at the files again
		p.dropped++
		return agent.OverProgressLimit(s.cfg.Tasks)
	}
	now, err := s.store.Task(p.task.ID) // the user can have changed it since
	if err != nil {
		return err
	}
	to := s.cfg.Tasks.NotifyThrough(now.Notify)
	if to == "" {
		return errors.New("the results of this work are not sent anywhere")
	}
	if p.tried >= s.cfg.Tasks.MaxProgressMessages {
		p.dropped++
		return agent.OverProgressLimit(s.cfg.Tasks)
	}
	if err := p.record(func(r *tasks.Progress) { r.Sending = true }); err != nil {
		return err
	}
	p.tried++

	defer message.Pause()()
	through := s.serves(to)
	n := &notice{sending: tasks.Notification{To: to, Plugin: through}, taskID: now.ID, about: called(now)}
	n.Notice = plugin.Notice{Title: now.Name(), Text: message.Text, Status: plugin.NoticeProgress, ID: now.ID, Job: now.Name(), Time: s.store.Now()}
	failure := s.sendNow(ctx, n)
	if err := p.record(func(r *tasks.Progress) {
		if failure != nil {
			r.Fail(to, through, s.store.Now(), clip(failure.Error(), maxNoticeError))
			return
		}
		r.Sending = false
		r.Sent++
		r.Destination = ""
		if through != "" {
			r.Destination = to
		}
	}); err != nil {
		s.sayf("%s: how sending a message went could not be recorded: %v", n.about, err)
	}
	if failure != nil {
		s.sayf("%s: a message could not be sent %s: %s", n.about, tasks.Through(to, through), tasks.OneLine(failure.Error(), 300))
	} else {
		s.sayf("%s: a message was sent %s", n.about, tasks.Through(to, through))
	}
	return failure
}

// sendNow sends a notification without waiting for anything.
func (s *Server) sendNow(ctx context.Context, n *notice) error {
	b, err := s.prepareNotice(n)
	defer b.close()
	if err != nil {
		return err
	}
	if b.held != "" {
		return errors.New("the notification plugin " + s.cfg.Destinations.PluginOf(n.sending.To) + " is being changed at this moment by task " + b.heldBy)
	}
	return s.callNotifier(ctx, b, n)
}

func (p *progress) record(change func(*tasks.Progress)) error {
	_, err := p.server.store.UpdateTask(p.task.ID, func(t *tasks.Task) error {
		if t.Progress == nil {
			t.Progress = &tasks.Progress{}
		}
		change(t.Progress)
		return nil
	})
	return err
}

// over records how many messages were dropped. That is done once and not for each, as
// a loop can drop a great many.
func (p *progress) over() {
	if p == nil || p.dropped == 0 {
		return
	}
	if err := p.record(func(r *tasks.Progress) { r.Dropped += p.dropped }); err != nil {
		p.server.sayf("%s: that %d messages were dropped could not be recorded: %v", called(p.task), p.dropped, err)
		return
	}
	p.server.sayf("%s: %d messages were dropped, over the limit of %d for one run", called(p.task), p.dropped, p.server.cfg.Tasks.MaxProgressMessages)
}
