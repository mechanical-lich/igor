// Package server runs queued tasks and schedules with nobody at the prompt.
//
// Its core is Step, which looks at the tasks folder once and does whatever is
// due. Run calls Step on a timer; tests call it directly with a clock of their
// own.
package server

import (
	"context"
	"errors"
	"fmt"
	"runtime/debug"
	"strings"
	"time"

	"github.com/mechanical-lich/igor/internal/agent"
	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/filelock"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/notes"
	"github.com/mechanical-lich/igor/internal/plugin"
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
	errCancelled = errors.New("cancelled by the user")
	errStopping  = errors.New("interrupted: igor-server was stopped while this task was running")
)

// errSkip makes an update leave the record as it is.
var errSkip = errors.New("skip")

// Server runs tasks one at a time.
type Server struct {
	cfg      config.Config
	store    *tasks.Store
	newModel func() llm.Client
	report   func(line string)

	// How often to look for work, and for a request to cancel the task that
	// is running.
	poll, cancelPoll time.Duration

	// holding is set while a prompt task is waiting for the chat to go quiet,
	// so that this is reported once rather than on every step.
	holding bool
}

// New returns a server for the tasks in store. newModel supplies the client
// for each prompt task and is never called for plugin tasks. report receives
// one line for each thing that happens.
func New(cfg config.Config, store *tasks.Store, newModel func() llm.Client, report func(line string)) *Server {
	return &Server{
		cfg: cfg, store: store, newModel: newModel, report: report,
		poll: time.Second, cancelPoll: 500 * time.Millisecond,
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

func (s *Server) sayf(format string, args ...any) { s.report(fmt.Sprintf(format, args...)) }

// Run recovers from any earlier interruption and then works until ctx is
// cancelled. A plugin task in progress at that point is allowed to finish,
// which takes no longer than the tool time limit; a prompt task is stopped.
func (s *Server) Run(ctx context.Context) {
	s.Recover()
	for ctx.Err() == nil {
		if s.Step(ctx) {
			continue // there may be more waiting
		}
		select {
		case <-ctx.Done():
		case <-time.After(s.poll):
		}
	}
}

// Recover deals with tasks an earlier server left marked as running. They are
// not run again: they may have done part of their work already, and doing it
// twice could be worse than not finishing it.
func (s *Server) Recover() {
	for _, t := range s.store.Unfinished() {
		if t.Status != tasks.Running {
			continue
		}
		t, err := s.store.UpdateTask(t.ID, func(t *tasks.Task) error {
			t.Status, t.Finished = tasks.Failed, s.store.Now()
			t.Error = "igor-server stopped while this task was running. It may have done part of its work, so it was not run again."
			return nil
		})
		if err != nil {
			s.sayf("could not update a task left over from last time: %v", err)
			continue
		}
		s.sayf("task %s was interrupted when the server last stopped; marked as failed", t.ID)
		// Not counted towards pausing the schedule: stopping the server says
		// nothing about whether the script works.
		s.updateSchedule(t.ScheduleID, func(sch *tasks.Schedule) error {
			sch.Runs++
			sch.FailedRuns++
			sch.LastTaskID, sch.LastStatus, sch.LastRun = t.ID, tasks.Failed, t.Finished
			return nil
		})
	}
}

// Step queues a task for every schedule that is due, then runs the oldest
// queued task that may start to completion. It reports whether it ran one.
func (s *Server) Step(ctx context.Context) bool {
	s.fireSchedules()
	if ctx.Err() != nil {
		return false
	}
	idle := time.Duration(s.cfg.Tasks.ChatIdleSeconds) * time.Second
	chatInUse := idle > 0 && s.store.ChatUsedWithin(idle)
	if !chatInUse {
		s.holding = false
	}
	for _, t := range s.store.Unfinished() {
		if t.Status != tasks.Queued || t.NotBefore.After(s.store.Now()) {
			continue
		}
		// Plugin tasks do not use the model, so they go ahead of a prompt
		// task that is being held.
		if chatInUse && t.Kind == tasks.KindPrompt {
			if !s.holding {
				s.holding = true
				s.sayf("task %s is waiting until no chat has been used for %s", t.ID, idle)
			}
			continue
		}
		if s.runTask(ctx, t.ID) {
			s.store.Prune(s.cfg.Tasks.KeepFinished)
			return true
		}
	}
	return false
}

// -----------------------------------------------------------------------------
// Schedules
// -----------------------------------------------------------------------------

func (s *Server) fireSchedules() {
	now := s.store.Now()
	var due []*tasks.Schedule
	for _, sch := range s.store.Schedules() {
		if sch.Paused || s.replanned(sch, now) || sch.NextRun.After(now) {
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
		if !s.updateSchedule(sch.ID, func(sch *tasks.Schedule) error { sch.NextRun = next; return nil }) {
			continue
		}
		if busy[sch.ID] {
			// Tasks run one at a time, so a long one can hold up a frequent
			// schedule. Letting its runs pile up would help nobody.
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
	next, err := sch.Next(sch.NextRun, now)
	if err != nil || next.Equal(sch.NextRun) {
		return false // a mistake in the file is dealt with when it fires
	}
	return s.updateSchedule(sch.ID, func(sch *tasks.Schedule) error { sch.NextRun = next; return nil })
}

func (s *Server) pause(id, reason string) {
	if s.updateSchedule(id, func(sch *tasks.Schedule) error {
		sch.Paused, sch.PausedReason = true, reason
		return nil
	}) {
		s.sayf("schedule %s paused: %s", id, tasks.OneLine(reason, 300))
	}
}

// updateSchedule changes a schedule and reports whether it did. The schedule
// may have been removed in the meantime, which is not a problem.
func (s *Server) updateSchedule(id string, change func(*tasks.Schedule) error) bool {
	if id == "" {
		return false
	}
	_, err := s.store.UpdateSchedule(id, change)
	if err != nil && !errors.Is(err, tasks.ErrNotFound) {
		s.sayf("could not update schedule %s: %v", id, err)
	}
	return err == nil
}

// -----------------------------------------------------------------------------
// Tasks
// -----------------------------------------------------------------------------

func (s *Server) runTask(ctx context.Context, id string) bool {
	t, err := s.store.UpdateTask(id, func(t *tasks.Task) error {
		if t.Status != tasks.Queued {
			return errSkip // cancelled a moment ago
		}
		t.Status, t.Started = tasks.Running, s.store.Now()
		return nil
	})
	if err != nil {
		if !errors.Is(err, errSkip) && !errors.Is(err, tasks.ErrNotFound) {
			// Not run: with no record that it started, it would be run
			// again on every step.
			s.sayf("could not start task %s: %v", id, err)
		}
		return false
	}
	s.sayf("task %s started: %s", t.ID, t.Describe())

	// A plugin task is short and may be half-way through writing a file, so
	// stopping the server waits for it. A prompt task can last for hours.
	base := ctx
	if t.Kind == tasks.KindPlugin {
		base = context.WithoutCancel(ctx)
	}
	runCtx, stop := context.WithCancelCause(base)
	watching := make(chan struct{})
	go func() {
		defer close(watching)
		s.watchForCancel(runCtx, t.ID, stop)
	}()
	result, notRun, err := s.carryOut(runCtx, t)
	cause := context.Cause(runCtx)
	stop(nil)
	<-watching

	status := tasks.Done
	switch {
	case notRun != "":
		status, err = tasks.Cancelled, errors.New("not run: "+notRun)
	case err != nil && errors.Is(cause, errCancelled):
		status, err = tasks.Cancelled, errCancelled
	case err != nil && ctx.Err() != nil && t.Kind == tasks.KindPrompt:
		status, err = tasks.Failed, errStopping
	case err != nil:
		status = tasks.Failed
	}
	s.finish(t, status, result, err)
	if t.ScheduleID != "" && notRun == "" {
		s.recordRun(t, status, result, err)
	}
	return true
}

// finish writes the outcome on the task's record.
func (s *Server) finish(t *tasks.Task, status tasks.Status, result string, taskErr error) {
	saved, err := s.store.UpdateTask(t.ID, func(t *tasks.Task) error {
		t.Status, t.Finished, t.Result = status, s.store.Now(), clip(result, maxResult)
		if taskErr != nil {
			t.Error = clip(taskErr.Error(), maxResult)
		}
		return nil
	})
	if err != nil {
		s.sayf("task %s ended (%s), but its record could not be saved: %v", t.ID, status, err)
		return
	}
	took := saved.Finished.Sub(saved.Started).Round(10 * time.Millisecond)
	if taskErr != nil {
		s.sayf("task %s %s after %s: %s", t.ID, status, took, tasks.OneLine(taskErr.Error(), 300))
	} else {
		s.sayf("task %s %s in %s", t.ID, status, took)
	}
}

// recordRun updates a schedule after one of its runs, and pauses it if it has
// failed too many times in a row.
func (s *Server) recordRun(t *tasks.Task, status tasks.Status, result string, taskErr error) {
	paused := ""
	s.updateSchedule(t.ScheduleID, func(sch *tasks.Schedule) error {
		sch.Runs++
		sch.LastTaskID, sch.LastStatus, sch.LastRun = t.ID, status, s.store.Now()
		if status == tasks.Failed {
			sch.FailedRuns++
		}
		switch {
		case status == tasks.Done:
			sch.Failures = 0
			sch.KeepOutput(t.ID, sch.LastRun, result)
		case status == tasks.Failed && !errors.Is(taskErr, errStopping):
			sch.Failures++
		}
		if sch.Failures >= s.cfg.Tasks.MaxFailures && !sch.Paused {
			paused = fmt.Sprintf("it failed %d times in a row. The last error was: %s", sch.Failures, tasks.OneLine(taskErr.Error(), 300))
			sch.Paused, sch.PausedReason = true, paused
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

// carryOut does a task's work. notRun is set, and nothing was done, if the
// task turned out to be one that should not run.
func (s *Server) carryOut(ctx context.Context, t *tasks.Task) (result, notRun string, err error) {
	// A bug set off by one task must not take down the server and with it
	// every schedule.
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("igor crashed while running this task: %v\n%s", p, debug.Stack())
		}
	}()

	if err := t.Work.Validate(); err != nil {
		return "", "", err
	}

	// Each task gets its own registry, so it sees the plugins as they are now
	// and no variables left over from an earlier run.
	sb, err := sandbox.New(s.cfg)
	if err != nil {
		return "", "", err
	}
	defer sb.Close()
	plugins, err := plugin.Open(sb, s.cfg)
	if err != nil {
		return "", "", err
	}
	agent.ReserveTaskTools(plugins)
	plugins.Reload()

	if t.ScheduleID != "" {
		if notRun = s.checkSchedule(t, plugins); notRun != "" {
			return "", notRun, nil
		}
	}
	if t.Fingerprint != "" && t.Kind == tasks.KindPlugin {
		// A one-off has no schedule to pause, so it fails: that is reported to
		// the user, who can have it set up again.
		if reason := notAsApproved(plugins, t.Plugin, t.Fingerprint); reason != "" {
			return "", "", errors.New("not run: " + reason + " If it is still wanted, check the plugin and ask igor to schedule it again.")
		}
	}
	if t.Kind == tasks.KindPlugin {
		result, err = plugins.Call(ctx, t.Plugin, string(t.Args))
		return result, "", err
	}
	result, err = s.runPrompt(ctx, t, plugins)
	return result, "", err
}

// checkSchedule decides whether a scheduled task may still run, and returns
// the reason if not. It pauses the schedule if the plugin is not the one that
// was approved. This is done here, just before the run, rather than when the
// schedule fires, because a task ahead of this one in the queue may have
// changed the plugin.
func (s *Server) checkSchedule(t *tasks.Task, plugins *plugin.Registry) (notRun string) {
	sch, err := s.store.Schedule(t.ScheduleID)
	if errors.Is(err, tasks.ErrNotFound) {
		return "its schedule was removed"
	}
	if err != nil {
		return err.Error()
	}
	if sch.Paused {
		return "its schedule is paused: " + sch.PausedReason
	}
	if t.Kind != tasks.KindPlugin {
		return ""
	}

	if sch.Fingerprint == "" {
		// Written by hand, by someone who could not be expected to work the
		// fingerprint out. Hold the schedule to the plugin as it is now.
		if tool, ok := plugins.Lookup(t.Plugin); ok {
			if !s.updateSchedule(sch.ID, func(sch *tasks.Schedule) error { sch.Fingerprint = tool.Fingerprint(); return nil }) {
				return "its schedule could not be updated"
			}
			return ""
		}
	}
	if notRun = notAsApproved(plugins, t.Plugin, sch.Fingerprint); notRun != "" {
		s.pause(sch.ID, notRun+" To carry on, check the plugin, then resume the schedule.")
	}
	return notRun
}

// notAsApproved returns what is wrong if a plugin is missing or is not the
// version with this fingerprint, which is the one the user approved.
func notAsApproved(plugins *plugin.Registry, name, fingerprint string) string {
	tool, ok := plugins.Lookup(name)
	if ok && tool.Fingerprint() == fingerprint {
		return ""
	}
	if ok {
		return fmt.Sprintf("the plugin %s, or a script it imports, was changed after the schedule was made.", name)
	}
	if plugins.Disabled(name) {
		return fmt.Sprintf("the tool %s is turned off by disabled_tools in the config.", name)
	}
	errs := plugins.Errors()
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
// background task cannot create more of them.
func (s *Server) runPrompt(ctx context.Context, t *tasks.Task, plugins *plugin.Registry) (string, error) {
	limit := time.Duration(s.cfg.Tasks.PromptTimeoutSeconds) * time.Second
	errTooLong := fmt.Errorf("stopped after running for %s, the limit set by tasks.prompt_timeout_seconds", limit)
	ctx, cancel := context.WithTimeoutCause(ctx, limit, errTooLong)
	defer cancel()

	ag := agent.New(s.newModel(), plugins, s.cfg.Limits, agent.Observer{})
	ag.SetPluginMode(s.cfg.PluginMode)
	ag.SetContextTokens(s.cfg.Model.ContextTokens)
	ag.AddToSystemPrompt(backgroundPrompt)
	if t.ScheduleID != "" {
		ag.AddToSystemPrompt("This is one run of a recurring job. " + inboxPrompt)
		ag.UsePreviousRuns(s.store, t.ScheduleID)
	} else if !t.NotBefore.IsZero() {
		ag.AddToSystemPrompt("The user set this job to run at this time. " + inboxPrompt)
	}
	ag.UseNotes(notes.Open(s.cfg.NotesPath()))

	if s.cfg.LogDir != "" {
		log, err := sessionlog.Create(s.cfg.LogDir)
		if err != nil {
			return "", err
		}
		defer log.Close()
		log.Record("session", map[string]any{
			"model": s.cfg.Model.Name, "base_url": s.cfg.Model.BaseURL, "workspace": s.cfg.Workspace, "task": t.ID,
			"plugin_mode": s.cfg.PluginMode,
		})
		ag.SetRecorder(log)
		// Saved now rather than at the end, so a task can be followed while
		// it runs.
		if _, err := s.store.UpdateTask(t.ID, func(t *tasks.Task) error { t.Log = log.Path(); return nil }); err != nil {
			return "", err
		}
	}

	answer, err := ag.Send(ctx, t.Prompt)
	if err != nil && errors.Is(context.Cause(ctx), errTooLong) {
		err = errTooLong
	}
	return answer, err
}

func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return strings.ToValidUTF8(s[:max], "") + fmt.Sprintf("\n... (cut off: the full text was %d characters)", len(s))
}
