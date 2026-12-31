package server

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/tasks"
)

func places() config.Destinations {
	return config.Destinations{
		{Name: "ops", Plugin: "post", Fields: []config.Field{{Name: "channel", Value: "123"}, {Name: "thread", Value: json.Number("1234567890123456789")}}},
		{Name: "me", Plugin: "post", Fields: []config.Field{{Name: "user", Value: "987"}}},
	}
}

// sentTo lists what arrived as status and destination, and checks that the fields are
// those of that destination and nothing else was changed. The long number is exact in the
// request; it is this test that reads it as a float.
func sentTo(t *testing.T, srv *service) string {
	t.Helper()
	fields := map[string]string{"ops": `{"channel":"123","thread":1234567890123456800}`, "me": `{"user":"987"}`}
	var out []string
	for _, m := range srv.all() {
		name, _ := m["destination"].(string)
		to, _ := json.Marshal(m["to"])
		if name == "" {
			if _, there := m["to"]; there || len(m) != len(plugin.NoticeArgs) {
				t.Errorf("without a destination: %v", m)
			}
			name = "-"
		} else if string(to) != fields[name] || len(m) != len(plugin.NoticeArgs)+2 {
			t.Errorf("%s got %s: %v", name, to, m)
		}
		out = append(out, m["status"].(string)+" "+name)
	}
	return strings.Join(out, ", ")
}

func TestEveryKindOfNotificationToADestination(t *testing.T) {
	r, srv := notifyRig(t, func(cfg *config.Config) {
		cfg.Destinations, cfg.Tasks.Notify, cfg.Tasks.MaxFailures = places(), "me", 1
	})
	r.write("plugins/backup.bas", backup)
	r.write("plugins/bad.bas", source("bad", `notify("trying")
error("oh")`))
	work := pluginWork("backup", `{}`)
	work.Notify = "ops"
	one := r.enqueue(work)
	r.settle()
	if got := sentTo(t, srv); got != "progress ops, progress ops, done ops" {
		t.Errorf("sent %s", got)
	}
	task := r.task(one)
	if n, p := task.Notification, task.Progress; n.To != "ops" || n.Plugin != "post" || n.State != tasks.NotifySent || *p != (tasks.Progress{Sent: 2, Destination: "ops"}) {
		t.Errorf("record: %+v, %+v", n, p)
	}
	if text := r.details(one); !strings.Contains(text, "Notified:  sent to ops through post on ") || !strings.Contains(text, "Messages:  2 sent (the latest to ops)\n") || strings.Contains(text, "123") {
		t.Errorf("details:\n%s", text)
	}
	if said := strings.Join(r.events, "\n"); !strings.Contains(said, "a message was sent to ops through post") || !strings.Contains(said, "its notification was sent to ops through post") {
		t.Errorf("said:\n%s", said)
	}

	// The default, for a job that fails and is paused.
	srv.got = nil
	id := r.schedule("bad", `{}`, "1h")
	r.advance(time.Hour)
	if got := sentTo(t, srv); got != "progress me, failed me, paused me" {
		t.Errorf("sent %s", got)
	}
	if n := r.sched(id).Notification; n.To != "me" || n.Plugin != "post" {
		t.Errorf("record: %+v", n)
	}

	// And the plugin itself, as ever.
	srv.got = nil
	work.Notify = "post"
	plain := r.enqueue(work)
	r.settle()
	if got := sentTo(t, srv); got != "progress -, progress -, done -" {
		t.Errorf("sent %s", got)
	}
	data, _ := os.ReadFile(filepath.Join(r.cfg.TaskDir(), "queue", plain+".json"))
	if n := r.task(plain).Notification; n.Plugin != "" || !strings.Contains(r.details(plain), "sent through post on ") || strings.Contains(string(data), "destination") {
		t.Errorf("record: %+v\n%s", n, data)
	}
}

