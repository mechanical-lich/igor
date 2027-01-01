// Package server runs queued tasks and schedules with nobody at the prompt.
//
// Tasks run in two lanes, one for prompts and one for plugins. Each does one
// task at a time: two prompts would slow each other down on one model, and two
// scripts could collide on files. The lanes run side by side, so that a prompt
// that takes hours does not hold up a script that takes a moment.
//
// A plugin task with a summary of its output takes its first step in the plugin
// lane and its second, which needs the model, in the other. See summary.go. What
// came of a run can be sent to the user, which happens in the plugin lane after the
// run is over. See notify.go.
//
// The plugins of threads run beside the lanes, each in a place of its own. See
// threads.go. Messages that the model answers have a lane of their own, which shares the
// model with that for prompts and goes first. See ask.go and floor.go.
//
// The core is Step, which looks at the tasks folder once and starts whatever is
// due in each lane that is free. Run calls Step on a timer and when a task
// ends; tests call it directly, with a clock of their own, and wait for a lane
// when they want its task to be over.
package server

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/mechanical-lich/igor/internal/agent"
	"github.com/mechanical-lich/igor/internal/commands"
	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/filelock"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/notes"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/review"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/sessionlog"
	"github.com/mechanical-lich/igor/internal/tasks"
)

const (
	// maxResult is how much of a result is kept in a task's record. The chat's
	// model sees less than this anyway, and a plugin with more to say should
	// write a file.
	maxResult = 50_000
)

// Why a task was stopped part-way.
var (
	errCancelled = tasks.ErrCancelled
	errStopping  = errors.New("interrupted: igor-server was stopped while this task was running")
)

// errSkip makes an update leave the record as it is.
var errSkip = errors.New("skip")

// Server runs tasks. Step, Run and wait must be called from one goroutine.
type Server struct {
	cfg      config.Config
	store    *tasks.Store
	newModel func(config.Config) llm.Client

	reporting sync.Mutex // so that report gets one line at a time
	report    func(line string)

	// How often to look for work, and for a request to cancel a task that is
	// running.
	poll, cancelPoll time.Duration

	plugins, prompts, messages lane
	floor                      *floor // for the last two
	// ended is sent to when a lane has become free after running a task.
	ended chan struct{}

	// holding is set while a prompt task is waiting for the chat to go quiet,
	// so that this is reported once rather than on every step.
	holding bool

	// settling is held while the end of a run is written down, which takes
	// several steps: its record, its schedule, and clearing out old records.
	// Without it the other lane could delete the record of a run its schedule
	// does not point to yet, or the next run be queued for a schedule that is
	// about to be paused.
	settling sync.Mutex

	edits edits

	// batch is the profile of the prompt task started last, and batchFrom when
	// the server began on that profile; see together.
	batch     string
	batchFrom time.Time

	threads threads

	// served is when each conversation had its latest turn, as a number that only grows,
	// while there are messages. It is for whoever has the lane for messages.
	served map[string]int
	turns  int
}

// lane is where tasks of one kind run, one after the other.
type lane struct {
	kind tasks.Kind
	done chan struct{} // closed when the latest task is over; nil before the first
}

func (l *lane) free() bool {
	if l.done == nil {
		return true
	}
	select {
	case <-l.done:
		return true
	default:
		return false
	}
}

func (l *lane) wait() {
	if l.done != nil {
		<-l.done
	}
}

// New returns a server for the tasks in store. newModel supplies the client
// for each prompt task and each summary, from the config with the task's profile,
// and is never called for a plugin. report receives one line for each thing that
// happens.
func New(cfg config.Config, store *tasks.Store, newModel func(config.Config) llm.Client, report func(line string)) *Server {
	return &Server{
		cfg: cfg, store: store, newModel: newModel, report: report,
		poll: time.Second, cancelPoll: 500 * time.Millisecond,
		plugins: lane{kind: tasks.KindPlugin}, prompts: lane{kind: tasks.KindPrompt},
		ended:    make(chan struct{}, 1),
		threads:  threads{pace: usualPace},
		messages: lane{kind: tasks.KindPrompt}, floor: newFloor(),
	}
}

// Lock makes this process the only server for a home folder until the lock is
// released.
func Lock(cfg *config.Config) (*filelock.Lock, error) {
	lock, err := filelock.TryAcquire(cfg.ServerLockPath())
	if errors.Is(err, filelock.ErrHeld) {
		return nil, fmt.Errorf("another igor-server is already running for %s", cfg.Home)
	}
	if err != nil {
		return nil, fmt.Errorf("cannot make sure this is the only igor-server: %w", err)
	}
	return lock, nil
}

// Running reports whether a server is running for a home folder.
func Running(cfg *config.Config) bool { return filelock.Held(cfg.ServerLockPath()) }

func (s *Server) sayf(format string, args ...any) {
	s.reporting.Lock()
	defer s.reporting.Unlock()
	s.report(fmt.Sprintf(format, args...))
}

// called is how the server's lines refer to a task. Two can be in progress, so
// every line has to say which it is about.
func called(t *tasks.Task) string {
	if t.Title == "" {
		return "task " + t.ID
	}
	return fmt.Sprintf("task %s (%s)", t.ID, tasks.OneLine(t.Title, 60))
}

