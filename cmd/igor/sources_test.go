package main

import (
	"os"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/tasks"
)

func TestSourcesFromTheCommandLine(t *testing.T) {
	c := newCommand(t)
	raw, _ := os.ReadFile(c.path("igor.json"))
	with := func(sources string) {
		c.write("igor.json", strings.TrimSuffix(string(raw), "}")+`, "sources": `+sources+`}`)
	}
	with(`{"feed": {"plugin": "greet", "run": "continuous", "events": {"do": "ask"}}}`)
	if _, stderr, code := c.run("", "-tasks"); code != 1 || !strings.Contains(stderr, `sources: "feed": "do": "ask" is planned, but not available yet`) {
		t.Errorf("exit %d, %q", code, stderr)
	}
	with(`{"feed": {"plugin": "greet", "run": "now and then", "events": {"do": "notify", "to": "post"}}}`)
	if _, stderr, code := c.run("", "-tasks"); code != 1 || !strings.Contains(stderr, `sources: "feed": "run": "now and then" is neither`) {
		t.Errorf("exit %d, %q", code, stderr)
	}

	with(`{"feed": {"plugin": "greet", "run": "continuous", "events": {"do": "notify", "to": "post"}}}`)
	if _, stderr, code := c.run("", "-start-source", "other"); code != 1 || !strings.Contains(stderr, `no source named "other"; those in it are: feed`) {
		t.Errorf("exit %d, %q", code, stderr)
	}
	if _, stderr, code := c.run("yes\n", "-start-source", "feed"); code != 1 || !strings.Contains(stderr, "the plugin greet does not exist") || !strings.Contains(stderr, "or take the source feed out of the config") {
		t.Errorf("exit %d, %q", code, stderr)
	}
	c.write("home/workspace/plugins/greet.bas", greetPlugin)
	if _, stderr, code := c.run("no\n", "-start-source", "feed"); code != 1 || !strings.Contains(stderr, `return "hello"`) || !strings.Contains(stderr, "not approved, so the source does not run") {
		t.Errorf("declined: exit %d, %q", code, stderr)
	}
	stdout, _, _ := c.run("", "-tasks")
	if !strings.Contains(stdout, "waits for your approval") || !strings.Contains(stdout, "To look at it and decide: igor -start-source feed") {
		t.Errorf("-tasks printed:\n%s", stdout)
	}
	stdout, stderr, code := c.run("yes\n", "-start-source", "feed")
	if code != 0 || !strings.Contains(stdout, "The source feed runs for as long as igor-server does.") || !strings.Contains(stdout, "there is no plugin named post yet") || !strings.Contains(stdout, "igor-server is NOT running") {
		t.Errorf("exit %d, %q, %q", code, stdout, stderr)
	}
	if stdout, _, _ := c.run("", "-tasks"); !strings.Contains(stdout, "not running, as igor-server is not") {
		t.Errorf("-tasks printed:\n%s", stdout)
	}
	if stdout, _, code := c.run("", "-stop-source", "feed"); code != 0 || !strings.Contains(stdout, "Stopped the source feed.") {
		t.Errorf("exit %d, %q", code, stdout)
	}
	if stdout, _, _ := c.run("", "-stop-source", "feed"); !strings.Contains(stdout, "is stopped already") {
		t.Errorf("printed %q", stdout)
	}
	if stdout, _, code := c.run("", "-task", "feed"); code != 0 || !strings.Contains(stdout, "State:     stopped by you") {
		t.Errorf("exit %d, %q", code, stdout)
	}
	src, _ := tasks.Open(c.path("home/tasks")).Source("feed")
	if stdout, stderr, code := c.run("", "-unpause", src.Main.ID); code != 0 || !strings.Contains(stdout, "The source feed is started again.") {
		t.Errorf("exit %d, %q, %q", code, stdout, stderr)
	}
	if _, stderr, code := c.run("", "-cancel", src.Main.ID); code != 1 || !strings.Contains(stderr, "belongs to the source feed") {
		t.Errorf("exit %d, %q", code, stderr)
	}

	// The model can neither start nor approve it, nor remove it.
	c.write("home/workspace/plugins/greet.bas", greetPlugin+"\n' changed\n")
	c.script(toolCall("resume_schedule", `{"id": "`+src.Main.ID+`"}`), toolCall("cancel_task", `{"id": "`+src.Main.ID+`"}`), text("ok"))
	c.run("", "-p", "x")
	c.mu.Lock()
	last := c.requests[len(c.requests)-1]
	c.mu.Unlock()
	if !strings.Contains(last, "only they can start or approve it") || !strings.Contains(last, "only they can remove that") {
		t.Errorf("the model read %s", last)
	}
	if _, stderr, _ := c.run("no\n", "-start-source", "feed"); !strings.Contains(stderr, "+ ' changed") {
		t.Errorf("asked %q", stderr)
	}
}