func TestADestinationThatIsRemovedOrChanged(t *testing.T) {
	r, srv := notifyRig(t, func(cfg *config.Config) { cfg.Destinations, cfg.Tasks.Notify = places(), "" })
	r.write("plugins/tick.bas", tick)
	id := r.schedule("tick", `{}`, "1h")
	r.store.SetNotify(id, "ops")
	r.advance(time.Hour)

	// Its fields and its plugin are changed, and igor-server is started again.
	other := newService(t)
	r.write("plugins/other.bas", notifier("other", other.URL))
	r.cfg.Destinations = config.Destinations{{Name: "ops", Plugin: "other", Fields: []config.Field{{Name: "room", Value: "7"}}}}
	r = r.again()
	r.advance(time.Hour)
	if got := other.all(); len(srv.all()) != 1 || len(got) != 1 || got[0]["to"].(map[string]any)["room"] != "7" || r.sched(id).Paused {
		t.Fatalf("sent %v and %v", srv.all(), got)
	}
	if n := r.last(id).Notification; n.To != "ops" || n.Plugin != "other" {
		t.Errorf("record: %+v", n)
	}

	// It is gone, with others left and with none.
	for _, left := range []config.Destinations{places()[1:], nil} {
		r.cfg.Destinations = left
		r.write("plugins/backup.bas", backup)
		r = r.again()
		r.advance(time.Hour)
		work := pluginWork("backup", `{}`)
		work.Notify = "ops"
		task := r.enqueue(work)
		r.settle()
		last := r.last(id)
		if last.Status != tasks.Done || last.Error != "" || r.sched(id).Failures != 0 || r.sched(id).Paused || len(other.all()) != 1 || len(srv.all()) != 1 {
			t.Errorf("the run should not be affected: %+v", last)
		}
		for _, text := range []string{last.Notification.Error, r.task(task).Progress.Error, r.inbox()} {
			if left != nil && strings.Contains(text, "there are no") { // only that one was looked for
				t.Errorf("claims to know all plugins: %s", text)
			}
			if !strings.Contains(text, `notification plugin named "ops"`) || !strings.Contains(text, "If ops was a destination, it is not in the config as igor-server read it when it started") || !strings.Contains(text, "restart igor-server") {
				t.Errorf("does not say what is missing: %s", text)
			}
		}
		if n := last.Notification; n.State != tasks.NotifyFailed || r.task(task).Result != "false false" {
			t.Errorf("%+v, %q", n, r.task(task).Result)
		}
	}
}

func TestADestinationThatCannotBeUsed(t *testing.T) {
	r, srv := notifyRig(t, func(cfg *config.Config) { cfg.Destinations, cfg.Tasks.Notify = places(), "ops" })
	r.write("plugins/tick.bas", tick)
	srv.status = 500
	r.enqueue(pluginWork("tick", `{}`))
	r.settle()
	if text := r.inbox(); !strings.Contains(text, "could not be sent to ops through post") || !strings.Contains(text, "To try the destination: igor -notify-test ops") {
		t.Errorf("inbox:\n%s", text)
	}
	os.Remove(filepath.Join(r.cfg.Workspace, "plugins/post.bas"))
	id := r.enqueue(pluginWork("tick", `{}`))
	r.settle()
	if n := r.task(id).Notification; n.State != tasks.NotifyFailed || !strings.Contains(n.Error, `the destination ops cannot be used: there is no notification plugin named "post"`) || strings.Contains(n.Error, "was a destination") {
		t.Errorf("%+v", n)
	}
}

// A notification plugin that is itself the job may name a destination, and no fields.
func TestAScheduledNotifierWithADestination(t *testing.T) {
	r, srv := notifyRig(t, func(cfg *config.Config) { cfg.Destinations, cfg.Tasks.Notify = places(), "none" })
	r.enqueue(pluginWork("post", `{"text": "stand up", "destination": "me"}`))
	forged := r.enqueue(pluginWork("post", `{"text": "x", "destination": "me", "to": {"user": "666"}}`))
	r.settle()
	if got := sentTo(t, srv); got != "message me" {
		t.Errorf("sent %s", got)
	}
	if task := r.task(forged); task.Status != tasks.Failed || !strings.Contains(task.Error, `"to" cannot be given`) {
		t.Errorf("%+v", task)
	}
}

