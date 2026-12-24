package tasks

import (
	"os"
	"path/filepath"
	"time"
)

// activityBeat is how often a chat renews its mark during a turn. A turn can
// take many minutes, and a mark made only at its start would look old by then.
const activityBeat = 500 * time.Millisecond

func (s *Store) activityPath() string { return filepath.Join(s.dir, ".chat-active") }

// markChat records that a chat is in use now, as the time on an empty file.
func (s *Store) markChat() error {
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return err
	}
	file, err := os.OpenFile(s.activityPath(), os.O_WRONLY|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	file.Close()
	now := s.now()
	return os.Chtimes(s.activityPath(), now, now)
}

// ChatTurn marks a chat as in use until the returned function is called. The
// mark goes stale by itself if igor crashes. Failing to make it is not worth
// interrupting the chat for: the worst outcome is a slower reply.
func (s *Store) ChatTurn() (done func()) {
	s.markChat()
	stop, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(activityBeat)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				s.markChat()
			case <-stop:
				s.markChat()
				return
			}
		}
	}()
	return func() { close(stop); <-stopped }
}

// ChatUsedWithin reports whether any chat was in use during the last d.
func (s *Store) ChatUsedWithin(d time.Duration) bool {
	info, err := os.Stat(s.activityPath())
	if err != nil {
		return false
	}
	ago := s.now().Sub(info.ModTime())
	// A mark well in the future means the clock was put back. Believing it
	// could hold tasks up for as long as the clock was wrong.
	return ago < d && ago > -time.Minute
}
