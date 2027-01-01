package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/tasks"
)

var twoPlaces = config.Destinations{
	{Name: "ops", Plugin: "post", Description: "The team's channel", Fields: []config.Field{{Name: "channel", Value: "PLACE-1"}, {Name: "silent", Value: true}}},
	{Name: "me", Plugin: "post", Fields: []config.Field{{Name: "user", Value: "PLACE-2"}}},
}

func TestNotifyArgumentWithADestination(t *testing.T) {
	const asks = `Results:    sent to the destination ops (The team's channel), which is channel "PLACE-1", silent true`
	for _, tool := range []string{"schedule_plugin", "schedule_prompt", "start_background_task"} {
		for _, c := range []struct{ def, given, keeps, asks, says, fails string }{
			{given: "ops", keeps: "ops", asks: asks + "\n  Through:    the notification plugin post (plugins/post.bas), with failures", says: "sent to ops through post"},
			{def: "ops", asks: asks + ", your default\n  Through:    the notification plugin post (plugins/post.bas), with", says: "sent to ops through post"},
			{def: "ops", given: "none", keeps: "none", asks: "in the inbox only"},
			{given: "post", keeps: "post", asks: "Results:    sent through the notification plugin post (plugins/post.bas), with", says: "sent through post"},
			{given: "nosuch", fails: `no destination or notification plugin named "nosuch". The notification plugins are: "post". The destinations are: "ops", "me"`},
		} {
			asked := ""
			result, model, store, _ := destinationChat(t, twoPlaces, postPlugin, func(o *TaskOptions) { o.Limits.Notify = c.def; o.Confirm = answer(true, &asked) }, workFor(tool, c.given))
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
				if !strings.Contains(result, c.says) {
					t.Errorf("%+v: %q", c, result)
				}
			} else if !strings.Contains(asked, c.asks) {
				t.Errorf("%s %+v asked:\n%s", tool, c, asked)
			}
			// The model is never told what is in one, in the instructions or in the result.
			for _, m := range model.seen[1] {
				if strings.Contains(m.Content, "PLACE-") {
					t.Errorf("%s %+v: the model was told: %s", tool, c, m.Content)
				}
			}
		}
	}
	lost := config.Destinations{{Name: "ops", Plugin: "gone"}}
	if result, _, store, _ := destinationChat(t, lost, postPlugin, nil, workFor("schedule_prompt", "ops")); !strings.Contains(result, `the destination ops cannot be used: there is no notification plugin named "gone"`) || len(store.Schedules()) != 0 {
		t.Errorf("its plugin is missing: %q", result)
	}
}

func TestSchedulingChecksTheSecretBehindADestination(t *testing.T) {
	asked, question := "", ""
	edit := func(o *TaskOptions) {
		o.Ask = func(_ context.Context, q Question) (Answer, error) { asked = q.Text; return Approve, nil }
		o.Confirm = answer(true, &question)
	}
	_, _, store, _ := destinationChat(t, twoPlaces, hookPlugin, edit, workFor("schedule_plugin", "ops"))
	if _, n := saved(store); n != 1 || !strings.Contains(asked, "hook: My channel") || !strings.Contains(question, "Uses secret: hook (My channel), which may be sent to: chat.example.com") || !strings.Contains(question, `channel "PLACE-1"`) {
		t.Errorf("asked:\n%s\n%s", asked, question)
	}
	result, _, store, _ := destinationChat(t, twoPlaces, hookPlugin, nil, workFor("schedule_plugin", "ops"))
	if _, n := saved(store); n != 0 || !strings.Contains(result, "igor -approve post") {
		t.Errorf("with nobody to ask: %q", result)
	}
}

func TestSchedulingANotifierWithADestination(t *testing.T) {
	schedule := func(args map[string]any) (string, string, int) {
		asked := ""
		args["text"] = "stand up"
		result, _, store, _ := destinationChat(t, twoPlaces, postPlugin, func(o *TaskOptions) { o.Confirm = answer(true, &asked) },
			call("s", "schedule_plugin", map[string]any{"plugin": "post", "args": args, "at": "09:00", "title": "Reminder"}))
		return result, asked, len(store.Schedules())
	}
	if _, asked, n := schedule(map[string]any{"destination": "ops"}); n != 1 || !strings.Contains(asked, `Sends to:   the destination ops (The team's channel), which is channel "PLACE-1", silent true`+"\n") {
		t.Errorf("%d saved, asked:\n%s", n, asked)
	}
	for want, args := range map[string]map[string]any{
		`no destination "nosuch"`: {"destination": "nosuch"},
		`"to" cannot be given`:    {"destination": "ops", "to": map[string]any{"channel": "666"}},
	} {
		if result, asked, n := schedule(args); n != 0 || asked != "" || !strings.Contains(result, want) {
			t.Errorf("%s: %d saved: %q", want, n, result)
		}
	}
}

