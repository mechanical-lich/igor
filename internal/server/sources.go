package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/mechanical-lich/igor/internal/agent"
	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// This file runs the sources in the user's config: plugins that report events, and the
// rules that say what comes of those.
//
// A source on a timer is a schedule, and everything in server.go is as it is for others.
// All there is here for it is that its events are taken. The plugin of a continuous source
// runs in a goroutine of its own, outside the lanes, until it is stopped. If it ends by
// itself it is started again, after a wait that grows.
//
// Events of both go the same way. take, which the script calls, decides whether one is
// accepted, and writes it down. Step then deals with them one after the other, so they
// are in order, and the script never waits for what comes of them. An event leaves the
// file once that is done. So a server that is killed loses none, and does none twice.

// pace is how long things take, which tests change.
type pace struct {
	first, most time.Duration // before a plugin that has ended is started again
	well        time.Duration // running for so long wipes out how often it ended before
	busy        time.Duration // without wait() is worth telling the user about
	flush       time.Duration // between writing down what can wait
}

var usualPace = pace{first: 5 * time.Second, most: 15 * time.Minute, well: 10 * time.Minute, busy: 10 * time.Minute, flush: 5 * time.Second}

type sources struct {
	pace
	opened bool
	all    []*liveSource
}

// liveSource is one of them.
type liveSource struct {
	server *Server
	conf   config.EventSource
	mainID string // of its records in the store

	mu      sync.Mutex // for what follows, which the script changes as well
	state   *tasks.SourceState
	unsaved bool
	saved   time.Time

	// The rest is for the goroutine of Step only.
	checked  bool // whether an earlier server had come to the first event
	oldSaid  bool
	run      *continuous
	failures int           // ends in a row
	retry    time.Time     // when to start it again
	sending  chan struct{} // closed when the event being sent is
	heldSaid bool
}

// continuous is one run of the plugin of a continuous source.
type continuous struct {
	stop    context.CancelCauseFunc
	life    plugin.Life
	began   time.Time
	version plugin.Version // what runs
	done    chan struct{}  // closed when it is over, and what follows is right
	result  string
	err     error
	cause   error // why it was stopped, or nil if it ended by itself
}

