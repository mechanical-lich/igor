package server

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mechanical-lich/igor/internal/agent"
	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// This file runs the threads in the user's config: plugins that report events, and the
// rules that say what comes of those.
//
// The plugin of a thread runs in a goroutine of its own, outside the lanes, until it is stopped. If it ends by
// itself it is started again, after a wait that grows.
//
// take, which the script calls, decides whether one is
// accepted, and writes it down. Step then deals with them one after the other, so they
// are in order, and the script never waits for what comes of them. An event leaves the
// file once that is done. So a server that is killed loses none, and does none twice.

// pace is how long things take, which tests change.
type pace struct {
	first, most time.Duration // before a plugin that has ended is started again
	well        time.Duration // running for so long wipes out how often it ended before
	busy        time.Duration // without wait() or ws_read() is worth telling the user about
	flush       time.Duration // between writing down what can wait
}

var usualPace = pace{first: 5 * time.Second, most: 15 * time.Minute, well: 10 * time.Minute, busy: 10 * time.Minute, flush: 5 * time.Second}

type threads struct {
	pace
	opened bool
	all    []*liveThread
}

// liveThread is one of them.
type liveThread struct {
	server *Server
	conf   config.Thread
	mainID string // of its records in the store

	mu      sync.Mutex // for what follows, which the script changes as well
	state   *tasks.ThreadState
	unsaved bool
	saved   time.Time

	// The rest is for the goroutine of Step only.
	checked  bool // whether an earlier server had come to the first event
	oldSaid  bool
	run      *liveRun
	failures int           // ends in a row
	retry    time.Time     // when to start it again
	sending  chan struct{} // closed when the event being sent is
	heldSaid bool

	// These are about messages for the model; see ask.go.
	looked   bool            // as checked, for those that were accepted
	replying chan struct{}   // closed when what is being sent about one is
	stopped  bool            // none are answered now
	waits    map[string]bool // reply plugins that the user has to look at
}

// liveRun is one run of the plugin of a thread.
type liveRun struct {
	stop    context.CancelCauseFunc
	life    plugin.Life
	began   time.Time
	version plugin.Version // what runs
	done    chan struct{}  // closed when it is over, and what follows is right
	result  string
	err     error
	cause   error // why it was stopped, or nil if it ended by itself
}

// Why the plugin of a thread is stopped. None of them count as a failure.
var (
	errThreadStopped = errors.New("it was stopped")
	errThreadChanged = errors.New("a plugin was changed")
)

// Why an event cannot be taken.
var errNotSaved = errors.New("it could not be written down")

