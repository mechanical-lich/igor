package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/tasks"
)

const postPlugin = `function manifest()
    return {"name": "post", "description": "Post it.", "notifier": true}
endfunction
function run(args)
    return "sent"
endfunction
`

const hookPlugin = `function manifest()
    return {"name": "post", "description": "Post it.", "notifier": true}
endfunction
function run(args)
    return http_request("POST", "", args["text"], {}, "hook")["status"]
endfunction
`

// notifyChat makes one tool call in a chat whose workspace has the shout plugin and
// this notification plugin, if any.
func notifyChat(t *testing.T, post string, edit func(*TaskOptions), call llm.Message) (result string, model *scriptedModel, store *tasks.Store, ag *Agent) {
	t.Helper()
	return destinationChat(t, nil, post, edit, call)
}

// destinationChat is notifyChat with these destinations in the config.
func destinationChat(t *testing.T, destinations config.Destinations, post string, edit func(*TaskOptions), call llm.Message) (result string, model *scriptedModel, store *tasks.Store, ag *Agent) {
	t.Helper()
	home := t.TempDir()
	os.WriteFile(filepath.Join(home, "secrets.json"), []byte(`{"hook": {"description": "My channel", "value": "https://chat.example.com/hooks/PRIVATE-PRIVATE-PRIVATE", "address": true}}`), 0o600)
	model = &scriptedModel{replies: []llm.Message{call, say("done")}}
	ag, dir := setup(t, model, func(cfg *config.Config) { cfg.Home, cfg.Destinations = home, destinations })
	os.MkdirAll(filepath.Join(dir, "plugins"), 0o755)
	os.WriteFile(filepath.Join(dir, "plugins/shout.bas"), []byte(shoutPlugin), 0o644)
	if post != "" {
		os.WriteFile(filepath.Join(dir, "plugins/post.bas"), []byte(post), 0o644)
	}
	ag.plugins.Reload()
	opts := TaskOptions{
		Store: tasks.Open(filepath.Join(t.TempDir(), "tasks")), Limits: config.Default().Tasks, ServerRunning: func() bool { return true },
		Confirm: func(context.Context, string) (bool, error) { return true, nil },
	}
	if edit != nil {
		edit(&opts)
	}
	GuardSecrets(ag.plugins, opts, "")
	ag.UseTasks(opts)
	if _, err := ag.Send(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	return lastToolResult(model.seen[1]), model, opts.Store, ag
}

// workFor is a call to each of the tools that take notify.
func workFor(tool, notify string) llm.Message {
	args := map[string]any{"title": "Job", "prompt": "think"}
	if tool != "start_background_task" {
		args["every"] = "12h"
	}
	if tool == "schedule_plugin" {
		args["plugin"], args["args"] = "shout", map[string]any{"text": "hi"}
	}
	if notify != "" {
		args["notify"] = notify
	}
	return call("s", tool, args)
}

func saved(store *tasks.Store) (notify string, n int) {
	for _, s := range store.Schedules() {
		notify, n = s.Notify, n+1
	}
	for _, t := range store.Tasks() {
		notify, n = t.Notify, n+1
	}
	return notify, n
}

func TestNotifyArgument(t *testing.T) {
	for _, tool := range []string{"schedule_plugin", "schedule_prompt", "start_background_task"} {
		for _, c := range []struct {
			def, given string
			keeps      string // what is saved
			asks       string // what the question says
			fails      string
		}{
			{given: "post", keeps: "post", asks: "Results:    sent through the notification plugin post (plugins/post.bas), with"},
			{given: "None", keeps: "none"},
			{given: ""},
			{def: "post", keeps: "", asks: "post (plugins/post.bas), your default"},
			{def: "post", given: "none", keeps: "none", asks: "in the inbox only"},
			{given: "nosuch", fails: `no notification plugin named "nosuch". The ones there are: "post"`},
			{given: "shout", fails: `shout is not a notification plugin`},
			{def: "gone", fails: `the user's config has "notify": "gone"`},
		} {
			asked := ""
			result, _, store, _ := notifyChat(t, postPlugin, func(o *TaskOptions) { o.Limits.Notify = c.def; o.Confirm = answer(true, &asked) }, workFor(tool, c.given))
			notify, n := saved(store)
			if c.fails != "" {
				if n != 0 || !strings.Contains(result, c.fails) || asked != "" {
					t.Errorf("%s %+v: %d saved, %q", tool, c, n, result)
				}
				continue
			}
			if n != 1 || notify != c.keeps {
				t.Errorf("%s %+v: %d saved with %q: %s", tool, c, n, notify, result)
			}
			if tool == "start_background_task" {
				if strings.Contains(result, "sent through post") != (c.given == "post" || c.def == "post" && c.given == "") {
					t.Errorf("%+v: %q", c, result)
				}
			} else if !strings.Contains(asked, c.asks) || c.asks == "" && strings.Contains(asked, "Results:") {
				t.Errorf("%s %+v asked:\n%s", tool, c, asked)
			}
		}
	}
	if result, _, _, _ := notifyChat(t, "", nil, workFor("schedule_plugin", "post")); !strings.Contains(result, "and there are no others") {
		t.Errorf("with none: %q", result)
	}
}

func TestSchedulingANotifierSendsOnce(t *testing.T) {
	_, _, store, _ := notifyChat(t, postPlugin, func(o *TaskOptions) { o.Limits.Notify = "post" },
		call("s", "schedule_plugin", map[string]any{"plugin": "post", "args": map[string]any{"text": "stand up"}, "at": "09:00", "title": "Reminder"}))
	if notify, n := saved(store); n != 1 || notify != "none" {
		t.Errorf("%d saved with %q", n, notify)
	}
}

func TestSchedulingChecksTheNotifiersSecret(t *testing.T) {
	for _, tool := range []string{"schedule_plugin", "schedule_prompt", "start_background_task"} {
		asked, question := "", ""
		ask := func(a Answer) func(context.Context, Question) (Answer, error) {
			return func(_ context.Context, q Question) (Answer, error) { asked = q.Text; return a, nil }
		}
		result, _, store, _ := notifyChat(t, hookPlugin, func(o *TaskOptions) { o.Ask = ask(Approve); o.Confirm = answer(true, &question) }, workFor(tool, "post"))
		if _, n := saved(store); n != 1 || !strings.Contains(asked, "hook: My channel\n    may be sent to: chat.example.com\n") || strings.Contains(asked+question+result, "PRIVATE") {
			t.Errorf("%s: %q, asked:\n%s", tool, result, asked)
		}
		if tool != "start_background_task" && !strings.Contains(question, "Uses secret: hook (My channel), which may be sent to: chat.example.com") {
			t.Errorf("%s: the question lacks the secret:\n%s", tool, question)
		}
		result, _, store, _ = notifyChat(t, hookPlugin, func(o *TaskOptions) { o.Ask = ask(Refuse) }, workFor(tool, "post"))
		if _, n := saved(store); n != 0 || !strings.Contains(result, "did not approve") {
			t.Errorf("%s refused: %q", tool, result)
		}
		result, _, store, _ = notifyChat(t, hookPlugin, nil, workFor(tool, "post"))
		if _, n := saved(store); n != 0 || !strings.Contains(result, "igor -approve post") {
			t.Errorf("%s with nobody to ask: %q", tool, result)
		}
	}
}

func TestInstructionsAboutNotifications(t *testing.T) {
	look := func(post, def string) (system, tools string) {
		_, model, _, ag := notifyChat(t, post, func(o *TaskOptions) { o.Limits.Notify = def }, call("1", "list_tasks", nil))
		raw, _ := json.Marshal(ag.turnTools)
		return model.seen[0][0].Content, string(raw)
	}
	without, tools := look("", "")
	sentence := ""
	for _, line := range strings.Split(without, "\n") {
		if strings.Contains(line, "notification") {
			sentence += line
		}
	}
	if strings.Count(sentence, ". ") != 0 || !strings.HasPrefix(sentence, "To have what scheduled") || strings.Contains(tools, "notif") {
		t.Errorf("with none there should be one sentence and no more: %q", sentence)
	}
	t.Logf("with none: %d characters", len(sentence))
	with, tools := look(postPlugin, "")
	if strings.Count(tools, `"notify":{`) != 3 || strings.Contains(with, "Without notify") {
		t.Errorf("tools: %s", tools)
	}
	for _, want := range []string{"There are: post.", `"notifier": true`, "title, text, status"} {
		if !strings.Contains(with, want) {
			t.Errorf("lacks %q", want)
		}
	}
	if with, tools = look(postPlugin, "post"); !strings.Contains(with, "Without notify, post is used.") || !strings.Contains(tools, "the user's default, post") {
		t.Error("the default is not mentioned")
	}
}

func TestInstructionsForAModelThatCannotWrite(t *testing.T) {
	ag, _ := setup(t, &scriptedModel{}, nil)
	if got := notifyPrompt(toldOf(ag.plugins, false, false), config.Tasks{}); got != "" {
		t.Errorf("got %q", got)
	}
}

func TestWritingANotifierSaysHowToUseIt(t *testing.T) {
	result, _, _, _ := notifyChat(t, "", nil, call("1", "write_file", map[string]any{"path": "plugins/post.bas", "content": postPlugin}))
	if !strings.Contains(result, "- post (arguments: text, title). It is a notification plugin: ") {
		t.Errorf("got %q", result)
	}
}

func TestSetNotify(t *testing.T) {
	_, _, store, ag := notifyChat(t, postPlugin, nil, workFor("schedule_plugin", ""))
	opts := TaskOptions{Store: store, Limits: config.Tasks{Notify: "post"}}
	id := store.Schedules()[0].ID
	run, _ := store.Enqueue(store.Schedules()[0].Work, id)
	set := func(id, name string) (string, error) {
		return SetNotify(context.Background(), opts, ag.plugins, id, name)
	}
	for _, c := range []struct{ name, keeps, says string }{
		{"post", "post", "sent through post"}, {"none", "none", "not sent anywhere"}, {"default", "", "sent through post"},
	} {
		said, err := set(id, c.name)
		sch, _ := store.Schedule(id)
		task, _ := store.Task(run.ID)
		if err != nil || !strings.Contains(said, c.says) || sch.Notify != c.keeps || task.Notify != c.keeps {
			t.Errorf("%s: %q, %v, %q, %q", c.name, said, err, sch.Notify, task.Notify)
		}
	}
	if _, err := set(id, "shout"); err == nil || !strings.Contains(err.Error(), "nothing was changed: shout is not") {
		t.Errorf("got %v", err)
	}
	if _, err := set(run.ID, "none"); err == nil || !strings.Contains(err.Error(), "a run of schedule "+id) {
		t.Errorf("got %v", err)
	}
	one, _ := store.Enqueue(tasks.Work{Kind: tasks.KindPrompt, Prompt: "x"}, "")
	if _, err := set(one.ID, "none"); err != nil {
		t.Error(err)
	}
	store.Cancel(one.ID)
	if _, err := set(one.ID, "post"); err == nil || !strings.Contains(err.Error(), "already finished") {
		t.Errorf("got %v", err)
	}
	if _, err := set("s-20200101-000000-abcd", "post"); err == nil {
		t.Error("there is no such schedule")
	}
}

func TestInstructionsAboutAddressSecrets(t *testing.T) {
	if got := instructions(t, `{"token": {"value": "token-value"}}`, config.PluginsFull, true); strings.Contains(got, "whole address") {
		t.Error("that form is only for such a secret")
	}
	got := instructions(t, `{"hook": {"value": "https://chat.example.com/hooks/PRIVATE", "address": true}}`, config.PluginsFull, true)
	for _, want := range []string{"- hook. May be sent to: chat.example.com. A whole address\n", `{"Content-Type": "application/json"}, "hook")`} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q", want)
		}
	}
	if strings.Contains(got, "PRIVATE") || strings.Contains(got, "Bearer") {
		t.Error("too much")
	}
}

