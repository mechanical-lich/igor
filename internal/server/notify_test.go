package server

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// service stands in for a chat service, and keeps what is posted to it.
type service struct {
	*httptest.Server
	mu     sync.Mutex
	got    []map[string]any
	paths  []string
	status int
	hold   chan struct{} // if set, requests wait for it to be closed
}

func (s *service) all() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]map[string]any(nil), s.got...)
}

func newService(t *testing.T) *service {
	s := &service{status: 204}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		body := map[string]any{}
		json.Unmarshal(data, &body)
		s.mu.Lock()
		s.got, s.paths = append(s.got, body), append(s.paths, r.URL.Path)
		status, hold := s.status, s.hold
		s.mu.Unlock()
		if hold != nil {
			<-hold
		}
		w.WriteHeader(status)
	}))
	t.Cleanup(s.Close)
	return s
}

// notifier is a notification plugin that posts its arguments as they are.
func notifier(name, address string) string {
	return "function manifest()\nreturn {\"name\": \"" + name + "\", \"description\": \"Send.\", \"notifier\": true}\nendfunction\n" +
		"function run(args)\nlet r = http_request(\"POST\", \"" + address + "\", json_stringify(args))\n" +
		"if r[\"status\"] > 299 then error(\"the service answered \" + str(r[\"status\"]))\nreturn \"ok\"\nendfunction\n"
}

func notifyRig(t *testing.T, edit func(*config.Config)) (*rig, *service) {
	t.Helper()
	srv := newService(t)
	r := newRig(t, func(cfg *config.Config) {
		cfg.HTTP.AllowPrivate = true
		cfg.Tasks.Notify = "post"
		if edit != nil {
			edit(cfg)
		}
	})
	r.write("plugins/post.bas", notifier("post", srv.URL))
	return r, srv
}

// again is the same home folder with a new server, as after a restart.
func (r *rig) again() *rig {
	next := *r
	next.Server = New(r.cfg, tasks.Open(r.cfg.TaskDir()), r.newModel, func(line string) { next.events = append(next.events, line) })
	next.store.SetClock(func() time.Time { return next.now })
	next.cancelPoll = 5 * time.Millisecond
	return &next
}

func wants(t *testing.T, got map[string]any, want map[string]string) {
	t.Helper()
	for key, value := range want {
		if got[key] != value {
			t.Errorf("%s is %q, want %q", key, got[key], value)
		}
	}
}

func TestNotifyOfAResult(t *testing.T) {
	r, srv := notifyRig(t, nil)
	r.write("plugins/tick.bas", tick)
	id := r.schedule("tick", `{}`, "1h")
	r.advance(time.Hour)
	got := srv.all()
	if len(got) != 1 || len(got[0]) != len(plugin.NoticeArgs) {
		t.Fatalf("sent %v", got)
	}
	last := r.last(id)
	wants(t, got[0], map[string]string{"title": "tick", "job": "tick", "text": "ticked", "status": "done", "id": last.ID, "time": "2026-12-24T10:00:00Z"})
	if n := last.Notification; n == nil || n.State != tasks.NotifySent || n.To != "post" {
		t.Errorf("record: %+v", n)
	}
	if text, _ := r.store.Details(last.ID); !strings.Contains(text, "Notified:  sent through post on ") {
		t.Errorf("details:\n%s", text)
	}
	if in, _ := r.store.Inbox(tasks.Seen{}); strings.Contains(in.Text(), "otification") {
		t.Errorf("one that was sent is not news:\n%s", in.Text())
	}
}

func TestNotifyWhom(t *testing.T) {
	for name, c := range map[string]struct {
		def, own string
		to       string
	}{
		"nothing anywhere": {"", "", ""},
		"the default":      {"post", "", "post"},
		"opted out":        {"post", "none", ""},
		"its own":          {"post", "other", "other"},
		"no default":       {"", "post", "post"},
		"default is none":  {"none", "", ""},
	} {
		r, srv := notifyRig(t, func(cfg *config.Config) { cfg.Tasks.Notify = c.def })
		other := newService(t)
		r.write("plugins/other.bas", notifier("other", other.URL))
		r.write("plugins/tick.bas", tick)
		work := pluginWork("tick", `{}`)
		work.Notify = c.own
		task := r.enqueue(work)
		r.settle()
		if n := r.task(task).Notification; (n == nil) != (c.to == "") || n != nil && (n.To != c.to || n.State != tasks.NotifySent) {
			t.Errorf("%s: %+v", name, n)
		}
		if (len(srv.all()) == 1) != (c.to == "post") || (len(other.all()) == 1) != (c.to == "other") {
			t.Errorf("%s: sent %v and %v", name, srv.all(), other.all())
		}
	}
}

