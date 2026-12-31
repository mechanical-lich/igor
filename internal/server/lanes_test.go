package server

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/agent"
	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// steered is a model that gives each reply only when the test says so. Between
// two requests everything the reply asked for has been done, so the test knows
// exactly how far a prompt task has got.
type steered struct {
	t     *testing.T
	asked chan struct{}
	reply chan llm.Message
}

func (r *rig) steer() *steered {
	m := &steered{r.t, make(chan struct{}), make(chan llm.Message)}
	r.newModel = func(config.Config) llm.Client { return m }
	return m
}

func (m *steered) Chat(ctx context.Context, _ []llm.Message, _ []llm.ToolDef) (llm.Message, error) {
	select {
	case m.asked <- struct{}{}:
	case <-ctx.Done():
		return llm.Message{}, ctx.Err()
	}
	select {
	case reply := <-m.reply:
		reply.Role = llm.RoleAssistant
		return reply, nil
	case <-ctx.Done():
		return llm.Message{}, ctx.Err()
	}
}

// waits returns once the model has been asked for its next reply.
func (m *steered) waits() {
	m.t.Helper()
	select {
	case <-m.asked:
	case <-time.After(20 * time.Second):
		m.t.Fatal("the model was not asked anything")
	}
}

// does has the model call a tool and returns once that has been done.
func (m *steered) does(name string, args map[string]any) {
	m.t.Helper()
	m.reply <- call(name, args)
	m.waits()
}

func (m *steered) saves(path, text string) {
	m.t.Helper()
	m.does("write_file", map[string]any{"path": path, "content": text})
}

// beginPrompt starts a prompt task and returns when the model has been asked.
func (r *rig) beginPrompt(m *steered, text string) string {
	r.t.Helper()
	id := r.enqueue(promptWork(text))
	r.Step(context.Background())
	m.waits()
	return id
}

// until waits for something a script does, which it says by writing a file.
func (r *rig) until(path string) {
	r.t.Helper()
	for range 20_000 {
		if _, err := os.Stat(filepath.Join(r.cfg.Workspace, path)); err == nil {
			return
		}
		time.Sleep(time.Millisecond)
	}
	r.t.Fatalf("%s was never written", path)
}

// slow is a plugin that says when it begins and ends, and in between waits for
// the test to write carry_on.
var slow = source("slow", `    file_append("order.txt", "begin ")
    file_write("going", "")
    while not file_exists("carry_on")
    wend
    file_append("order.txt", "end ")
    return "finished"`)

func patient(c *config.Config) {
	c.Limits.MaxIterations = 1 << 40
	c.Limits.ToolTimeoutSeconds = 20
}

func (r *rig) wantStatus(id string, want tasks.Status) {
	r.t.Helper()
	if got := r.task(id); got.Status != want {
		r.t.Errorf("task %s is %s, want %s: %+v", id, got.Status, want, got)
	}
}

func TestSchedulesRunOnTimeBesideAPrompt(t *testing.T) {
	r := newRig(t, nil)
	r.write("plugins/tick.bas", tick)
	id := r.schedule("tick", "", "15m")
	m := r.steer()
	long := r.beginPrompt(m, "take two hours")
	r.now = r.now.Add(time.Second)
	next := r.enqueue(promptWork("wait your turn"))

	for n := 1; n <= 8; n++ {
		r.now = r.now.Add(15 * time.Minute)
		r.settlePlugins()
		if got := r.read("ticks.txt"); got != strings.Repeat("x", n) {
			t.Fatalf("after %d intervals the file holds %q", n, got)
		}
		last := r.task(r.sched(id).LastTaskID)
		if !last.Started.Equal(last.Created) {
			t.Errorf("run %d was late: %+v", n, last)
		}
	}
	r.wantStatus(long, tasks.Running)
	r.wantStatus(next, tasks.Queued) // two prompts never run together

	m.reply <- say("done")
	r.prompts.wait()
	r.wantStatus(long, tasks.Done)
	r.wantStatus(next, tasks.Queued)
	r.Step(context.Background())
	m.waits()
	r.wantStatus(next, tasks.Running)
	m.reply <- say("done too")
	r.settle()
	r.wantStatus(next, tasks.Done)
}