// Why the plugin of a source is stopped. None of them count as a failure.
var (
	errSourceStopped = errors.New("it was stopped")
	errSourceChanged = errors.New("a plugin was changed")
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

// openSources makes the records of the sources fit the config, and goes on from where an
// earlier server left off.
func (s *Server) openSources() {
	s.sources.opened = true
	gone, err := s.store.KeepSources(s.cfg.EventSources.Names())
	if err != nil {
		s.sayf("what is left of sources that are no longer in the config could not be deleted: %v", err)
	}
	for _, name := range gone {
		s.sayf("the source %s is not in the config any more, so its approval and what was known of it are deleted", name)
	}
	for _, conf := range s.cfg.EventSources {
		rec, err := s.store.SyncSource(conf)
		if err != nil {
			s.sayf("the source %s cannot be used: %v", conf.Name, err)
			continue
		}
		src := &liveSource{server: s, conf: conf, mainID: rec.Main.ID, state: rec.State}
		src.state.Life, src.state.Since, src.state.Restarts, src.state.BusySince = tasks.NotRunning, s.store.Now(), 0, time.Time{}
		if p := src.state.Pending; len(p) > 0 && p[0].Sending {
			src.failed(p[0], errUnsure)
			src.state.Pending = p[1:]
		}
		src.save()
		s.sources.all = append(s.sources.all, src)
		switch waits := rec.Waits(); {
		case rec.Main.Stopped:
			s.sayf("source %s is stopped, as you left it. To start it: %s", conf.Name, rec.Main.ToResume())
		case waits != nil:
			s.sayf("source %s does not run: %s. To look at it and decide: %s", conf.Name, tasks.OneLine(waits.PausedReason, 600), waits.ToResume())
		case rec.Main.Role == tasks.RoleTimer:
			s.sayf("source %s runs %s", conf.Name, rec.Main.InWords())
		}
	}
}

// timedSource returns the source that a task is a run of, if it is one on a timer.
func (s *Server) timedSource(t *tasks.Task) *liveSource {
	for _, src := range s.sources.all {
		if !src.conf.Run.Continuous && t.ScheduleID != "" && t.ScheduleID == src.mainID {
			return src
		}
	}
	return nil
}

// mayFire reports whether a schedule is one that comes due. That of a source does so only
// while the plugin that would get its events is approved too.
func (s *Server) mayFire(sch *tasks.Schedule) bool {
	if sch.Source == "" {
		return true
	}
	if sch.Role != tasks.RoleTimer {
		return false
	}
	for _, src := range s.sources.all {
		if src.mainID == sch.ID && !src.conf.Run.Continuous {
			rec := s.store.SourceRecords()[sch.Source]
			return src.fits(rec) && rec.Waits() == nil
		}
	}
	return false // the config that this server has does not know it
}

// stepSources looks at each source once: it deals with the next event, and starts or stops
// a continuous plugin.
func (s *Server) stepSources(ctx context.Context) {
	if !s.sources.opened {
		s.openSources()
	}
	if len(s.sources.all) == 0 {
		return
	}
	records := s.store.SourceRecords()
	for _, src := range s.sources.all {
		if ctx.Err() != nil {
			return
		}
		if !src.fits(records[src.conf.Name]) {
			// The record was deleted by hand, or the user changed the config and has
			// approved something that this server knows nothing of.
			src.stop(errSourceStopped)
			if !src.oldSaid {
				src.oldSaid = true
				s.sayf("source %s is not what it was in the config when igor-server started. It does not run until you restart igor-server", src.conf.Name)
			}
			continue
		}
		rec := records[src.conf.Name]
		src.handleEvents(ctx, rec)
		if src.conf.Run.Continuous {
			src.keepRunning(ctx, rec)
		}
		src.flush()
	}
}

// fits reports whether the records are those of the source as this server knows it.
func (src *liveSource) fits(rec *tasks.Source) bool {
	if rec == nil || rec.Main.ID != src.mainID || rec.Main.Plugin != src.conf.Plugin || (rec.Main.Role == tasks.RoleContinuous) != src.conf.Run.Continuous {
		return false
	}
	if src.conf.Rule.Do != config.DoRun {
		return rec.Handler == nil
	}
	return rec.Handler != nil && rec.Handler.Plugin == src.conf.Rule.Plugin
}

// stopSources stops all continuous plugins, and waits until they have and until an event
// that is being sent has been.
func (s *Server) stopSources() {
	for _, src := range s.sources.all {
		src.stop(errStopping)
	}
	for _, src := range s.sources.all {
		if src.run != nil {
			<-src.run.done
			src.run = nil
			s.sayf("source %s stopped", src.conf.Name)
		}
		if src.sending != nil {
			<-src.sending
		}
		src.setLife(tasks.NotRunning, time.Time{})
	}
}

// -----------------------------------------------------------------------------
// Taking events
// -----------------------------------------------------------------------------

// take is what emit() calls, in the goroutine of the script.
func (src *liveSource) take(_ context.Context, e plugin.Event) (plugin.Verdict, error) {
	s := src.server
	src.mu.Lock()
	defer src.mu.Unlock()
	before := src.state.Clone()
	v, first := src.state.Take(tasks.Event{ID: e.ID, Text: e.Text, Data: e.Data}, s.store.Now(), src.conf.MaxPerHour)
	switch v {
	case tasks.EventSeen:
		src.unsaved = true
		return plugin.Verdict{Reason: plugin.Duplicate}, nil
	case tasks.EventOver:
		src.unsaved = true
		if first {
			text := fmt.Sprintf("The source %s reports more events than it may: %d in an hour, which is max_per_hour in the config, or more are waiting than igor keeps. Events are dropped until there is room again. You are told of this once, and not for each event.", src.conf.Name, src.conf.MaxPerHour)
			s.sayf("source %s: %s", src.conf.Name, text)
			if src.noticeTo() != "" {
				src.state.Pending = append(src.state.Pending, tasks.Event{Text: text, At: s.store.Now(), Notice: true})
			}
			src.save()
			s.nudge()
		}
		return plugin.Verdict{Reason: plugin.OverLimit}, nil
	}
	if err := src.save(); err != nil {
		src.state = before
		return plugin.Verdict{}, errNotSaved
	}
	s.nudge()
	return plugin.Verdict{Accepted: true}, nil
}

// noticeTo is where the user is told that events are dropped, or "".
func (src *liveSource) noticeTo() string {
	if src.conf.Rule.Do == config.DoNotify {
		return src.conf.Rule.To
	}
	return src.server.cfg.Tasks.NotifyThrough("")
}

// nudge has Run look for work now.
func (s *Server) nudge() {
	select {
	case s.ended <- struct{}{}:
	default:
	}
}

// save writes the state down. Call it with mu held, or before anything else has the
// source.
func (src *liveSource) save() error {
	err := src.server.store.SaveSourceState(src.state)
	src.unsaved, src.saved = err != nil, src.server.store.Now()
	if err != nil {
		src.server.sayf("source %s: what happened could not be written down: %v", src.conf.Name, err)
	}
	return err
}

// flush writes down what did not need to be at once, such as how many events were
// dropped. A script can cause a great many of those.
func (src *liveSource) flush() {
	src.mu.Lock()
	defer src.mu.Unlock()
	if since := src.server.store.Now().Sub(src.saved); src.unsaved && (since >= src.server.sources.flush || since < 0) {
		src.save()
	}
}

// change alters the state and writes it down.
func (src *liveSource) change(do func(*tasks.SourceState)) error {
	src.mu.Lock()
	defer src.mu.Unlock()
	do(src.state)
	return src.save()
}

func (src *liveSource) setLife(life tasks.Life, again time.Time) {
	now := src.server.store.Now()
	src.mu.Lock()
	defer src.mu.Unlock()
	if src.state.Life == life && src.state.Again.Equal(again) && !src.unsaved {
		return
	}
	if src.state.Life != life {
		src.state.Life, src.state.Since = life, now
	}
	src.state.Again, src.state.BusySince = again, time.Time{}
	src.save()
}

// -----------------------------------------------------------------------------
// Dealing with events
// -----------------------------------------------------------------------------

// handleEvents deals with the first event that waits, unless the one before is not done.
// What the rule says is for igor to carry out. The plugin has no part in it.
func (src *liveSource) handleEvents(ctx context.Context, rec *tasks.Source) {
	if src.sending != nil {
		if !isClosed(src.sending) {
			return
		}
		src.sending = nil
	}
	if rec.Main.Stopped {
		return
	}
	for {
		src.mu.Lock()
		if len(src.state.Pending) == 0 {
			src.checked = true
			src.mu.Unlock()
			return
		}
		e := src.state.Pending[0]
		src.mu.Unlock()

		switch {
		case e.Notice:
			src.sending = src.send(ctx, e, src.noticeTo(), plugin.NoticeMessage)
			return
		case src.conf.Rule.Do == config.DoNotify:
			src.sending = src.send(ctx, e, src.conf.Rule.To, plugin.NoticeEvent)
			return
		case src.conf.Rule.Do == config.DoRun:
			if !src.runHandler(rec.Handler, e) {
				return
			}
		default: // which the config does not let through
			return
		}
	}
}

// runHandler has the plugin of the rule run with the first event, and reports whether that
// is over. There is only one run at a time, so that events are in order. It waits in the
// plugin lane like any other task. The event stays in the file until then: if the plugin
// turns out to be changed, the event is for the version that the user approves next.
func (src *liveSource) runHandler(handler *tasks.Schedule, e tasks.Event) bool {
	s := src.server
	if e.TaskID == "" && !src.checked {
		// The server before this one may have been killed after it had queued the task
		// and before it had written that down.
		if t := s.store.EventTask(src.conf.Name, e.Number); t != nil {
			e.TaskID = t.ID
			_ = src.change(func(state *tasks.SourceState) { state.Pending[0].TaskID = t.ID })
		}
	}
	src.checked = true
	if e.TaskID != "" {
		t, err := s.store.Task(e.TaskID)
		if err == nil && !t.Status.Finished() {
			return false
		}
		if err != nil || !t.NotRun {
			src.dealtWith(nil)
			return true
		}
	}
	if handler.Paused {
		return false
	}
	t, err := s.store.EnqueueEvent(handler, e)
	if err != nil {
		s.sayf("source %s: event %d could not be queued: %v", src.conf.Name, e.Number, err)
		return false
	}
	_ = src.change(func(state *tasks.SourceState) { state.Pending[0].TaskID = t.ID })
	s.sayf("source %s: event %d goes to %s, as task %s", src.conf.Name, e.Number, handler.Plugin, t.ID)
	return false
}

// dealtWith takes the first event out of the file. failure is why it could not be sent.
func (src *liveSource) dealtWith(failure error) {
	_ = src.change(func(state *tasks.SourceState) {
		e := state.Pending[0]
		state.Pending = state.Pending[1:]
		if failure != nil {
			src.failed(e, failure)
		}
	})
}

// failed records that an event could not be sent. It is not tried again, like any other
// notification.
func (src *liveSource) failed(e tasks.Event, why error) {
	to := src.conf.Rule.To
	if e.Notice {
		to = src.noticeTo()
	}
	src.state.NotSent(tasks.SendFailure{At: src.server.store.Now(), To: to, Plugin: src.server.serves(to), Error: clip(why.Error(), maxNoticeError)})
}

// send sends the first event to a destination or through a notification plugin, in a
// goroutine. It does not go through the plugin lane, where a long job could hold it up.
func (src *liveSource) send(ctx context.Context, e tasks.Event, to, status string) chan struct{} {
	s, done := src.server, make(chan struct{})
	name := src.conf.Name
	n := &notice{sending: tasks.Notification{To: to, Plugin: s.serves(to)}, about: "source " + name}
	n.Notice = plugin.Notice{Title: name, Text: e.Text, Status: status, ID: src.mainID, Job: name, Time: e.At}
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
		if src.change(func(state *tasks.SourceState) { state.Pending[0].Sending = true }) != nil {
			return // or it could be sent twice
		}
		if err == nil {
			err = s.callNotifier(context.WithoutCancel(ctx), b, n)
		}
		src.dealtWith(err)
		if err != nil {
			s.sayf("source %s: %s could not be sent %s: %s", name, what, tasks.Through(to, n.sending.Plugin), tasks.OneLine(err.Error(), 300))
		} else {
			s.sayf("source %s: %s was sent %s", name, what, tasks.Through(to, n.sending.Plugin))
		}
		s.nudge()
	}()
	return done
}

