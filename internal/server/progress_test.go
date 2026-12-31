package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/tasks"
)

var backup = source("backup", `let a = notify("Backup started")
let b = notify("Half way")
return str(a) + " " + str(b)`)

func texts(srv *service) string {
	var out []string
	for _, m := range srv.all() {
		out = append(out, m["status"].(string)+": "+m["text"].(string))
	}
	return strings.Join(out, " | ")
}

func (r *rig) details(id string) string {
	text, err := r.store.Details(id)
	if err != nil {
		r.t.Fatal(err)
	}
	return text
}

func TestProgressThenTheResult(t *testing.T) {
	r, srv := notifyRig(t, nil)
	r.write("plugins/backup.bas", backup)
	id := r.schedule("backup", `{}`, "1h")
	r.store.UpdateSchedule(id, func(s *tasks.Schedule) error { s.Title = "Nightly"; return nil })
	r.advance(time.Hour)
	if got := texts(srv); got != "progress: Backup started | progress: Half way | done: true true" {
		t.Fatalf("sent %s", got)
	}
	last := r.last(id)
	wants(t, srv.all()[0], map[string]string{"title": "Nightly", "job": "Nightly", "id": last.ID, "status": "progress", "time": "2026-12-24T10:00:00Z"})
	if p := last.Progress; p == nil || *p != (tasks.Progress{Sent: 2}) || last.Result != "true true" || !strings.Contains(r.details(last.ID), "Messages:  2 sent\n") {
		t.Errorf("record %+v:\n%s", last.Progress, r.details(last.ID))
	}
	if strings.Contains(r.inbox(), "could not") {
		t.Errorf("inbox:\n%s", r.inbox())
	}
	// Having said it all, a plugin can leave out the end.
	r.write("plugins/said.bas", source("said", `notify("All done")
return {"notify": false}`))
	said := r.enqueue(pluginWork("said", `{}`))
	r.settle()
	if got := texts(srv); !strings.HasSuffix(got, " | progress: All done") || !r.task(said).Quiet {
		t.Errorf("sent %s", got)
	}
}

func TestProgressGoesWhereTheJobGoes(t *testing.T) {
	r, srv := notifyRig(t, nil)
	other := newService(t)
	r.write("plugins/other.bas", notifier("other", other.URL))
	r.write("plugins/backup.bas", backup)
	for _, c := range []struct{ to, result string }{{"other", "true true"}, {"none", "false false"}} {
		work := pluginWork("backup", `{}`)
		work.Notify = c.to
		id := r.enqueue(work)
		r.settle()
		if task := r.task(id); task.Status != tasks.Done || task.Result != c.result || (task.Progress == nil) != (c.to == "none") {
			t.Errorf("%s: %+v", c.to, task)
		}
	}
	if len(srv.all()) != 0 || len(other.all()) != 3 {
		t.Errorf("sent %v and %v", srv.all(), other.all())
	}
	if strings.Contains(r.inbox(), "could not be sent") {
		t.Errorf("nowhere to send is no failure:\n%s", r.inbox())
	}
}

func TestProgressLimit(t *testing.T) {
	r, srv := notifyRig(t, func(cfg *config.Config) { cfg.Tasks.MaxProgressMessages = 3 })
	r.write("plugins/loop.bas", source("loop", `let n = 0
for i = 1 to 500
if notify("m" + str(i)) then n++
next
return n`))
	id := r.enqueue(pluginWork("loop", `{}`))
	r.settle()
	if got := texts(srv); got != "progress: m1 | progress: m2 | progress: m3 | done: 3" {
		t.Errorf("sent %s", got)
	}
	if p := r.task(id).Progress; *p != (tasks.Progress{Sent: 3, Dropped: 497}) || !strings.Contains(r.details(id), "3 sent, 497 dropped, over the limit for one run") {
		t.Errorf("record: %+v", p)
	}
	// The plugins of one prompt count together.
	r.write("plugins/backup.bas", backup)
	run := call("run_plugin", map[string]any{"name": "backup"})
	r.model = &scriptedModel{replies: []llm.Message{run, run, say("Done.")}}
	id = r.enqueue(promptWork("x"))
	r.settle()
	if p := r.task(id).Progress; p.Sent != 3 || p.Dropped != 1 {
		t.Errorf("a prompt: %+v", p)
	}
	if got := r.model.results[1]; !strings.HasPrefix(got, "Messages of this plugin to the user that were NOT sent:\n- \"Half way\": one run may send 3 messages") {
		t.Errorf("the model was told %q", got)
	}
}

