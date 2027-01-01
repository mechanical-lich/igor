package server

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/agent"
	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// withThreads is a config with these, as the file would have them.
func withThreads(t *testing.T, text string) func(*config.Config) {
	return func(cfg *config.Config) {
		t.Helper()
		if err := json.Unmarshal([]byte(text), &cfg.Threads); err != nil {
			t.Fatal(err)
		}
	}
}

func continuousThread(name, more string) string {
	return fmt.Sprintf(`{"feed": {"plugin": %q, "events": {"do": "notify", "to": "post"}%s}}`, name, more)
}

// threadRig is a server with threads, a notification plugin and a service. The waits
// between restarts are by the clock of the test, which nothing moves but the test.
func threadRig(t *testing.T, threads string, edit func(*config.Config)) (*rig, *service) {
	t.Helper()
	r, srv := notifyRig(t, func(cfg *config.Config) {
		cfg.Tasks.Notify = ""
		withThreads(t, threads)(cfg)
		if edit != nil {
			edit(cfg)
		}
	})
	r.lockClock()
	t.Cleanup(func() { r.stopThreads() })
	return r, srv
}

// clock guards the time of the tests here: scripts and messages ask for it whenever they
// like, and not only while a test waits for them.
var clock sync.Mutex

func (r *rig) lockClock() {
	r.store.SetClock(func() time.Time { clock.Lock(); defer clock.Unlock(); return r.now })
}

func (r *rig) pass(d time.Duration) {
	clock.Lock()
	defer clock.Unlock()
	r.now = r.now.Add(d)
}

// restarted is again with such a clock.
func (r *rig) restarted() *rig {
	next := r.again()
	next.lockClock()
	return next
}