// Run recovers from any earlier interruption and then works until ctx is
// cancelled, and returns when all lanes have stopped. A plugin task in progress
// at that point is allowed to finish, which can take as long as
// tasks.plugin_timeout_seconds allows; a prompt task is stopped.
func (s *Server) Run(ctx context.Context) {
	s.Recover()
	if s.cfg.Tasks.AutoApproves(config.ProfileChanges) {
		s.sayf("tasks.auto_approve includes %q: when a model profile in the config is changed, scheduled prompts use it without asking you", config.ProfileChanges)
	}
	if s.cfg.Tasks.AutoApproves(config.PluginChanges) {
		s.sayf("tasks.auto_approve includes %q: when a scheduled plugin is changed, the new version is accepted and run without asking you", config.PluginChanges)
	}
	if s.cfg.Tasks.AutoApproves(config.SecretUse) {
		s.sayf("tasks.auto_approve includes %q: a plugin may use a secret without asking you, unless it looks as if the value could be read", config.SecretUse)
	}
	if to := s.cfg.Tasks.NotifyThrough(""); to != "" {
		through := "through the plugin " + to
		if by := s.serves(to); by != "" {
			through = "to " + to + " through the plugin " + by
		}
		s.sayf("what comes of tasks and schedules is sent %s, unless they say otherwise", through)
	}
	for ctx.Err() == nil {
		s.Step(ctx)
		select {
		case <-ctx.Done():
		case <-s.ended: // there may be more waiting for that lane
		case <-time.After(s.poll):
		}
	}
	s.stopThreads()
	s.sayWaiting()
	s.plugins.wait()
	s.prompts.wait()
	s.messages.wait()
}

// jobLimit is how long the plugin of a task may run: what its schedule says, or the
// config if that says nothing. A file written by hand, or from before the maximum was
// lowered, can ask for more than is allowed, and gets the maximum.
func (s *Server) jobLimit(t *tasks.Task) plugin.JobLimit {
	limits := s.cfg.Tasks
	change := "To give it longer, ask igor to schedule it again with a longer time limit"
	if t.ScheduleID != "" {
		change = "To give it longer: igor -task " + t.ScheduleID + " -set-time-limit <time>, such as 1h"
	}
	own, err := tasks.ParseTimeLimit(t.TimeLimit)
	if t.TimeLimit == "" || err != nil {
		return plugin.JobLimit{For: time.Duration(limits.PluginTimeoutSeconds) * time.Second,
			Says: fmt.Sprintf("%d seconds, the limit set by tasks.plugin_timeout_seconds in the config. %s. Or raise that setting for all jobs and restart igor-server", limits.PluginTimeoutSeconds, change)}
	}
	if most := time.Duration(limits.MaxPluginTimeoutSeconds) * time.Second; own > most {
		return plugin.JobLimit{For: most,
			Says: fmt.Sprintf("%s, the longest that tasks.max_plugin_timeout_seconds in the config allows, although this job has a time limit of %s. To give it longer, raise that setting and restart igor-server", tasks.TimeText(most), tasks.TimeText(own))}
	}
	whose := "the time limit of this job"
	if t.ScheduleID != "" {
		whose = "the time limit of schedule " + t.ScheduleID
	}
	return plugin.JobLimit{For: own, Says: tasks.TimeText(own) + ", " + whose + ". " + change}
}

// sayWaiting tells the user why the server does not stop at once, and for how long,
// if a plugin is running.
func (s *Server) sayWaiting() {
	if s.plugins.free() {
		return
	}
	for _, t := range s.store.Unfinished() {
		if t.Status != tasks.Running || laneOf(t) != tasks.KindPlugin {
			continue
		}
		limit := s.jobLimit(t).For
		ran := s.store.Now().Sub(t.Started)
		s.sayf("waiting for %s to finish. It has run for %s and is stopped after %s, not counting the time its messages take to send. "+
			"Ctrl-C again quits without waiting: the plugin then ends where it is, and is marked as failed when igor-server next starts",
			called(t), ran.Round(time.Second), tasks.TimeText(limit))
	}
}

// Recover deals with tasks an earlier server left marked as running. They are
// not run again: they may have done part of their work already, and doing it
// twice could be worse than not finishing it. The exception is a summary, which
// does nothing but ask the model.
func (s *Server) Recover() {
	s.recoverNotices()
	for _, t := range s.store.Unfinished() {
		if t.Status != tasks.Running || t.AtSummary() && s.putBack(t) {
			continue
		}
		t, err := s.store.UpdateTask(t.ID, func(t *tasks.Task) error {
			t.Status, t.Finished = tasks.Failed, s.store.Now()
			t.Error = "igor-server stopped while this task was running. It may have done part of its work, so it was not run again."
			if t.AtSummary() && t.CancelRequested {
				t.Status, t.Error = tasks.Cancelled, errCancelled.Error()
			}
			if p := t.Progress; p != nil && p.Sending {
				to := s.cfg.Tasks.NotifyThrough(t.Notify)
				p.Fail(to, s.serves(to), s.store.Now(), errUnsure.Error())
			}
			t.Notification = s.outcomeNotification(t, outcome{})
			return nil
		})
		if err != nil {
			s.sayf("could not update a task left over from last time: %v", err)
			continue
		}
		s.sayf("%s was interrupted when the server last stopped; marked as %s", called(t), t.Status)
		// Not counted towards pausing the schedule: stopping the server says
		// nothing about whether the script works.
		s.updateSchedule(t.ScheduleID, func(sch *tasks.Schedule) error {
			sch.Runs++
			if t.Status == tasks.Failed {
				sch.FailedRuns++
			}
			sch.LastTaskID, sch.LastStatus, sch.LastRun, sch.LastQuiet = t.ID, t.Status, t.Finished, false
			return nil
		})
	}
}

// Step queues a task for every schedule that is due, then starts the oldest
// queued task that may run in each lane that is free. Notifications go before plugin
// tasks: each is about something that has happened already, and there are at most a
// few for each run. It does not wait for them.
// It reports whether it started anything.
func (s *Server) Step(ctx context.Context) bool {
	s.stepThreads(ctx)
	s.fireSchedules()
	started := false
	messages := s.nextMessages()
	s.floor.expect(len(messages) > 0 || !s.messages.free())
	for _, l := range []*lane{&s.messages, &s.plugins, &s.prompts} {
		if ctx.Err() != nil || !l.free() {
			continue
		}
		var next []func() bool
		if l == &s.messages {
			for _, t := range messages {
				next = append(next, func() bool { return s.answer(ctx, t) })
			}
			if len(next) > 0 {
				s.start(ctx, l, next)
				started = true
			}
			continue
		}
		if l == &s.prompts && s.floor.expected() {
			continue // they go first
		}
		if l.kind == tasks.KindPlugin {
			for _, n := range s.notices() {
				if n.sending.State == tasks.NotifyWaiting && !s.edits.holds(n.key()) {
					next = append(next, func() bool { return s.send(ctx, n) })
				}
			}
		}
		for _, t := range s.runnable(l.kind) {
			next = append(next, func() bool {
				if l != &s.prompts {
					return s.runTask(ctx, t, nil)
				}
				has := &turn{s.floor, s.floor.take(ctx, false)}
				defer has.end()
				return has.has && s.runTask(ctx, t, has)
			})
		}
		if len(next) > 0 {
			s.start(ctx, l, next)
			started = true
		}
	}
	return started
}