func TestInstructionsAboutProgress(t *testing.T) {
	ag, dir := setup(t, &scriptedModel{}, nil)
	without := systemPrompt(toldOf(ag.plugins, false, true))
	os.MkdirAll(filepath.Join(dir, "plugins"), 0o755)
	os.WriteFile(filepath.Join(dir, "plugins/post.bas"), []byte(postPlugin), 0o644)
	ag.plugins.Reload()
	with := systemPrompt(toldOf(ag.plugins, false, true))
	if strings.Contains(without, "notify(") || !strings.Contains(with, "\n- Progress: notify(text)") || len(with)-len(without) != len(promptNotify) {
		t.Error("it should be there only with a notification plugin")
	}
	if strings.Contains(systemPrompt(toldOf(ag.plugins, false, false)), "notify(") {
		t.Error("a model that writes no plugins has no use for it")
	}
	t.Logf("%d characters", len(promptNotify))
}

func TestInstructionsAboutThreads(t *testing.T) {
	ag, _ := setup(t, &scriptedModel{}, nil)
	without := systemPrompt(toldOf(ag.plugins, false, true))
	if strings.Contains(without, "emit(") || strings.Contains(without, "wait(") || strings.Contains(without, "ws_") {
		t.Error("without threads nothing should be said of them")
	}
	cfg := config.Default()
	if err := json.Unmarshal([]byte(`{"feed": {"plugin": "p", "events": {"do": "notify", "to": "x"}}}`), &cfg.Threads); err != nil {
		t.Fatal(err)
	}
	with, err := plugin.Open(ag.plugins.Sandbox(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := systemPrompt(toldOf(with, false, true)); strings.Replace(got, promptThreads, "", 1) != without || !strings.Contains(got, promptThreads) {
		t.Error("only that part should be added")
	}
	if systemPrompt(toldOf(with, false, false)) != systemPrompt(toldOf(ag.plugins, false, false)) {
		t.Error("a model that writes no plugins has no use for it")
	}
	t.Logf("%d characters", len(promptThreads))
}
