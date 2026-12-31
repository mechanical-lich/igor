package server

import (
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/review"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// edits keeps scripts from being run while the prompt task in the other lane is
// working on them. The model often writes a plugin, tries it and rewrites it
// several times, so a file that is whole need not be finished. From the first
// time the task writes or deletes a script until the task is over, no run of a
// plugin made of that script starts. The run waits, and the rule that a plugin
// must be the version the user approved then decides about it as usual.
//
// This is kept in memory, and filled in by the sandbox and not by looking at
// files, so nothing in the workspace can fake or undo it. If the server stops,
// the prompt task is over too.
//
// A chat is another program and is not covered. Its changes meet the approval
// rule straight away: the changed plugin does not run, and its schedule is
// paused.
type edits struct {
	mu    sync.Mutex
	by    string          // the prompt task
	paths map[string]bool // what it has changed, as the sandbox names them
	held  map[string]bool // plugin tasks and notifications to leave alone until it is over
}

// add notes that a prompt task is about to change a file, and reports whether
// that is new. It is called before the change, so whoever has read the new text
// finds it here.
func (e *edits) add(task, path string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.paths == nil {
		e.paths = map[string]bool{}
	}
	known := e.paths[path]
	e.by, e.paths[path] = task, true
	return !known
}

// maxWrote is how many scripts are remembered of one task.
const maxWrote = 200

// isScript counts the manifest of a library as well: it is a part of what a plugin
// is made of.
func isScript(path string) bool {
	return strings.HasSuffix(strings.ToLower(path), ".bas") || plugin.IsManifest(path)
}

// writing is called when a prompt task is about to change a file. Scripts also
// go on its record, for other programs to see that it is at work on them.
func (s *Server) writing(id, path string) {
	if !s.edits.add(id, path) || !isScript(path) {
		return
	}
	if _, err := s.store.UpdateTask(id, func(t *tasks.Task) error {
		if len(t.Wrote) >= maxWrote {
			return errSkip
		}
		t.Wrote = append(t.Wrote, tasks.Written{Path: path})
		return nil
	}); err != nil && !errors.Is(err, errSkip) {
		s.sayf("task %s is changing %s, but that could not be recorded: %v", id, path, err)
	}
}

// wrote records what a prompt task has left in the scripts it changed. That is
// how a change is traced to it later, unless somebody changes the file again.
func (s *Server) wrote(id string, sb *sandbox.Sandbox) {
	_, err := s.store.UpdateTask(id, func(t *tasks.Task) error {
		if len(t.Wrote) == 0 {
			return errSkip
		}
		for i := range t.Wrote {
			t.Wrote[i].Sum = review.SumOf(sb, t.Wrote[i].Path)
		}
		return nil
	})
	if err != nil && !errors.Is(err, errSkip) && !errors.Is(err, tasks.ErrNotFound) {
		s.sayf("what task %s changed could not be recorded: %v", id, err)
	}
}

// over is for when the prompt task has ended.
func (e *edits) over() {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.by, e.paths, e.held = "", nil, nil
}

func (e *edits) holds(id string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.held[id]
}

// changing returns why a plugin made of these scripts must not run, and the
// prompt task that is the reason, or "" if nothing is changing them.
func (e *edits) changing(sb *sandbox.Sandbox, scripts []string) (why, by string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, script := range scripts {
		for path := range e.paths {
			if !sb.Same(path, script) {
				continue
			}
			what := "its plugin"
			if strings.HasPrefix(script, plugin.LibDir+"/") {
				what = script + ", which its plugin imports,"
			}
			return fmt.Sprintf("%s was being changed by task %s", what, e.by), e.by
		}
	}
	return "", ""
}

// changingAny is changing for a plugin that is nowhere to be found, which may
// only be so for now: it may be on its way to another file.
func (e *edits) changingAny() (why, by string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	for path := range e.paths {
		if isScript(path) {
			return fmt.Sprintf("its plugin was missing while task %s was changing scripts", e.by), e.by
		}
	}
	return "", ""
}

// hold leaves a plugin task alone until a prompt task is over. It returns false
// if that is already so.
func (e *edits) hold(id, by string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.by != by {
		return false
	}
	if e.held == nil {
		e.held = map[string]bool{}
	}
	e.held[id] = true
	return true
}

// holdBack leaves a task in the queue if its plugin is being changed, and
// reports whether it did.
func (s *Server) holdBack(t *tasks.Task, b *bench) bool {
	why := b.held
	if why == "" {
		return false
	}
	if !s.edits.hold(t.ID, b.heldBy) {
		return true // the prompt task has just ended; the next step looks again
	}
	_, err := s.store.UpdateTask(t.ID, func(t *tasks.Task) error {
		if t.Status != tasks.Queued {
			return errSkip // cancelled a moment ago
		}
		t.Held = why
		return nil
	})
	switch {
	case err == nil:
		s.sayf("%s is held back: %s; it will be looked at again when that task has ended", called(t), why)
	case !errors.Is(err, errSkip) && !errors.Is(err, tasks.ErrNotFound):
		s.sayf("%s is held back: %s; its record could not be updated: %v", called(t), why, err)
	}
	return true
}