func TestNotifyOnlyIfThereIsSomethingToReport(t *testing.T) {
	for back, want := range map[string]string{
		`""`:                             "",
		`[]`:                             "",
		`{"notify": false}`:              "",
		`{"notify": false, "text": "x"}`: "",
		`{"notify": true, "data": "Disk is full"}`: "Disk is full",
		`{"notify": true, "text": "1 new"}`:        "1 new",
		`{"notify": true, "a": 1, "b": "x"}`:       "{\n  \"a\": 1,\n  \"b\": \"x\"\n}",
		`{"notify": "maybe"}`:                      "{\n  \"notify\": \"maybe\"\n}",
		`"text"`:                                   "text",
	} {
		r, srv := notifyRig(t, nil)
		r.write("plugins/check.bas", source("check", "return "+back))
		task := r.enqueue(pluginWork("check", `{}`))
		r.settle()
		got := srv.all()
		if done := r.task(task); done.Status != tasks.Done || done.Quiet != strings.Contains(back, "false") || (len(got) == 0) != (want == "") {
			t.Errorf("%s: %+v, sent %v", back, done, got)
		} else if want != "" && got[0]["text"] != want {
			t.Errorf("%s: sent %q", back, got[0]["text"])
		}
	}
}

func TestNotifyOfASummaryAndAnAnswer(t *testing.T) {
	r, srv := notifyRig(t, nil)
	r.write("data.txt", "raw data")
	r.summarized("gather", gather, "1h")
	r.listen("In short: fine.", "The answer.")
	r.advance(time.Hour)
	r.enqueue(promptWork("think"))
	r.settle()
	got := srv.all()
	if len(got) != 2 || got[0]["text"] != "In short: fine." || got[1]["text"] != "The answer." || got[1]["job"] != "ask the model: think" {
		t.Fatalf("sent %v", got)
	}
	r.write("data.txt", "")
	r.advance(time.Hour)
	if n := len(srv.all()); n != 2 {
		t.Errorf("a run with nothing to report sent %v", srv.all()[2:])
	}
}

func TestNotifyOfFailuresAndOnePause(t *testing.T) {
	r, srv := notifyRig(t, func(cfg *config.Config) { cfg.Tasks.MaxFailures = 2 })
	r.write("plugins/bad.bas", source("bad", `error("`+strings.Repeat("e", 3000)+`")`))
	id := r.schedule("bad", `{}`, "1h")
	for range 4 {
		r.advance(time.Hour)
	}
	got := srv.all()
	if len(got) != 3 {
		t.Fatalf("two failures and one pause should make three, got %d: %v", len(got), got)
	}
	wants(t, got[0], map[string]string{"title": "bad failed", "status": "failed"})
	if text := got[0]["text"].(string); len(text) > 1200 || !strings.Contains(text, "... (cut off here, after 1000 of ") || !strings.Contains(text, "igor -task t-") {
		t.Errorf("error: %s", text)
	}
	wants(t, got[2], map[string]string{"title": "bad is paused", "status": "paused", "id": id, "job": "bad"})
	if text := got[2]["text"].(string); !strings.Contains(text, "it failed 2 times in a row") || !strings.HasSuffix(text, "igor -unpause "+id) {
		t.Errorf("pause: %s", text)
	}
	// Resumed and paused again: that is another pause.
	sch := r.sched(id)
	r.store.Resume(id, plugin.Version{Fingerprint: sch.Fingerprint})
	r.advance(time.Hour)
	r.advance(time.Hour)
	if got = srv.all(); len(got) != 6 || got[5]["status"] != "paused" {
		t.Errorf("after resuming: %v", got[3:])
	}
}