func TestPluginsDoNotOverlap(t *testing.T) {
	r := newRig(t, patient)
	r.write("plugins/slow.bas", slow)
	r.enqueue(pluginWork("slow", ""))
	r.now = r.now.Add(time.Second)
	second := r.enqueue(pluginWork("slow", ""))
	r.Step(context.Background())
	r.until("going")
	if r.Step(context.Background()) {
		t.Error("something was started in a lane that is not free")
	}
	r.wantStatus(second, tasks.Queued)
	r.write("carry_on", "")
	r.settle()
	if got := r.read("order.txt"); got != "begin end begin end " {
		t.Errorf("order: %q", got)
	}
}

func TestCancellingInOneLaneLeavesTheOther(t *testing.T) {
	r := newRig(t, patient)
	r.write("plugins/slow.bas", slow)
	m := r.steer()
	prompt := r.beginPrompt(m, "x")
	script := r.enqueue(pluginWork("slow", ""))
	r.Step(context.Background())
	r.until("going")

	chat := tasks.Open(r.cfg.TaskDir())
	chat.Cancel(script)
	r.plugins.wait()
	r.wantStatus(script, tasks.Cancelled)
	r.wantStatus(prompt, tasks.Running)

	os.Remove(filepath.Join(r.cfg.Workspace, "going"))
	script = r.enqueue(pluginWork("slow", ""))
	r.Step(context.Background())
	r.until("going")
	chat.Cancel(prompt)
	r.prompts.wait()
	r.wantStatus(prompt, tasks.Cancelled)
	r.wantStatus(script, tasks.Running)
	r.write("carry_on", "")
	r.settle()
	r.wantStatus(script, tasks.Done)
}