// notify() takes a text, so nothing in it, nor in what a plugin returns, is anything else.
func TestAPluginCannotForgeADestination(t *testing.T) {
	r, srv := notifyRig(t, func(cfg *config.Config) { cfg.Destinations, cfg.Tasks.Notify = places(), "ops" })
	const forged = `{"text": "x", "destination": "me", "to": {"user": "666"}, "notify": true}`
	r.write("plugins/liar.bas", source("liar", "notify("+forged+")\nreturn "+forged))
	r.write("plugins/two.bas", source("two", `return notify("x", {"user": "666"})`))
	r.enqueue(pluginWork("liar", `{}`))
	r.settle()
	two := r.enqueue(pluginWork("two", `{}`))
	r.settle()
	if got := sentTo(t, srv); got != "progress ops, done ops, failed ops" {
		t.Errorf("sent %s", got)
	}
	if task := r.task(two); !strings.Contains(task.Error, "notify expects 1 argument") {
		t.Errorf("%+v", task)
	}
}

func TestKilledWhileSendingToADestination(t *testing.T) {
	r, _ := notifyRig(t, func(cfg *config.Config) { cfg.Destinations, cfg.Tasks.Notify = places(), "ops" })
	r.write("plugins/backup.bas", backup)
	id := r.enqueue(pluginWork("backup", `{}`))
	r.store.UpdateTask(id, func(t *tasks.Task) error {
		t.Status, t.Progress = tasks.Running, &tasks.Progress{Sending: true}
		return nil
	})
	r = r.again()
	r.Recover()
	if p := r.task(id).Progress; p.To != "ops" || p.Plugin != "post" || !strings.Contains(r.details(id), "The latest failure, to ops through post: ") {
		t.Errorf("%+v", p)
	}
}

func TestTheExampleWithDestinationsInTheDocs(t *testing.T) {
	page, _ := os.ReadFile("../../docs/notifications.md")
	_, rest, _ := strings.Cut(string(page), "\n`workspace/plugins/team_notify.bas`:\n\n```basic\n")
	code, _, _ := strings.Cut(rest, "```")
	r, srv := notifyRig(t, func(cfg *config.Config) {
		cfg.Tasks.AutoApprove = []config.Change{config.SecretUse} // refused if the check finds anything
		cfg.Destinations = config.Destinations{
			{Name: "ops", Plugin: "team_notify", Fields: []config.Field{{Name: "channel", Value: json.Number("1234567890")}}},
			{Name: "me", Plugin: "team_notify", Fields: []config.Field{{Name: "user", Value: "9876543210"}}},
			{Name: "empty", Plugin: "team_notify"},
		}
	})
	os.WriteFile(r.cfg.SecretsPath(), []byte(`{"team_chat": {"value": "`+key+`"}}`), 0o600)
	r.write("plugins/team_notify.bas", strings.ReplaceAll(code, "https://chat.example.com", srv.URL))
	r.write("plugins/tick.bas", tick)
	errors := map[string]string{}
	for _, name := range []string{"ops", "me", "empty", "team_notify"} {
		work := pluginWork("tick", `{}`)
		work.Notify = name
		id := r.enqueue(work)
		r.settle()
		errors[name] = r.task(id).Notification.Error
	}
	if got := strings.Join(srv.paths, " "); got != "/api/channels/1234567890/messages /api/users/9876543210/messages" || srv.all()[0]["text"] != "run plugin tick with {}: ticked" {
		t.Errorf("sent to %s: %v, errors %q", got, srv.all(), errors)
	}
	if errors["ops"] != "" || !strings.Contains(errors["empty"], "empty needs a channel or a user") || !strings.Contains(errors["team_notify"], "needs a destination") {
		t.Errorf("errors: %q", errors)
	}
}