// -----------------------------------------------------------------------------
// Continuous plugins
// -----------------------------------------------------------------------------

// stop asks the plugin to stop, if it runs. It does so at once, also in wait().
func (src *liveSource) stop(why error) {
	if src.run != nil {
		src.run.stop(why)
	}
}

// keepRunning brings a continuous plugin to where it should be: running, unless one of
// the two plugins waits for the user, or it is not time to start it again.
func (src *liveSource) keepRunning(ctx context.Context, rec *tasks.Source) {
	s, name := src.server, src.conf.Name
	waits := rec.Waits()
	if r := src.run; r != nil {
		switch {
		case isClosed(r.done):
			src.run = nil
			if !src.over(ctx, r) {
				return
			}
		case waits != nil:
			r.stop(errSourceStopped)
			return
		case src.changed(rec.Main, r.version) || src.changed(rec.Handler, plugin.Version{}):
			s.sayf("source %s: a plugin of it was changed, so it is stopped", name)
			r.stop(errSourceChanged)
			return
		default:
			src.watchBusy(r)
			return
		}
	}
	now := s.store.Now()
	if waits != nil {
		src.failures, src.retry = 0, time.Time{}
		src.setLife(tasks.NotRunning, time.Time{})
		return
	}
	if now.Before(src.retry) {
		return
	}

	// The plugin that gets the events first: without it there is no point in any.
	if rec.Handler != nil {
		b, ready := src.ready(ctx, rec.Handler)
		b.close()
		if !ready {
			return
		}
	}
	b, ready := src.ready(ctx, rec.Main)
	if !ready {
		b.close()
		return
	}
	src.start(ctx, rec.Main, b)
}

