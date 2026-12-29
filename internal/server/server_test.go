package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/agent"
	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/filelock"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// scriptedModel plays back replies, like the one in the agent tests. When
// block is set it instead waits, as a slow model would, until cancelled.
type scriptedModel struct {
	replies []llm.Message
	system  string
	tools   []string
	results []string // of the tools it called
	block   bool
	started chan struct{} // closed when a blocking request arrives
}

func (m *scriptedModel) Chat(ctx context.Context, messages []llm.Message, tools []llm.ToolDef) (llm.Message, error) {
	m.system = messages[0].Content
	if last := messages[len(messages)-1]; last.Role == llm.RoleTool {
		m.results = append(m.results, last.Content)
	}
	m.tools = nil
	for _, t := range tools {
		m.tools = append(m.tools, t.Function.Name)
	}
	if m.block {
		close(m.started)
		<-ctx.Done()
		return llm.Message{}, ctx.Err()
	}
	if len(m.replies) == 0 {
		return llm.Message{}, errors.New("scripted model ran out of replies")
	}
	reply := m.replies[0]
	m.replies = m.replies[1:]
	reply.Role = llm.RoleAssistant
	return reply, nil
}

func call(name string, args map[string]any) llm.Message {
	raw, _ := json.Marshal(args)
	return llm.Message{ToolCalls: []llm.ToolCall{{
		ID: name, Type: "function", Function: llm.FunctionCall{Name: name, Arguments: string(raw)},
	}}}
}

func say(text string) llm.Message { return llm.Message{Content: text} }

// rig is a server with its own home folder and a clock the test controls.
type rig struct {
	*Server
	t      *testing.T
	now    time.Time
	model  *scriptedModel // nil means a model call fails the test
	events []string
}

func newRig(t *testing.T, edit func(*config.Config)) *rig {
	t.Helper()
	cfg := config.Default()
	cfg.Home = t.TempDir()
	cfg.Workspace = filepath.Join(cfg.Home, "workspace")
	cfg.LogDir = filepath.Join(cfg.Home, "logs")
	if edit != nil {
		edit(&cfg)
	}
	r := &rig{t: t, now: time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)}
	store := tasks.Open(cfg.TaskDir())
	store.SetClock(func() time.Time { return r.now })
	r.Server = New(cfg, store, func(config.Config) llm.Client {
		if r.model == nil {
			t.Error("the model was called")
			return &scriptedModel{}
		}
		return r.model
	}, func(line string) { r.events = append(r.events, line) })
	r.cancelPoll = 5 * time.Millisecond
	return r
}

func (r *rig) write(path, text string) {
	r.t.Helper()
	full := filepath.Join(r.cfg.Workspace, path)
	os.MkdirAll(filepath.Dir(full), 0o755)
	if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) read(path string) string {
	data, _ := os.ReadFile(filepath.Join(r.cfg.Workspace, path))
	return string(data)
}

// settle steps until there is nothing left to do at the current time, and
// nothing in progress.
func (r *rig) settle() {
	r.t.Helper()
	r.settleLanes(&r.plugins, &r.prompts)
}

// settlePlugins is settle for while a prompt task is in progress, which it does
// not wait for.
func (r *rig) settlePlugins() {
	r.t.Helper()
	r.settleLanes(&r.plugins)
}

func (r *rig) settleLanes(lanes ...*lane) {
	r.t.Helper()
	for range 50 {
		// A task that was in progress may have been holding others back, so
		// its end calls for another look, as it does in Run.
		busy := false
		for _, l := range lanes {
			busy = busy || !l.free()
		}
		started := r.Step(context.Background())
		for _, l := range lanes {
			l.wait()
		}
		if !started && !busy {
			return
		}
	}
	r.t.Fatal("the server never ran out of work")
}

func (r *rig) advance(d time.Duration) {
	r.t.Helper()
	r.now = r.now.Add(d)
	r.settle()
}

// schedule adds a schedule for a plugin as the chat would, fingerprint and all.
func (r *rig) schedule(name, args, every string) string {
	r.t.Helper()
	return r.scheduleAt(name, args, tasks.Timing{Every: every})
}

func (r *rig) scheduleAt(name, args string, timing tasks.Timing) string {
	r.t.Helper()
	sb, err := sandbox.New(r.cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	defer sb.Close()
	reg, err := plugin.NewRegistry(sb, r.cfg.Limits)
	if err != nil {
		r.t.Fatal(err)
	}
	reg.Reload()
	tool, ok := reg.Lookup(name)
	if !ok {
		r.t.Fatalf("no plugin %s: %v", name, reg.Errors())
	}
	work := tasks.Work{Kind: tasks.KindPlugin, Title: name, Plugin: name, Args: json.RawMessage(args)}
	sch, err := r.store.AddSchedule(work, timing, tool.Version(), 20)
	if err != nil {
		r.t.Fatal(err)
	}
	return sch.ID
}

func (r *rig) enqueue(work tasks.Work) string {
	r.t.Helper()
	t, err := r.store.Enqueue(work, "")
	if err != nil {
		r.t.Fatal(err)
	}
	return t.ID
}

func (r *rig) task(id string) *tasks.Task {
	r.t.Helper()
	t, err := r.store.Task(id)
	if err != nil {
		r.t.Fatal(err)
	}
	return t
}

func (r *rig) sched(id string) *tasks.Schedule {
	r.t.Helper()
	s, err := r.store.Schedule(id)
	if err != nil {
		r.t.Fatal(err)
	}
	return s
}

func (r *rig) said(want string) bool { return strings.Contains(strings.Join(r.events, "\n"), want) }

func pluginWork(name, args string) tasks.Work {
	return tasks.Work{Kind: tasks.KindPlugin, Plugin: name, Args: json.RawMessage(args)}
}

func promptWork(text string) tasks.Work { return tasks.Work{Kind: tasks.KindPrompt, Prompt: text} }

// source is a plugin whose run function has the given body.
func source(name, body string) string {
	return fmt.Sprintf("function manifest()\n    return {\"name\": %q, \"description\": \"Test plugin.\"}\nendfunction\n\nfunction run(args)\n%s\nendfunction\n", name, body)
}

// tick adds a line to ticks.txt each time it runs, so runs can be counted.
var tick = source("tick", `    file_append("ticks.txt", get(args, "mark", "x"))
    return "ticked"`)

func TestScheduleFiresOnTime(t *testing.T) {
	r := newRig(t, nil)
	r.write("plugins/tick.bas", tick)
	id := r.schedule("tick", `{"mark": "m"}`, "12h")

	r.settle()
	if r.read("ticks.txt") != "" {
		t.Error("the first run should be one interval away")
	}
	r.advance(12*time.Hour - time.Second)
	if r.read("ticks.txt") != "" {
		t.Error("it ran early")
	}
	r.advance(time.Second)
	for n := 1; n <= 3; n++ {
		if got := r.read("ticks.txt"); got != strings.Repeat("m", n) {
			t.Errorf("after %d intervals the file holds %q", n, got)
		}
		r.advance(12 * time.Hour)
	}
	sch := r.sched(id)
	if sch.Runs != 4 || sch.Failures != 0 || sch.LastStatus != tasks.Done {
		t.Errorf("schedule: %+v", sch)
	}
	last := r.task(sch.LastTaskID)
	if last.Status != tasks.Done || last.Result != "ticked" || last.ScheduleID != id || !last.Finished.Equal(r.now) {
		t.Errorf("task: %+v", last)
	}
	if !r.said("fired") || !r.said("started: run plugin tick") || !r.said("done in") {
		t.Errorf("events: %q", r.events)
	}
}

func TestDowntimeCausesOneRunNotMany(t *testing.T) {
	r := newRig(t, nil)
	r.write("plugins/tick.bas", tick)
	id := r.schedule("tick", "", "1h")
	planned := r.sched(id).NextRun

	r.advance(10*time.Hour + 20*time.Minute)
	if got := r.read("ticks.txt"); got != "x" {
		t.Errorf("ran %d times after being down", len(got))
	}
	// Still on the hour, not an hour from when the server came back.
	if got, want := r.sched(id).NextRun, planned.Add(10*time.Hour); !got.Equal(want) {
		t.Errorf("next run %v, want %v", got, want)
	}
}

func TestNextRun(t *testing.T) {
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		planned time.Time
		want    time.Time
	}{
		{now, now.Add(time.Hour)},
		{now.Add(-time.Minute), now.Add(59 * time.Minute)},
		{now.Add(-time.Hour), now.Add(time.Hour)},
		{now.Add(-1000*time.Hour - time.Minute), now.Add(59 * time.Minute)},
		{time.Time{}, now.Add(time.Hour)}, // left out of a file written by hand
	} {
		if got := tasks.NextRun(c.planned, time.Hour, now); !got.Equal(c.want) {
			t.Errorf("NextRun(%v) = %v, want %v", c.planned, got, c.want)
		}
	}
}