func TestNotifyOfAPauseForAChange(t *testing.T) {
	r, srv := notifyRig(t, nil)
	r.write("plugins/tick.bas", tick)
	r.schedule("tick", `{}`, "1h")
	r.write("plugins/tick.bas", tick+"' other\n")
	r.advance(time.Hour)
	r.advance(time.Hour)
	// The run itself did not happen, so there is nothing to say of it.
	if got := srv.all(); len(got) != 1 || got[0]["status"] != "paused" || !strings.Contains(got[0]["text"].(string), "was changed after") {
		t.Errorf("sent %v", got)
	}
	// A change to the notification plugin pauses nothing.
	r.write("plugins/ok.bas", source("ok", `return "fine"`))
	id := r.schedule("ok", `{}`, "1h")
	r.write("plugins/post.bas", notifier("post", srv.URL)+"' other\n")
	r.advance(time.Hour)
	if got := srv.all(); r.sched(id).Paused || len(got) != 2 || got[1]["text"] != "fine" {
		t.Errorf("sent %v", got)
	}
}

func TestNotifiedTextIsSafeAndShort(t *testing.T) {
	r, srv := notifyRig(t, nil)
	os.WriteFile(r.cfg.SecretsPath(), []byte(`{"token": {"value": "`+key+`"}}`), 0o600)
	split := key[:6] + "\u200d" + key[6:] // whole again once it is cleaned
	r.listen("a\x1b[2Jb "+key+" "+split, strings.Repeat("é", 9000))
	work := promptWork("x")
	work.Title = "Job " + key
	r.enqueue(work)
	r.settle()
	id := r.enqueue(promptWork("long"))
	r.settle()
	got := srv.all()
	if len(got) != 2 || got[0]["text"] != "a␛[2Jb [secret token] [secret token]" || got[0]["title"] != "Job [secret token]" || got[0]["job"] != got[0]["title"] {
		t.Fatalf("sent %v", got)
	}
	if want := strings.Repeat("é", 8000) + "\n... (cut off here, after 8000 of 9000 characters. To see all of it: igor -task " + id + ")"; got[1]["text"] != want {
		t.Errorf("long: ...%s", got[1]["text"].(string)[15900:])
	}
}

func TestFailedNotificationChangesNothingElse(t *testing.T) {
	r, srv := notifyRig(t, nil)
	srv.status = 500
	r.write("plugins/tick.bas", tick)
	id := r.schedule("tick", `{}`, "1h")
	r.advance(time.Hour)
	r.advance(time.Hour)
	sch, last := r.sched(id), r.last(id)
	if last.Status != tasks.Done || last.Error != "" || sch.FailedRuns != 0 || sch.Failures != 0 || sch.Paused || len(srv.all()) != 2 {
		t.Errorf("task %+v, schedule %+v, sent %d", last, sch, len(srv.all()))
	}
	if n := last.Notification; n.State != tasks.NotifyFailed || !strings.Contains(n.Error, "answered 500") {
		t.Errorf("record: %+v", n)
	}
	if text, _ := r.store.Details(last.ID); !strings.Contains(text, "Notified:  could not be sent through post") {
		t.Errorf("details:\n%s", text)
	}
	in, _ := r.store.Inbox(tasks.Seen{})
	if text := in.Text(); in.News != 2 || !strings.Contains(text, "Notifications that could not be sent:\n  tick ("+id+"): 2 of them; the latest could not be sent") || !strings.Contains(text, "answered 500") {
		t.Errorf("inbox:\n%s", text)
	}
	r.now = r.now.Add(time.Minute)
	in, _ = r.store.Inbox(tasks.Seen{})
	r.store.MarkSeen(in)
	if in, _ = r.store.Inbox(r.store.Seen()); !in.Empty() {
		t.Errorf("told twice:\n%s", in.Text())
	}
}

func TestMissingNotifier(t *testing.T) {
	for what, code := range map[string]string{"there is no notification plugin named": "", "is not a notification plugin": source("post", "return 1"), "does not load": "function"} {
		r, _ := notifyRig(t, nil)
		if r.write("plugins/post.bas", code); code == "" {
			os.Remove(filepath.Join(r.cfg.Workspace, "plugins/post.bas"))
		}
		r.write("plugins/tick.bas", tick)
		id := r.enqueue(pluginWork("tick", `{}`))
		r.settle()
		if task := r.task(id); task.Status != tasks.Done || task.Notification.State != tasks.NotifyFailed || !strings.Contains(task.Notification.Error, what) {
			t.Errorf("%s: %+v", what, task.Notification)
		}
	}
}

