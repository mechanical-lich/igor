package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/mechanical-lich/igor/internal/tasks"
)

func TestNotifyFromTheCommandLine(t *testing.T) {
	var mu sync.Mutex
	var posted []string
	status := 204
	sent := func() []string { mu.Lock(); defer mu.Unlock(); return slices.Clone(posted) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		posted = append(posted, r.URL.Path+" "+string(body))
		w.WriteHeader(status)
	}))
	defer srv.Close()
	c := newCommand(t)
	raw, _ := os.ReadFile(c.path("igor.json"))
	c.write("igor.json", strings.TrimSuffix(string(raw), "}")+`, "http": {"allow_private": true}, "destinations": {"ops": {"plugin": "post", "channel": "123"}, "me": {"plugin": "post", "user": "987"}, "lost": {"plugin": "gone"}}}`)
	c.write("home/secrets.json", `{"hook": {"description": "My channel", "value": "`+srv.URL+`/hooks/PRIVATE-PRIVATE-PRIVATE", "address": true}}`)
	c.write("home/workspace/plugins/greet.bas", greetPlugin)
	c.write("home/workspace/plugins/post.bas", `function manifest()
    return {"name": "post", "description": "Post it.", "notifier": true}
endfunction
function run(args)
    let r = http_request("POST", "", args["status"] + ": " + args["text"] + json_stringify(get(args, "to", "")), {}, "hook")
    if r["status"] > 299 then error("answered " + str(r["status"]))
    return "ok"
endfunction
`)
	_, stderr, code := c.run("no\n", "-notify-test", "post")
	if code != 1 || !strings.Contains(stderr, "My channel") || !strings.Contains(stderr, "not approved, so nothing was sent") || len(sent()) != 0 {
		t.Errorf("declined: exit %d, %q, sent %q", code, stderr, sent())
	}
	stdout, stderr, code := c.run("yes\n", "-notify-test", "post")
	got := sent()
	if code != 0 || !strings.Contains(stdout, "post ran without an error") || !strings.Contains(stdout, "It answered: ok") || strings.Contains(stdout+stderr, "PRIVATE") ||
		len(got) != 1 || !strings.HasPrefix(got[0], "/hooks/PRIVATE-PRIVATE-PRIVATE message: If you can read this") {
		t.Errorf("exit %d, %q, %q, sent %q", code, stdout, stderr, got)
	}
	mu.Lock()
	status = 404
	mu.Unlock()
	if _, stderr, code := c.run("", "-notify-test", "post"); code != 1 || !strings.Contains(stderr, "could not be sent: ") || !strings.Contains(stderr, "answered 404") {
		t.Errorf("exit %d, %q", code, stderr)
	}
	if _, stderr, code := c.run("", "-notify-test", "greet"); code != 1 || !strings.Contains(stderr, `greet is not a notification plugin`) || !strings.Contains(stderr, `"post"`) {
		t.Errorf("exit %d, %q", code, stderr)
	}

	task, _ := tasks.Open(c.path("home/tasks")).Enqueue(tasks.Work{Kind: tasks.KindPrompt, Prompt: "x"}, "")
	if stdout, stderr, code := c.run("", "-task", task.ID, "-set-notify", "post"); code != 0 || !strings.Contains(stdout, "is sent through post") {
		t.Errorf("exit %d, %q, %q", code, stdout, stderr)
	}
	if stdout, _, _ := c.run("", "-task", task.ID); !strings.Contains(stdout, "Notify:    post") {
		t.Errorf("-task printed:\n%s", stdout)
	}
	if stdout, stderr, code := c.run("", "-task", task.ID, "-set-notify", "me"); code != 0 || !strings.Contains(stdout, "is sent to me through post") {
		t.Errorf("exit %d, %q, %q", code, stdout, stderr)
	}
	mu.Lock()
	status, posted = 204, nil
	mu.Unlock()
	for _, name := range []string{"ops", "me"} {
		if stdout, stderr, code := c.run("", "-notify-test", name); code != 0 || !strings.Contains(stdout, "post sent a message to "+name+" without an error") {
			t.Errorf("exit %d, %q, %q", code, stdout, stderr)
		}
	}
	if got := sent(); len(got) != 2 || !strings.HasSuffix(got[0], `notifications to ops work.{"channel":"123"}`) || !strings.HasSuffix(got[1], `notifications to me work.{"user":"987"}`) {
		t.Errorf("sent %q", got)
	}
	for name, want := range map[string]string{"nosuch": `The destinations are: "ops", "me", "lost"`, "lost": "the destination lost cannot be used"} {
		if _, stderr, code := c.run("", "-notify-test", name); code != 1 || !strings.Contains(stderr, want) {
			t.Errorf("exit %d, %q", code, stderr)
		}
	}
	if _, stderr, code := c.run("", "-set-notify", "post"); code != 1 || !strings.Contains(stderr, "needs -task") {
		t.Errorf("exit %d, %q", code, stderr)
	}
}

func TestTimeLimitFromTheCommandLine(t *testing.T) {
	c := newCommand(t)
	store := tasks.Open(c.path("home/tasks"))
	task, _ := store.Enqueue(tasks.Work{Kind: tasks.KindPlugin, Plugin: "x"}, "")
	if stdout, stderr, code := c.run("", "-task", task.ID, "-set-time-limit", "1h"); code != 0 || !strings.Contains(stdout, "is stopped after 1h from now on") {
		t.Errorf("exit %d, %q, %q", code, stdout, stderr)
	}
	if now, _ := store.Task(task.ID); now.TimeLimit != "1h" {
		t.Errorf("saved %q", now.TimeLimit)
	}
	for want, args := range map[string][]string{
		"over the longest one allowed": {"-task", task.ID, "-set-time-limit", "5h"}, "needs -task": {"-set-time-limit", "1h"}, "one at a time": {"-task", task.ID, "-set-time-limit", "1h", "-set-notify", "none"},
	} {
		if _, stderr, code := c.run("", args...); code != 1 || !strings.Contains(stderr, want) {
			t.Errorf("%v: exit %d, %q", args, code, stderr)
		}
	}
}
