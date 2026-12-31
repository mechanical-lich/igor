//go:build unix

package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/tasks"
)

func define(t *testing.T, a *App, text string) {
	t.Helper()
	a.cfg.CommandsGiven = nil
	if err := json.Unmarshal([]byte(text), &a.cfg.CommandsGiven); err != nil {
		t.Fatal(err)
	}
	if err := a.cfg.OpenCommands(); err != nil {
		t.Fatal(err)
	}
}

func runCommand(name string, params map[string]any) any {
	return call("run_command", map[string]any{"name": name, "params": params})
}

func TestConfirmingACommandInAChat(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	restart := runCommand("restart", map[string]any{"unit": "web 1"})
	a := newApp(t, restart, say("1"), restart, say("2"), call("run_plugin", map[string]any{"name": "greet"}), say("3"), restart, say("4"))
	define(t, a, `{"restart": {"description": "Restarts a service.", "confirm": true, "run": ["sh", "-c", "echo x >> `+ran+`; echo restarted $1", "sh", "{unit}"],
		"params": {"unit": {"description": "Which.", "choices": ["web 1"]}}}}`)
	u := &user{}
	a.SetApprover(u)
	writePlugin(t, a, "function manifest()\nreturn {\"name\": \"greet\", \"description\": \"G.\"}\nendfunction\nfunction run(args)\nreturn command(\"restart\", {\"unit\": \"web 1\"})\nendfunction\n")
	s := newChat(t, a)

	u.next(Refuse)
	events, _ := run(t, s, "one")
	if !strings.Contains(events[1], "the user was asked and did not approve it") || len(u.asked) != 1 {
		t.Errorf("refused: %q", events)
	}
	for _, want := range []string{"igor wants to run a command of yours", "restart (Restarts a service.)", "/sh -c 'echo x >> ", " sh 'web 1'\n"} {
		if !strings.Contains(u.asked[0], want) {
			t.Errorf("the question lacks %q:\n%s", want, u.asked[0])
		}
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("it was run all the same")
	}

	u.next(Approve)
	if events, _ = run(t, s, "two"); !strings.HasSuffix(events[1], "restarted web 1\n") || len(u.asked) != 1 {
		t.Errorf("approved: %q", events)
	}
	// Each time, and also in a plugin.
	u.next(Approve)
	if events, _ = run(t, s, "three"); !strings.HasSuffix(events[1], "restarted web 1\n") || len(u.asked) != 1 || !strings.Contains(u.asked[0], "The plugin greet wants to run") {
		t.Errorf("in a plugin: %q, asked %q", events, u.asked)
	}
	a.approver = nil // as with -p
	if events, _ = run(t, s, "four"); !strings.Contains(events[1], "nobody here to ask") {
		t.Errorf("nobody: %q", events)
	}
	if data, _ := os.ReadFile(ran); string(data) != "x\nx\n" {
		t.Errorf("it was run %q", data)
	}
}

const reportPlugin = "function manifest()\nreturn {\"name\": \"greet\", \"description\": \"G.\"}\nendfunction\nfunction run(args)\nreturn command(\"disk\")\nendfunction\n"

