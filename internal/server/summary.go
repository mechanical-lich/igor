package server

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mechanical-lich/igor/internal/agent"
	"github.com/mechanical-lich/igor/internal/secrets"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// outcome is what came of one step of a task.
type outcome struct {
	result string
	// notRun is set, and nothing was done, if the step turned out to be one
	// that should not be taken.
	notRun string
	// collected is set after the first step of a task with a summary, and quiet
	// if there was nothing in it to report.
	collected *tasks.Collected
	quiet     bool
	// say is what of the result to send to the user, if the work is sent anywhere,
	// and silent is set if there is nothing in it to report.
	say    string
	silent bool
}

// laneOf says in which lane the next step of a task belongs. A file edited by
// hand may hold a kind there is no such thing as. It goes with the plugins, where
// it fails at once with an error.
func laneOf(t *tasks.Task) tasks.Kind {
	if t.Kind == tasks.KindPrompt || t.AtSummary() {
		return tasks.KindPrompt
	}
	return tasks.KindPlugin
}

// notDone opens the reason why the next step of a task was not taken.
func notDone(t *tasks.Task) string {
	if t.AtSummary() {
		return "no summary was made: "
	}
	return "not run: "
}

// collect runs the plugin of a task with a summary.
func (s *Server) collect(ctx context.Context, t *tasks.Task, b *bench) (outcome, error) {
	text, report, err := b.plugins.Collect(ctx, t.Plugin, string(t.Args))
	if err != nil {
		return outcome{result: text}, err
	}
	return outcome{quiet: !report, collected: &tasks.Collected{At: s.store.Now(), Text: clip(text, maxResult)}}, nil
}

// handOver puts a task whose plugin has run back in the queue, for the prompt
// lane to take. From then on its output is safe if the server stops.
func (s *Server) handOver(t *tasks.Task, collected *tasks.Collected) error {
	saved, err := s.store.UpdateTask(t.ID, func(t *tasks.Task) error {
		t.Collected = collected
		return t.AwaitSummary()
	})
	if err != nil {
		return err
	}
	s.sayf("%s collected %d characters in %s; the summary is next", called(t), len(collected.Text), saved.Collected.At.Sub(saved.Started).Round(10*time.Millisecond))
	return nil
}

// putBack has a summary that was interrupted made later. It reports whether it
// could.
func (s *Server) putBack(t *tasks.Task) bool {
	_, err := s.store.UpdateTask(t.ID, (*tasks.Task).AwaitSummary)
	if err == nil {
		s.sayf("%s was interrupted while its summary was being made; what its plugin returned is kept, and the summary will be started again", called(t))
	} else if !errors.Is(err, tasks.ErrCancelled) {
		s.sayf("%s could not be put back in the queue: %v", called(t), err)
	}
	return err == nil
}

// summarize has the model word a summary of what the plugin returned.
func (s *Server) summarize(ctx context.Context, t *tasks.Task, b *bench) (string, error) {
	ctx, over := s.limitTime(ctx)
	defer over.cancel()
	log, err := s.openLog(t, b)
	if err != nil {
		return "", err
	}
	var recorder agent.Recorder
	if log != nil {
		defer log.Close()
		recorder = log
	}

	req := agent.Summary{
		Instruction: strings.TrimSpace(t.Summarize), Collected: t.Collected.Text, CollectedAt: s.store.Show(t.Collected.At),
		ContextTokens: b.cfg.Model.ContextTokens,
		// What was collected has been through this already. That may have been
		// before a secret was added to the file, and the rest has not.
		Blank: secrets.Open(s.cfg.SecretsPath(), s.cfg.Workspace, s.cfg.HTTP.AllowPrivate).Blank,
	}
	if t.ScheduleID != "" {
		previous, at := s.store.Previous(t.ScheduleID)
		req.Previous, req.PreviousAt = previous, s.store.Show(at)
	}
	text, given, err := agent.Summarize(ctx, s.newModel(b.cfg), req, recorder)
	if given > 0 && given < len(t.Collected.Text) {
		if _, err := s.store.UpdateTask(t.ID, func(t *tasks.Task) error { t.Collected.Given = given; return nil }); err != nil {
			s.sayf("how much of its data the model was given could not be recorded for %s: %v", called(t), err)
		}
	}
	if err = over.explain(ctx, err); err != nil {
		return "", fmt.Errorf("the plugin ran, but no summary could be made of what it returned: %w", err)
	}
	return text, nil
}