// runnable returns the queued tasks of a kind that may start now, oldest first.
func (s *Server) runnable(kind tasks.Kind) []*tasks.Task {
	idle := time.Duration(s.cfg.Tasks.ChatIdleSeconds) * time.Second
	// Only prompts and summaries wait for the chat: plugins do not use the model.
	chatInUse := kind == tasks.KindPrompt && idle > 0 && s.store.ChatUsedWithin(idle)
	if kind == tasks.KindPrompt && !chatInUse {
		s.holding = false
	}
	var out []*tasks.Task
	for _, t := range s.store.Unfinished() {
		if laneOf(t) != kind || t.Message != nil || t.Status != tasks.Queued || t.NotBefore.After(s.store.Now()) || s.edits.holds(t.ID) {
			continue
		}
		if chatInUse {
			if !s.holding {
				s.holding = true
				s.sayf("%s is waiting until no chat has been used for %s", called(t), idle)
			}
			break
		}
		out = append(out, t)
	}
	if kind == tasks.KindPrompt {
		return s.together(out)
	}
	return out
}

func profileOf(t *tasks.Task) string {
	if t.Profile == nil {
		return ""
	}
	return t.Profile.Profile
}

// together puts tasks on the profile used last before the others, since each
// change can make the model server load another model. Only those that were
// waiting when the server began on that profile go first, or a steady supply of
// them could keep the others waiting for ever.
func (s *Server) together(waiting []*tasks.Task) []*tasks.Task {
	if len(waiting) == 0 {
		return nil
	}
	var first, rest []*tasks.Task
	for _, t := range waiting {
		if profileOf(t) == s.batch && t.Created.Before(s.batchFrom) {
			first = append(first, t)
		} else {
			rest = append(rest, t)
		}
	}
	if len(first) == 0 {
		s.batch, s.batchFrom = profileOf(rest[0]), s.store.Now()
	}
	return append(first, rest...)
}

// start does the first of these that turns out possible, in a goroutine. Each
// reports whether it was. The others are there because a task may have been cancelled
// a moment ago, or have to wait for its plugin.
func (s *Server) start(ctx context.Context, l *lane, next []func() bool) {
	done := make(chan struct{})
	l.done = done
	go func() {
		ran := false
		for _, do := range next {
			if ran = do(); ran || ctx.Err() != nil {
				break
			}
		}
		close(done)
		// Not after a failure to start anything, or a full disk would have the
		// server trying again without a pause.
		if ran {
			select {
			case s.ended <- struct{}{}:
			default:
			}
		}
	}()
}

// -----------------------------------------------------------------------------
// Schedules
// -----------------------------------------------------------------------------

func (s *Server) fireSchedules() {
	s.settling.Lock()
	defer s.settling.Unlock()
	now := s.store.Now()
	var due []*tasks.Schedule
	for _, sch := range s.store.Schedules() {
		if sch.Paused || sch.Thread != "" || s.replanned(sch, now) || sch.NextRun.After(now) {
			continue
		}
		due = append(due, sch)
	}
	if len(due) == 0 {
		return
	}

	busy := map[string]bool{}
	for _, t := range s.store.Unfinished() {
		busy[t.ScheduleID] = true
	}
	for _, sch := range due {
		next, err := sch.Next(sch.NextRun, now)
		if err == nil {
			err = sch.Work.Validate()
		}
		if err != nil { // only possible in a file edited by hand
			s.pause(sch.ID, "its file has a mistake in it: "+err.Error())
			continue
		}
		// Move the schedule on before queuing the run. If the server died
		// between the two, one run would be missed; the other way round it
		// would happen twice.
		if !s.updateSchedule(sch.ID, func(sch *tasks.Schedule) error {
			if sch.Paused || sch.NextRun.After(now) {
				return errSkip // the chat paused or resumed it just now
			}
			sch.NextRun = next
			return nil
		}) {
			continue
		}
		if busy[sch.ID] {
			// It may be running, behind another task, or held back. Letting
			// runs pile up would help nobody.
			s.sayf("schedule %s is due, but its previous run has not finished; skipping this one", sch.ID)
			continue
		}
		t, err := s.store.Enqueue(sch.Work, sch.ID)
		if err != nil {
			s.sayf("schedule %s is due, but its task could not be queued: %v", sch.ID, err)
			continue
		}
		s.sayf("schedule %s fired: queued task %s, next run %s", sch.ID, t.ID, s.store.Show(next))
	}
}

// replanned puts right the next run of a schedule with a time of day, if the
// one in its file does not match that time, and reports whether it did. The
// file may have been written by hand with no next run, which must not make it
// run at once, or edited since, or the computer moved to another time zone. A
// next run that has passed is left alone: that is a run to catch up on.
func (s *Server) replanned(sch *tasks.Schedule, now time.Time) bool {
	if sch.At == "" || !sch.NextRun.IsZero() && !sch.NextRun.After(now) {
		return false
	}
	planned := sch.NextRun
	next, err := sch.Next(planned, now)
	if err != nil || next.Equal(planned) {
		return false // a mistake in the file is dealt with when it fires
	}
	return s.updateSchedule(sch.ID, func(sch *tasks.Schedule) error {
		if !sch.NextRun.Equal(planned) {
			return errSkip // changed since it was read
		}
		sch.NextRun = next
		return nil
	})
}

