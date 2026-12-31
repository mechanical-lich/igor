package tui

import (
	"path/filepath"
	"testing"
)

const sourceSettings = plainSettings + `, "sources": {"feed": {"plugin": "watch", "run": "continuous", "events": {"do": "notify", "to": "post"}}}`

func TestSourcesOnTheScreen(t *testing.T) {
	t.Parallel()
	s := startWith(t, sourceSettings, func(s *screen) {
		write(t, filepath.Join(s.home, "workspace/plugins/watch.bas"), "function manifest()\nreturn {\"name\": \"watch\", \"description\": \"Watch.\"}\nendfunction\nfunction run(args)\nreturn 1\nendfunction\n")
		if _, err := s.store.SyncSource(s.app.Config().EventSources[0]); err != nil {
			t.Fatal(err)
		}
	})
	s.shows("1 plugin of a source needs you")
	s.open(viewTasks)
	s.inOrder("source     feed", "waits for your approval", "0 accepted and 0", "r starts a source")
	s.press("r")
	s.shows("Approve this source?")
	s.inOrder("have not approved for this yet", "watch (the script plugins/watch.bas", "Source:     feed")
	s.press("pgdown", "pgdown", "pgdown", "pgdown")
	s.write("yes")
	s.press("enter")
	s.shows("not running, as igor-server is not")
	s.press("x")
	s.shows("Stop this source?")
	s.press("y")
	s.shows("stopped by you")
	s.press("enter")
	s.shows("Runs:      continuously")
	s.press("esc", "tab")
	s.shows("Nothing is scheduled.") // it is no schedule
	s.open(viewInbox)
	s.lacks("feed") // the user knows
}