func TestInstructionsAboutDestinations(t *testing.T) {
	look := func(d config.Destinations, post string) (system, tools string) {
		_, model, _, ag := destinationChat(t, d, post, nil, call("1", "list_tasks", nil))
		raw, _ := json.Marshal(ag.turnTools)
		return model.seen[0][0].Content, string(raw)
	}
	before, toolsBefore := look(nil, postPlugin)
	if strings.Contains(before+toolsBefore, "destination") {
		t.Error("nothing should be said of them if there are none")
	}
	with, tools := look(twoPlaces, postPlugin)
	for _, want := range []string{"notify can also be one of the user's destinations: ops (The team's channel), me.", "gets args destination, its name, and to, a map of its fields"} {
		if !strings.Contains(with, want) {
			t.Errorf("lacks %q", want)
		}
	}
	if strings.Contains(with+tools, "PLACE-") || strings.Count(tools, "The destination or notification plugin to send the outcome to") != 3 || !strings.Contains(tools, "Where to: ops, me") {
		t.Errorf("tools: %s", tools)
	}
	t.Logf("two destinations cost %d characters of instructions and %d of tools", len(with)-len(before), len(tools)-len(toolsBefore))
	without, _ := look(twoPlaces, "")
	if !strings.Contains(without, "To have what scheduled") || !strings.Contains(without, "destinations: ops (The team's channel), me.") {
		t.Error("a missing plugin can still be written for them")
	}
	ag, _ := setup(t, &scriptedModel{}, func(cfg *config.Config) { cfg.Destinations = twoPlaces })
	if got := notifyPrompt(toldOf(ag.plugins, false, false), config.Tasks{}); got != "" {
		t.Errorf("a model that cannot write one has no use for them: %q", got)
	}
}

func TestSetNotifyToADestination(t *testing.T) {
	_, _, store, ag := destinationChat(t, twoPlaces, postPlugin, nil, workFor("schedule_plugin", ""))
	id := store.Schedules()[0].ID
	running := false
	opts := TaskOptions{Store: store, Limits: config.Tasks{Notify: "me"}, ServerRunning: func() bool { return running }}
	said, err := SetNotify(context.Background(), opts, ag.plugins, id, "ops")
	if sch, _ := store.Schedule(id); err != nil || sch.Notify != "ops" || said != "What comes of "+id+" is sent to ops through post from now on." {
		t.Errorf("%q, %v, %q", said, err, sch.Notify)
	}
	running = true
	said, err = SetNotify(context.Background(), opts, ag.plugins, id, "default")
	if sch, _ := store.Schedule(id); err != nil || sch.Notify != "" || !strings.Contains(said, "sent to me through post") || !strings.Contains(said, "restart it") {
		t.Errorf("%q, %v, %q", said, err, sch.Notify)
	}
	if _, err := SetNotify(context.Background(), opts, ag.plugins, id, "nosuch"); err == nil || !strings.Contains(err.Error(), `The destinations are: "ops", "me"`) {
		t.Errorf("got %v", err)
	}
	// The question about resuming shows it as it is now.
	tools := &taskTools{TaskOptions: opts, plugins: ag.plugins}
	sch, _ := store.Schedule(id)
	if text := tools.resumeQuestion(sch, "plugins/shout.bas", false); !strings.Contains(text, `sent to the destination me, which is user "PLACE-2", through the notification plugin post`) {
		t.Errorf("asked:\n%s", text)
	}
}

func TestDestinationWarnings(t *testing.T) {
	cfg := config.Default()
	cfg.Home = t.TempDir()
	cfg.Workspace, cfg.LogDir = filepath.Join(cfg.Home, "workspace"), filepath.Join(cfg.Home, "logs")
	store := tasks.Open(cfg.TaskDir())
	if got := DestinationWarnings(cfg, store); len(got) != 0 {
		t.Errorf("with none: %q", got)
	}
	if _, err := os.Stat(cfg.Workspace); err == nil {
		t.Error("with none, nothing should be looked at")
	}
	cfg.Destinations = append(slices.Clone(twoPlaces), config.Destination{Name: "lost", Plugin: "gone"}, config.Destination{Name: "odd", Plugin: "shout"})
	dir := filepath.Join(cfg.Workspace, "plugins")
	os.MkdirAll(dir, 0o755)
	for name, code := range map[string]string{"post": postPlugin, "shout": shoutPlugin, "me": strings.Replace(postPlugin, `"post"`, `"me"`, 1)} {
		os.WriteFile(filepath.Join(dir, name+".bas"), []byte(code), 0o600)
	}
	got := strings.Join(DestinationWarnings(cfg, store), "\n")
	for _, want := range []string{"plugins/me.bas has the name of the destination me", "the destination lost cannot be used", "the destination odd cannot be used: shout is not"} {
		if !strings.Contains(got, want) {
			t.Errorf("lacks %q:\n%s", want, got)
		}
	}
	if strings.Count(got, "\n") != 2 {
		t.Errorf("too many:\n%s", got)
	}
}