func isClosed(done chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

// openThreads makes the records of the threads fit the config, and goes on from where an
// earlier server left off.
func (s *Server) openThreads() {
	s.threads.opened = true
	gone, err := s.store.KeepThreads(s.cfg.Threads.Names())
	if err != nil {
		s.sayf("what is left of threads that are no longer in the config could not be deleted: %v", err)
	}
	for _, name := range gone {
		s.forgetConversations(name)
		s.sayf("the thread %s is not in the config any more, so its approval and what was known of it are deleted", name)
	}
	defer s.recoverMessages()
	for _, conf := range s.cfg.Threads {
		rec, err := s.store.SyncThread(conf)
		if err != nil {
			s.sayf("the thread %s cannot be used: %v", conf.Name, err)
			continue
		}
		th := &liveThread{server: s, conf: conf, mainID: rec.Main.ID, state: rec.State}
		th.state.Life, th.state.Since, th.state.Restarts, th.state.BusySince = tasks.NotRunning, s.store.Now(), 0, time.Time{}
		th.state.Connections, th.state.NotConnected = nil, time.Time{}
		if i := slices.IndexFunc(th.state.Outbox, func(d tasks.Delivery) bool { return d.Sending }); i >= 0 {
			th.failedDelivery(th.state.Outbox[i].Through, errUnsure)
			th.state.Outbox = slices.Delete(slices.Clone(th.state.Outbox), i, i+1)
		}
		if p := th.state.Pending; len(p) > 0 && p[0].Sending {
			th.failed(p[0], errUnsure)
			th.state.Pending = p[1:]
		}
		th.save()
		s.threads.all = append(s.threads.all, th)
		switch waits := rec.Waits(); {
		case rec.Main.Stopped:
			s.sayf("thread %s is stopped, as you left it. To start it: %s", conf.Name, rec.Main.ToResume())
		case waits != nil:
			s.sayf("thread %s does not run: %s. To look at it and decide: %s", conf.Name, tasks.OneLine(waits.PausedReason, 600), waits.ToResume())
		}
	}
}

// stepThreads looks at each thread once: it deals with the next event, and starts or stops
// its plugin.
func (s *Server) stepThreads(ctx context.Context) {
	if !s.threads.opened {
		s.openThreads()
	}
	if len(s.threads.all) == 0 {
		return
	}
	records := s.store.ThreadRecords()
	for _, th := range s.threads.all {
		if ctx.Err() != nil {
			return
		}
		if !th.fits(records[th.conf.Name]) {
			// The record was deleted by hand, or the user changed the config and has
			// approved something that this server knows nothing of.
			th.stop(errThreadStopped)
			th.stopped = true
			if !th.oldSaid {
				th.oldSaid = true
				s.sayf("thread %s is not what it was in the config when igor-server started. It does not run until you restart igor-server", th.conf.Name)
			}
			continue
		}
		rec := records[th.conf.Name]
		th.handleEvents(ctx, rec)
		th.keepRunning(ctx, rec)
		th.flush()
	}
}

// fits reports whether the records are those of the thread as this server knows it.
func (th *liveThread) fits(rec *tasks.Thread) bool {
	if rec == nil || rec.Main.ID != th.mainID || rec.Main.Plugin != th.conf.Plugin {
		return false
	}
	for i := range th.conf.Rules {
		if r := &th.conf.Rules[i]; r.Do != config.DoNotify && rec.HandlerFor(r) == nil {
			return false
		}
	}
	return len(rec.Handlers) == tasks.HandlersOf(th.conf)
}

// stopThreads stops the plugins of all threads, and waits until they have and until an event
// that is being sent has been.
func (s *Server) stopThreads() {
	for _, th := range s.threads.all {
		th.stop(errStopping)
	}
	for _, th := range s.threads.all {
		if th.run != nil {
			<-th.run.done
			th.run = nil
			s.sayf("thread %s stopped", th.conf.Name)
		}
		if th.sending != nil {
			<-th.sending
		}
		if th.replying != nil {
			<-th.replying
		}
		th.setLife(tasks.NotRunning, time.Time{})
	}
}

// -----------------------------------------------------------------------------
// Taking events
// -----------------------------------------------------------------------------

// take is what emit() calls, in the goroutine of the script.
func (th *liveThread) take(_ context.Context, e plugin.Event) (plugin.Verdict, error) {
	s := th.server
	event := tasks.Event{ID: e.ID, Text: e.Text, Data: e.Data}
	sender, place := "", ""
	if m := e.Message; m != nil {
		event.Message = &tasks.Message{Sender: m.Sender, SenderName: m.SenderName, Place: m.Place, PlaceName: m.PlaceName,
			Conversation: m.Conversation, Reply: m.Reply, StartOver: m.StartOver}
		sender, place = m.Sender, m.Place
	}
	rule := th.conf.Match(sender, place)
	if rule == nil || rule.Do == config.DoAsk {
		return th.takeMessage(event, e.Message, rule)
	}
	if e.Text == "" {
		// Only a message for the model may have none. Here there is nothing to do with it.
		return plugin.Verdict{Reason: plugin.Incomplete}, nil
	}
	if len(th.conf.Rules) > 1 {
		event.Rule = rule.Key
	}
	th.mu.Lock()
	defer th.mu.Unlock()
	before := th.state.Clone()
	v, first := th.state.Take(event, s.store.Now(), th.conf.MaxPerHour)
	switch v {
	case tasks.EventSeen:
		th.unsaved = true
		return plugin.Verdict{Reason: plugin.Duplicate}, nil
	case tasks.EventOver:
		th.unsaved = true
		if first {
			text := fmt.Sprintf("The thread %s reports more events than it may: %d in an hour, which is max_per_hour in the config, or more are waiting than igor keeps. Events are dropped until there is room again. You are told of this once, and not for each event.", th.conf.Name, th.conf.MaxPerHour)
			s.sayf("thread %s: %s", th.conf.Name, text)
			if th.noticeTo() != "" {
				th.state.Pending = append(th.state.Pending, tasks.Event{Text: text, At: s.store.Now(), Notice: true})
			}
			th.save()
			s.nudge()
		}
		return plugin.Verdict{Reason: plugin.OverLimit}, nil
	}
	if err := th.save(); err != nil {
		th.state = before
		return plugin.Verdict{}, errNotSaved
	}
	s.nudge()
	return plugin.Verdict{Accepted: true}, nil
}

// ruleOf returns the rule for an event that was accepted, as the config is now.
func (th *liveThread) ruleOf(e *tasks.Event) *config.EventRule {
	if e.Message == nil {
		return th.conf.Match("", "")
	}
	return th.conf.Match(e.Message.Sender, e.Message.Place)
}

// noticeTo is where the user is told that events are dropped, or "": where those go, if they
// all go to one place, and else their default.
func (th *liveThread) noticeTo() string {
	if rules := th.conf.Rules; len(rules) == 1 && rules[0].Do == config.DoNotify {
		return rules[0].To
	}
	return th.server.cfg.Tasks.NotifyThrough("")
}

// nudge has Run look for work now.
func (s *Server) nudge() {
	select {
	case s.ended <- struct{}{}:
	default:
	}
}

// save writes the state down. Call it with mu held, or before anything else has the
// thread.
func (th *liveThread) save() error {
	err := th.server.store.SaveThreadState(th.state)
	th.unsaved, th.saved = err != nil, th.server.store.Now()
	if err != nil {
		th.server.sayf("thread %s: what happened could not be written down: %v", th.conf.Name, err)
	}
	return err
}

// flush writes down what did not need to be at once, such as how many events were
// dropped. A script can cause a great many of those.
func (th *liveThread) flush() {
	th.mu.Lock()
	defer th.mu.Unlock()
	if since := th.server.store.Now().Sub(th.saved); th.unsaved && (since >= th.server.threads.flush || since < 0) {
		th.save()
	}
}

// change alters the state and writes it down.
func (th *liveThread) change(do func(*tasks.ThreadState)) error {
	th.mu.Lock()
	defer th.mu.Unlock()
	do(th.state)
	return th.save()
}

func (th *liveThread) setLife(life tasks.Life, again time.Time) {
	now := th.server.store.Now()
	th.mu.Lock()
	defer th.mu.Unlock()
	if th.state.Life == life && th.state.Again.Equal(again) && !th.unsaved {
		return
	}
	if th.state.Life != life {
		th.state.Life, th.state.Since = life, now
	}
	th.state.Again, th.state.BusySince = again, time.Time{}
	th.state.Connections, th.state.NotConnected = nil, time.Time{}
	th.save()
}

// -----------------------------------------------------------------------------
// Dealing with events
// -----------------------------------------------------------------------------

// handleEvents deals with the first event that waits, unless the one before is not done.
// What the rule says is for igor to carry out. The plugin has no part in it.
func (th *liveThread) handleEvents(ctx context.Context, rec *tasks.Thread) {
	if th.conf.Asks() {
		th.handleMessages(ctx, rec)
	}
	if th.sending != nil {
		if !isClosed(th.sending) {
			return
		}
		th.sending = nil
	}
	if rec.Main.Stopped {
		return
	}
	for {
		th.mu.Lock()
		if len(th.state.Pending) == 0 {
			th.checked = true
			th.mu.Unlock()
			return
		}
		e := th.state.Pending[0]
		th.mu.Unlock()

		rule := th.ruleOf(&e)
		switch {
		case e.Notice:
			th.sending = th.send(ctx, e, th.noticeTo(), plugin.NoticeMessage)
			return
		case rule == nil: // the config has changed since it came
			s := th.server
			s.sayf("thread %s: event %d is dropped, as no rule allows it any more", th.conf.Name, e.Number)
			th.dealtWith(nil)
		case rule.Do == config.DoNotify:
			th.sending = th.send(ctx, e, rule.To, plugin.NoticeEvent)
			return
		case rule.Do == config.DoRun:
			if !th.runHandler(rec.HandlerFor(rule), e) {
				return
			}
		default: // a message that came just now, which queueMessages takes out next time
			return
		}
	}
}

// runHandler has the plugin of the rule run with the first event, and reports whether that
// is over. There is only one run at a time, so that events are in order. It waits in the
// plugin lane like any other task. The event stays in the file until then: if the plugin
// turns out to be changed, the event is for the version that the user approves next.
func (th *liveThread) runHandler(handler *tasks.Schedule, e tasks.Event) bool {
	s := th.server
	if e.TaskID == "" && !th.checked {
		// The server before this one may have been killed after it had queued the task
		// and before it had written that down.
		if t := s.store.EventTask(th.conf.Name, e.Number); t != nil {
			e.TaskID = t.ID
			_ = th.change(func(state *tasks.ThreadState) { state.Pending[0].TaskID = t.ID })
		}
	}
	th.checked = true
	if e.TaskID != "" {
		t, err := s.store.Task(e.TaskID)
		if err == nil && !t.Status.Finished() {
			return false
		}
		if err != nil || !t.NotRun {
			th.dealtWith(nil)
			return true
		}
	}
	if handler.Paused {
		return false
	}
	t, err := s.store.EnqueueEvent(handler, e)
	if err != nil {
		s.sayf("thread %s: event %d could not be queued: %v", th.conf.Name, e.Number, err)
		return false
	}
	_ = th.change(func(state *tasks.ThreadState) { state.Pending[0].TaskID = t.ID })
	s.sayf("thread %s: event %d goes to %s, as task %s", th.conf.Name, e.Number, handler.Plugin, t.ID)
	return false
}

// dealtWith takes the first event out of the file. failure is why it could not be sent.
func (th *liveThread) dealtWith(failure error) {
	_ = th.change(func(state *tasks.ThreadState) {
		e := state.Pending[0]
		state.Pending = state.Pending[1:]
		if failure != nil {
			th.failed(e, failure)
		}
	})
}

// failed records that an event could not be sent. It is not tried again, like any other
// notification.
func (th *liveThread) failed(e tasks.Event, why error) {
	to := th.noticeTo()
	if rule := th.ruleOf(&e); rule != nil && !e.Notice {
		to = rule.To
	}
	th.state.NotSent(tasks.SendFailure{At: th.server.store.Now(), To: to, Plugin: th.server.serves(to), Error: clip(why.Error(), maxNoticeError)})
}

// send sends the first event to a destination or through a notification plugin, in a
// goroutine. It does not go through the plugin lane, where a long job could hold it up.
func (th *liveThread) send(ctx context.Context, e tasks.Event, to, status string) chan struct{} {
	s, done := th.server, make(chan struct{})
	name := th.conf.Name
	n := &notice{sending: tasks.Notification{To: to, Plugin: s.serves(to)}, about: "thread " + name}
	n.Notice = plugin.Notice{Title: name, Text: e.Text, Status: status, ID: th.mainID, Job: name, Time: e.At}
	what := fmt.Sprintf("event %d", e.Number)
	if e.Notice {
		what = "that events are dropped"
	}
	go func() {
		defer close(done)
		b, err := s.prepareNotice(n)
		defer b.close()
		if ctx.Err() != nil || err == nil && b.held != "" {
			return // it stays where it is, until that plugin is finished or there is a server
		}
		if th.change(func(state *tasks.ThreadState) { state.Pending[0].Sending = true }) != nil {
			return // or it could be sent twice
		}
		if err == nil {
			err = s.callNotifier(context.WithoutCancel(ctx), b, n)
		}
		th.dealtWith(err)
		if err != nil {
			s.sayf("thread %s: %s could not be sent %s: %s", name, what, tasks.Through(to, n.sending.Plugin), tasks.OneLine(err.Error(), 300))
		} else {
			s.sayf("thread %s: %s was sent %s", name, what, tasks.Through(to, n.sending.Plugin))
		}
		s.nudge()
	}()
	return done
}

// -----------------------------------------------------------------------------
// Running the plugins
// -----------------------------------------------------------------------------

// stop asks the plugin to stop, if it runs. It does so at once, also in wait().
func (th *liveThread) stop(why error) {
	if th.run != nil {
		th.run.stop(why)
	}
}

// keepRunning brings the plugin of a thread to where it should be: running, unless one of
// the two plugins waits for the user, or it is not time to start it again.
func (th *liveThread) keepRunning(ctx context.Context, rec *tasks.Thread) {
	s, name := th.server, th.conf.Name
	waits := rec.Waits()
	if r := th.run; r != nil {
		switch {
		case isClosed(r.done):
			th.run = nil
			if !th.over(ctx, r) {
				return
			}
		case waits != nil:
			r.stop(errThreadStopped)
			return
		case th.changed(rec.Main, r.version) || slices.ContainsFunc(rec.Handlers, func(sch *tasks.Schedule) bool { return th.changed(sch, plugin.Version{}) }):
			s.sayf("thread %s: a plugin of it was changed, so it is stopped", name)
			r.stop(errThreadChanged)
			return
		default:
			th.watchBusy(r)
			th.watchConnections(r)
			return
		}
	}
	now := s.store.Now()
	if waits != nil {
		th.failures, th.retry = 0, time.Time{}
		th.setLife(tasks.NotRunning, time.Time{})
		return
	}
	if now.Before(th.retry) {
		return
	}

	// The plugins that get the events first: without them there is no point in any.
	for _, sch := range rec.Handlers {
		b, ready := th.ready(ctx, sch)
		b.close()
		if !ready {
			return
		}
	}
	b, ready := th.ready(ctx, rec.Main)
	if !ready {
		b.close()
		return
	}
	th.start(ctx, rec.Main, b)
}

// ready loads the plugin of a record and reports whether it may run: whether it is the
// version that was approved. If not, the thread waits for the user from now on.
func (th *liveThread) ready(ctx context.Context, sch *tasks.Schedule) (b *bench, ok bool) {
	s := th.server
	t := &tasks.Task{ID: "the thread " + th.conf.Name, Work: sch.Work, ScheduleID: sch.ID}
	b, err := s.benchFor(t)
	if err != nil {
		s.sayf("thread %s could not be started: %v", th.conf.Name, err)
		th.retry = s.store.Now().Add(s.threads.first)
		return b, false
	}
	if b.held != "" {
		if !th.heldSaid {
			th.heldSaid = true
			s.sayf("thread %s is held back: %s", th.conf.Name, b.held)
		}
		return b, false
	}
	th.heldSaid = false
	if s.checkSchedule(t, b) != "" {
		return b, false
	}
	wrong := ""
	if tool, there := b.plugins.Lookup(sch.Plugin); !there {
		wrong = "its plugin " + sch.Plugin + " does not load"
	} else if why := wrongKind(sch, tool); why != nil {
		wrong = why.Error()
	} else if err := b.plugins.CheckSecrets(ctx, tool); err != nil {
		wrong = err.Error()
	}
	if wrong != "" {
		s.pause(sch.ID, wrong)
		return b, false
	}
	return b, true
}

// benchFor is prepare for the plugin of a thread.
func (s *Server) benchFor(t *tasks.Task) (b *bench, err error) {
	defer caught(&err)
	b = &bench{cfg: s.cfg}
	if b.sandbox, err = sandbox.New(b.cfg); err != nil {
		return b, err
	}
	if b.plugins, err = plugin.Open(b.sandbox, b.cfg); err != nil {
		return b, err
	}
	agent.ReserveTaskTools(b.plugins)
	agent.GuardSecrets(b.plugins, agent.TaskOptions{Store: s.store, Limits: s.cfg.Tasks}, "")
	s.loadPlugin(t, b)
	return b, nil
}

// changed reports whether a plugin is not the approved version any more. It looks at the
// files and runs nothing. While a prompt task is at work on them the answer is no: what
// runs is the version that was approved, whatever the files say, and the task may put it
// back.
func (th *liveThread) changed(sch *tasks.Schedule, runs plugin.Version) bool {
	if sch == nil {
		return false
	}
	if runs.File() == "" {
		runs, _ = th.server.store.Approved(sch.Fingerprint)
	}
	sb, err := sandbox.New(th.server.cfg)
	if err != nil {
		return false
	}
	defer sb.Close()
	now, _ := plugin.Read(sb, sch.Plugin, runs.File())
	if now.Fingerprint == sch.Fingerprint {
		return false
	}
	var paths []string
	for _, script := range append(append([]plugin.Script{}, runs.Scripts...), now.Scripts...) {
		paths = append(paths, script.Path)
	}
	why, _ := th.server.edits.changing(sb, paths)
	return why == ""
}

func (th *liveThread) start(ctx context.Context, sch *tasks.Schedule, b *bench) {
	s, name := th.server, th.conf.Name
	tool, _ := b.plugins.Lookup(sch.Plugin)
	runCtx, stop := context.WithCancelCause(ctx)
	r := &liveRun{stop: stop, began: s.store.Now(), version: tool.Version(), done: make(chan struct{})}
	th.run = r
	b.plugins.OnEmit(th.take)
	if th.failures > 0 {
		th.mu.Lock()
		th.state.Restarts++
		th.unsaved = true
		th.mu.Unlock()
	}
	th.setLife(tasks.IsRunning, time.Time{})
	s.sayf("thread %s runs: plugin %s with %s", name, sch.Plugin, tasks.OneLine(sch.ArgsText(), 120))
	go func() {
		defer s.nudge()
		defer close(r.done)
		defer stop(nil)
		defer b.close()
		r.result, r.err = continueSafely(runCtx, b, sch, &r.life)
		if runCtx.Err() != nil {
			r.cause = context.Cause(runCtx)
		}
	}()
}

func continueSafely(ctx context.Context, b *bench, sch *tasks.Schedule, life *plugin.Life) (result string, err error) {
	defer caught(&err)
	return b.plugins.Continue(ctx, sch.Plugin, string(sch.Args), life)
}

// over deals with a run that has ended, and reports whether to look at once whether to
// start it again.
func (th *liveThread) over(ctx context.Context, r *liveRun) bool {
	s, name := th.server, th.conf.Name
	if ctx.Err() != nil {
		return false
	}
	if r.cause != nil {
		if errors.Is(r.cause, errThreadStopped) {
			s.sayf("thread %s stopped", name)
		}
		th.failures, th.retry = 0, time.Time{}
		th.setLife(tasks.NotRunning, time.Time{})
		return true
	}

	now := s.store.Now()
	ran := now.Sub(r.began)
	if why := r.life.Stopped(); why != "" {
		th.mu.Lock()
		th.state.LastEnd, th.state.LastEndAt, th.unsaved = "it stopped for good: "+tasks.OneLine(why, 600), now, true
		th.mu.Unlock()
		th.setLife(tasks.NotRunning, time.Time{})
		s.pause(th.mainID, "its plugin has stopped it, and it is not started again by itself. The reason it gave: "+why)
		return false
	}
	if ran >= s.threads.well {
		th.failures = 0
	}
	th.failures++
	why := "it came to its end by itself"
	if r.err != nil {
		why = r.err.Error()
	} else if result := strings.TrimSpace(r.result); result != "" {
		why += " and returned: " + result
	}
	why = tasks.OneLine(why, 600)
	th.mu.Lock()
	th.state.LastEnd, th.state.LastEndAt, th.unsaved = why, now, true
	th.mu.Unlock()

	if th.failures > th.conf.MaxRestarts {
		th.setLife(tasks.NotRunning, time.Time{})
		s.pause(th.mainID, fmt.Sprintf("its plugin ended %d times in a row, and is not started again (max_restarts in the config is %d). The last time: %s", th.failures, th.conf.MaxRestarts, why))
		return false
	}
	wait := s.threads.first
	for i := 1; i < th.failures && wait < s.threads.most; i++ {
		wait *= 2
	}
	wait = min(wait, s.threads.most)
	th.retry = now.Add(wait)
	th.setLife(tasks.Restarting, th.retry)
	s.sayf("thread %s ended after %s: %s. It is started again in %s", name, ran.Round(time.Second), tasks.OneLine(why, 300), wait)
	return false
}

// watchBusy tells the user if a plugin has not waited for long, as it may be in a loop
// that keeps the computer busy for nothing. It is not stopped: it has no limits.
func (th *liveThread) watchBusy(r *liveRun) {
	since := r.life.BusySince()
	if since.IsZero() || time.Since(since) < th.server.threads.busy {
		since = time.Time{}
	}
	th.mu.Lock()
	defer th.mu.Unlock()
	if th.state.BusySince.Equal(since) {
		return
	}
	th.state.BusySince = since
	th.save()
	if !since.IsZero() {
		th.server.sayf("thread %s has not called wait() or ws_read() for %s. It may be in a loop that never waits", th.conf.Name, th.server.threads.busy)
	}
}

// watchConnections writes down which websockets the plugin has open, for the lists. When the
// last message came is written once a minute at most, as they can come all the time.
func (th *liveThread) watchConnections(r *liveRun) {
	open, none := r.life.Connections()
	th.mu.Lock()
	defer th.mu.Unlock()
	var now []tasks.Connection
	for _, c := range open {
		now = append(now, tasks.Connection{Host: c.Host, Since: c.Since.Round(0), LastMessage: c.LastMessage.Truncate(time.Minute)})
	}
	if none = none.Round(0); slices.Equal(now, th.state.Connections) && none.Equal(th.state.NotConnected) {
		return
	}
	th.state.Connections, th.state.NotConnected = now, none
	th.save()
}