func TestEditedPluginPausesItsSchedule(t *testing.T) {
	for name, edit := range map[string]func(*rig){
		"plugin": func(r *rig) { r.write("plugins/tick.bas", tick+"\n' harmless, but nobody approved it\n") },
		"import": func(r *rig) { r.write("plugins/lib/helper.bas", "function helper()\n    return 2\nendfunction\n") },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, nil)
			r.write("plugins/lib/helper.bas", "function helper()\n    return 1\nendfunction\n")
			r.write("plugins/tick.bas", "import \"helper\"\n"+tick)
			id := r.schedule("tick", "", "1h")
			r.advance(time.Hour)
			edit(r)
			if name == "plugin" { // keep the import, so only one thing differs
				r.write("plugins/tick.bas", "import \"helper\"\n"+r.read("plugins/tick.bas"))
			}
			r.advance(time.Hour)
			r.advance(time.Hour)

			if got := r.read("ticks.txt"); got != "x" {
				t.Errorf("the changed plugin ran: %q", got)
			}
			sch := r.sched(id)
			if !sch.Paused || !strings.Contains(sch.PausedReason, "was changed") || sch.Runs != 1 {
				t.Errorf("schedule: %+v", sch)
			}
			all := r.store.Tasks()
			if len(all) != 2 || all[1].Status != tasks.Cancelled || !strings.Contains(all[1].Error, "not run") {
				t.Errorf("the run that did not happen should be recorded once: %+v", all[len(all)-1])
			}
			if !r.said("schedule " + id + " paused") {
				t.Errorf("events: %q", r.events)
			}
		})
	}
}

func TestDeletedPluginPausesItsSchedule(t *testing.T) {
	r := newRig(t, nil)
	r.write("plugins/tick.bas", tick)
	id := r.schedule("tick", "", "1h")
	os.Remove(filepath.Join(r.cfg.Workspace, "plugins/tick.bas"))
	r.advance(time.Hour)
	if sch := r.sched(id); !sch.Paused || !strings.Contains(sch.PausedReason, "no longer exists") {
		t.Errorf("schedule: %+v", sch)
	}
}

func TestRepeatedFailuresPauseAndSuccessResets(t *testing.T) {
	r := newRig(t, func(c *config.Config) { c.Tasks.MaxFailures = 3 })
	// Fails while the file "broken" exists.
	r.write("plugins/flaky.bas", source("flaky", `    if file_exists("broken") then error("it broke")
    return "fine"`))
	id := r.schedule("flaky", "", "1h")
	broken := filepath.Join(r.cfg.Workspace, "broken")

	r.write("broken", "")
	r.advance(time.Hour)
	r.advance(time.Hour)
	if sch := r.sched(id); sch.Failures != 2 || sch.Paused || sch.LastStatus != tasks.Failed {
		t.Errorf("after two failures: %+v", sch)
	}
	os.Remove(broken)
	r.advance(time.Hour)
	if sch := r.sched(id); sch.Failures != 0 || sch.LastStatus != tasks.Done {
		t.Errorf("a success should reset the count: %+v", sch)
	}
	r.write("broken", "")
	for range 5 {
		r.advance(time.Hour)
	}
	sch := r.sched(id)
	if !sch.Paused || sch.Failures != 3 || sch.Runs != 6 || !strings.Contains(sch.PausedReason, "it broke") {
		t.Errorf("after three in a row: %+v", sch)
	}
}

func TestPromptTaskRunsToAnAnswer(t *testing.T) {
	r := newRig(t, nil)
	os.WriteFile(r.cfg.NotesPath(), []byte("- Reports go in reports/\n"), 0o600)
	r.model = &scriptedModel{replies: []llm.Message{
		call("write_file", map[string]any{"path": "reports/a.txt", "content": "hello"}),
		say("Wrote reports/a.txt."),
	}}
	id := r.enqueue(promptWork("Write a report"))
	r.settle()

	got := r.task(id)
	if got.Status != tasks.Done || got.Result != "Wrote reports/a.txt." || got.Error != "" {
		t.Fatalf("task: %+v", got)
	}
	if r.read("reports/a.txt") != "hello" {
		t.Error("the task should work in the shared workspace")
	}
	log, err := os.ReadFile(got.Log)
	if err != nil || !strings.HasPrefix(got.Log, r.cfg.LogDir) || !strings.Contains(string(log), "Write a report") || !strings.Contains(string(log), id) {
		t.Errorf("log %q: %v\n%s", got.Log, err, log)
	}
	if !strings.Contains(r.model.system, "Reports go in reports/") {
		t.Error("the user's notes should be loaded")
	}

	// It must not be able to create more work.
	for _, name := range r.model.tools {
		if strings.Contains(name, "task") || strings.Contains(name, "schedule") {
			t.Errorf("a background task was given %s", name)
		}
	}
	if len(r.model.tools) == 0 || strings.Contains(r.model.system, "schedule_plugin") {
		t.Error("the instructions should not mention tools it does not have")
	}
}