func (s *Server) pause(id, reason string) {
	if s.updateSchedule(id, func(sch *tasks.Schedule) error {
		if sch.Paused {
			return errSkip
		}
		s.setPaused(sch, reason)
		return nil
	}) {
		s.sayf("schedule %s paused: %s", id, tasks.OneLine(reason, 300))
	}
}

// updateSchedule changes a schedule and reports whether it did. The schedule
// may have been removed in the meantime, which is not a problem. change is given
// the schedule as it is at that moment, and any decision that depends on it has
// to be made there: the chat and the other lane may have changed it since it was
// last read.
func (s *Server) updateSchedule(id string, change func(*tasks.Schedule) error) bool {
	if id == "" {
		return false
	}
	_, err := s.store.UpdateSchedule(id, change)
	if err != nil && !errors.Is(err, tasks.ErrNotFound) && !errors.Is(err, errSkip) {
		s.sayf("could not update schedule %s: %v", id, err)
	}
	return err == nil
}

// -----------------------------------------------------------------------------
// Tasks
// -----------------------------------------------------------------------------

// runTask runs a task to its end, or to the end of its step in this lane. It
// reports whether it did: the task may have been cancelled a moment ago, or have
// to wait until its plugin is finished. has is the turn with the model that it has, or nil
// for a plugin.
func (s *Server) runTask(ctx context.Context, queued *tasks.Task, has *turn) bool {
	// Before the task is marked as started, because whether it may start
	// depends on which files its plugin is made of.
	b, prepareErr := s.prepare(queued)
	defer b.close()
	b.turn = has
	if queued.Kind == tasks.KindPrompt && queued.Message == nil { // which cannot change any, and another may be at it
		defer s.edits.over()
	}
	if prepareErr == nil && laneOf(queued) == tasks.KindPlugin && s.holdBack(queued, b) {
		return false
	}
	if ctx.Err() != nil {
		return false
	}

	t, err := s.store.UpdateTask(queued.ID, func(t *tasks.Task) error {
		if t.Status != tasks.Queued {
			return errSkip // cancelled a moment ago
		}
		if !sameProfile(t.Profile, queued.Profile) {
			return errSkip // the user has just chosen another; the next step sees it
		}
		t.Status = tasks.Running
		if t.AtSummary() {
			t.Collected.Began = s.store.Now()
		} else {
			t.Started = s.store.Now()
		}
		return nil
	})
	if err != nil {
		if !errors.Is(err, errSkip) && !errors.Is(err, tasks.ErrNotFound) {
			// Not run: with no record that it started, it would be run
			// again on every step.
			s.sayf("could not start %s: %v", called(queued), err)
		}
		return false
	}
	if t.AtSummary() {
		s.sayf("%s: the model is asked for its summary", called(t))
	} else if t.Message != nil {
		s.sayf("%s started", called(t)) // what people write is not for the terminal
	} else {
		s.sayf("%s started: %s", called(t), t.Describe())
	}

	// A plugin task is short and may be half-way through writing a file, so
	// stopping the server waits for it. A prompt task can last for hours.
	base := ctx
	if laneOf(t) == tasks.KindPlugin {
		base = context.WithoutCancel(ctx)
	}
	runCtx, stop := context.WithCancelCause(base)
	watching := make(chan struct{})
	go func() {
		defer close(watching)
		s.watchForCancel(runCtx, t.ID, stop)
	}()
	var out outcome
	if err = prepareErr; err == nil {
		out, err = s.carryOut(runCtx, t, b)
	}
	cause := context.Cause(runCtx)
	stop(nil)
	<-watching
	b.progress.over()

	if err == nil && out.collected != nil && !out.quiet {
		if err = s.handOver(t, out.collected); err == nil {
			return true
		}
		cause = err // if it was cancelled just now
	}
	if err != nil && ctx.Err() != nil && t.AtSummary() && !errors.Is(cause, errCancelled) && s.putBack(t) {
		return true
	}

	status := tasks.Done
	switch {
	case out.notRun != "":
		status, err = tasks.Cancelled, errors.New(notDone(t)+out.notRun)
	case err != nil && errors.Is(cause, errCancelled):
		status, err = tasks.Cancelled, errCancelled
	case err != nil && ctx.Err() != nil && laneOf(t) == tasks.KindPrompt:
		status, err = tasks.Failed, errStopping
	case err != nil:
		status = tasks.Failed
	}

	if t.Kind == tasks.KindPrompt && b.sandbox != nil && t.Message == nil {
		s.wrote(t.ID, b.sandbox)
	}
	s.settling.Lock()
	defer s.settling.Unlock()
	s.finish(t, status, out, err)
	if t.Message != nil && status != tasks.Done {
		s.countFailure(t)
	}
	if t.ScheduleID != "" && out.notRun == "" {
		s.recordRun(t, status, out, err)
	}
	s.store.Prune(s.cfg.Tasks.KeepFinished)
	return true
}

// finish writes the outcome on the task's record.
func (s *Server) finish(t *tasks.Task, status tasks.Status, out outcome, taskErr error) {
	saved, err := s.store.UpdateTask(t.ID, func(t *tasks.Task) error {
		t.Status, t.Finished, t.Result = status, s.store.Now(), clip(out.result, maxResult)
		t.Quiet = out.quiet
		t.NotRun = t.Event != nil && out.notRun != ""
		if out.collected != nil {
			t.Collected = out.collected
		}
		if taskErr != nil {
			t.Error = clip(taskErr.Error(), maxResult)
		}
		t.Notification = s.outcomeNotification(t, out)
		return nil
	})
	if err != nil {
		s.sayf("%s ended (%s), but its record could not be saved: %v", called(t), status, err)
		return
	}
	began := saved.Started
	if c := saved.Collected; c != nil && !c.Began.IsZero() {
		began = c.Began // not counting the wait for the model
	}
	took := saved.Finished.Sub(began).Round(10 * time.Millisecond)
	if taskErr != nil {
		s.sayf("%s %s after %s: %s", called(t), status, took, tasks.OneLine(taskErr.Error(), 300))
	} else if out.quiet {
		s.sayf("%s %s in %s, with nothing to report", called(t), status, took)
	} else {
		s.sayf("%s %s in %s", called(t), status, took)
	}
}