func TestResumingAfterACommandWasChanged(t *testing.T) {
	a := newApp(t, call("schedule_plugin", map[string]any{"plugin": "greet", "every": "12h", "title": "Disk"}), say("1"))
	define(t, a, `{"disk": {"description": "D.", "run": ["echo", "one"]}}`)
	u := &user{yes: true}
	a.SetApprover(u)
	writePlugin(t, a, reportPlugin)
	run(t, newChat(t, a), "one")
	all := a.tasks.Schedules()
	if len(all) != 1 || len(all[0].Commands) != 1 {
		t.Fatalf("schedules: %+v", all)
	}
	id := all[0].ID
	resume := func() (string, error) { return a.ResumeSchedule(context.Background(), id) }
	if _, err := resume(); err == nil || !strings.Contains(err.Error(), "nothing to resume") {
		t.Errorf("unchanged: %v", err)
	}
	if text, _ := a.TaskDetails(id); !strings.Contains(text, "Commands:  disk") || strings.Contains(text, "different") {
		t.Errorf("details:\n%s", text)
	}

	define(t, a, `{"disk": {"description": "D.", "run": ["echo", "two"]}}`)
	a.tasks.UpdateSchedule(id, func(s *tasks.Schedule) error { s.Paused = true; return nil })
	const difference = "What is different about the commands it uses:\n  disk was changed\n  - run: echo one\n  + run: echo two"
	if text, _ := a.TaskDetails(id); !strings.Contains(text, difference) {
		t.Errorf("details:\n%s", text)
	}
	u.next()
	u.yes = false
	if _, err := resume(); !errors.Is(err, ErrDeclined) || !a.tasks.Schedules()[0].Paused {
		t.Errorf("declined: %v", err)
	}
	if len(u.asked) != 1 || !strings.Contains(u.asked[0], difference) || !strings.Contains(u.asked[0], "a command that it uses is not defined as it was then") || !strings.Contains(u.asked[0], "which runs: echo two") {
		t.Errorf("asked %q", u.asked)
	}
	u.yes = true
	if _, err := resume(); err != nil {
		t.Error(err)
	}
	if sch := a.tasks.Schedules()[0]; sch.Paused || !strings.Contains(strings.Join(sch.Commands[0].About, "\n"), "echo two") {
		t.Errorf("resumed: %+v", sch)
	}

	// Both changed: one question about both. The version from before can be put
	// back, with its command as that is now.
	writePlugin(t, a, reportPlugin+"' changed\n")
	define(t, a, `{"disk": {"description": "D.", "run": ["echo", "three"]}}`)
	u.next(Restore, Approve)
	if _, err := resume(); err != nil || len(u.asked) != 2 {
		t.Fatalf("%v, asked %q", err, u.asked)
	}
	for i, want := range []string{"+ ' changed", "igor will put back"} {
		if !strings.Contains(u.asked[i], want) || !strings.Contains(u.asked[i], "+ run: echo three") {
			t.Errorf("question %d lacks something:\n%s", i, u.asked[i])
		}
	}
	if sch := a.tasks.Schedules()[0]; !strings.Contains(strings.Join(sch.Commands[0].About, "\n"), "echo three") {
		t.Errorf("restored: %+v", sch)
	}

	// There is nothing to say yes to here.
	for text, want := range map[string]string{
		`{}`: "which is not in the config",
		`{"disk": {"description": "D.", "run": ["echo", "three"], "confirm": true}}`: `has "confirm" in the config`,
	} {
		define(t, a, text)
		u.next()
		if _, err := resume(); err == nil || !strings.Contains(err.Error(), want) || len(u.asked) != 0 {
			t.Errorf("%s: %v, asked %q", text, err, u.asked)
		}
	}
}

func TestCommandsAreCheckedAtStart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "igor.json")
	put := func(text string) { os.WriteFile(path, []byte(`{"home": "home", `+text+`}`), 0o600) }
	put(`"commands": {"x": {"description": "X.", "run": ["no-such-program-x"]}}`)
	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), `the command "x" has the program "no-such-program-x"`) {
		t.Errorf("got %v", err)
	}
	put(`"disabled_tools": ["run_command"], "commands": {"x": {"description": "X.", "run": ["echo", "{p}"], "params": {"p": {"description": "P.", "pattern": ".*"}}}}`)
	a, err := Open(path)
	if err != nil || len(a.Warnings()) != 1 || !strings.Contains(a.Warnings()[0], "mean something to a shell") {
		t.Fatalf("%v", err)
	}
	// Turned off for the model, and still there for plugins.
	a.SetModel(&scriptedModel{})
	s := newChat(t, a)
	if text := s.agent.Messages()[0].Content; strings.Contains(text, config.RunCommandTool) || !strings.Contains(text, `In a plugin, use command("x")`) {
		t.Errorf("instructions:\n%s", text)
	}
	if v := (plugin.Version{Scripts: []plugin.Script{{Path: "plugins/a.bas", Text: `command("x")`}}}); len(plugin.CommandsOf(v)) != 1 {
		t.Error("the plugin does not use it")
	}
}

func TestASingleRunShowsWhichCommandWasChanged(t *testing.T) {
	a := newApp(t, call("schedule_plugin", map[string]any{"plugin": "greet", "once": "in 10 minutes", "title": "Disk"}), say("1"))
	define(t, a, `{"disk": {"description": "D.", "run": ["echo", "one"]}}`)
	a.SetApprover(&user{yes: true})
	writePlugin(t, a, reportPlugin)
	run(t, newChat(t, a), "one")
	all := a.tasks.Tasks()
	if len(all) != 1 {
		t.Fatalf("tasks: %+v", all)
	}
	define(t, a, `{"disk": {"description": "D.", "run": ["echo", "two"]}}`)
	for _, status := range []tasks.Status{tasks.Queued, tasks.Failed} {
		a.tasks.UpdateTask(all[0].ID, func(t *tasks.Task) error { t.Status = status; return nil })
		if text, _ := a.TaskDetails(all[0].ID); !strings.Contains(text, "  - run: echo one\n  + run: echo two") {
			t.Errorf("%s:\n%s", status, text)
		}
	}
}