func TestFailingTasksDoNotStopTheServer(t *testing.T) {
	r := newRig(t, nil)
	r.model = &scriptedModel{} // every request fails
	noModel := r.enqueue(promptWork("anything"))
	missing := r.enqueue(pluginWork("nosuch", ""))
	r.write("plugins/bad.bas", source("bad", `    print "got this far"
    error("oh no")`))
	bad := r.enqueue(pluginWork("bad", ""))
	r.write("plugins/tick.bas", tick)
	good := r.enqueue(pluginWork("tick", ""))
	r.settle()

	for id, want := range map[string]string{noModel: "ran out of replies", missing: `no tool named "nosuch"`, bad: "oh no"} {
		if got := r.task(id); got.Status != tasks.Failed || !strings.Contains(got.Error, want) {
			t.Errorf("want an error with %q: %+v", want, got)
		}
	}
	if got := r.task(bad); !strings.Contains(got.Result, "got this far") {
		t.Errorf("output before the failure should be kept: %+v", got)
	}
	if got := r.task(good); got.Status != tasks.Done {
		t.Errorf("the last task should still have run: %+v", got)
	}
}

type panickingModel struct{}

func (panickingModel) Chat(context.Context, []llm.Message, []llm.ToolDef) (llm.Message, error) {
	panic("a bug")
}

func TestCrashInATaskIsContained(t *testing.T) {
	r := newRig(t, nil)
	r.newModel = func(config.Config) llm.Client { return panickingModel{} }
	id := r.enqueue(promptWork("x"))
	r.settle()
	if got := r.task(id); got.Status != tasks.Failed || !strings.Contains(got.Error, "a bug") {
		t.Errorf("task: %+v", got)
	}
}

func TestCancelQueuedTask(t *testing.T) {
	r := newRig(t, nil)
	r.write("plugins/tick.bas", tick)
	id := r.enqueue(pluginWork("tick", ""))
	if _, err := r.store.Cancel(id); err != nil {
		t.Fatal(err)
	}
	r.settle()
	if r.read("ticks.txt") != "" || r.task(id).Status != tasks.Cancelled {
		t.Errorf("a cancelled task ran: %+v", r.task(id))
	}
}

func TestCancelRunningTasks(t *testing.T) {
	t.Run("prompt", func(t *testing.T) {
		r := newRig(t, nil)
		r.model = &scriptedModel{block: true, started: make(chan struct{})}
		id := r.enqueue(promptWork("take for ever"))
		go func() {
			<-r.model.started
			// The chat has its own store on the same folder.
			tasks.Open(r.cfg.TaskDir()).Cancel(id)
		}()
		r.settle()
		if got := r.task(id); got.Status != tasks.Cancelled || got.Error != errCancelled.Error() || got.Log == "" {
			t.Errorf("task: %+v", got)
		}
	})
	t.Run("scheduled plugin", func(t *testing.T) {
		r := newRig(t, func(c *config.Config) { c.Limits.MaxIterations = 1 << 40 })
		r.write("plugins/spin.bas", source("spin", "    file_write(\"going\", \"\")\n    while true\n    wend"))
		id := r.schedule("spin", "", "1h")
		go func() {
			for {
				time.Sleep(time.Millisecond)
				if _, err := os.Stat(filepath.Join(r.cfg.Workspace, "going")); err != nil {
					continue
				}
				for _, task := range r.store.Tasks() {
					r.store.Cancel(task.ID)
				}
				return
			}
		}()
		began := time.Now()
		r.advance(time.Hour)
		if took := time.Since(began); took > 10*time.Second {
			t.Errorf("took %v to stop", took)
		}
		sch := r.sched(id)
		if sch.LastStatus != tasks.Cancelled || sch.Failures != 0 || sch.Paused {
			t.Errorf("cancelling a run is not a failure of the schedule: %+v", sch)
		}
	})
}

func TestStoppingTheServer(t *testing.T) {
	t.Run("interrupts a prompt task", func(t *testing.T) {
		r := newRig(t, nil)
		r.model = &scriptedModel{block: true, started: make(chan struct{})}
		id := r.enqueue(promptWork("take for ever"))
		ctx, stop := context.WithCancel(context.Background())
		go func() { <-r.model.started; stop() }()
		r.Run(ctx) // returns because ctx was cancelled
		if got := r.task(id); got.Status != tasks.Failed || !strings.Contains(got.Error, "interrupted") {
			t.Errorf("task: %+v", got)
		}
	})
	t.Run("lets a plugin finish", func(t *testing.T) {
		r := newRig(t, nil)
		r.write("plugins/slow.bas", source("slow", `    file_write("going", "")
    while not file_exists("carry_on")
    wend
    return "finished"`))
		r.cfg.Limits.MaxIterations = 1 << 40
		r.cfg.Limits.ToolTimeoutSeconds = 10
		id := r.enqueue(pluginWork("slow", ""))
		r.now = r.now.Add(time.Second) // so there is no doubt which goes first
		next := r.enqueue(pluginWork("slow", ""))
		ctx, stop := context.WithCancel(context.Background())
		go func() {
			for r.task(id).Status != tasks.Running {
				time.Sleep(time.Millisecond)
			}
			stop()
			r.write("carry_on", "")
		}()
		r.Run(ctx)
		if got := r.task(id); got.Status != tasks.Done || got.Result != "finished" {
			t.Errorf("task: %+v", got)
		}
		if got := r.task(next); got.Status != tasks.Queued {
			t.Errorf("nothing new should start while stopping: %+v", got)
		}
	})
}

func TestTasksLeftRunningAreFailedNotRepeated(t *testing.T) {
	r := newRig(t, nil)
	r.write("plugins/tick.bas", tick)
	sch := r.schedule("tick", "", "1h")
	left, err := r.store.Enqueue(pluginWork("tick", ""), sch)
	if err != nil {
		t.Fatal(err)
	}
	r.store.UpdateTask(left.ID, func(t *tasks.Task) error { t.Status = tasks.Running; return nil })
	queued := r.enqueue(pluginWork("tick", ""))

	r.Recover()
	r.settle()
	if got := r.task(left.ID); got.Status != tasks.Failed || !strings.Contains(got.Error, "stopped while this task was running") {
		t.Errorf("task: %+v", got)
	}
	if r.read("ticks.txt") != "x" || r.task(queued).Status != tasks.Done {
		t.Error("only the queued task should have run")
	}
	if got := r.sched(sch); got.Failures != 0 || got.LastStatus != tasks.Failed || got.FailedRuns != 1 {
		t.Errorf("schedule: %+v", got)
	}
}

func TestRunsDoNotPileUpBehindALongTask(t *testing.T) {
	r := newRig(t, nil)
	r.write("plugins/tick.bas", tick)
	r.schedule("tick", "", "1h")
	r.now = r.now.Add(time.Hour)
	r.fireSchedules()
	r.now = r.now.Add(time.Hour) // the first run is still waiting
	r.fireSchedules()
	r.settle()
	if got := r.read("ticks.txt"); got != "x" {
		t.Errorf("ran %d times", len(got))
	}
}