func TestProgressThatCannotBeSent(t *testing.T) {
	r, srv := notifyRig(t, func(cfg *config.Config) { cfg.Tasks.MaxProgressMessages = 1 })
	srv.status = 500
	r.write("plugins/backup.bas", backup)
	id := r.schedule("backup", `{}`, "1h")
	r.advance(time.Hour)
	sch, last := r.sched(id), r.last(id)
	if last.Status != tasks.Done || last.Result != "false false" || sch.FailedRuns != 0 || len(srv.all()) != 2 {
		t.Errorf("task %+v, sent %v", last, srv.all())
	}
	if p := last.Progress; p.Failed != 1 || p.Dropped != 1 || p.To != "post" || p.Sending || !strings.Contains(p.Error, "answered 500") {
		t.Errorf("record: %+v", p)
	}
	if text := r.inbox(); !strings.Contains(text, "Notifications that could not be sent:\n  backup ("+id+"): 2 of them") {
		t.Errorf("inbox:\n%s", text)
	}
}

func TestUnapprovedNotifierDuringARun(t *testing.T) {
	r, srv := notifyRig(t, nil)
	os.WriteFile(r.cfg.SecretsPath(), []byte(`{"hook": {"value": "`+srv.URL+`/hooks/abcdefgh12345678xyz", "address": true}}`), 0o600)
	r.write("plugins/post.bas", strings.Replace(notifier("post", ""), "json_stringify(args))", `json_stringify(args), {}, "hook")`, 1))
	r.write("plugins/backup.bas", backup)
	id := r.enqueue(pluginWork("backup", `{}`))
	r.settle()
	task := r.task(id)
	if task.Status != tasks.Done || task.Result != "false false" || task.Progress.Failed != 2 || !strings.Contains(task.Progress.Error, "igor -approve post") || len(srv.all()) != 0 {
		t.Errorf("%+v, sent %v", task.Progress, srv.all())
	}
	if text := r.inbox(); !strings.Contains(text, "post: uses hook; a run in task "+id) {
		t.Errorf("inbox:\n%s", text)
	}
}

// The first message has to arrive while its plugin is still running, which waits for
// the test, and while a prompt occupies the other lane.
func TestProgressDoesNotWaitForTheLanes(t *testing.T) {
	r, srv := notifyRig(t, nil)
	m := r.steer()
	prompt := r.beginPrompt(m, "work for hours")
	r.write("plugins/long.bas", source("long", `notify("started")
while not file_exists("go.txt")
wend
return "finished"`))
	r.cfg.Limits.MaxIterations = 1 << 40
	id := r.enqueue(pluginWork("long", `{}`))
	r.Step(context.Background())
	for end := time.Now().Add(20 * time.Second); r.task(id).Progress == nil || r.task(id).Progress.Sent == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("nothing was sent")
		}
	}
	if got := texts(srv); got != "progress: started" || r.plugins.free() || r.task(id).Status != tasks.Running || r.task(prompt).Status != tasks.Running {
		t.Errorf("sent %s", got)
	}
	r.write("go.txt", "")
	r.settlePlugins()
	if got := texts(srv); got != "progress: started | done: finished" {
		t.Errorf("sent %s", got)
	}
	// While that prompt is changing the notification plugin, a message cannot wait.
	m.saves("plugins/post.bas", notifier("post", srv.URL)+"' new\n")
	r.write("plugins/backup.bas", backup)
	id = r.enqueue(pluginWork("backup", `{}`))
	r.settlePlugins()
	if p := r.task(id).Progress; p.Failed != 2 || !strings.Contains(p.Error, "being changed at this moment by task "+prompt) {
		t.Errorf("record: %+v", p)
	}
	m.reply <- say("ok")
	r.settle()
}

