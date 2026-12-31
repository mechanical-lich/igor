//go:build unix

package tui

import "testing"

func TestConfirmingACommandOnTheScreen(t *testing.T) {
	t.Parallel()
	restart := call("run_command", map[string]any{"name": "restart"})
	s := startWith(t, plainSettings+`, "commands": {"restart": {"description": "Restarts it.", "run": ["echo", "it is back"], "confirm": true}}`, nil,
		restart, "Not done.", restart, "Done.")
	s.write("restart it")
	s.press("enter")
	s.shows("Run this command?")
	s.inOrder("igor wants to run a command of yours", "restart (Restarts it.)", "echo 'it is back'", "yes + Enter runs it")
	s.press("esc")
	s.idle()
	s.shows("Not done.")
	s.write("again")
	s.press("enter")
	s.shows("Run this command?")
	s.write("yes")
	s.press("enter")
	s.idle()
	s.shows("Done.")
}