func TestRemovedScheduleDoesNotRun(t *testing.T) {
	r := newRig(t, nil)
	r.write("plugins/tick.bas", tick)
	id := r.schedule("tick", "", "1h")
	r.store.Cancel(id)
	r.advance(5 * time.Hour)
	if r.read("ticks.txt") != "" || len(r.store.Tasks()) != 0 {
		t.Error("a removed schedule ran")
	}
}

func TestHandWrittenSchedules(t *testing.T) {
	r := newRig(t, nil)
	r.write("plugins/tick.bas", tick)
	put := func(id, body string) {
		dir := filepath.Join(r.cfg.TaskDir(), "schedules")
		os.MkdirAll(dir, 0o700)
		if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	good, badGap, badKind := "s-20261224-090000-0001", "s-20261224-090000-0002", "s-20261224-090000-0003"
	put(good, `{"kind": "plugin", "plugin": "tick", "every": "1h"}`)
	put(badGap, `{"kind": "plugin", "plugin": "tick", "every": "0d"}`)
	put(badKind, `{"kind": "shell", "every": "1h"}`)
	r.settle()

	// With no next_run it is due straight away.
	sch := r.sched(good)
	if r.read("ticks.txt") != "x" || sch.Runs != 1 || !sch.NextRun.Equal(r.now.Add(time.Hour)) || sch.Fingerprint == "" {
		t.Errorf("schedule: %+v", sch)
	}
	for _, id := range []string{badGap, badKind} {
		if got := r.sched(id); !got.Paused || !strings.Contains(got.PausedReason, "mistake") {
			t.Errorf("schedule: %+v", got)
		}
	}
	// The fingerprint recorded on the first run counts from then on.
	r.write("plugins/tick.bas", tick+"\n")
	r.advance(time.Hour)
	if !r.sched(good).Paused {
		t.Error("the plugin changed, so the schedule should be paused")
	}
}

func TestFinishedTasksArePruned(t *testing.T) {
	r := newRig(t, func(c *config.Config) { c.Tasks.KeepFinished = 2 })
	r.write("plugins/tick.bas", tick)
	r.schedule("tick", "", "1h")
	for range 6 {
		r.advance(time.Hour)
	}
	if n := len(r.store.Tasks()); n != 2 {
		t.Errorf("%d records left, want 2", n)
	}
}

func TestLongResultsAreCut(t *testing.T) {
	r := newRig(t, nil)
	r.write("plugins/big.bas", source("big", fmt.Sprintf(`    let s = "0123456789"
    while len(s) < %d
        s = s + s
    wend
    return s`, 2*maxResult)))
	id := r.enqueue(pluginWork("big", ""))
	r.settle()
	if got := r.task(id); got.Status != tasks.Done || len(got.Result) > maxResult+100 || !strings.Contains(got.Result, "cut off") {
		t.Errorf("%s, %d characters, %s", got.Status, len(got.Result), got.Error)
	}
}

func TestOnlyOneServerPerHome(t *testing.T) {
	r := newRig(t, nil)
	if Running(&r.cfg) {
		t.Error("no server is running yet")
	}
	lock, err := Lock(&r.cfg)
	if errors.Is(err, filelock.ErrUnsupported) {
		t.Skip(err)
	}
	if err != nil {
		t.Fatal(err)
	}
	if !Running(&r.cfg) {
		t.Error("the chat should see the server")
	}
	if _, err := Lock(&r.cfg); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Errorf("a second server should be refused: %v", err)
	}
	lock.Release()
	if Running(&r.cfg) {
		t.Error("the server has gone")
	}
}