func TestUnapprovedNotifier(t *testing.T) {
	r, srv := notifyRig(t, nil)
	address := srv.URL + "/hooks/abcdefgh12345678xyz"
	os.WriteFile(r.cfg.SecretsPath(), []byte(`{"hook": {"value": "`+address+`", "address": true}}`), 0o600)
	code := strings.Replace(notifier("post", ""), "json_stringify(args))", `json_stringify(args), {}, "hook")`, 1)
	r.write("plugins/post.bas", code)
	r.write("plugins/tick.bas", tick)
	id := r.enqueue(pluginWork("tick", `{}`))
	r.settle()
	task := r.task(id)
	if task.Status != tasks.Done || task.Notification.State != tasks.NotifyFailed || !strings.Contains(task.Notification.Error, "igor -approve post") || len(srv.all()) != 0 {
		t.Errorf("%+v, sent %v", task.Notification, srv.all())
	}
	in, _ := r.store.Inbox(tasks.Seen{})
	if text := in.Text(); in.Unapproved != 1 || !strings.Contains(text, "post: uses hook; a run in task "+id+" was refused") {
		t.Errorf("inbox:\n%s", text)
	}
	v := plugin.Version{Scripts: []plugin.Script{{Path: "plugins/post.bas", Text: code}}}
	v.Fingerprint = plugin.FingerprintOf(v.Scripts)
	r.store.ApproveSecrets("post", v, []string{"hook"}, false)
	r.enqueue(pluginWork("tick", `{}`))
	r.settle()
	if got := srv.all(); len(got) != 1 {
		t.Errorf("approved: %v", got)
	}
	// The service is gone: the error has no part of the address but its host.
	srv.Close()
	id = r.enqueue(pluginWork("tick", `{}`))
	r.settle()
	if n := r.task(id).Notification; n.State != tasks.NotifyFailed || strings.Contains(n.Error, "abcdefgh") {
		t.Errorf("record: %+v", n)
	}
}

func TestNotificationsAndTheLanes(t *testing.T) {
	r, srv := notifyRig(t, nil)
	r.write("plugins/tick.bas", tick)
	m := r.steer()
	prompt := r.beginPrompt(m, "work for hours")
	// A prompt in progress does not hold a notification up.
	r.enqueue(pluginWork("tick", `{}`))
	r.settlePlugins()
	if len(srv.all()) != 1 {
		t.Fatalf("sent %v", srv.all())
	}
	// Unless it is changing that plugin.
	m.saves("plugins/post.bas", notifier("post", srv.URL)+"' new\n")
	id := r.enqueue(pluginWork("tick", `{}`))
	r.settlePlugins()
	if n := r.task(id).Notification; n.State != tasks.NotifyWaiting || len(srv.all()) != 1 {
		t.Errorf("while it is being changed: %+v", n)
	}
	// A slow one does not hold the prompts up, nor change what it is about.
	hold := make(chan struct{})
	srv.mu.Lock()
	srv.hold = hold
	srv.mu.Unlock()
	r.now = r.now.Add(time.Second) // so that its notification comes after the other
	m.reply <- say("done")
	r.prompts.wait()
	r.Step(context.Background())
	for len(srv.all()) < 2 {
		time.Sleep(time.Millisecond)
	}
	if n := r.task(id); n.Status != tasks.Done || n.Notification.State != tasks.NotifySending {
		t.Errorf("while it is being sent: %+v", n.Notification)
	}
	next := r.beginPrompt(m, "another")
	m.reply <- say("done too")
	r.prompts.wait()
	if r.task(next).Status != tasks.Done || r.plugins.free() {
		t.Error("the prompt should have run meanwhile")
	}
	close(hold)
	r.settle()
	if got := srv.all(); len(got) != 4 || r.task(prompt).Notification.State != tasks.NotifySent {
		t.Errorf("sent %v", got)
	}
}

