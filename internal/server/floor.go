package server

import (
	"context"
	"sync"
	"time"
)

// Prompts and messages use the same model, so only one of them is at work at a time: it has
// the floor. Somebody waits for the answer to a message, and nobody for a prompt that runs in the
// background. So messages go first, and a prompt that is running stops for them where it
// can: between two requests to the model. Otherwise a message could wait for hours. The
// prompt then goes on where it was.

// floor is who may use the model.
type floor struct {
	mu       sync.Mutex
	taken    bool
	messages bool          // whether any wait or are being answered, as of the latest step
	changed  chan struct{} // closed when any of this changes
}

func newFloor() *floor { return &floor{changed: make(chan struct{})} }

// change does something with the floor held, and wakes those who wait.
func (f *floor) change(do func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	do()
	close(f.changed)
	f.changed = make(chan struct{})
}

// expect says whether there are messages.
func (f *floor) expect(messages bool) {
	f.mu.Lock()
	same := f.messages == messages
	f.mu.Unlock()
	if !same {
		f.change(func() { f.messages = messages })
	}
}

// take waits until the floor is free, and for a prompt also until there are no messages. It
// returns false if ctx is done before that.
func (f *floor) take(ctx context.Context, message bool) bool {
	for {
		f.mu.Lock()
		if ctx.Err() == nil && !f.taken && (message || !f.messages) {
			f.taken = true
			f.mu.Unlock()
			return true
		}
		changed := f.changed
		f.mu.Unlock()
		select {
		case <-changed:
		case <-ctx.Done():
			return false
		}
	}
}

func (f *floor) leave() { f.change(func() { f.taken = false }) }

// expected reports whether there are messages that a prompt should stop for.
func (f *floor) expected() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.messages
}

// turn is the time that one task has the floor.
type turn struct {
	floor *floor
	has   bool
}

func (t *turn) end() {
	if t.has {
		t.has = false
		t.floor.leave()
	}
}

// giveWay lets messages go first, if there are any, and returns once they are answered or
// ctx is done. It reports whether it did.
func (t *turn) giveWay(ctx context.Context, began func()) bool {
	if !t.has || !t.floor.expected() {
		return false
	}
	began()
	t.end()
	t.has = t.floor.take(ctx, false)
	return true
}

// timeLimit is how long a task may use the model. It can be paused.
type timeLimit struct {
	cancel context.CancelFunc
	err    error // what ending it says

	timer *time.Timer
	left  time.Duration
	since time.Time
}

func limited(ctx context.Context, limit time.Duration, err error) (context.Context, *timeLimit) {
	ctx, cancel := context.WithCancelCause(ctx)
	l := &timeLimit{err: err, left: limit, since: time.Now()}
	l.timer = time.AfterFunc(limit, func() { cancel(err) })
	l.cancel = func() {
		l.timer.Stop()
		cancel(nil)
	}
	return ctx, l
}

// pause stops the clock until what it returns is called. Both are for the goroutine that
// does the task.
func (l *timeLimit) pause() (resume func()) {
	if !l.timer.Stop() {
		return func() {}
	}
	l.left -= time.Since(l.since)
	return func() {
		l.since = time.Now()
		l.timer.Reset(max(l.left, 0))
	}
}
