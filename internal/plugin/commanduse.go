package plugin

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/mechanical-lich/igor/internal/sandbox"
)

// Commands lists the commands that the tool names in its code, or in a script it
// imports. It can run no others.
func (t *Tool) Commands() []string { return t.commands }

// CommandsOf finds out which commands a version of a plugin uses, without running
// any of it.
func CommandsOf(v Version) []string {
	if len(v.Scripts) == 0 {
		return nil
	}
	return commandsNamed(v.Scripts[0].Text, v.libraries())
}

// WithCommands adds to a version how the commands it uses are defined now, for the
// record of what the user approved.
func (r *Registry) WithCommands(v Version) Version {
	v.Commands = r.sb.Commands().Approve(CommandsOf(v), r.sb.Secrets().Blank)
	return v
}

func commandsNamed(src string, libs map[string]library) []string {
	if definesOwn(sandbox.CommandFunc, src, libs) {
		return nil
	}
	names := scan(src).commands
	for _, lib := range libs {
		names = append(names, scan(lib.source).commands...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// timeLimit is a context with a time limit that can be stopped for a while: the time
// that the user takes to answer a question is not the plugin's.
type timeLimit struct {
	context.Context
	cancel context.CancelFunc
	done   chan struct{}

	mu     sync.Mutex
	timer  *time.Timer
	left   time.Duration
	since  time.Time // when left was right; zero while stopped
	err    error
	closed bool
}

func startLimit(parent context.Context, limit time.Duration) *timeLimit {
	c := &timeLimit{done: make(chan struct{}), left: limit, since: time.Now()}
	c.Context, c.cancel = context.WithCancel(parent)
	c.timer = time.AfterFunc(limit, func() { c.end(context.DeadlineExceeded) })
	context.AfterFunc(c.Context, func() { c.end(c.Context.Err()) })
	return c
}

func (c *timeLimit) end(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	c.closed, c.err = true, err
	close(c.done)
}

func (c *timeLimit) stop() {
	c.timer.Stop()
	c.cancel()
}

// Done and Err are the context's, with its time limit.
func (c *timeLimit) Done() <-chan struct{} { return c.done }

func (c *timeLimit) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return c.err
	}
	return c.Context.Err()
}

// pause stops the clock until resume is called.
func (c *timeLimit) pause() (resume func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.since.IsZero() || !c.timer.Stop() {
		return func() {}
	}
	c.left -= time.Since(c.since)
	c.since = time.Time{}
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.since = time.Now()
		c.timer.Reset(max(c.left, 0))
	}
}