// recordRun updates a schedule after one of its runs, and pauses it if it has
// failed too many times in a row.
func (s *Server) recordRun(t *tasks.Task, status tasks.Status, out outcome, taskErr error) {
	paused := ""
	s.updateSchedule(t.ScheduleID, func(sch *tasks.Schedule) error {
		sch.Runs++
		sch.LastTaskID, sch.LastStatus, sch.LastRun = t.ID, status, s.store.Now()
		sch.LastQuiet = out.quiet
		if status == tasks.Failed {
			sch.FailedRuns++
		}
		switch {
		case status == tasks.Done:
			sch.Failures = 0
			if !out.quiet { // or the latest summary would be lost to the next run
				sch.KeepOutput(t.ID, sch.LastRun, out.result)
			}
		case status == tasks.Failed && !errors.Is(taskErr, errStopping):
			sch.Failures++
		}
		if sch.Failures >= s.cfg.Tasks.MaxFailures && !sch.Paused {
			paused = fmt.Sprintf("it failed %d times in a row. The last error was: %s", sch.Failures, tasks.OneLine(taskErr.Error(), 300))
			s.setPaused(sch, paused)
		}
		return nil
	})
	if paused != "" {
		s.sayf("schedule %s paused: %s", t.ScheduleID, paused)
	}
}

// watchForCancel stops the task when the chat or the user asks for that, which
// they do by setting a flag on its record.
func (s *Server) watchForCancel(ctx context.Context, id string, stop context.CancelCauseFunc) {
	ticker := time.NewTicker(s.cancelPoll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if t, err := s.store.Task(id); err == nil && t.CancelRequested {
				stop(errCancelled)
				return
			}
		}
	}
}

// caught turns a panic into an error. A bug set off by one task must not take
// down the server and with it every schedule and the task in the other lane.
func caught(err *error) {
	if p := recover(); p != nil {
		*err = fmt.Errorf("igor crashed while running this task: %v\n%s", p, debug.Stack())
	}
}

// bench is what one task works with. Each task gets its own, so it sees the
// plugins as they are now and no variables left over from an earlier run, and
// the two lanes share nothing.
type bench struct {
	sandbox *sandbox.Sandbox
	plugins *plugin.Registry

	// cfg is the config with the profile of a prompt task or summary. profile is
	// also there while the plugin of a task with a summary runs.
	cfg     config.Config
	profile profileState

	// The rest is for plugin tasks. approved is the fingerprint the plugin has
	// to have, or "" if none was recorded. present says that there is a script
	// which may be the plugin, in whatever version.
	approved string
	present  bool
	// yours is the fingerprint of the version the user approved last. It is
	// another than approved if a change was accepted automatically since.
	yours string
	// accepted is a changed version to be accepted without asking, and unfit
	// why there is none although the config allows it.
	accepted *plugin.Version
	unfit    string
	progress *progress // the messages of the run
	turn     *turn     // with the model

	// held is why the task has to wait, if it does, and heldBy the prompt task
	// it waits for.
	held, heldBy string
}

func (b *bench) close() {
	if b.sandbox != nil {
		b.sandbox.Close()
	}
}

// prepare loads the plugins the task needs, as they are now. A plugin runs as
// it was loaded here, whatever happens to its files afterwards.
func (s *Server) prepare(t *tasks.Task) (b *bench, err error) {
	defer caught(&err)
	b = &bench{cfg: s.cfg}
	chosen := t.Profile
	if t.Kind == tasks.KindPrompt {
		role, err := s.cfg.FindRole(t.InRole)
		if err != nil {
			return b, fmt.Errorf("not run: %w.%s", err, restartHint)
		}
		if chosen == nil && role.Profile != "" {
			// Nobody chose one for it, such as when it was started by code or written by
			// hand.
			if cfg, err := s.cfg.UseProfile(role.Profile); err == nil {
				chosen = cfg.Target()
			}
		}
	}
	if t.UsesModel() {
		cfg, profile := s.lookUpProfile(chosen)
		b.profile = profile
		if laneOf(t) == tasks.KindPrompt { // a plugin runs as any other does
			b.cfg = cfg
		}
	}
	if err := t.Work.Validate(); err != nil {
		return b, err
	}
	if t.AtSummary() {
		return b, nil // it gets no tools
	}
	if t.Kind == tasks.KindPrompt {
		use := b.cfg.UseRole
		if t.Message != nil {
			use = b.cfg.UseRoleForMessages
		}
		if b.cfg, err = use(t.InRole); err != nil {
			return b, err
		}
	}
	if b.sandbox, err = sandbox.New(b.cfg); err != nil {
		return b, err
	}
	if t.Kind == tasks.KindPrompt {
		if t.Message == nil {
			b.sandbox.OnChange(func(path string) { s.writing(t.ID, path) })
		}
		if !b.cfg.WritePlugins {
			b.sandbox.Protect(plugin.Dir, b.cfg.WhyNoWriting())
		}
	}
	if b.plugins, err = plugin.Open(b.sandbox, b.cfg); err != nil {
		return b, err
	}
	agent.ReserveTaskTools(b.plugins)
	agent.GuardSecrets(b.plugins, agent.TaskOptions{Store: s.store, Limits: s.cfg.Tasks}, t.ID)
	if t.Message != nil {
		s.restrict(b)
	} else {
		b.progress = s.sendProgress(t, b)
	}
	b.plugins.LimitJobs(s.jobLimit(t))
	if t.Kind == tasks.KindPlugin {
		s.loadPlugin(t, b)
	} else {
		b.plugins.Reload() // the model may use any of them
	}
	return b, nil
}

