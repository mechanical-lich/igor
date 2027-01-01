package main

import (
	"os"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/tasks"
)

func TestThreadsFromTheCommandLine(t *testing.T) {
	c := newCommand(t)
	raw, _ := os.ReadFile(c.path("igor.json"))
	with := func(threads string) {
		c.write("igor.json", strings.TrimSuffix(string(raw), "}")+`, "threads": `+threads+`}`)
	}
	with(`{"feed": {"plugin": "greet", "events": {"do": "ask"}}}`)
	if _, stderr, code := c.run("", "-tasks"); code != 1 || !strings.Contains(stderr, `threads: "feed": "do": "ask" is planned, but not available yet`) {
		t.Errorf("exit %d, %q", code, stderr)
	}
	with(`{"feed": {"plugin": "greet", "run": "5m", "events": {"do": "notify", "to": "post"}}}`)
	if _, stderr, code := c.run("", "-tasks"); code != 1 || !strings.Contains(stderr, `threads: "feed": there is no "run" in a thread: take it out`) {
		t.Errorf("exit %d, %q", code, stderr)
	}

	with(`{"feed": {"plugin": "greet", "events": {"do": "notify", "to": "post"}}}`)
	if _, stderr, code := c.run("", "-start-thread", "other"); code != 1 || !strings.Contains(stderr, `no thread named "other"; those in it are: feed`) {
		t.Errorf("exit %d, %q", code, stderr)
	}
	if _, stderr, code := c.run("yes\n", "-start-thread", "feed"); code != 1 || !strings.Contains(stderr, "the plugin greet does not exist") || !strings.Contains(stderr, "or take the thread feed out of the config") {
		t.Errorf("exit %d, %q", code, stderr)
	}
	c.write("home/workspace/plugins/greet.bas", greetPlugin)
	if _, stderr, code := c.run("no\n", "-start-thread", "feed"); code != 1 || !strings.Contains(stderr, `return "hello"`) || !strings.Contains(stderr, "not approved, so the thread does not run") {
		t.Errorf("declined: exit %d, %q", code, stderr)
	}
	stdout, _, _ := c.run("", "-tasks")
	if !strings.Contains(stdout, "waits for your approval") || !strings.Contains(stdout, "To look at it and decide: igor -start-thread feed") {
		t.Errorf("-tasks printed:\n%s", stdout)
	}
	stdout, stderr, code := c.run("yes\n", "-start-thread", "feed")
	if code != 0 || !strings.Contains(stdout, "The thread feed runs for as long as igor-server does.") || !strings.Contains(stdout, "there is no plugin named post yet") || !strings.Contains(stdout, "igor-server is NOT running") {
		t.Errorf("exit %d, %q, %q", code, stdout, stderr)
	}
	if stdout, _, _ := c.run("", "-tasks"); !strings.Contains(stdout, "not running, as igor-server is not") {
		t.Errorf("-tasks printed:\n%s", stdout)
	}
	if stdout, _, code := c.run("", "-stop-thread", "feed"); code != 0 || !strings.Contains(stdout, "Stopped the thread feed.") {
		t.Errorf("exit %d, %q", code, stdout)
	}
	if stdout, _, _ := c.run("", "-stop-thread", "feed"); !strings.Contains(stdout, "is stopped already") {
		t.Errorf("printed %q", stdout)
	}
	if stdout, _, code := c.run("", "-task", "feed"); code != 0 || !strings.Contains(stdout, "State:     stopped by you") {
		t.Errorf("exit %d, %q", code, stdout)
	}
	th, _ := tasks.Open(c.path("home/tasks")).Thread("feed")
	if stdout, stderr, code := c.run("", "-unpause", th.Main.ID); code != 0 || !strings.Contains(stdout, "The thread feed is started again.") {
		t.Errorf("exit %d, %q, %q", code, stdout, stderr)
	}
	if _, stderr, code := c.run("", "-cancel", th.Main.ID); code != 1 || !strings.Contains(stderr, "belongs to the thread feed") {
		t.Errorf("exit %d, %q", code, stderr)
	}

	// The model can neither start nor approve it, nor remove it.
	c.write("home/workspace/plugins/greet.bas", greetPlugin+"\n' changed\n")
	c.script(toolCall("resume_schedule", `{"id": "`+th.Main.ID+`"}`), toolCall("cancel_task", `{"id": "`+th.Main.ID+`"}`), text("ok"))
	c.run("", "-p", "x")
	c.mu.Lock()
	last := c.requests[len(c.requests)-1]
	c.mu.Unlock()
	if !strings.Contains(last, "only they can start or approve it") || !strings.Contains(last, "only they can remove that") {
		t.Errorf("the model read %s", last)
	}
	if _, stderr, _ := c.run("no\n", "-start-thread", "feed"); !strings.Contains(stderr, "+ ' changed") {
		t.Errorf("asked %q", stderr)
	}
}
