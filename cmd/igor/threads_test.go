package main

import (
	"os"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/chat"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/tasks"
)

func TestThreadsFromTheCommandLine(t *testing.T) {
	c := newCommand(t)
	raw, _ := os.ReadFile(c.path("igor.json"))
	with := func(threads string) {
		c.write("igor.json", strings.TrimSuffix(string(raw), "}")+`, "threads": `+threads+`}`)
	}
	with(`{"feed": {"plugin": "greet", "events": {"do": "ask"}}}`)
	if _, stderr, code := c.run("", "-tasks"); code != 1 || !strings.Contains(stderr, `threads: "feed": "events": "do": "ask" needs "allow"`) {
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

func TestConversationsFromTheCommandLine(t *testing.T) {
	c := newCommand(t)
	raw, _ := os.ReadFile(c.path("igor.json"))
	c.write("igor.json", strings.TrimSuffix(string(raw), "}")+`, "threads": {"chat": {"plugin": "greet", "events": [{"do": "ask", "role": "igor", "reply": "answer", "allow": {"senders": ["*"], "places": ["a"]}}, {"do": "notify", "to": "x", "allow": {"senders": ["*"]}}, {"do": "notify", "to": "x", "allow": {"senders": ["ann"], "places": ["a"]}}]}}}`)
	_, stderr, _ := c.run("", "-p", "x")
	for _, want := range []string{"in the role igor, but without cancel_task", "write_plugins: no message from outside may use those", "use every plugin there is", "rule 2 of the thread chat allows nobody yet", "rule 3 of the thread chat is never used", "rule 1 of the thread chat answers ANYONE who writes, in the place a", "there is none named answer yet"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("no warning with %q:\n%s", want, stderr)
		}
	}
	if stdout, _, _ := c.run("", "-conversations"); !strings.Contains(stdout, "There are no conversations") {
		t.Errorf("printed %q", stdout)
	}
	of := chat.OpenThread(c.path("home/conversations/chat"), "chat")
	talk := of.New("m")
	talk.Conversation = "k"
	if err := of.Save(talk, []llm.Message{{Role: "system", Content: "S"}, {Role: "user", Content: "[Message from u1, in p]\nhi\x1b[1m"}, {Role: "assistant", Content: "hello"}}); err != nil {
		t.Fatal(err)
	}
	id := "chat/" + talk.ID
	if stdout, _, _ := c.run("", "-conversations"); !strings.Contains(stdout, id) {
		t.Errorf("printed %q", stdout)
	}
	if stdout, _, _ := c.run("", "-chats"); strings.Contains(stdout, talk.ID) {
		t.Errorf("it is among the chats: %q", stdout)
	}
	if stdout, _, _ := c.run("", "-conversation", id); !strings.Contains(stdout, "hi␛[1m\n\nigor: hello") {
		t.Errorf("printed %q", stdout)
	}
	if _, stderr, code := c.run("", "-delete-conversation", "../chats/x"); code != 1 || !strings.Contains(stderr, "is not the id of a conversation") {
		t.Errorf("exit %d, %q", code, stderr)
	}
	if stdout, _, code := c.run("", "-delete-conversation", id); code != 0 || !strings.Contains(stdout, "Deleted the conversation "+id) {
		t.Errorf("exit %d, %q", code, stdout)
	}
	if stdout, _, _ := c.run("", "-conversations"); strings.Contains(stdout, id) {
		t.Errorf("printed %q", stdout)
	}
}