// loadPlugin loads the one plugin a task runs, if it is the version that was
// approved. Loading runs code, so no other script is loaded: not a changed
// version of this plugin, and not somebody else's either, which nobody has
// approved to run at this moment.
func (s *Server) loadPlugin(t *tasks.Task, b *bench) {
	b.approved, b.yours = t.Fingerprint, t.Fingerprint
	ofThread := false
	if t.ScheduleID != "" {
		sch, err := s.store.Schedule(t.ScheduleID)
		if err != nil || sch.Paused {
			return // checkSchedule says what is wrong
		}
		b.approved, b.yours = sch.Fingerprint, sch.Yours()
		if ofThread = sch.Thread != ""; ofThread && b.approved == "" {
			return // no version of it is approved, and it is not taken as it is
		}
	}
	found := false
	var held, heldBy string // for scripts that only may be the plugin
	b.plugins.ReloadOnly(func(src plugin.Source) bool {
		named := src.MayDefine(t.Plugin)
		// With nothing recorded, in a file written by hand, the name is all
		// there is to go by.
		wanted := src.Fingerprint == b.approved || b.approved == "" && named
		if !named && !wanted {
			return false
		}
		b.present = true
		why, by := s.edits.changing(b.sandbox, src.Paths)
		if !wanted {
			if why != "" {
				held, heldBy = why, by
			}
			return false
		}
		found = true
		if why != "" {
			b.held, b.heldBy = why, by
		}
		return why == ""
	})
	if _, ok := b.plugins.Lookup(t.Plugin); ok || found {
		return
	}
	if held == "" {
		held, heldBy = s.edits.changingAny()
	}
	b.held, b.heldBy = held, heldBy
	if b.held == "" && !ofThread && s.cfg.Tasks.AutoApproves(config.PluginChanges) {
		s.loadChanged(t, b)
	}
}

// loadChanged loads a plugin that is not the approved version, for when the
// config says to accept those. If it cannot be used, nothing is accepted, and
// what happens is the same as without that setting.
func (s *Server) loadChanged(t *tasks.Task, b *bench) {
	if b.approved == "" || b.approved == "builtin" {
		return
	}
	before, _ := s.store.Approved(b.yours)
	now, ok := plugin.Read(b.sandbox, t.Plugin, before.File())
	if !ok {
		return
	}
	b.plugins.ReloadOnly(func(src plugin.Source) bool {
		if src.File() != now.File() || src.Fingerprint != now.Fingerprint {
			return false
		}
		// Asked again, as a prompt task may have begun on it since.
		b.held, b.heldBy = s.edits.changing(b.sandbox, src.Paths)
		return b.held == ""
	})
	tool, ok := b.plugins.Lookup(t.Plugin)
	if !ok {
		return
	}
	if err := agent.CheckArgs(tool, t.Args); err != nil {
		b.unfit = err.Error()
		return
	}
	v := tool.Version()
	b.accepted = &v
}

// carryOut does a task's work, or the step of it that is next.
func (s *Server) carryOut(ctx context.Context, t *tasks.Task, b *bench) (out outcome, err error) {
	defer caught(&err)
	if t.ScheduleID != "" {
		if notRun := s.checkSchedule(t, b); notRun != "" {
			return outcome{notRun: notRun}, nil
		}
	}
	if t.UsesModel() {
		if err := s.settleProfile(t, b); err != nil {
			return out, err
		}
	}
	if t.AtSummary() {
		out.result, err = s.summarize(ctx, t, b)
		return out, err
	}
	if t.Fingerprint != "" && t.Kind == tasks.KindPlugin {
		// A one-off has no schedule to pause, so it fails: that is reported to
		// the user, who can have it set up again.
		reason := b.notAsApproved(t.Plugin, t.Fingerprint)
		if reason == "" || b.accepted != nil {
			if wrong := b.commandsWrong(t.Plugin, t.Commands, reason != ""); wrong != "" {
				return out, errors.New("not run: " + wrong + restartHint + " If it is still wanted, ask igor to schedule it again.")
			}
		}
		if reason != "" && b.accepted != nil {
			if err := s.acceptOnce(t, b); err != nil {
				return out, fmt.Errorf("not run: its plugin was changed, and that the new version was accepted could not be recorded: %w", err)
			}
		} else if reason != "" {
			look := review.Look(s.store, b.sandbox, t.ID, t.Plugin, t.Fingerprint, nil)
			if _, err := s.store.UpdateTask(t.ID, func(t *tasks.Task) error { t.Changes = look.Changes; return nil }); err != nil {
				s.sayf("what changed could not be recorded for %s: %v", called(t), err)
			}
			if what := s.store.Changes(look.Changes); what != "" {
				reason += " " + what + " To see what is different: igor -task " + t.ID + "."
			}
			return out, errors.New("not run: " + reason + " If it is still wanted, check the plugin and ask igor to schedule it again.")
		}
	}
	switch {
	case t.Summarized():
		return s.collect(ctx, t, b)
	case t.Kind == tasks.KindPlugin:
		out.result, out.quiet, out.silent, err = b.plugins.CallReport(ctx, t.Plugin, string(t.Args))
	case t.Message != nil:
		out.result, err = s.runMessage(ctx, t, b)
	default:
		out.result, err = s.runPrompt(ctx, t, b)
	}
	return out, err
}

// acceptOnce accepts a changed plugin for a one-off task.
func (s *Server) acceptOnce(t *tasks.Task, b *bench) error {
	look := review.LookAt(s.store, b.sandbox, t.ID, *b.accepted, t.Fingerprint, nil)
	saved, err := s.store.UpdateTask(t.ID, func(t *tasks.Task) error {
		t.Accepted = &tasks.Accepted{Yours: t.Fingerprint, At: s.store.Now(), Changes: look.Changes}
		t.Fingerprint, t.Commands = b.accepted.Fingerprint, b.plugins.WithCommands(*b.accepted).Commands
		return s.store.KeepApproved(*b.accepted)
	})
	if err == nil {
		s.sayf("%s: %s", called(t), s.store.AcceptedText(saved.Accepted))
	}
	return err
}