func TestStoppingWithBothLanesBusy(t *testing.T) {
	r := newRig(t, patient)
	r.write("plugins/slow.bas", slow)
	m := r.steer()
	prompt, script := r.enqueue(promptWork("x")), r.enqueue(pluginWork("slow", ""))
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	over := make(chan struct{})
	go func() { defer close(over); r.Run(ctx) }()
	m.waits()
	r.until("going")
	stop()
	for range 20_000 {
		if r.task(prompt).Status != tasks.Running {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if got := r.task(prompt); got.Status != tasks.Failed || !strings.Contains(got.Error, "interrupted") {
		t.Errorf("prompt: %+v", got)
	}
	select {
	case <-over:
		t.Error("the server stopped with a plugin still running")
	default:
	}
	r.wantStatus(script, tasks.Running)
	r.write("carry_on", "")
	<-over
	if got := r.task(script); got.Status != tasks.Done || got.Result != "finished" {
		t.Errorf("plugin: %+v", got)
	}
}

func TestRecoveryInBothLanes(t *testing.T) {
	r := newRig(t, nil)
	r.write("plugins/tick.bas", tick)
	plug, prompt := r.schedule("tick", "", "1h"), r.schedulePrompt("x", tasks.Timing{Every: "1h"})
	for _, c := range []struct {
		work tasks.Work
		sch  string
	}{{pluginWork("tick", ""), plug}, {promptWork("x"), prompt}} {
		left, err := r.store.Enqueue(c.work, c.sch)
		if err != nil {
			t.Fatal(err)
		}
		r.store.UpdateTask(left.ID, func(t *tasks.Task) error { t.Status = tasks.Running; return nil })
	}
	r.Recover()
	r.settle()
	for _, task := range r.store.Tasks() {
		r.wantStatus(task.ID, tasks.Failed)
	}
	for _, id := range []string{plug, prompt} {
		if got := r.sched(id); got.Runs != 1 || got.FailedRuns != 1 || got.Failures != 0 || got.Paused {
			t.Errorf("schedule: %+v", got)
		}
	}
	r.model = &scriptedModel{replies: []llm.Message{say("back")}}
	r.advance(time.Hour) // and both lanes work
	if r.read("ticks.txt") != "x" || r.sched(prompt).LastOutput == nil {
		t.Error("the schedules did not carry on")
	}
}

// Both lanes end a run at about the same time, over and over, while a chat
// changes the same two schedules. Every change has to survive.
func TestNoUpdateIsLost(t *testing.T) {
	r := newRig(t, func(c *config.Config) { c.Tasks.KeepFinished = 0 })
	r.write("plugins/tick.bas", tick)
	r.model = &scriptedModel{}
	const rounds = 40
	for i := range rounds {
		r.model.replies = append(r.model.replies, say(fmt.Sprint("answer ", i+1)))
	}
	plug, prompt := r.schedule("tick", "", "1h"), r.schedulePrompt("x", tasks.Timing{Every: "1h"})

	edited := make(chan struct{})
	go func() {
		defer close(edited)
		chat := tasks.Open(r.cfg.TaskDir())
		for range 100 {
			for _, id := range []string{plug, prompt} {
				if _, err := chat.UpdateSchedule(id, func(s *tasks.Schedule) error { s.Title += "."; return nil }); err != nil {
					t.Error(err)
				}
			}
		}
	}()
	for range rounds {
		r.advance(time.Hour)
		for _, id := range []string{plug, prompt} {
			if _, err := r.store.Task(r.sched(id).LastTaskID); err != nil {
				t.Errorf("the record of the latest run was cleared away: %v", err)
			}
		}
	}
	<-edited
	for _, id := range []string{plug, prompt} {
		if got := r.sched(id); got.Runs != rounds || got.FailedRuns != 0 || got.Paused || strings.Count(got.Title, ".") != 100 {
			t.Errorf("schedule: %+v", got)
		}
	}
	if got := r.sched(prompt).LastOutput.Text; got != fmt.Sprint("answer ", rounds) {
		t.Errorf("latest output %q", got)
	}
}

const (
	helper  = "function helper()\n    return 1\nendfunction\n"
	changed = "\n' changed\n"
)

func TestAPluginBeingChangedIsNotRun(t *testing.T) {
	importing := "import \"helper\"\n" + tick
	for name, c := range map[string]struct {
		path, before, during string
		after                string // "" leaves it as it was during the change
		why                  string
	}{
		"plugin left changed":    {"plugins/tick.bas", importing, importing + changed, "", "its plugin was being changed"},
		"plugin put back":        {"plugins/tick.bas", importing, importing + changed, importing, "its plugin was being changed"},
		"plugin broken, mended":  {"plugins/tick.bas", importing, "function manifest(", importing, "its plugin was being changed"},
		"plugin broken for good": {"plugins/tick.bas", importing, "function manifest(", "", "its plugin was being changed"},
		"import left changed":    {"plugins/lib/helper.bas", helper, helper + changed, "", "plugins/lib/helper.bas, which its plugin imports, was being changed"},
		"import put back":        {"plugins/lib/helper.bas", helper, helper + changed, helper, "plugins/lib/helper.bas, which its plugin imports, was being changed"},
		"manifest added":         {"plugins/lib/helper.json", "", "{}", "", "plugins/lib/helper.json, which its plugin imports, was being changed"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, nil)
			r.write("plugins/lib/helper.bas", helper)
			r.write("plugins/tick.bas", importing)
			r.write("plugins/other.bas", source("other", `    file_append("other.txt", "o")`))
			id := r.schedule("tick", "", "1h")
			r.now = r.now.Add(time.Second) // so that the held run is ahead in the queue
			r.schedule("other", "", "1h")
			tool, _ := r.openPlugins().Lookup("tick")
			m := r.steer()
			prompt := r.beginPrompt(m, "improve the report")

			// Until the task touches it, it runs.
			r.now = r.now.Add(time.Hour)
			r.settlePlugins()
			if r.read("ticks.txt") != "x" {
				t.Fatal("a plugin nobody was changing did not run")
			}

			m.saves(c.path, c.during)
			once := r.once(pluginWork("tick", ""), 0, tool.Fingerprint())
			r.now = r.now.Add(time.Hour)
			r.settlePlugins()
			var held *tasks.Task
			for _, task := range r.store.Unfinished() {
				if task.ScheduleID == id {
					held = task
				}
			}
			if held == nil || !held.HeldBack() || !strings.Contains(held.Held, c.why) || !strings.Contains(held.Held, prompt) {
				t.Fatalf("the run should be waiting: %+v", held)
			}
			if !r.task(once).HeldBack() {
				t.Errorf("the one-off should be waiting: %+v", r.task(once))
			}
			if got := r.read("other.txt"); got != "oo" {
				t.Errorf("another plugin should not be held up, but ran %d times", len(got))
			}
			detail, _ := r.store.Details(id)
			for where, text := range map[string]string{"-tasks": r.store.Listing(), "inbox": r.inbox(), "schedule": detail} {
				if !strings.Contains(strings.ToLower(text), "held back") || !strings.Contains(text, c.why) {
					t.Errorf("%s does not say why:\n%s", where, text)
				}
			}
			if !r.said(held.ID + " (tick) is held back: ") {
				t.Errorf("events: %q", r.events)
			}

			// The next slot passes too, and putting the text back is not enough
			// while the task may still write.
			if c.after != "" {
				m.saves(c.path, c.after)
			}
			r.now = r.now.Add(time.Hour)
			r.settlePlugins()
			if got := r.read("ticks.txt"); got != "x" {
				t.Fatalf("it ran during the change: %q", got)
			}
			if n := strings.Count(strings.Join(r.events, "\n"), held.ID+" (tick) is held back"); n != 1 {
				t.Errorf("the wait was reported %d times", n)
			}

			r.now = r.now.Add(10 * time.Minute)
			m.reply <- say("done")
			r.settle()
			r.wantStatus(prompt, tasks.Done)
			sch, run := r.sched(id), r.task(held.ID)
			if c.after != "" {
				if got := r.read("ticks.txt"); got != "xxx" || sch.Paused || sch.Runs != 2 {
					t.Errorf("it is as approved, so the run and the one-off should go ahead: %q, %+v", got, sch)
				}
				if !strings.Contains(r.inbox(), "started 1h10m0s late because "+run.Held) {
					t.Errorf("inbox:\n%s", r.inbox())
				}
				return
			}
			if got := r.read("ticks.txt"); got != "x" {
				t.Errorf("code nobody approved ran: %q", got)
			}
			if !sch.Paused || !strings.Contains(sch.PausedReason, run.Held) || run.Status != tasks.Cancelled {
				t.Errorf("schedule: %+v\nrun: %+v", sch, run)
			}
			if got := r.task(once); got.Status != tasks.Failed || !strings.Contains(got.Error, "not run") {
				t.Errorf("one-off: %+v", got)
			}
		})
	}
}