func TestRestartBeforeANotification(t *testing.T) {
	r, srv := notifyRig(t, func(cfg *config.Config) { cfg.Tasks.MaxFailures = 1; cfg.Tasks.KeepFinished = 0 })
	r.write("plugins/bad.bas", source("bad", `error("oh")`))
	id := r.schedule("bad", `{}`, "1h")
	r.now = r.now.Add(time.Hour)
	r.Step(context.Background()) // the run, and no more
	r.plugins.wait()
	task := r.sched(id).LastTaskID
	if len(srv.all()) != 0 || r.task(task).Notification.State != tasks.NotifyWaiting || r.sched(id).Notification.State != tasks.NotifyWaiting {
		t.Fatalf("task %+v, schedule %+v", r.task(task).Notification, r.sched(id).Notification)
	}
	r = r.again()
	r.Recover()
	r.settle()
	if got := srv.all(); len(got) != 2 || got[0]["status"] != "failed" || got[1]["status"] != "paused" {
		t.Fatalf("sent %v", got)
	}
	r = r.again()
	r.Recover()
	r.settle()
	if len(srv.all()) != 2 {
		t.Error("sent twice")
	}
}

func TestRestartDuringANotification(t *testing.T) {
	r, srv := notifyRig(t, nil)
	r.write("plugins/tick.bas", tick)
	id := r.enqueue(pluginWork("tick", `{}`))
	r.settle()
	r.store.UpdateTask(id, func(t *tasks.Task) error { t.Notification.State = tasks.NotifySending; return nil })
	r = r.again()
	r.Recover()
	r.settle()
	if n := r.task(id).Notification; len(srv.all()) != 1 || n.State != tasks.NotifyFailed || !strings.Contains(n.Error, "may or may not have arrived") {
		t.Errorf("sent %d, %+v", len(srv.all()), n)
	}
	if in, _ := r.store.Inbox(tasks.Seen{}); !strings.Contains(in.Text(), "may or may not have arrived") {
		t.Errorf("inbox:\n%s", in.Text())
	}
	// A task that was itself interrupted has failed, which is told.
	id = r.enqueue(pluginWork("tick", `{}`))
	r.store.UpdateTask(id, func(t *tasks.Task) error { t.Status = tasks.Running; return nil })
	r.Recover()
	r.settle()
	if got := srv.all(); len(got) != 2 || got[1]["status"] != "failed" || got[1]["id"] != id {
		t.Errorf("sent %v", got)
	}
}

func TestAStoppedServerSendsNothingMore(t *testing.T) {
	r, srv := notifyRig(t, nil)
	r.write("plugins/tick.bas", tick)
	id := r.enqueue(pluginWork("tick", `{}`))
	r.Step(context.Background())
	r.plugins.wait()
	ctx, stop := context.WithCancel(context.Background())
	stop()
	r.Step(ctx)
	r.plugins.wait()
	if len(srv.all()) != 0 || r.task(id).Notification.State != tasks.NotifyWaiting {
		t.Error("it should wait for the next server")
	}
	r.store.Cancel(r.enqueue(pluginWork("tick", `{}`)))
	r.settle()
	if len(srv.all()) != 1 {
		t.Errorf("a cancelled task is not told of: %v", srv.all())
	}
}