// approve starts a thread as the user would, saying yes to everything. It returns the
// questions.
func (r *rig) approve(name string) (questions []string) {
	r.t.Helper()
	conf, _ := r.cfg.Threads.Find(name)
	if _, err := r.store.SyncThread(conf); err != nil {
		r.t.Fatal(err)
	}
	sb, err := sandbox.New(r.cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	defer sb.Close()
	reg, err := plugin.Open(sb, r.cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	opts := agent.TaskOptions{Store: r.store, Limits: r.cfg.Tasks,
		Confirm: func(_ context.Context, q string) (bool, error) { questions = append(questions, q); return true, nil },
		Ask: func(_ context.Context, q agent.Question) (agent.Answer, error) {
			questions = append(questions, q.Text)
			return agent.Approve, nil
		}}
	agent.GuardSecrets(reg, opts, "")
	if _, err := agent.StartThread(context.Background(), opts, reg, name); err != nil {
		r.t.Fatal(err)
	}
	return questions
}

// until steps until something is so. The scripts run in real time, so this does wait, but
// never for a set time.
func (r *rig) stepUntil(what string, so func() bool) {
	r.t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(2 * time.Millisecond) {
		r.Step(context.Background())
		if so() {
			return
		}
	}
	th, _ := r.store.Thread("feed")
	r.t.Fatalf("never happened: %s\nthread: %+v\nsaid: %s", what, th, strings.Join(r.lines(), "\n"))
}

func (r *rig) lines() []string {
	r.reporting.Lock()
	defer r.reporting.Unlock()
	return append([]string(nil), r.events...)
}

func (r *rig) heard(want string) bool { return strings.Contains(strings.Join(r.lines(), "\n"), want) }

func (r *rig) thread(name string) *tasks.Thread {
	r.t.Helper()
	th, ok := r.store.Thread(name)
	if !ok {
		r.t.Fatalf("no thread %s", name)
	}
	return th
}

func eventTexts(srv *service) string {
	var out []string
	for _, m := range srv.all() {
		out = append(out, m["text"].(string))
	}
	return strings.Join(out, "|")
}

// feeder emits every line that is put in feed.txt, once, and then waits.
var feeder = source("feeder", `    let n = 0
    while true
        if file_exists("feed.txt") then
            let lines = split(trim(file_read("feed.txt")), "\n")
            for i = n to len(lines) - 1
                let got = emit(json_parse(lines[i]))
                file_append("verdicts.txt", str(got["accepted"]) + " " + got["reason"] + "\n")
            next
            n = len(lines)
        endif
        wait(0.01)
    wend`)

func TestAContinuousThreadFromStartToStop(t *testing.T) {
	r, srv := threadRig(t, continuousThread("feeder", `, "args": {"a": 1}`), nil)
	r.write("plugins/feeder.bas", feeder)
	r.write("plugins/tick.bas", tick)

	// It is new, so it does not run until the user has seen it.
	r.settle()
	th := r.thread("feed")
	if th.Main.PausedReason != "its plugin feeder has not been approved yet" || th.State.Life != tasks.NotRunning || r.threads.all[0].run != nil {
		t.Fatalf("%+v", th.Main)
	}
	if in, _ := r.store.Inbox(tasks.Seen{}); !strings.Contains(in.Text(), "Threads in your config that need you") || !strings.Contains(in.Text(), "igor -start-thread feed") || in.News != 1 || in.WaitingThreads != 1 || in.Paused != 0 {
		t.Errorf("inbox %+v:\n%s", in, in.Text())
	}
	questions := r.approve("feed")
	if len(questions) != 1 {
		t.Fatalf("%d questions", len(questions))
	}
	for _, want := range []string{"a plugin that you have not approved for this yet", "feeder (the script plugins/feeder.bas", `{"a":1}`, "continuously, with no limit", "through the notification plugin post, at most 60 an hour", "wait(0.01)"} {
		if !strings.Contains(questions[0], want) {
			t.Errorf("the question lacks %q:\n%s", want, questions[0])
		}
	}

	r.stepUntil("it runs", func() bool { return r.thread("feed").State.Life == tasks.IsRunning })
	r.write("feed.txt", `"one"`+"\n"+`{"text": "two\u001b[31m", "id": 7, "data": {"x": [1]}}`+"\n"+`{"text": "again", "id": "7"}`+"\n")
	r.stepUntil("both are sent", func() bool { return len(srv.all()) == 2 && len(r.thread("feed").State.Pending) == 0 })
	if got := r.read("verdicts.txt"); got != "true \ntrue \nfalse duplicate\n" {
		t.Errorf("the script was told %q", got)
	}
	wants(t, srv.all()[0], map[string]string{"title": "feed", "job": "feed", "text": "one", "status": "event", "id": th.Main.ID, "time": "2026-12-24T09:00:00Z"})
	if eventTexts(srv) != "one|two␛[31m" {
		t.Errorf("sent %q", eventTexts(srv))
	}

	// It holds up neither lane.
	r.model = &scriptedModel{block: true, started: make(chan struct{})}
	prompt := r.enqueue(promptWork("x"))
	id := r.schedule("tick", `{}`, "1h")
	r.pass(time.Hour)
	r.settlePlugins()
	<-r.model.started
	if r.sched(id).Runs != 1 || r.task(prompt).Status != tasks.Running || r.thread("feed").State.Life != tasks.IsRunning {
		t.Error("a scheduled plugin and a prompt should both run beside it")
	}
	r.store.Cancel(prompt)
	r.prompts.wait()

	// The views.
	r.store.SetServerCheck(func() bool { return true })
	list := r.store.Listing()
	if !strings.Contains(list, "running since Thu 2026-12-24 09:00") || !strings.Contains(list, "2 accepted, 0 dropped") || strings.Count(list, th.Main.ID) != 1 {
		t.Errorf("listing:\n%s", list)
	}
	if text := r.details(th.Main.ID); !strings.Contains(text, "State:     running since") || !strings.Contains(text, "Events:    2 accepted and 0 dropped in the last hour, the last on") || !strings.Contains(text, "Runs:      continuously") {
		t.Errorf("details:\n%s", text)
	}

	// Stopped and started by the user.
	if said, err := r.store.StopThread("feed"); err != nil || !strings.Contains(said, "igor -start-thread feed") {
		t.Errorf("%q, %v", said, err)
	}
	r.stepUntil("it stops", func() bool { return r.thread("feed").State.Life == tasks.NotRunning })
	if in, _ := r.store.Inbox(tasks.Seen{}); strings.Contains(in.Text(), "Threads in your config") {
		t.Errorf("the user knows:\n%s", in.Text())
	}
	if questions := r.approve("feed"); len(questions) != 0 {
		t.Errorf("nothing changed, but asked %q", questions)
	}
	r.stepUntil("it runs again", func() bool { return r.thread("feed").State.Life == tasks.IsRunning })
	if r.thread("feed").State.Restarts != 0 {
		t.Error("that is no restart")
	}
}

func TestStoppingTheServerEndsAWait(t *testing.T) {
	r, _ := threadRig(t, continuousThread("sleeper", ""), nil)
	r.write("plugins/sleeper.bas", source("sleeper", `    file_write("awake.txt", "x")
    try
        wait(3600)
    catch e
        file_write("caught.txt", e)
    end try
    file_write("after.txt", "x")`))
	r.approve("feed")
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	r.poll = 5 * time.Millisecond
	go func() { r.Run(ctx); close(done) }()
	for r.read("awake.txt") == "" {
		time.Sleep(time.Millisecond)
	}
	began := time.Now()
	stop()
	<-done
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("it took %s", took)
	}
	if r.read("caught.txt")+r.read("after.txt") != "" {
		t.Error("the script went on")
	}
	if th := r.thread("feed"); th.State.Life != tasks.NotRunning || th.Main.Paused || th.State.LastEnd != "" || !r.heard("thread feed stopped") {
		t.Errorf("%+v", th.State)
	}
}

func TestRestartsWithGrowingWaits(t *testing.T) {
	r, srv := threadRig(t, continuousThread("flaky", `, "max_restarts": 4`), func(cfg *config.Config) { cfg.Tasks.Notify = "post" })
	r.threads.most = 20 * time.Second
	r.write("plugins/flaky.bas", source("flaky", `    file_append("starts.txt", "x")
    if len(file_read("starts.txt")) = 1 then return "done early"
    error("no luck " + str(len(file_read("starts.txt"))))`))
	r.approve("feed")
	for n, wait := range []time.Duration{5, 10, 20, 20} {
		r.stepUntil("it ended", func() bool { return r.thread("feed").State.Life == tasks.Restarting })
		state := r.thread("feed").State
		if got := state.Again.Sub(r.now); got != wait*time.Second || state.Restarts != n {
			t.Errorf("end %d: again in %s, %d restarts", n+1, got, state.Restarts)
		}
		if n == 0 && state.LastEnd != "it came to its end by itself and returned: done early" {
			t.Errorf("why: %q", state.LastEnd)
		}
		r.pass(wait*time.Second - time.Millisecond)
		r.settle()
		if got := len(r.read("starts.txt")); got != n+1 {
			t.Errorf("started too early: %d", got)
		}
		r.pass(time.Millisecond)
	}
	r.stepUntil("it gives up", func() bool { return r.thread("feed").Main.Paused })
	r.settle()
	reason := r.thread("feed").Main.PausedReason
	if len(r.read("starts.txt")) != 5 || !strings.Contains(reason, "ended 5 times in a row") || !strings.Contains(reason, "no luck 5") {
		t.Errorf("%q, %q", r.read("starts.txt"), reason)
	}
	if got := srv.all(); len(got) != 1 || got[0]["status"] != "paused" || !strings.Contains(got[0]["text"].(string), "run: igor -start-thread feed") || strings.Contains(got[0]["text"].(string), "unpause") {
		t.Errorf("sent %v", got)
	}

	// It is the user's to start it again, and then it is counted anew.
	if questions := r.approve("feed"); len(questions) != 0 {
		t.Errorf("asked %q", questions)
	}
	r.stepUntil("it ended again", func() bool { return r.thread("feed").State.Life == tasks.Restarting })
	if got := r.thread("feed").State.Again.Sub(r.now); got != 5*time.Second {
		t.Errorf("again in %s", got)
	}
}

func TestRunningWellResetsTheWait(t *testing.T) {
	r, _ := threadRig(t, continuousThread("flaky", ""), nil)
	r.write("plugins/flaky.bas", source("flaky", `    file_append("starts.txt", "x")
    while not file_exists("end.txt")
        wait(0.005)
    wend
    error("oh")`))
	r.approve("feed")
	r.write("end.txt", "x")
	r.stepUntil("the first end", func() bool { return r.thread("feed").State.Life == tasks.Restarting })
	r.pass(5 * time.Second)
	r.stepUntil("the second", func() bool {
		s := r.thread("feed").State
		return s.Life == tasks.Restarting && s.Again.Sub(r.now) == 10*time.Second
	})
	os.Remove(filepath.Join(r.cfg.Workspace, "end.txt"))
	r.pass(10 * time.Second)
	r.stepUntil("it runs", func() bool { return len(r.read("starts.txt")) == 3 })
	r.pass(11 * time.Minute)
	r.write("end.txt", "x")
	r.stepUntil("the third", func() bool { s := r.thread("feed").State; return s.Life == tasks.Restarting })
	if got := r.thread("feed").State.Again.Sub(r.now); got != 5*time.Second {
		t.Errorf("again in %s", got)
	}
}

func TestAChangeWhileItRuns(t *testing.T) {
	r, _ := threadRig(t, continuousThread("feeder", ""), func(cfg *config.Config) {
		// Neither counts for threads.
		cfg.Tasks.ConfirmSchedules, cfg.Tasks.AutoApprove = false, []config.Change{config.PluginChanges}
	})
	r.write("plugins/feeder.bas", feeder)
	if questions := r.approve("feed"); len(questions) != 1 {
		t.Fatalf("asked %q", questions)
	}
	r.stepUntil("it runs", func() bool { return r.thread("feed").State.Life == tasks.IsRunning })

	// While a prompt task is at work on it, the approved version goes on.
	r.edits.add("t-1", "plugins/feeder.bas")
	r.write("plugins/feeder.bas", feeder+"\n' another\n")
	for range 5 {
		r.settle()
	}
	if r.thread("feed").Main.Paused || r.threads.all[0].run == nil {
		t.Error("stopped too early")
	}
	r.edits.over()
	r.stepUntil("it is stopped", func() bool { return r.thread("feed").Main.Paused })
	r.settle()
	th := r.thread("feed")
	if r.threads.all[0].run != nil || th.State.Life != tasks.NotRunning || !strings.Contains(th.Main.PausedReason, "was changed after") || !strings.Contains(th.Main.PausedReason, "To carry on, run: igor -start-thread feed") || len(th.Main.Changes) != 1 {
		t.Errorf("%+v", th.Main)
	}
	if questions := r.approve("feed"); len(questions) != 1 || !strings.Contains(questions[0], "+ ' another") || !strings.Contains(questions[0], "is not the version you approved before") {
		t.Errorf("asked %q", questions)
	}
	r.stepUntil("it runs again", func() bool { return r.thread("feed").State.Life == tasks.IsRunning })
}

const runRule = `{"feed": {"plugin": "feeder", "events": {"do": "run", "plugin": "handle", "args": {"mark": 12345678901234567}}}}`

// handle writes down what it was given.
var handle = source("handle", `    let e = args["event"]
    file_append("handled.txt", e["text"] + "," + e["id"] + "," + json_stringify(e["data"]) + "," + e["thread"] + "," + e["time"] + "," + str(args["mark"]) + "\n")
    if e["text"] = "bad" then error("cannot")
    return "handled " + e["text"]`)

func TestEventsForAPlugin(t *testing.T) {
	r, _ := threadRig(t, runRule, nil)
	r.write("plugins/feeder.bas", feeder)
	r.write("plugins/handle.bas", handle)
	questions := r.approve("feed")
	if len(questions) != 2 || !strings.Contains(questions[0], "gives the events of a thread to a plugin") || !strings.Contains(questions[1], "each is given to the plugin handle") {
		t.Fatalf("asked %q", questions)
	}
	r.write("feed.txt", `"one"`+"\n"+`{"text": "two", "id": "x", "data": {"n": 1}}`+"\n"+`"three"`)
	r.stepUntil("all are handled", func() bool {
		return strings.Count(r.read("handled.txt"), "\n") == 3 && len(r.thread("feed").State.Pending) == 0
	})
	at := ",feed,2026-12-24T09:00:00Z,12345678901234567\n"
	if got := r.read("handled.txt"); got != "one,,null"+at+`two,x,{"n":1}`+at+"three,,null"+at {
		t.Errorf("got %q", got)
	}
	th := r.thread("feed")
	task := r.task(th.Handlers[0].LastTaskID)
	if task.Result != "handled three" || task.Event == nil || task.Event.Number != 3 || th.Handlers[0].Runs != 3 {
		t.Errorf("%+v", task)
	}
	// No model with tools gets to see the event itself.
	text, _ := r.store.DetailsForModel(task.ID)
	if strings.Contains(text, `"three"`) || !strings.Contains(text, "one event of the thread feed, which is not shown to you") || !strings.Contains(r.details(task.ID), `"three"`) {
		t.Errorf("details:\n%s", text)
	}
	if in, _ := r.store.Inbox(tasks.Seen{}); !strings.Contains(in.Text(), "for each event of the thread feed): 3 runs, none failed") {
		t.Errorf("inbox:\n%s", in.Text())
	}

	// Its plugin is changed: the thread stops, and an event that came is kept for the
	// version that is approved.
	r.store.UpdateSchedule(th.Handlers[0].ID, func(sch *tasks.Schedule) error { sch.Fingerprint = "0123456789abcdef"; return nil })
	r.stepUntil("the thread waits", func() bool { s := r.thread("feed"); return s.Handlers[0].Paused && s.State.Life == tasks.NotRunning })
	r.threads.all[0].take(context.Background(), plugin.Event{Text: "four"})
	r.settle()
	if len(r.thread("feed").State.Pending) != 1 || r.thread("feed").Main.Paused {
		t.Errorf("%+v", r.thread("feed").State)
	}
	r.approve("feed")
	r.stepUntil("the event is handled", func() bool {
		return strings.Contains(r.read("handled.txt"), "four") && len(r.thread("feed").State.Pending) == 0
	})
}

func TestAnEventWhosePluginWasNotRun(t *testing.T) {
	r, _ := threadRig(t, runRule, nil)
	r.write("plugins/feeder.bas", source("feeder", `while true
wait(1)
wend`))
	r.write("plugins/handle.bas", handle)
	r.approve("feed")
	r.settle()
	th := r.threads.all[0]
	th.take(context.Background(), plugin.Event{Text: "one"})
	// The change comes when its task is in the queue already.
	th.runHandler(r.thread("feed").Handlers[0], r.thread("feed").State.Pending[0])
	r.write("plugins/handle.bas", handle+"\n' new")
	r.stepUntil("the thread waits", func() bool { return r.thread("feed").Handlers[0].Paused })
	r.settle()
	if got := r.thread("feed").State.Pending; len(got) != 1 || r.read("handled.txt") != "" || !r.task(got[0].TaskID).NotRun {
		t.Fatalf("%+v", got)
	}
	r.approve("feed")
	r.stepUntil("the event is handled", func() bool {
		return strings.HasPrefix(r.read("handled.txt"), "one,") && len(r.thread("feed").State.Pending) == 0
	})
	if strings.Count(r.read("handled.txt"), "\n") != 1 {
		t.Errorf("handled %q", r.read("handled.txt"))
	}
}

func TestEventsAfterAServerWasKilled(t *testing.T) {
	r, srv := threadRig(t, continuousThread("quiet", ""), nil)
	r.write("plugins/quiet.bas", source("quiet", `while true
wait(1)
wend`))
	r.approve("feed")
	r.settle()
	th := r.threads.all[0]
	th.take(context.Background(), plugin.Event{Text: "on its way", ID: "a"})
	th.take(context.Background(), plugin.Event{Text: "next", ID: "b"})
	r.stopThreads()
	th.change(func(s *tasks.ThreadState) { s.Life = tasks.IsRunning; s.Pending[0].Sending = true })

	r = r.restarted()
	defer r.stopThreads()
	r.stepUntil("the other is sent", func() bool { return len(srv.all()) == 1 && len(r.thread("feed").State.Pending) == 0 })
	if state := r.thread("feed").State; eventTexts(srv) != "next" || len(state.Failures) != 1 || !strings.Contains(state.Failures[0].Error, "may or may not have arrived") {
		t.Errorf("sent %q, %+v", eventTexts(srv), state.Failures)
	}
	if in, _ := r.store.Inbox(tasks.Seen{}); !strings.Contains(in.Text(), "feed ("+r.thread("feed").Main.ID+"): 1 event could not be sent through post") {
		t.Errorf("inbox:\n%s", in.Text())
	}
	// Ids are remembered.
	for id, want := range map[string]string{"a": plugin.Duplicate, "b": plugin.Duplicate, "c": ""} {
		if v, err := r.threads.all[0].take(context.Background(), plugin.Event{Text: "x", ID: id}); err != nil || v.Reason != want {
			t.Errorf("%s: %+v, %v", id, v, err)
		}
	}

	// A task that was queued for the event, just before.
	r2, _ := threadRig(t, runRule, nil)
	r2.write("plugins/feeder.bas", source("feeder", "while true\nwait(1)\nwend"))
	r2.write("plugins/handle.bas", handle)
	r2.approve("feed")
	r2.settle()
	r2.threads.all[0].take(context.Background(), plugin.Event{Text: "once"})
	r2.store.EnqueueEvent(r2.thread("feed").Handlers[0], r2.thread("feed").State.Pending[0])
	r2.stopThreads()
	r2 = r2.restarted()
	defer r2.stopThreads()
	r2.stepUntil("it is handled", func() bool { return len(r2.thread("feed").State.Pending) == 0 })
	if got := r2.read("handled.txt"); strings.Count(got, "once") != 1 {
		t.Errorf("handled %q", got)
	}
}

func TestTheHourlyLimit(t *testing.T) {
	r, srv := threadRig(t, continuousThread("quiet", `, "max_per_hour": 2`), nil)
	r.write("plugins/quiet.bas", source("quiet", "while true\nwait(1)\nwend"))
	r.approve("feed")
	r.settle()
	th := r.threads.all[0]
	give := func(n int) (accepted int) {
		for i := range n {
			if v, _ := th.take(context.Background(), plugin.Event{Text: fmt.Sprint("e", i)}); v.Accepted {
				accepted++
			} else if v.Reason != plugin.OverLimit {
				t.Errorf("%+v", v)
			}
		}
		return accepted
	}
	if n := give(10); n != 2 {
		t.Errorf("%d accepted", n)
	}
	r.stepUntil("three are sent", func() bool { return len(srv.all()) == 3 && len(r.thread("feed").State.Pending) == 0 })
	if got := srv.all(); got[2]["status"] != "message" || !strings.Contains(got[2]["text"].(string), "reports more events than it may: 2 in an hour") {
		t.Errorf("sent %v", got)
	}
	r.pass(59 * time.Minute)
	if n := give(5); n != 0 {
		t.Errorf("%d accepted", n)
	}
	r.pass(2 * time.Minute)
	if n := give(5); n != 2 {
		t.Errorf("%d accepted after an hour", n)
	}
	r.stepUntil("they are sent, and no notice", func() bool { return len(srv.all()) == 5 && len(r.thread("feed").State.Pending) == 0 })
	r.pass(5 * time.Second)
	r.settle()
	if in, _ := r.store.Inbox(tasks.Seen{}); !strings.Contains(in.Text(), "16 of its events were dropped") {
		t.Errorf("inbox:\n%s", in.Text())
	}
	if !strings.Contains(r.store.Listing(), "2 accepted, 8 dropped") {
		t.Errorf("listing:\n%s", r.store.Listing())
	}
}

func TestWhereEmitAndWaitAreNotThere(t *testing.T) {
	r, srv := threadRig(t, continuousThread("feeder", ""), nil)
	r.write("plugins/feeder.bas", feeder)
	r.approve("feed")
	r.stopThreads()
	r.write("plugins/other.bas", source("other", `return json_stringify(emit("x"))`))
	r.write("plugins/waits.bas", source("waits", `wait(1)`))
	other, waits := r.enqueue(pluginWork("other", `{}`)), r.enqueue(pluginWork("waits", `{}`))
	// Nor in a plugin that a model runs, even if it is that of a thread.
	r.write("feed.txt", `"from the model"`)
	r.model = &scriptedModel{replies: []llm.Message{call("run_plugin", map[string]any{"name": "feeder", "args": map[string]any{}}), say("ok")}}
	r.enqueue(promptWork("x"))
	r.store.StopThread("feed")
	r.settle()
	if got := r.task(other).Result; got != `{"accepted":false,"reason":"not a thread"}` {
		t.Errorf("got %s", got)
	}
	if got := r.task(waits).Error; !strings.Contains(got, "wait can only be used in a plugin that igor-server runs without end") {
		t.Errorf("got %s", got)
	}
	if got := strings.Join(r.model.results, ""); !strings.Contains(got, "Nothing came of them") || !strings.Contains(got, `"from the model"`) || !strings.Contains(got, "wait can only be used") {
		t.Errorf("the model read %s", got)
	}
	if len(srv.all()) != 0 || len(r.thread("feed").State.Pending) != 0 {
		t.Error("an event got through")
	}
}

func TestSecretsInEventsAndInTheirPlugins(t *testing.T) {
	r, srv := threadRig(t, continuousThread("leaky", ""), nil)
	os.WriteFile(r.cfg.SecretsPath(), []byte(`{"token": {"value": "abcdefgh12345678"}}`), 0o600)
	r.write("plugins/leaky.bas", source("leaky", `    let s = secret("token")
    emit({"text": "the key is " + s, "data": {"k": [s]}})
    while true
        wait(1)
    wend`))
	questions := r.approve("feed")
	if len(questions) != 2 || !strings.Contains(questions[0], "Uses secret: token") || !strings.Contains(questions[1], "WARNING") {
		t.Fatalf("asked %q", questions)
	}
	r.stepUntil("it is sent", func() bool { return len(srv.all()) == 1 })
	if got := eventTexts(srv); strings.Contains(got, "abcdefgh") || !strings.Contains(got, "the key is ") {
		t.Errorf("sent %q", got)
	}
	r.stopThreads()
	// The approval is taken back.
	os.Remove(filepath.Join(r.cfg.TaskDir(), "secret-uses.json"))
	r = r.restarted()
	r.settle()
	if th := r.thread("feed"); !th.Main.Paused || !strings.Contains(th.Main.PausedReason, "the user has not approved") {
		t.Errorf("%+v", th.Main)
	}
}

func TestAThreadTakenOutOfTheConfig(t *testing.T) {
	r, _ := threadRig(t, runRule, nil)
	r.write("plugins/feeder.bas", feeder)
	r.write("plugins/handle.bas", handle)
	r.approve("feed")
	r.settle()
	r.stopThreads()
	kept := r.schedule("handle", `{"event": {}}`, "1h")

	withThreads(t, strings.Replace(runRule, `"feeder"`, `"other"`, 1))(&r.cfg)
	r = r.restarted()
	r.settle()
	if th := r.thread("feed"); !th.Main.Paused || th.Main.Fingerprint != "" || th.Handlers[0].Paused || !strings.Contains(th.Main.PausedReason, "Before, the config named feeder") {
		t.Errorf("another plugin has to be approved: %+v", th.Main)
	}
	r.cfg.Threads = nil
	r = r.restarted()
	r.settle()
	if all := r.store.Schedules(); len(all) != 1 || all[0].ID != kept || !r.heard("the thread feed is not in the config any more") {
		t.Errorf("left: %v", all)
	}
	if _, err := os.Stat(filepath.Join(r.cfg.TaskDir(), "threads", "feed.json")); err == nil {
		t.Error("its state is still there")
	}
}

func TestWithoutThreadsNothingIsDifferent(t *testing.T) {
	r := newRig(t, nil)
	r.write("plugins/tick.bas", tick)
	id := r.schedule("tick", `{}`, "1h")
	r.pass(time.Hour)
	r.settle()
	data, _ := os.ReadFile(filepath.Join(r.cfg.TaskDir(), "schedules", id+".json"))
	task, _ := os.ReadFile(filepath.Join(r.cfg.TaskDir(), "queue", r.sched(id).LastTaskID+".json"))
	for _, word := range []string{"thread", "role", "paused_at", "event", "stopped"} {
		if strings.Contains(string(data)+string(task), word) || strings.Contains(strings.ToLower(r.store.Listing()), "thread") {
			t.Errorf("there is %q:\n%s%s", word, data, task)
		}
	}
	if _, err := os.Stat(filepath.Join(r.cfg.TaskDir(), "threads")); err == nil {
		t.Error("a folder was made")
	}
}

// What is collected of a run, or counted, must not add up while it lasts.
func TestALongRunKeepsNothing(t *testing.T) {
	r, _ := threadRig(t, continuousThread("busy", ""), func(cfg *config.Config) { cfg.Limits.MaxIterations = 100 })
	r.write("plugins/busy.bas", source("busy", `    let n = 0
    while n < 20000
        n++
        if n mod 100 = 0 then
            print "line " + str(n)
            notify("x")
            wait(0)
        endif
    wend
    return "all of them"`))
	r.approve("feed")
	r.stepUntil("it ended", func() bool { return r.thread("feed").State.LastEnd != "" })
	if got := r.thread("feed").State.LastEnd; got != "it came to its end by itself and returned: all of them" {
		t.Errorf("ended with %q", got) // and not with what it printed, nor at the limit on loops
	}
	log, _ := os.ReadFile(filepath.Join(r.cfg.PluginLogDir(), "busy.log"))
	if strings.Count(string(log), "\n") != 200 || !strings.Contains(string(log), "line 20000") {
		t.Errorf("%d lines in the log", strings.Count(string(log), "\n"))
	}
}

func TestAPluginThatNeverWaits(t *testing.T) {
	r, _ := threadRig(t, continuousThread("spin", ""), nil)
	r.threads.busy = 20 * time.Millisecond
	r.write("plugins/spin.bas", source("spin", "while true\nlet x = 1\nwend"))
	r.approve("feed")
	r.stepUntil("the user is told", func() bool { return !r.thread("feed").State.BusySince.IsZero() })
	r.store.SetServerCheck(func() bool { return true })
	if !strings.Contains(r.store.Listing(), "but has not called wait() or ws_read() since") || r.thread("feed").State.Life != tasks.IsRunning {
		t.Errorf("listing:\n%s", r.store.Listing())
	}
	r.store.StopThread("feed") // which works in such a loop too
	r.stepUntil("it stops", func() bool { return r.thread("feed").State.Life == tasks.NotRunning })
}

// The example in the documentation, word for word.
func TestTheExampleOfAThreadInTheDocs(t *testing.T) {
	page, err := os.ReadFile("../../docs/threads.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, _ := strings.Cut(string(page), "\n`workspace/plugins/watch_lines.bas`:\n\n```basic\n")
	code, _, _ := strings.Cut(rest, "```")
	_, rest, _ = strings.Cut(string(page), "3. Add the thread to `igor.json`:\n\n   ```json\n")
	settings, _, _ := strings.Cut(rest, "```")
	var given struct {
		Threads json.RawMessage `json:"threads"`
	}
	if err := json.Unmarshal([]byte(settings), &given); err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(given.Threads), `"path"`, `"seconds": 0.01, "path"`, 1)
	r, srv := threadRig(t, text, func(cfg *config.Config) { cfg.Destinations = places() })
	r.write("plugins/watch_lines.bas", code)
	r.approve("errors")
	add := func(more string) { r.write("app.log", r.read("app.log")+more) }
	sent := func(want string) {
		t.Helper()
		r.stepUntil("sent "+want, func() bool {
			return len(srv.all()) > strings.Count(want, "|") && len(r.thread("errors").State.Pending) == 0
		})
		if eventTexts(srv) != want {
			t.Errorf("sent %q, want %q", eventTexts(srv), want)
		}
	}
	notes := func() string { return r.read("watch_lines/app.log ERROR.json") }

	// The file is not there at first. Then every line in it is new.
	r.stepUntil("it watches", func() bool { return notes() != "" })
	add("ERROR one\nfine\nERROR tw")
	sent("ERROR one")
	add("o\nERROR two\r\n") // the same text again is another line
	want := "ERROR one|ERROR two|ERROR two␍"
	r.stepUntil("three are sent", func() bool { return len(srv.all()) == 3 })
	want = eventTexts(srv)
	if !strings.HasPrefix(want, "ERROR one|ERROR two|ERROR two") {
		t.Fatalf("sent %q", want)
	}
	if got := sentTo(t, srv); got != "event ops, event ops, event ops" {
		t.Errorf("sent to %s", got)
	}

	// Replaced by a longer file, with the first line the same.
	r.write("app.log", "ERROR one\n"+strings.Repeat("a new file\n", 10))
	want += "|ERROR one"
	sent(want)
	// Cut short.
	r.write("app.log", "ERROR short\n")
	want += "|ERROR short"
	sent(want)
	// Gone for a while.
	os.Remove(filepath.Join(r.cfg.Workspace, "app.log"))
	r.settle()

	// Lines from while igor-server was not running, and none again.
	r.stopThreads()
	r.write("app.log", "ERROR short\nERROR meanwhile\n")
	r = r.restarted()
	defer func() { r.stopThreads() }()
	want += "|ERROR meanwhile"
	sent(want)

	// Killed after the events were taken and before the notes were written.
	r.stopThreads()
	old := notes()
	add("ERROR last\n")
	r = r.restarted()
	want += "|ERROR last"
	sent(want)
	r.stepUntil("the notes are written", func() bool { return notes() != old })
	r.stopThreads()
	r.write("watch_lines/app.log ERROR.json", old)
	r = r.restarted()
	r.stepUntil("it has caught up", func() bool { return notes() != old })
	add("ERROR really last\n")
	sent(want + "|ERROR really last")
	if th := r.thread("errors"); th.Main.Paused || th.State.LastEnd != "" {
		t.Errorf("it had trouble: %+v", th.State.LastEnd)
	}
}

func TestTheExampleLeavesOutWhatWasThere(t *testing.T) {
	page, _ := os.ReadFile("../../docs/threads.md")
	_, rest, _ := strings.Cut(string(page), "\n`workspace/plugins/watch_lines.bas`:\n\n```basic\n")
	code, _, _ := strings.Cut(rest, "```")
	r, srv := threadRig(t, continuousThread("watch_lines", `, "args": {"path": "a/b.log", "word": "x", "seconds": 0.01}`), nil)
	r.write("plugins/watch_lines.bas", code)
	r.write("a/b.log", "x old\nx ol")
	r.approve("feed")
	r.stepUntil("it watches", func() bool { return r.read("watch_lines/a_b.log x.json") != "" })
	r.write("a/b.log", "x old\nx older\nx new\n")
	r.stepUntil("two are sent", func() bool { return len(srv.all()) == 2 })
	if eventTexts(srv) != "x older|x new" {
		t.Errorf("sent %q", eventTexts(srv))
	}
}