func TestSendingDoesNotUseUpTheTimeOfTheJob(t *testing.T) {
	r, srv := notifyRig(t, func(cfg *config.Config) { cfg.Limits.ToolTimeoutSeconds = 2 })
	srv.hold = make(chan struct{})
	r.write("plugins/backup.bas", source("backup", `return [notify("a"), notify("b")]`))
	id := r.enqueue(pluginWork("backup", `{}`))
	r.Step(context.Background())
	for range 2 {
		before := len(srv.all())
		for len(srv.all()) == before {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(1200 * time.Millisecond)
		srv.mu.Lock()
		close(srv.hold)
		srv.hold = nil
		if len(srv.got) == 1 {
			srv.hold = make(chan struct{})
		}
		srv.mu.Unlock()
	}
	r.settle()
	if task := r.task(id); task.Status != tasks.Done || task.Progress.Sent != 2 {
		t.Errorf("%+v, %+v", task, task.Progress)
	}
}

func TestProgressTextIsSafeAndShort(t *testing.T) {
	r, srv := notifyRig(t, nil)
	os.WriteFile(r.cfg.SecretsPath(), []byte(`{"token": {"value": "`+key+`"}}`), 0o600)
	r.write("in.txt", "a\x1b[2J "+key[:6]+"\u200d"+key[6:])
	r.write("long.txt", strings.Repeat("é", 9000))
	r.write("plugins/p.bas", source("p", `notify(file_read("in.txt"))
notify(file_read("long.txt"))
notify(42)
notify("  ")
return {"notify": false}`))
	r.enqueue(pluginWork("p", `{}`))
	r.settle()
	got := srv.all()
	if len(got) != 3 || got[0]["text"] != "a␛[2J [secret token]" || got[1]["text"] != strings.Repeat("é", 8000)+"\n... (cut off here, after 8000 of 9000 characters.)" || got[2]["text"] != "42" {
		t.Errorf("sent %.300v", got)
	}
}

func TestProgressWithASummaryAndAFailure(t *testing.T) {
	r, srv := notifyRig(t, nil)
	r.summarized("p", source("p", `notify("looking")
return "raw"`), "1h")
	m := r.listen("In words.")
	r.advance(time.Hour)
	if got := texts(srv); got != "progress: looking | done: In words." || strings.Contains(m.got[0].user, "looking") {
		t.Errorf("sent %s, asked %+v", got, m.got)
	}
	r.write("plugins/bad.bas", source("bad", `notify("begun")
error("oh")`))
	r.enqueue(pluginWork("bad", `{}`))
	r.settle()
	if got := texts(srv); !strings.Contains(got, "progress: begun | failed: ") {
		t.Errorf("sent %s", got)
	}
}

func TestANotifierCannotNotify(t *testing.T) {
	r, srv := notifyRig(t, nil)
	r.write("plugins/post.bas", strings.Replace(notifier("post", srv.URL), "function run(args)\n", "function run(args)\nif notify(\"again\") then error(\"looped\")\n", 1))
	r.write("plugins/backup.bas", backup)
	id := r.enqueue(pluginWork("backup", `{}`))
	r.enqueue(pluginWork("post", `{"text": "hi"}`))
	r.settle()
	if got := srv.all(); r.task(id).Result != "true true" || strings.Contains(texts(srv), "again") || len(got) != 5 {
		t.Errorf("sent %s", texts(srv))
	}
}

func TestKilledWhileAMessageIsSent(t *testing.T) {
	r, srv := notifyRig(t, nil)
	r.write("plugins/backup.bas", backup)
	id := r.enqueue(pluginWork("backup", `{}`))
	r.store.UpdateTask(id, func(t *tasks.Task) error {
		t.Status, t.Progress = tasks.Running, &tasks.Progress{Sent: 1, Sending: true}
		return nil
	})
	r = r.again()
	r.Recover()
	r.settle()
	if p := r.task(id).Progress; p.Sent != 1 || p.Failed != 1 || p.Sending || !strings.Contains(p.Error, "may or may not have arrived") {
		t.Errorf("record: %+v", p)
	}
	if got := srv.all(); len(got) != 1 || got[0]["status"] != "failed" || !strings.Contains(r.inbox(), "may or may not have arrived") {
		t.Errorf("sent %s, inbox:\n%s", texts(srv), r.inbox())
	}
}

func TestRunsWithoutNotifyAreAsBefore(t *testing.T) {
	r, _ := notifyRig(t, nil)
	r.write("plugins/tick.bas", tick)
	// A function of the plugin's own goes before igor's, as with secret().
	r.write("plugins/own.bas", "function notify(x)\nreturn \"mine \" + x\nendfunction\n"+source("own", `return notify("a")`))
	one, two := r.enqueue(pluginWork("tick", `{}`)), r.enqueue(pluginWork("own", `{}`))
	r.settle()
	if r.task(two).Result != "mine a" || r.task(two).Progress != nil {
		t.Errorf("%+v", r.task(two))
	}
	if data, _ := os.ReadFile(filepath.Join(r.cfg.TaskDir(), "queue", one+".json")); strings.Contains(string(data), "progress") || strings.Contains(r.details(one), "Messages") {
		t.Errorf("record: %s", data)
	}
}