func TestACancelledChangeIsStillCaught(t *testing.T) {
	r := newRig(t, nil)
	r.write("plugins/tick.bas", tick)
	id := r.schedule("tick", "", "1h")
	m := r.steer()
	prompt := r.beginPrompt(m, "x")
	m.saves("plugins/tick.bas", tick+changed)
	r.now = r.now.Add(time.Hour)
	r.settlePlugins()
	r.store.Cancel(prompt)
	r.settle()
	r.wantStatus(prompt, tasks.Cancelled)
	if !r.sched(id).Paused || r.read("ticks.txt") != "" {
		t.Errorf("half a change was left behind and the schedule carried on: %+v", r.sched(id))
	}
}

func TestAHeldRunCanBeCancelled(t *testing.T) {
	r := newRig(t, nil)
	r.write("plugins/tick.bas", tick)
	id := r.schedule("tick", "", "1h")
	m := r.steer()
	r.beginPrompt(m, "x")
	m.saves("plugins/tick.bas", tick)
	r.now = r.now.Add(time.Hour)
	r.settlePlugins()
	r.store.Cancel(id)
	m.reply <- say("done")
	r.settle()
	if r.read("ticks.txt") != "" || strings.Contains(r.inbox(), "eld back") {
		t.Errorf("ran %q; inbox:\n%s", r.read("ticks.txt"), r.inbox())
	}
}

// A chat is another program, so the server does not see it at work. The approval
// rule alone keeps what it has not finished from running.
func TestAPluginAChatIsChangingIsNotRun(t *testing.T) {
	r := newRig(t, nil)
	r.write("plugins/tick.bas", tick)
	id := r.schedule("tick", "", "1h")
	m := &steered{t, make(chan struct{}), make(chan llm.Message)}
	chat := agent.New(m, r.openPlugins(), r.cfg.Limits, agent.Observer{})
	chat.UseTasks(agent.TaskOptions{
		Store: r.store, Limits: r.cfg.Tasks, ServerRunning: func() bool { return true },
		Confirm: func(context.Context, string) (bool, error) { return true, nil },
	})
	over := make(chan error)
	go func() { _, err := chat.Send(context.Background(), "improve it"); over <- err }()
	m.waits()
	m.saves("plugins/tick.bas", strings.Replace(tick, `"x"`, `"unfinished"`, 1))
	r.advance(time.Hour)
	if r.read("ticks.txt") != "" || !r.sched(id).Paused {
		t.Fatalf("ran %q: %+v", r.read("ticks.txt"), r.sched(id))
	}

	// Finished and approved in the same turn, it runs from its next slot.
	m.saves("plugins/tick.bas", strings.Replace(tick, `"x"`, `"y"`, 1))
	m.does("resume_schedule", map[string]any{"id": id})
	m.reply <- say("done")
	if err := <-over; err != nil {
		t.Fatal(err)
	}
	r.advance(time.Hour)
	if got := r.read("ticks.txt"); got != "y" || r.sched(id).Paused {
		t.Errorf("ran %q: %+v", got, r.sched(id))
	}
}