// checkSchedule decides whether a scheduled task may still run, and returns
// the reason if not. It pauses the schedule if the plugin is not the one that
// was approved. This is done here, just before the run, rather than when the
// schedule fires, because the plugin may have been changed while the task was
// waiting.
func (s *Server) checkSchedule(t *tasks.Task, b *bench) (notRun string) {
	if t.UsesModel() {
		if notRun = s.checkScheduleProfile(t, b); notRun != "" || laneOf(t) == tasks.KindPrompt {
			return notRun
		}
	}
	paused, accepted, hint := "", "", ""
	var look *review.Review
	if b.approved != "" && b.notAsApproved(t.Plugin, b.approved) != "" {
		if b.accepted != nil {
			look = review.LookAt(s.store, b.sandbox, t.ScheduleID, *b.accepted, b.yours, nil)
		} else {
			look = review.Look(s.store, b.sandbox, t.ScheduleID, t.Plugin, b.yours, nil)
		}
	}
	// All in one update, so that the user cannot resume the schedule with a new
	// version of the plugin between the check and the pause.
	_, err := s.store.UpdateSchedule(t.ScheduleID, func(sch *tasks.Schedule) error {
		if sch.Paused {
			notRun = "its schedule is paused: " + sch.PausedReason
			return errSkip
		}
		if sch.Fingerprint != b.approved || sch.Yours() != b.yours {
			// The version that was loaded is not the one to go by any more.
			notRun = "its schedule was approved again just as this run was starting"
			return errSkip
		}
		if sch.Fingerprint == "" && sch.Thread == "" {
			// Written by hand, by someone who could not be expected to work the
			// fingerprint out. Hold the schedule to the plugin as it is now.
			if tool, ok := b.plugins.Lookup(t.Plugin); ok {
				if notRun = s.cfg.Commands.Unusable(tool.Commands()); notRun == "" {
					v := b.plugins.WithCommands(tool.Version())
					sch.Fingerprint, sch.Commands = v.Fingerprint, v.Commands
					return s.store.KeepApproved(v)
				}
				notRun, hint = notRun+".", restartHint
			}
		}
		if notRun == "" {
			notRun = b.notAsApproved(t.Plugin, sch.Fingerprint)
		}
		if notRun == "" || b.accepted != nil && look != nil {
			// By this server's config, which is what would run. It may be older than
			// the one the schedule was approved with, or newer.
			if wrong := b.commandsWrong(t.Plugin, sch.Commands, notRun != ""); wrong != "" {
				notRun, hint = wrong, restartHint
			}
		}
		if notRun == "" {
			// Schedules approved before igor kept copies get theirs now. What is
			// loaded has the approved fingerprint, so it is what was approved.
			if tool, ok := b.plugins.Lookup(t.Plugin); ok && !s.store.HasApproved(sch.Fingerprint) {
				if err := s.store.KeepApproved(tool.Version()); err != nil {
					s.sayf("no copy of the approved version of %s could be kept: %v", t.Plugin, err)
				}
			}
			return errSkip
		}
		if b.accepted != nil && look != nil && hint == "" {
			// Written down before the run: if it cannot be, there is no run.
			if err := s.store.KeepApproved(*b.accepted); err != nil {
				return err
			}
			notRun = ""
			sch.Fingerprint, sch.Changes = b.accepted.Fingerprint, nil
			sch.Commands = b.plugins.WithCommands(*b.accepted).Commands
			if sch.Fingerprint == b.yours {
				sch.Accepted = nil
				accepted = "its plugin is the version you approved again"
				return nil
			}
			sch.Accepted = &tasks.Accepted{Yours: b.yours, At: s.store.Now(), Changes: look.Changes}
			accepted = s.store.AcceptedText(sch.Accepted)
			return nil
		}
		paused = notRun
		if b.unfit != "" {
			paused += " The new version could not be accepted automatically: " + b.unfit + "."
		}
		if look != nil {
			sch.Changes = look.Changes
			if what := s.store.Changes(look.Changes); what != "" {
				paused += " " + what
			}
		}
		if t.Held != "" {
			paused += " The run was held back because " + t.Held + "."
		}
		how := "resume the schedule."
		if sch.Thread != "" {
			how = "run: " + sch.ToResume()
		}
		paused += hint + " To see what is different: igor -task " + t.ScheduleID + ". To carry on, " + how
		s.setPaused(sch, paused)
		return nil
	})
	return s.checked(t, err, notRun, accepted, paused)
}

// checkScheduleProfile is checkSchedule for the model profile.
func (s *Server) checkScheduleProfile(t *tasks.Task, b *bench) (notRun string) {
	var paused, accepted string
	_, err := s.store.UpdateSchedule(t.ScheduleID, func(sch *tasks.Schedule) error {
		if sch.Paused {
			notRun = "its schedule is paused: " + sch.PausedReason
			return errSkip
		}
		var change bool
		if notRun, paused, accepted, change = s.checkProfile(sch, t, b); !change {
			return errSkip
		}
		return nil
	})
	return s.checked(t, err, notRun, accepted, paused)
}

// checked reports what came of a check of a schedule, which ended with err.
func (s *Server) checked(t *tasks.Task, err error, notRun, accepted, paused string) string {
	switch {
	case errors.Is(err, tasks.ErrNotFound):
		return "its schedule was removed"
	case err != nil && !errors.Is(err, errSkip):
		return "its schedule could not be read or updated: " + err.Error()
	}
	if accepted != "" {
		s.sayf("schedule %s: %s", t.ScheduleID, tasks.OneLine(accepted, 800))
	}
	if paused != "" {
		s.sayf("schedule %s paused: %s", t.ScheduleID, tasks.OneLine(paused, 800))
	}
	return notRun
}