// ready loads the plugin of a record and reports whether it may run: whether it is the
// version that was approved. If not, the source waits for the user from now on.
func (src *liveSource) ready(ctx context.Context, sch *tasks.Schedule) (b *bench, ok bool) {
	s := src.server
	t := &tasks.Task{ID: "the source " + src.conf.Name, Work: sch.Work, ScheduleID: sch.ID}
	b, err := s.benchFor(t)
	if err != nil {
		s.sayf("source %s could not be started: %v", src.conf.Name, err)
		src.retry = s.store.Now().Add(s.sources.first)
		return b, false
	}
	if b.held != "" {
		if !src.heldSaid {
			src.heldSaid = true
			s.sayf("source %s is held back: %s", src.conf.Name, b.held)
		}
		return b, false
	}
	src.heldSaid = false
	if s.checkSchedule(t, b) != "" {
		return b, false
	}
	wrong := ""
	if tool, there := b.plugins.Lookup(sch.Plugin); !there {
		wrong = "its plugin " + sch.Plugin + " does not load"
	} else if err := b.plugins.CheckSecrets(ctx, tool); err != nil {
		wrong = err.Error()
	}
	if wrong != "" {
		s.pause(sch.ID, wrong)
		return b, false
	}
	return b, true
}

// benchFor is prepare for the plugin of a source.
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
func (src *liveSource) changed(sch *tasks.Schedule, runs plugin.Version) bool {
	if sch == nil {
		return false
	}
	if runs.File() == "" {
		runs, _ = src.server.store.Approved(sch.Fingerprint)
	}
	sb, err := sandbox.New(src.server.cfg)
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
	why, _ := src.server.edits.changing(sb, paths)
	return why == ""
}