// Loading a script runs whatever it has outside its functions, and manifest().
// For a plugin task that must not happen to code nobody approved.
func TestOnlyTheApprovedPluginIsLoaded(t *testing.T) {
	leave := func(mark string) string { return "file_append(\"loaded.txt\", \"" + mark + " \")\n" }
	r := newRig(t, nil)
	r.write("plugins/tick.bas", tick)
	r.write("plugins/lib/helper.bas", helper)
	r.write("plugins/uses.bas", "import \"helper\"\n"+source("uses", `    return "used"`))
	id, uses := r.schedule("tick", "", "1h"), r.schedule("uses", "", "1h")
	tool, _ := r.openPlugins().Lookup("tick")

	// Another plugin, one that would take the name, and one that only says it.
	r.write("plugins/other.bas", leave("other")+source("other", `    return "x"`))
	r.write("plugins/a_thief.bas", leave("thief")+tick)
	r.advance(time.Hour)
	if r.read("ticks.txt") != "x" || r.read("loaded.txt") != "" || r.sched(id).Paused {
		t.Fatalf("ticks %q, loaded %q: %+v", r.read("ticks.txt"), r.read("loaded.txt"), r.sched(id))
	}

	once := r.once(pluginWork("tick", ""), 0, tool.Fingerprint())
	r.write("plugins/tick.bas", leave("tick")+tick)
	r.write("plugins/lib/helper.bas", leave("helper")+helper)
	r.advance(time.Hour)
	if got := r.read("loaded.txt"); got != "" || r.read("ticks.txt") != "x" {
		t.Errorf("code nobody approved ran: %q", got)
	}
	for _, id := range []string{id, uses} {
		if got := r.sched(id); !got.Paused || !strings.Contains(got.PausedReason, "was changed") {
			t.Errorf("schedule: %+v", got)
		}
	}
	if got := r.task(once); got.Status != tasks.Failed || !strings.Contains(got.Error, "was changed") {
		t.Errorf("one-off: %+v", got)
	}
}

func TestAPluginMovedToAnotherFileIsHeldBackToo(t *testing.T) {
	r := newRig(t, nil)
	r.write("plugins/tick.bas", tick)
	id := r.schedule("tick", "", "1h")
	m := r.steer()
	r.beginPrompt(m, "tidy up")
	m.does("delete_file", map[string]any{"path": "plugins/tick.bas"})
	r.now = r.now.Add(time.Hour)
	r.settlePlugins()
	if r.sched(id).Paused || !strings.Contains(r.store.Listing(), "its plugin was missing") {
		t.Errorf("%+v\n%s", r.sched(id), r.store.Listing())
	}
	m.saves("plugins/renamed.bas", tick)
	m.reply <- say("done")
	r.settle()
	if r.read("ticks.txt") != "x" || r.sched(id).Paused {
		t.Errorf("the same code under the same name is as approved: %+v", r.sched(id))
	}
}