// commandsWrong returns what is wrong if a command that a plugin uses is not
// defined as it was approved, or cannot be used with nobody there. With added, the
// plugin is a new version that is accepted as it is, and may use others as well.
func (b *bench) commandsWrong(name string, approved []commands.Approved, added bool) string {
	tool, ok := b.plugins.Lookup(name)
	if !ok {
		return ""
	}
	set, used := b.sandbox.Commands(), tool.Commands()
	if why := set.Unusable(used); why != "" {
		return why + "."
	}
	changed := set.Changed(approved, used, added)
	switch len(changed) {
	case 0:
		return ""
	case 1:
		return fmt.Sprintf("the command %s, which its plugin uses, is not defined in the config as it was when the schedule was approved.", changed[0])
	}
	return fmt.Sprintf("the commands %s, which its plugin uses, are not defined in the config as they were when the schedule was approved.", strings.Join(changed, ", "))
}

// notAsApproved returns what is wrong if a plugin is missing or is not the
// version with this fingerprint, which is the one the user approved.
func (b *bench) notAsApproved(name, fingerprint string) string {
	tool, ok := b.plugins.Lookup(name)
	if ok && tool.Fingerprint() == fingerprint {
		return ""
	}
	if b.plugins.Disabled(name) {
		return fmt.Sprintf("the tool %s is turned off by disabled_tools in the config.", name)
	}
	errs := b.plugins.Errors()
	if ok || b.present && len(errs) == 0 {
		return fmt.Sprintf("the plugin %s, or a script it imports, was changed after the schedule was made.", name)
	}
	if len(errs) == 0 {
		return fmt.Sprintf("the plugin %s no longer exists.", name)
	}
	reason := fmt.Sprintf("the plugin %s was deleted or no longer loads. Plugins that fail to load:", name)
	for file, msg := range errs {
		reason += fmt.Sprintf(" %s/%s: %s.", plugin.Dir, file, strings.TrimSuffix(tasks.OneLine(msg, 200), "."))
	}
	return reason
}

const backgroundPrompt = `# Background task

You are running as a background task. Nobody is reading along and nobody can answer a question, so make sensible choices yourself and finish the job. Your final answer is saved for the user to read later: say what you did, where you put any files, and anything that went wrong. You cannot schedule or queue further tasks.`

const inboxPrompt = `The user's inbox shows the beginning of your final answer, so if you were asked for a text, answer with the text itself and no introduction.`

// runPrompt gives the prompt to the model in a fresh conversation, set up as
// cmd/igor does for a chat but without the tools that manage tasks, so a
// background task cannot create more of them, whatever its role has. The role is in the
// plugins, which prepare has opened for it.
func (s *Server) runPrompt(ctx context.Context, t *tasks.Task, b *bench) (string, error) {
	ctx, over := s.limitTime(ctx)
	defer over.cancel()

	ag := agent.New(s.newModel(b.cfg), b.plugins, b.cfg.Limits, agent.Observer{Step: func(int) {
		defer over.pause()() // it does not count against this one
		if b.turn.giveWay(ctx, func() { s.sayf("%s waits while messages are answered", called(t)) }) {
			s.sayf("%s goes on", called(t))
		}
	}})
	ag.SetWritePlugins(b.cfg.WritePlugins)
	ag.SetPluginMode(b.cfg.PluginMode)
	ag.SetContextTokens(b.cfg.Model.ContextTokens)
	ag.AddToSystemPrompt(backgroundPrompt)
	if t.ScheduleID != "" {
		ag.AddToSystemPrompt("This is one run of a recurring job. " + inboxPrompt)
		ag.UsePreviousRuns(s.store, t.ScheduleID)
	} else if !t.NotBefore.IsZero() {
		ag.AddToSystemPrompt("The user set this job to run at this time. " + inboxPrompt)
	}
	ag.UseNotes(notes.Open(s.cfg.NotesPath()))

	log, err := s.openLog(t, b, "")
	if err != nil {
		return "", err
	}
	if log != nil {
		defer log.Close()
		ag.SetRecorder(log)
	}

	answer, err := ag.Send(ctx, t.Prompt)
	return answer, over.explain(ctx, err)
}

func (s *Server) limitTime(ctx context.Context) (context.Context, *timeLimit) {
	limit := time.Duration(s.cfg.Tasks.PromptTimeoutSeconds) * time.Second
	return limited(ctx, limit, fmt.Errorf("stopped after running for %s, the limit set by tasks.prompt_timeout_seconds", limit))
}

// explain returns the limit in place of an error that it caused.
func (l *timeLimit) explain(ctx context.Context, err error) error {
	if err != nil && errors.Is(context.Cause(ctx), l.err) {
		return l.err
	}
	return err
}

// openLog begins the session log of a task that uses the model. It is nil if the
// config turns logs off. conversation is what the log is a part of, if it is, so that it is
// deleted with that.
func (s *Server) openLog(t *tasks.Task, b *bench, conversation string) (*sessionlog.Log, error) {
	if s.cfg.LogDir == "" {
		return nil, nil
	}
	log, err := sessionlog.Create(s.cfg.LogDir)
	if err != nil {
		return nil, err
	}
	about := map[string]any{
		"model": b.cfg.Model.Name, "base_url": b.cfg.Model.BaseURL, "workspace": s.cfg.Workspace, "task": t.ID,
		"plugin_mode": b.cfg.PluginMode, "profile": b.cfg.Profile, "role": b.cfg.Role,
	}
	if conversation != "" {
		about["chat"] = conversation
	}
	log.Record("session", about)
	// Saved now rather than at the end, so a task can be followed while it runs.
	if _, err := s.store.UpdateTask(t.ID, func(t *tasks.Task) error { t.Log = log.Path(); return nil }); err != nil {
		log.Close()
		return nil, err
	}
	return log, nil
}

func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return strings.ToValidUTF8(s[:max], "") + fmt.Sprintf("\n... (cut off: the full text was %d characters)", len(s))
}