// The plugins in the documentation, word for word, but for the address.
func TestExamplesInTheDocs(t *testing.T) {
	page, err := os.ReadFile("../../docs/notifications.md")
	if err != nil {
		t.Fatal(err)
	}
	// Every file of an example is a block after a line with its path.
	files := map[string]string{}
	for _, part := range strings.Split(string(page), "\n`workspace/plugins/")[1:] {
		path, rest, _ := strings.Cut(part, "`:\n\n```")
		_, code, _ := strings.Cut(rest, "\n")
		files[path], _, _ = strings.Cut(code, "```")
	}
	if len(files) != 7 {
		t.Fatalf("%d files in the examples", len(files))
	}
	for _, name := range []string{"discord", "slack"} {
		r, srv := notifyRig(t, func(cfg *config.Config) {
			cfg.Tasks.Notify = name + "_notify"
			cfg.Tasks.AutoApprove = []config.Change{config.SecretUse} // refused if the check finds anything
		})
		srv.status = 200
		os.WriteFile(r.cfg.SecretsPath(), []byte(`{"`+name+`_alerts": {"value": "`+srv.URL+`/hooks/abcdefgh12345678xyz", "address": true}}`), 0o600)
		for _, file := range []string{"lib/" + name + ".bas", "lib/" + name + ".json", name + "_notify.bas"} {
			r.write("plugins/"+file, files[file])
		}
		r.listen("1 < 2 & <!channel>", strings.Repeat("😀", 7000))
		r.enqueue(tasks.Work{Kind: tasks.KindPrompt, Title: "Job", Prompt: "x"})
		r.settle()
		r.enqueue(promptWork("y"))
		r.settle()
		got := srv.all()
		if len(got) != 2 {
			t.Fatalf("%s: sent %v, %q", name, got, r.events)
		}
		if name == "discord" {
			mentions, _ := got[0]["allowed_mentions"].(map[string]any)
			if list, ok := mentions["parse"].([]any); !ok || len(list) != 0 || got[0]["content"] != "**Job**\n1 < 2 & <!channel>" {
				t.Errorf("sent %v", got[0])
			}
			if n := len([]rune(got[1]["content"].(string))); n > 2000 || n < 1900 {
				t.Errorf("%d characters", n)
			}
		} else {
			if got[0]["text"] != "*Job*\n1 &lt; 2 &amp; &lt;!channel&gt;" {
				t.Errorf("sent %v", got[0])
			}
			if n := len([]rune(got[1]["text"].(string))); n > 4000 || n < 3500 {
				t.Errorf("%d characters", n)
			}
		}
		srv.status = 404
		r.listen("z")
		id := r.enqueue(promptWork("z"))
		r.settle()
		if n := r.task(id).Notification; n.State != tasks.NotifyFailed || !strings.Contains(strings.ToLower(n.Error), name+" answered 404") {
			t.Errorf("%s: %+v", name, n)
		}
	}
}

func TestPromptsAreAsBeforeWithoutNotifications(t *testing.T) {
	r := newRig(t, nil)
	r.model = &scriptedModel{replies: []llm.Message{say("ok")}}
	id := r.enqueue(promptWork("x"))
	r.settle()
	if strings.Contains(r.model.system, "notif") || r.task(id).Notification != nil {
		t.Error("nothing should have changed")
	}
	if data, _ := os.ReadFile(filepath.Join(r.cfg.TaskDir(), "queue", id+".json")); strings.Contains(string(data), "notif") {
		t.Errorf("record: %s", data)
	}
}

// The inbox, the notification and what a summary is made from are the same text.
func TestTheContentIsTheSameEverywhere(t *testing.T) {
	r, srv := notifyRig(t, nil)
	r.write("news.txt", "true")
	watch := source("watch", `return {"notify": file_read("news.txt") = "true", "text": "order 1004 FAILED"}`)
	r.write("plugins/watch.bas", watch)
	id := r.schedule("watch", `{}`, "1h")
	r.advance(time.Hour)
	in, _ := r.store.Inbox(tasks.Seen{})
	if got := srv.all(); len(got) != 1 || got[0]["text"] != "order 1004 FAILED" || r.last(id).Result != "order 1004 FAILED" || !strings.Contains(in.Text(), ":\n      order 1004 FAILED\n") {
		t.Errorf("sent %v, inbox:\n%s", got, in.Text())
	}
	r.write("news.txt", "false")
	r.advance(time.Hour)
	in, _ = r.store.Inbox(tasks.Seen{})
	if text := in.Text(); len(srv.all()) != 1 || !r.last(id).Quiet || !strings.Contains(text, "with nothing to report\n    latest output") {
		t.Errorf("a quiet run should leave the output before it, inbox:\n%s", text)
	}
	r.write("news.txt", "true")
	sum := r.summarized("watch2", strings.Replace(watch, `"watch"`, `"watch2"`, 1), "1h")
	m := r.listen("In words.")
	r.now = r.now.Add(time.Hour)
	r.settle()
	if len(m.got) != 1 || r.last(sum).Collected.Text != "order 1004 FAILED" || strings.Contains(m.got[0].user, "notify") {
		t.Errorf("asked %+v", m.got)
	}
}