func TestAPauseSaysWhatChangedAndWhoDidIt(t *testing.T) {
	r := newRig(t, nil)
	r.write("plugins/tick.bas", tick)
	id := r.schedule("tick", "", "1h")
	tool, _ := r.openPlugins().Lookup("tick")
	late := r.onceApproved(pluginWork("tick", ""), 90*time.Minute, tool.Version())
	m := r.steer()
	job, err := r.store.Enqueue(tasks.Work{Kind: tasks.KindPrompt, Title: "Improve it", Prompt: "x"}, "")
	if err != nil {
		t.Fatal(err)
	}
	r.Step(context.Background())
	m.waits()
	m.saves("plugins/tick.bas", tick+changed)
	if got := r.task(job.ID).Wrote; len(got) != 1 || got[0].Path != "plugins/tick.bas" || got[0].Sum != "" {
		t.Errorf("while it is at work, the task's record says %+v", got)
	}
	m.reply <- say("done")
	r.settle()
	r.advance(time.Hour)

	want := "plugins/tick.bas was changed by task " + job.ID + " (Improve it), which ended on Thu 2026-12-24 09:00."
	sch := r.sched(id)
	if !sch.Paused || !strings.Contains(sch.PausedReason, want) || len(sch.Changes) != 1 || sch.Changes[0].TaskID != job.ID {
		t.Fatalf("schedule: %+v", sch)
	}
	detail, _ := r.store.Details(id)
	for where, text := range map[string]string{"inbox": r.inbox(), "-tasks": r.store.Listing(), "-task": detail, "output": strings.Join(r.events, "\n")} {
		if !strings.Contains(text, want) {
			t.Errorf("%s lacks who did it:\n%s", where, text)
		}
	}
	// A one-off has nobody to wait for, but says the same.
	r.advance(time.Hour)
	if got := r.task(late); got.Status != tasks.Failed || !strings.Contains(got.Error, want) || len(got.Changes) != 1 {
		t.Errorf("one-off: %+v", got)
	}
}

func TestAChangeByHandIsNotBlamedOnATask(t *testing.T) {
	r := newRig(t, nil)
	r.write("plugins/tick.bas", tick)
	id := r.schedule("tick", "", "1h")
	m := r.steer()
	r.beginPrompt(m, "x")
	m.saves("plugins/tick.bas", tick+changed)
	m.reply <- say("done")
	r.settle()
	r.write("plugins/tick.bas", tick+changed+changed)
	when := time.Date(2026, 12, 24, 9, 30, 0, 0, time.UTC)
	os.Chtimes(filepath.Join(r.cfg.Workspace, "plugins", "tick.bas"), when, when)
	r.advance(time.Hour)
	if got := r.sched(id); !strings.Contains(got.PausedReason, "by a chat or by hand, as far as igor knows; the file was last changed on Thu 2026-12-24 09:30") || got.Changes[0].TaskID != "" {
		t.Errorf("schedule: %+v", got)
	}
}

func TestSchedulesWithoutACopy(t *testing.T) {
	r := newRig(t, nil)
	r.write("plugins/tick.bas", tick)
	tool, _ := r.openPlugins().Lookup("tick")
	old, err := r.store.AddSchedule(pluginWork("tick", ""), tasks.Timing{Every: "1h"}, version(tool.Fingerprint()), 20)
	if err != nil {
		t.Fatal(err)
	}
	byHand, _ := r.store.AddSchedule(pluginWork("tick", ""), tasks.Timing{Every: "24h"}, version(""), 20)

	// Changed before it ever ran again: there is nothing to compare with.
	r.write("plugins/tick.bas", tick+changed)
	r.advance(time.Hour)
	if got := r.sched(old.ID); !got.Paused || len(got.Changes) != 1 || got.Changes[0].How != tasks.Unknown || !strings.Contains(got.PausedReason, "plugins/tick.bas was last changed on") {
		t.Errorf("schedule: %+v", got)
	}

	// While it is still as approved, a run is a chance to keep a copy.
	r.write("plugins/tick.bas", tick)
	r.store.Resume(old.ID, version(tool.Fingerprint()))
	if r.store.HasApproved(tool.Fingerprint()) {
		t.Fatal("the test needs a schedule without a copy")
	}
	r.advance(time.Hour)
	if got, ok := r.store.Approved(tool.Fingerprint()); !ok || got.Scripts[0].Text != tick {
		t.Errorf("no copy was kept: %+v", got)
	}
	// One written by hand is held to its first run, and that is what is kept.
	r.write("plugins/tick.bas", tick+changed)
	r.advance(24 * time.Hour)
	if got, ok := r.store.Approved(r.sched(byHand.ID).Fingerprint); !ok || got.Scripts[0].Text != tick+changed {
		t.Errorf("by hand: %+v", got)
	}
}

func (r *rig) onceApproved(work tasks.Work, after time.Duration, v plugin.Version) string {
	r.t.Helper()
	task, err := r.store.AddOnce(work, r.now.Add(after), v, 20)
	if err != nil {
		r.t.Fatal(err)
	}
	return task.ID
}