// The case igor-server was made for: the user asks for a report every 12
// hours. The chat's model writes a plugin, tries it and schedules it, and
// from then on the plugin runs without the model.
func TestReportEveryTwelveHours(t *testing.T) {
	r := newRig(t, nil)
	r.write("data/sales.csv", "item,amount\nnuts,3\nbolts,4\n")

	report := source("sales_report", `    let total = 0
    for each row in csv_parse(file_read("data/sales.csv"))
        total = total + val(row["amount"])
    next
    file_append("reports/sales.txt", "total " + str(total) + chr(10))
    return "total " + str(total)`)
	chatModel := &scriptedModel{replies: []llm.Message{
		call("write_file", map[string]any{"path": "plugins/sales_report.bas", "content": report}),
		call("run_plugin", map[string]any{"name": "sales_report", "args": map[string]any{}}),
		call("schedule_plugin", map[string]any{"plugin": "sales_report", "args": map[string]any{}, "every": "12h", "title": "Sales report"}),
		say("Your report will be updated every 12 hours."),
	}}

	sb, err := sandbox.New(r.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()
	reg, err := plugin.NewRegistry(sb, r.cfg.Limits)
	if err != nil {
		t.Fatal(err)
	}
	chat := agent.New(chatModel, reg, r.cfg.Limits, agent.Observer{})
	asked := 0
	chat.UseTasks(agent.TaskOptions{
		Store: r.store, Limits: r.cfg.Tasks, ServerRunning: func() bool { return true },
		Confirm: func(context.Context, string) (bool, error) { asked++; return true, nil },
	})
	if _, err := chat.Send(context.Background(), "Generate a sales report every 12 hours"); err != nil {
		t.Fatal(err)
	}
	if asked != 1 || len(r.store.Schedules()) != 1 {
		t.Fatalf("asked %d times, %d schedules", asked, len(r.store.Schedules()))
	}
	if got := r.read("reports/sales.txt"); got != "total 7\n" {
		t.Fatalf("the trial run wrote %q", got)
	}

	// 36 hours pass. r.model is nil, so any model call fails the test.
	r.write("data/sales.csv", "item,amount\nnuts,3\nbolts,4\nscrews,5\n")
	for range 36 * 4 {
		r.advance(15 * time.Minute)
	}
	if got, want := r.read("reports/sales.txt"), "total 7\n"+strings.Repeat("total 12\n", 3); got != want {
		t.Errorf("the reports are %q, want %q", got, want)
	}
	runs := r.store.Tasks()
	if len(runs) != 3 {
		t.Fatalf("%d runs in 36 hours, want 3", len(runs))
	}
	for _, run := range runs {
		if run.Status != tasks.Done || run.Kind != tasks.KindPlugin || run.Result != "total 12" {
			t.Errorf("run: %+v", run)
		}
	}
}

func TestResumedScheduleRunsAtItsNextUsualTime(t *testing.T) {
	r := newRig(t, nil)
	r.write("plugins/tick.bas", tick)
	id := r.schedule("tick", "", "1h")
	r.write("plugins/tick.bas", tick+"\n")
	r.advance(time.Hour)
	if !r.sched(id).Paused {
		t.Fatal("the plugin changed, so the schedule should be paused")
	}

	r.advance(5*time.Hour + 20*time.Minute)
	sb, err := sandbox.New(r.cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()
	reg, err := plugin.NewRegistry(sb, r.cfg.Limits)
	if err != nil {
		t.Fatal(err)
	}
	reg.Reload()
	if _, err := agent.ResumeSchedule(context.Background(), agent.TaskOptions{
		Store: r.store, Limits: r.cfg.Tasks, ServerRunning: func() bool { return true },
		Confirm: func(context.Context, string) (bool, error) { return true, nil },
	}, reg, id); err != nil {
		t.Fatal(err)
	}

	r.settle()
	if r.read("ticks.txt") != "" {
		t.Error("missed runs should not be made up for")
	}
	r.advance(40 * time.Minute)
	if got := r.read("ticks.txt"); got != "x" || r.sched(id).Paused {
		t.Errorf("ran %d times: %+v", len(got), r.sched(id))
	}
	r.write("plugins/tick.bas", tick+"\n\n")
	r.advance(time.Hour)
	if !r.sched(id).Paused {
		t.Error("a later edit should pause it again")
	}
}

func TestPromptTaskIsStoppedAtItsTimeLimit(t *testing.T) {
	r := newRig(t, func(c *config.Config) { c.Tasks.PromptTimeoutSeconds = 1 })
	r.model = &scriptedModel{block: true, started: make(chan struct{})} // a model server that has hung
	id := r.enqueue(promptWork("take for ever"))
	r.settle()
	if got := r.task(id); got.Status != tasks.Failed || !strings.Contains(got.Error, "after running for 1s") {
		t.Errorf("task: %+v", got)
	}
}

func TestPromptTasksWaitForAQuietChat(t *testing.T) {
	r := newRig(t, func(c *config.Config) { c.Tasks.ChatIdleSeconds = 300 })
	r.write("plugins/tick.bas", tick)
	r.model = &scriptedModel{replies: []llm.Message{say("done")}}
	first := r.enqueue(promptWork("one"))
	r.schedule("tick", "", "1m")

	r.store.ChatTurn()()
	for range 4 {
		r.advance(time.Minute)
	}
	if got := r.task(first); got.Status != tasks.Queued {
		t.Errorf("the chat was in use four minutes ago: %+v", got)
	}
	if got := r.read("ticks.txt"); got != "xxxx" {
		t.Errorf("schedules should carry on, but ran %d times", len(got))
	}
	if n := strings.Count(strings.Join(r.events, "\n"), "is waiting until no chat"); n != 1 {
		t.Errorf("the wait was reported %d times", n)
	}

	r.store.ChatTurn()() // another message starts the wait again
	r.advance(4 * time.Minute)
	if got := r.task(first); got.Status != tasks.Queued {
		t.Errorf("the chat was used again: %+v", got)
	}
	r.advance(time.Minute)
	if got := r.task(first); got.Status != tasks.Done {
		t.Errorf("five quiet minutes have passed: %+v", got)
	}
}

func TestPromptTasksDoNotWaitByDefault(t *testing.T) {
	r := newRig(t, nil)
	r.model = &scriptedModel{replies: []llm.Message{say("done")}}
	id := r.enqueue(promptWork("one"))
	r.store.ChatTurn()()
	r.settle()
	if got := r.task(id); got.Status != tasks.Done {
		t.Errorf("task: %+v", got)
	}
}

func newYork(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// The feature as a user meets it: a report every weekday morning, and a line
// about the week's runs afterwards. The clocks go forward on the Sunday.
func TestWeekdayMorningsForAWeek(t *testing.T) {
	r := newRig(t, nil)
	r.now = time.Date(2026, 3, 5, 12, 0, 0, 0, newYork(t)) // a Thursday
	r.write("plugins/tick.bas", tick)
	id := r.scheduleAt("tick", "", tasks.Timing{At: "08:00", Days: tasks.Days{"weekdays"}})

	for range 7 * 24 * 4 {
		r.advance(15 * time.Minute)
	}

	var ran []string
	for _, run := range r.store.Tasks() {
		ran = append(ran, run.Started.In(r.now.Location()).Format("Mon 02 15:04"))
	}
	if got, want := strings.Join(ran, ", "), "Fri 06 08:00, Mon 09 08:00, Tue 10 08:00, Wed 11 08:00, Thu 12 08:00"; got != want {
		t.Errorf("ran at %s\nwant %s", got, want)
	}
	inbox, err := r.store.Inbox(r.store.Seen())
	if err != nil {
		t.Fatal(err)
	}
	want := "Schedules that ran:\n  tick (" + id + ", Mon to Fri at 08:00): 5 runs, none failed, last on Thu 2026-03-12 08:00\n" +
		"    latest output (" + r.sched(id).LastTaskID + "):\n      ticked\n"
	if got := inbox.Text(); got != want {
		t.Errorf("inbox:\n%s\nwant:\n%s", got, want)
	}
}

func TestTimeOfDayAfterDowntime(t *testing.T) {
	r := newRig(t, nil)
	r.now = time.Date(2026, 3, 5, 12, 0, 0, 0, newYork(t))
	r.write("plugins/tick.bas", tick)
	id := r.scheduleAt("tick", "", tasks.Timing{At: "08:00"})

	// Off from Thursday noon until Monday at 07:00.
	r.advance(4*24*time.Hour - 6*time.Hour)
	if got := r.read("ticks.txt"); got != "x" {
		t.Errorf("ran %d times on starting, want once", len(got))
	}
	if next := r.sched(id).NextRun; next.In(r.now.Location()).Format("Mon 15:04") != "Mon 08:00" {
		t.Errorf("next run %v", next)
	}
	r.advance(59 * time.Minute)
	if got := r.read("ticks.txt"); got != "x" {
		t.Errorf("ran %d times before 08:00", len(got))
	}
	r.advance(time.Minute)
	if got := r.read("ticks.txt"); got != "xx" {
		t.Errorf("ran %d times by 08:00, want twice", len(got))
	}
}

func TestHandWrittenTimeOfDay(t *testing.T) {
	r := newRig(t, nil) // Thursday 24 December, 09:00
	r.write("plugins/tick.bas", tick)
	put := func(id, body string) {
		dir := filepath.Join(r.cfg.TaskDir(), "schedules")
		os.MkdirAll(dir, 0o700)
		if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	good, both, badDay := "s-20261224-090000-0001", "s-20261224-090000-0002", "s-20261224-090000-0003"
	put(good, `{"kind": "plugin", "plugin": "tick", "at": "8am", "days": "weekdays"}`)
	put(both, `{"kind": "plugin", "plugin": "tick", "at": "08:00", "every": "1h"}`)
	put(badDay, `{"kind": "plugin", "plugin": "tick", "at": "08:00", "days": ["someday"]}`)
	r.settle()

	// It waits for its time, though it has no next_run.
	if got := r.sched(good); r.read("ticks.txt") != "" || !got.NextRun.Equal(r.now.Add(23*time.Hour)) {
		t.Errorf("schedule: %+v", got)
	}
	for _, id := range []string{both, badDay} {
		if got := r.sched(id); !got.Paused || !strings.Contains(got.PausedReason, "mistake") {
			t.Errorf("schedule: %+v", got)
		}
	}

	// Changing the time in the file is enough; next_run follows.
	r.store.UpdateSchedule(good, func(sch *tasks.Schedule) error { sch.At = "10:00"; return nil })
	r.settle()
	r.advance(time.Hour)
	if got := r.read("ticks.txt"); got != "x" {
		t.Errorf("ran %d times at the new time", len(got))
	}
	r.advance(22 * time.Hour)
	if got := r.read("ticks.txt"); got != "x" {
		t.Errorf("ran %d times, so the old time was still used", len(got))
	}
}

// openPlugins gives a chat, or a command, its own view of the plugins.
func (r *rig) openPlugins() *plugin.Registry {
	r.t.Helper()
	sb, err := sandbox.New(r.cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { sb.Close() })
	reg, err := plugin.NewRegistry(sb, r.cfg.Limits)
	if err != nil {
		r.t.Fatal(err)
	}
	reg.Reload()
	return reg
}

func (r *rig) inbox() string {
	r.t.Helper()
	in, err := r.store.Inbox(r.store.Seen())
	if err != nil {
		r.t.Fatal(err)
	}
	return in.Text()
}

func (r *rig) schedulePrompt(text string, timing tasks.Timing) string {
	r.t.Helper()
	sch, err := r.store.AddSchedule(promptWork(text), timing, version(""), 20)
	if err != nil {
		r.t.Fatal(err)
	}
	return sch.ID
}

// The user's own case: "write a haiku every 15 minutes".
func TestHaikuEveryFifteenMinutes(t *testing.T) {
	r := newRig(t, nil)
	const prompt = "Write one haiku about the season. Answer with the haiku only."
	chatModel := &scriptedModel{replies: []llm.Message{
		call("schedule_prompt", map[string]any{"prompt": prompt, "every": "15m", "title": "Haiku"}),
		say("You will find a new haiku in your inbox every 15 minutes."),
	}}
	chat := agent.New(chatModel, r.openPlugins(), r.cfg.Limits, agent.Observer{})
	asked := ""
	chat.UseTasks(agent.TaskOptions{
		Store: r.store, Limits: r.cfg.Tasks, ServerRunning: func() bool { return true },
		Confirm: func(_ context.Context, question string) (bool, error) { asked += question; return true, nil },
	})
	if _, err := chat.Send(context.Background(), "Create a task that writes a haiku every 15 minutes"); err != nil {
		t.Fatal(err)
	}
	if strings.Count(asked, prompt) != 1 || len(r.store.Schedules()) != 1 {
		t.Fatalf("%d schedules after asking %q", len(r.store.Schedules()), asked)
	}

	haiku := []string{"Snow on the cedar\na crow shakes the quiet loose\nand the branch lifts up", "Ice along the pond\none leaf held under the glass\nstill the shape of wind", "Lamp in the window\nthe long night leans in to read\nover my shoulder"}
	r.model = &scriptedModel{replies: []llm.Message{say(haiku[0]), say(haiku[1]), say(haiku[2])}}
	for range 9 {
		r.advance(5 * time.Minute)
	}

	runs := r.store.Tasks()
	if len(runs) != 3 {
		t.Fatalf("%d runs in 45 minutes, want 3", len(runs))
	}
	for i, run := range runs {
		if run.Status != tasks.Done || run.Kind != tasks.KindPrompt || run.Result != haiku[i] || run.Log == "" {
			t.Errorf("run %d: %+v", i, run)
		}
	}
	sch := r.store.Schedules()[0]
	want := "Schedules that ran:\n  Haiku (" + sch.ID + ", every 15m): 3 runs, none failed, last on Thu 2026-12-24 09:45\n" +
		"    latest output (" + runs[2].ID + "):\n      " + strings.ReplaceAll(haiku[2], "\n", "\n      ") + "\n"
	if got := r.inbox(); got != want {
		t.Errorf("inbox:\n%s\nwant:\n%s", got, want)
	}

	// The run cannot make more schedules, and knows that it is one of many.
	for _, name := range r.model.tools {
		if strings.Contains(name, "schedule") || strings.Contains(name, "task") || name == "whats_new" {
			t.Errorf("a scheduled prompt was given the tool %s", name)
		}
	}
	if !strings.Contains(r.model.system, "one run of a recurring job") || strings.Contains(r.model.system, "Lamp in the window") {
		t.Errorf("the instructions of a run:\n%s", r.model.system)
	}
}

func TestScheduledPromptPausesAndResumes(t *testing.T) {
	r := newRig(t, nil)
	r.model = &scriptedModel{replies: []llm.Message{say("fine")}} // and then it fails
	id := r.schedulePrompt("x", tasks.Timing{Every: "15m"})
	for range 6 {
		r.advance(15 * time.Minute)
	}
	sch := r.sched(id)
	if !sch.Paused || sch.Runs != 4 || sch.FailedRuns != 3 || !strings.Contains(sch.PausedReason, "ran out of replies") {
		t.Fatalf("schedule: %+v", sch)
	}
	// The last good answer is still news, and so are the failures.
	if got := r.inbox(); !strings.Contains(got, "4 runs, 3 failed") || !strings.Contains(got, "last failure") || !strings.Contains(got, "      fine\n") || !strings.Contains(got, "Paused schedules") {
		t.Errorf("inbox:\n%s", got)
	}

	// There is no script that could have changed, so nothing to approve.
	said, err := agent.ResumeSchedule(context.Background(), agent.TaskOptions{Store: r.store, Limits: r.cfg.Tasks}, r.openPlugins(), id)
	if err != nil || !strings.Contains(said, "is active") {
		t.Fatalf("resume: %q, %v", said, err)
	}
	if _, err := agent.ResumeSchedule(context.Background(), agent.TaskOptions{Store: r.store, Limits: r.cfg.Tasks}, r.openPlugins(), id); err == nil || strings.Contains(err.Error(), "plugin") {
		t.Errorf("resuming twice: %v", err)
	}
	r.model.replies = []llm.Message{say("back again")}
	r.advance(15 * time.Minute)
	if sch = r.sched(id); sch.Runs != 5 || sch.Failures != 0 || sch.LastOutput.Text != "back again" {
		t.Errorf("after resuming: %+v", sch)
	}
}

func TestScheduledPromptWaitsForAQuietChatWithoutPilingUp(t *testing.T) {
	r := newRig(t, func(c *config.Config) { c.Tasks.ChatIdleSeconds = 1000 })
	r.model = &scriptedModel{replies: []llm.Message{say("one")}}
	id := r.schedulePrompt("x", tasks.Timing{Every: "15m"})
	for range 4 {
		r.now = r.now.Add(15 * time.Minute)
		r.store.ChatTurn()()
		r.settle()
	}
	if waiting := r.store.Unfinished(); len(waiting) != 1 || r.sched(id).Runs != 0 {
		t.Fatalf("%d waiting, %d runs", len(waiting), r.sched(id).Runs)
	}
	if !r.said("its previous run has not finished") {
		t.Errorf("events: %q", r.events)
	}
	r.advance(1001 * time.Second) // the next one is due too, and is skipped
	if got := r.sched(id); got.Runs != 1 || got.LastOutput.Text != "one" || len(r.store.Unfinished()) != 0 {
		t.Errorf("once quiet: %+v", got)
	}
}

func TestScheduledPromptIsStoppedAtItsTimeLimit(t *testing.T) {
	r := newRig(t, func(c *config.Config) { c.Tasks.PromptTimeoutSeconds = 1 })
	r.model = &scriptedModel{block: true, started: make(chan struct{})}
	id := r.schedulePrompt("x", tasks.Timing{At: "10:00"})
	r.advance(time.Hour)
	if got := r.sched(id); got.Failures != 1 || got.LastOutput != nil || !strings.Contains(r.task(got.LastTaskID).Error, "prompt_timeout_seconds") {
		t.Errorf("schedule: %+v", got)
	}
}

func TestHandWrittenPromptSchedule(t *testing.T) {
	r := newRig(t, nil)
	r.model = &scriptedModel{replies: []llm.Message{say("hello")}}
	const id = "s-20261224-090000-0001"
	dir := filepath.Join(r.cfg.TaskDir(), "schedules")
	os.MkdirAll(dir, 0o700)
	if err := os.WriteFile(filepath.Join(dir, id+".json"), []byte(`{"kind": "prompt", "prompt": "Greet me", "at": "9:30am"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r.advance(time.Minute)
	r.advance(29 * time.Minute)
	sch := r.sched(id)
	if sch.Runs != 1 || sch.LastStatus != tasks.Done || sch.Paused {
		t.Errorf("schedule: %+v", sch)
	}
	details, _ := r.store.Details(id)
	for _, text := range []string{r.store.Listing(), details, r.inbox()} {
		if !strings.Contains(text, "Greet me") || !strings.Contains(text, "every day at 09:30") {
			t.Errorf("described as:\n%s", text)
		}
	}
	if strings.Count(details, "Greet me") != 1 || !strings.Contains(details, "Result:\nhello\n") {
		t.Errorf("details:\n%s", details)
	}
}

func TestLatestOutputOutlivesOtherRecords(t *testing.T) {
	r := newRig(t, func(c *config.Config) { c.Tasks.KeepFinished = 0 })
	r.write("plugins/tick.bas", tick)
	r.write("plugins/daily.bas", strings.Replace(source("daily", `    return "Hello world!"`), "tick", "daily", 1))
	daily := r.scheduleAt("daily", "", tasks.Timing{At: "10:00"})
	r.schedule("tick", "", "1h")
	for range 12 {
		r.advance(time.Hour)
	}
	last := r.sched(daily).LastTaskID
	if n := len(r.store.Tasks()); n != 2 || r.task(last).Result != "Hello world!" {
		t.Errorf("%d records left, want the latest of each schedule", n)
	}
	// Even without its record there is the schedule's own copy.
	os.Remove(filepath.Join(r.cfg.TaskDir(), "queue", last+".json"))
	details, _ := r.store.Details(daily)
	if !strings.Contains(details, "Hello world!") || !strings.Contains(r.inbox(), "      Hello world!\n") {
		t.Errorf("without the record:\n%s\n%s", details, r.inbox())
	}
}

// asks takes one turn of a chat in which the user approves everything.
func (r *rig) asks(text string, replies ...llm.Message) (question string) {
	r.t.Helper()
	chat := agent.New(&scriptedModel{replies: append(replies, say("done"))}, r.openPlugins(), r.cfg.Limits, agent.Observer{})
	chat.UseTasks(agent.TaskOptions{
		Store: r.store, Limits: r.cfg.Tasks, ServerRunning: func() bool { return true },
		Confirm: func(_ context.Context, q string) (bool, error) { question = q; return true, nil },
	})
	if _, err := chat.Send(context.Background(), text); err != nil {
		r.t.Fatal(err)
	}
	return question
}

// The first of the user's two requests that igor could not carry out before.
func TestAnnounceHelloWorldInTenMinutes(t *testing.T) {
	r := newRig(t, nil)
	question := r.asks("Create a task that triggers in 10 minutes and announces Hello world",
		call("write_file", map[string]any{"path": "plugins/hello.bas", "content": source("hello", `    return "Hello world!"`)}),
		call("run_plugin", map[string]any{"name": "hello", "args": map[string]any{}}),
		call("schedule_plugin", map[string]any{"plugin": "hello", "once": "in 10 minutes", "title": "Announce"}))
	if !strings.Contains(question, "once, on Thu 2026-12-24 09:10") {
		t.Errorf("question:\n%s", question)
	}

	for range 9 {
		r.advance(time.Minute)
	}
	waiting := r.store.Unfinished()
	if len(waiting) != 1 || !waiting[0].Waiting() || r.inbox() != "" {
		t.Fatalf("before its time: %+v, inbox %q", waiting, r.inbox())
	}
	for range 100 {
		r.advance(time.Minute)
	}
	all := r.store.Tasks()
	if len(all) != 1 || !all[0].Started.Equal(all[0].NotBefore) || r.store.Pending() != 0 {
		t.Fatalf("ran wrongly: %+v", all[0])
	}
	if got, want := r.inbox(), "Background tasks that finished:\n  Announce ("+all[0].ID+") succeeded on Thu 2026-12-24 09:10: Hello world!\n"; got != want {
		t.Errorf("inbox:\n%s\nwant:\n%s", got, want)
	}
}

// And the second.
func TestHaikuEveryFifteenMinutesStartingNow(t *testing.T) {
	r := newRig(t, nil)
	r.asks("Write a haiku every 15 minutes starting now",
		call("schedule_prompt", map[string]any{"prompt": "Write one haiku.", "every": "15m", "start_now": true, "title": "Haiku"}))
	r.model = &scriptedModel{replies: []llm.Message{say("first"), say("second"), say("third"), say("fourth")}}
	began := r.now
	r.settle()
	if n := len(r.store.Tasks()); n != 1 || r.store.Tasks()[0].Result != "first" {
		t.Fatalf("%d runs at once", n)
	}
	for range 45 {
		r.advance(time.Minute)
	}
	runs := r.store.Tasks()
	if len(runs) != 4 {
		t.Fatalf("%d runs in 45 minutes, want 4", len(runs))
	}
	for i, run := range runs {
		if want := began.Add(time.Duration(i) * 15 * time.Minute); !run.Started.Equal(want) {
			t.Errorf("run %d at %v, want %v", i, run.Started, want)
		}
	}
	if got := r.inbox(); !strings.Contains(got, "4 runs, none failed") || !strings.Contains(got, "      fourth\n") {
		t.Errorf("inbox:\n%s", got)
	}
}

func (r *rig) once(work tasks.Work, after time.Duration, fingerprint string) string {
	r.t.Helper()
	task, err := r.store.AddOnce(work, r.now.Add(after), version(fingerprint), 20)
	if err != nil {
		r.t.Fatal(err)
	}
	return task.ID
}

func TestOneOffPromptAfterDowntime(t *testing.T) {
	r := newRig(t, nil)
	r.model = &scriptedModel{replies: []llm.Message{say("late but here")}}
	id := r.once(promptWork("x"), time.Hour, "")

	// The server was off at the time, and a new one starts two days later.
	r.now = r.now.Add(48 * time.Hour)
	r.Recover()
	r.settle()
	if got := r.task(id); got.Status != tasks.Done || got.Result != "late but here" {
		t.Errorf("task: %+v", got)
	}
	for _, name := range r.model.tools {
		if strings.Contains(name, "schedule") || strings.Contains(name, "task") {
			t.Errorf("a one-off was given the tool %s", name)
		}
	}
	r.advance(48 * time.Hour) // a second run would fail for want of a reply
	if n := len(r.store.Tasks()); n != 1 || !strings.Contains(r.inbox(), "late but here") {
		t.Errorf("%d tasks, inbox:\n%s", n, r.inbox())
	}
}

func TestOneOffCancelledOrChangedDoesNotRun(t *testing.T) {
	r := newRig(t, nil)
	r.write("plugins/tick.bas", tick)
	tool, _ := r.openPlugins().Lookup("tick")
	cancelled := r.once(pluginWork("tick", ""), time.Hour, tool.Fingerprint())
	r.store.Cancel(cancelled)
	r.advance(2 * time.Hour)
	if r.read("ticks.txt") != "" || r.task(cancelled).Status != tasks.Cancelled {
		t.Error("a cancelled one-off ran")
	}

	good := r.once(pluginWork("tick", ""), time.Hour, tool.Fingerprint())
	r.advance(time.Hour)
	if r.read("ticks.txt") != "x" || r.task(good).Status != tasks.Done {
		t.Errorf("the approved plugin did not run: %+v", r.task(good))
	}
	changed := r.once(pluginWork("tick", ""), time.Hour, tool.Fingerprint())
	r.write("plugins/tick.bas", tick+"\n' edited\n")
	r.advance(time.Hour)
	if got := r.task(changed); r.read("ticks.txt") != "x" || got.Status != tasks.Failed || !strings.Contains(got.Error, "was changed after") {
		t.Errorf("changed after approval: %+v", got)
	}
	deleted := r.once(pluginWork("tick", ""), time.Hour, tool.Fingerprint())
	os.Remove(filepath.Join(r.cfg.Workspace, "plugins", "tick.bas"))
	r.advance(time.Hour)
	if got := r.task(deleted); got.Status != tasks.Failed || !strings.Contains(got.Error, "no longer exists") {
		t.Errorf("deleted: %+v", got)
	}
	if got := r.inbox(); strings.Count(got, "FAILED") != 2 || !strings.Contains(got, "schedule it again") {
		t.Errorf("inbox:\n%s", got)
	}
}

func TestOneOffDoesNotHoldUpTheQueue(t *testing.T) {
	r := newRig(t, nil)
	r.write("plugins/tick.bas", tick)
	r.once(pluginWork("tick", ""), 24*time.Hour, "")
	r.now = r.now.Add(time.Minute)
	next := r.enqueue(pluginWork("tick", ""))
	r.settle()
	if r.task(next).Status != tasks.Done || r.read("ticks.txt") != "x" {
		t.Error("a task behind a waiting one-off did not run")
	}
}

func TestScheduledPromptLooksUpItsEarlierRuns(t *testing.T) {
	r := newRig(t, nil)
	look := call("previous_runs", nil)
	r.model = &scriptedModel{replies: []llm.Message{
		look, say("snow on the cedar"),
		say("a secret of another job"),
		look, say("ice along the pond"),
	}}
	r.schedulePrompt("Write a new haiku", tasks.Timing{Every: "1h"})
	r.now = r.now.Add(time.Minute)
	r.schedulePrompt("Another job", tasks.Timing{At: "10:30"})
	for range 8 {
		r.advance(15 * time.Minute)
	}

	seen := r.model.results
	if len(seen) != 2 || len(r.model.replies) != 0 {
		t.Fatalf("looked up %q, with %d replies left", seen, len(r.model.replies))
	}
	if !strings.Contains(seen[0], "no earlier run of this job") {
		t.Errorf("the first run was told %q", seen[0])
	}
	if want := "--- Run of Thu 2026-12-24 10:01 ---\nsnow on the cedar"; !strings.HasSuffix(seen[1], "asks for a comparison.\n\n"+want) {
		t.Errorf("the second run was told %q, want %q", seen[1], want)
	}
	if !strings.Contains(r.model.system, "call previous_runs first") || strings.Contains(r.model.system, "snow on the cedar") {
		t.Errorf("the instructions of a run:\n%s", r.model.system)
	}
}

func TestOnlyRepeatingPromptsHaveEarlierRuns(t *testing.T) {
	r := newRig(t, nil)
	r.model = &scriptedModel{replies: []llm.Message{say("one"), say("two")}}
	r.enqueue(promptWork("in the background"))
	r.settle()
	r.once(promptWork("once"), time.Minute, "")
	for _, wait := range []time.Duration{0, time.Minute} {
		r.advance(wait)
		if strings.Contains(strings.Join(r.model.tools, " ")+r.model.system, "previous_runs") {
			t.Error("a job that does not repeat was told about earlier runs")
		}
	}
}

func TestHistoryOfAPromptOutlivesABusySchedule(t *testing.T) {
	r := newRig(t, func(c *config.Config) { c.Tasks.KeepFinished = 0 })
	r.write("plugins/tick.bas", tick)
	r.model = &scriptedModel{}
	for range 25 {
		r.model.replies = append(r.model.replies, say("answer"))
	}
	prompt := r.schedulePrompt("x", tasks.Timing{Every: "1h"})
	r.schedule("tick", "", "15m")
	for range 25 * 4 {
		r.advance(15 * time.Minute)
	}
	if n := len(r.store.PreviousRuns(prompt, 100)); n != tasks.HistoryKept || r.sched(prompt).Runs != 25 {
		t.Errorf("%d of %d runs kept, want %d", n, r.sched(prompt).Runs, tasks.HistoryKept)
	}
	if n := len(r.store.Tasks()); n != tasks.HistoryKept+1 {
		t.Errorf("%d records in all; the plugin should have only its latest", n)
	}
	r.store.MarkSeen(&tasks.Inbox{})
	r.store.Cancel(prompt)
	r.advance(15 * time.Minute)
	if n := len(r.store.Tasks()); n != 1 {
		t.Errorf("%d records left once the schedule is gone", n)
	}
}