func (src *liveSource) start(ctx context.Context, sch *tasks.Schedule, b *bench) {
	s, name := src.server, src.conf.Name
	tool, _ := b.plugins.Lookup(sch.Plugin)
	runCtx, stop := context.WithCancelCause(ctx)
	r := &continuous{stop: stop, began: s.store.Now(), version: tool.Version(), done: make(chan struct{})}
	src.run = r
	b.plugins.OnEmit(src.take)
	if src.failures > 0 {
		src.mu.Lock()
		src.state.Restarts++
		src.unsaved = true
		src.mu.Unlock()
	}
	src.setLife(tasks.IsRunning, time.Time{})
	s.sayf("source %s runs: plugin %s with %s", name, sch.Plugin, tasks.OneLine(sch.ArgsText(), 120))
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
func (src *liveSource) over(ctx context.Context, r *continuous) bool {
	s, name := src.server, src.conf.Name
	if ctx.Err() != nil {
		return false
	}
	if r.cause != nil {
		if errors.Is(r.cause, errSourceStopped) {
			s.sayf("source %s stopped", name)
		}
		src.failures, src.retry = 0, time.Time{}
		src.setLife(tasks.NotRunning, time.Time{})
		return true
	}

	now := s.store.Now()
	ran := now.Sub(r.began)
	if ran >= s.sources.well {
		src.failures = 0
	}
	src.failures++
	why := "it came to its end by itself"
	if r.err != nil {
		why = r.err.Error()
	} else if result := strings.TrimSpace(r.result); result != "" {
		why += " and returned: " + result
	}
	why = tasks.OneLine(why, 600)
	src.mu.Lock()
	src.state.LastEnd, src.state.LastEndAt, src.unsaved = why, now, true
	src.mu.Unlock()

	if src.failures > src.conf.MaxRestarts {
		src.setLife(tasks.NotRunning, time.Time{})
		s.pause(src.mainID, fmt.Sprintf("its plugin ended %d times in a row, and is not started again (max_restarts in the config is %d). The last time: %s", src.failures, src.conf.MaxRestarts, why))
		return false
	}
	wait := s.sources.first
	for i := 1; i < src.failures && wait < s.sources.most; i++ {
		wait *= 2
	}
	wait = min(wait, s.sources.most)
	src.retry = now.Add(wait)
	src.setLife(tasks.Restarting, src.retry)
	s.sayf("source %s ended after %s: %s. It is started again in %s", name, ran.Round(time.Second), tasks.OneLine(why, 300), wait)
	return false
}

// watchBusy tells the user if a plugin has not waited for long, as it may be in a loop
// that keeps the computer busy for nothing. It is not stopped: it has no limits.
func (src *liveSource) watchBusy(r *continuous) {
	since := r.life.BusySince()
	if since.IsZero() || time.Since(since) < src.server.sources.busy {
		since = time.Time{}
	}
	src.mu.Lock()
	defer src.mu.Unlock()
	if src.state.BusySince.Equal(since) {
		return
	}
	src.state.BusySince = since
	src.save()
	if !since.IsZero() {
		src.server.sayf("source %s has not called wait() for %s. It may be in a loop that never waits", src.conf.Name, src.server.sources.busy)
	}
}
