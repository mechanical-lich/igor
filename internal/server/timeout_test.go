//go:build unix

package server

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// busy is a plugin that works for so many seconds, by the clock with whole seconds
// that scripts have, so it can take up to one less.
func busy(name, seconds, then string) string {
	return source(name, "let until_ = timestamp() + "+seconds+"\nwhile timestamp() < until_\nwend\n"+then)
}

func timed(tool, job int) func(*config.Config) {
	return func(cfg *config.Config) {
		cfg.Limits.ToolTimeoutSeconds, cfg.Tasks.PluginTimeoutSeconds, cfg.Limits.MaxIterations = tool, job, 1<<40
	}
}

const overTime = "the plugin was stopped after 1 seconds, the limit set by tasks.plugin_timeout_seconds in the config"

func TestJobsHaveATimeLimitOfTheirOwn(t *testing.T) {
	t.Parallel()
	r, srv := notifyRig(t, timed(1, 20))
	r.write("plugins/job.bas", busy("job", "3", `return "finished"`))
	scheduled := r.schedule("job", `{}`, "1h")
	summed := r.summarized("job2", busy("job2", "3", `return "raw"`), "1h")
	m := r.listen("In words.")
	once := r.enqueue(pluginWork("job", `{}`))
	r.advance(time.Hour)
	for what, task := range map[string]*tasks.Task{"scheduled": r.last(scheduled), "one-off": r.task(once)} {
		if task.Status != tasks.Done || task.Result != "finished" {
			t.Errorf("%s: %+v", what, task)
		}
	}
	if task := r.last(summed); task.Status != tasks.Done || len(m.got) != 1 || !strings.Contains(m.got[0].user, "raw") {
		t.Errorf("with a summary: %+v", task)
	}
	if got := srv.all(); len(got) != 3 {
		t.Errorf("sent %v", got)
	}
}

func TestToolsKeepTheirLimitInAPrompt(t *testing.T) {
	t.Parallel()
	r := newRig(t, timed(1, 20))
	r.write("plugins/job.bas", busy("job", "3", `return "finished"`))
	r.model = &scriptedModel{replies: []llm.Message{call("run_plugin", map[string]any{"name": "job"}), say("ok")}}
	r.enqueue(promptWork("x"))
	r.settle()
	if got := r.model.results; len(got) != 1 || !strings.Contains(got[0], "tool timed out after 1 seconds") {
		t.Errorf("the model was told %q", got)
	}
}

func TestJobsOverTheirLimitFail(t *testing.T) {
	t.Parallel()
	r, srv := notifyRig(t, func(cfg *config.Config) {
		timed(20, 1)(cfg)
		cfg.Tasks.MaxFailures = 9
		json.Unmarshal([]byte(`{"slow": {"description": "S.", "run": ["sleep", "30"], "timeout_seconds": 25}}`), &cfg.CommandsGiven)
		if err := cfg.OpenCommands(); err != nil {
			t.Fatal(err)
		}
	})
	r.write("plugins/job.bas", busy("job", "9", `return 1`))
	r.write("plugins/caught.bas", busy("caught", "0", "try\nlet x = command(\"slow\")\ncatch e\nend try\nreturn 1"))
	r.write("plugins/runs.bas", source("runs", `return command("slow")`))
	id := r.schedule("job", `{}`, "1h")
	summed := r.summarized("job2", busy("job2", "9", `return 1`), "1h")
	began := time.Now()
	r.advance(time.Hour)
	one, two := r.enqueue(pluginWork("runs", `{}`)), r.enqueue(pluginWork("caught", `{}`))
	r.settle()
	if took := time.Since(began); took > 15*time.Second {
		t.Errorf("it took %s", took)
	}
	for what, task := range map[string]*tasks.Task{"scheduled": r.last(id), "with a summary": r.last(summed), "in a command": r.task(one), "caught by the script": r.task(two)} {
		if task.Status != tasks.Failed || !strings.HasPrefix(task.Error, overTime) {
			t.Errorf("%s: %s, %q", what, task.Status, task.Error)
		}
	}
	if text := r.task(one).Error; !strings.Contains(text, "the command slow was stopped, because the call it is part of") {
		t.Errorf("which command was running is not told: %q", text)
	}
	if r.sched(id).Failures != 1 {
		t.Error("it is a failed run like any other")
	}
	if got := srv.all(); len(got) != 4 || got[0]["status"] != "failed" || !strings.Contains(got[0]["text"].(string), "tasks.plugin_timeout_seconds") {
		t.Errorf("sent %v", got)
	}
}

// A service that never answers is given the time of a tool, not that of the job, and
// that comes on top of the job's own.
func TestNotifiersKeepTheLimitOfATool(t *testing.T) {
	t.Parallel()
	r, srv := notifyRig(t, timed(1, 3))
	r.cfg.Limits.ToolTimeoutSeconds = 2
	r.cfg.Tasks.PluginTimeoutSeconds = 1
	hold := make(chan struct{})
	defer close(hold)
	srv.hold = hold
	r.write("plugins/job.bas", source("job", `return notify("a")`))
	began := time.Now()
	id := r.enqueue(pluginWork("job", `{}`))
	r.settle()
	task := r.task(id)
	if task.Status != tasks.Done || task.Result != "false" || task.Progress.Failed != 1 || task.Notification.State != tasks.NotifyFailed {
		t.Errorf("%+v, %+v, %+v", task, task.Progress, task.Notification)
	}
	if took := time.Since(began); took < 4*time.Second || took > 15*time.Second {
		t.Errorf("two sends of two seconds took %s", took)
	}
}

func TestStoppingSaysWhatItWaitsFor(t *testing.T) {
	t.Parallel()
	r := newRig(t, timed(1, 20))
	r.write("plugins/job.bas", source("job", `file_write("begun.txt", "x")
while not file_exists("go.txt")
wend
return "finished"`))
	id := r.enqueue(pluginWork("job", `{}`))
	ctx, stop := context.WithCancel(context.Background())
	over := make(chan struct{})
	go func() { defer close(over); r.Run(ctx) }()
	for r.read("begun.txt") == "" {
		time.Sleep(time.Millisecond)
	}
	stop()
	for {
		r.reporting.Lock()
		said := r.said("waiting for task " + id)
		r.reporting.Unlock()
		if said {
			break
		}
		time.Sleep(time.Millisecond)
	}
	os.WriteFile(r.cfg.Workspace+"/go.txt", nil, 0o600)
	<-over
	if r.task(id).Status != tasks.Done || !r.said("is stopped after 20s") || !r.said("Ctrl-C again quits without waiting") {
		t.Errorf("events: %q", r.events)
	}
	// With nothing running there is nothing to say.
	r = newRig(t, nil)
	r.Run(ctx)
	if r.said("waiting") {
		t.Errorf("events: %q", r.events)
	}
}

func (r *rig) limit(id, limit string) {
	r.t.Helper()
	if _, err := r.store.SetTimeLimit(id, limit); err != nil {
		r.t.Fatal(err)
	}
}

func TestAJobWithATimeLimitOfItsOwn(t *testing.T) {
	t.Parallel()
	r := newRig(t, timed(1, 1))
	// Longer than the usual one, for each kind of job.
	r.write("plugins/job.bas", busy("job", "3", `return "finished"`))
	scheduled := r.schedule("job", `{}`, "1h")
	summed := r.summarized("job2", busy("job2", "3", `return "raw"`), "1h")
	r.listen("In words.")
	r.limit(scheduled, "20s")
	r.limit(summed, "20s")
	work := pluginWork("job", `{}`)
	work.TimeLimit = "20s"
	once := r.enqueue(work)
	r.advance(time.Hour)
	for what, task := range map[string]*tasks.Task{"scheduled": r.last(scheduled), "with a summary": r.last(summed), "one-off": r.task(once)} {
		if task.Status != tasks.Done {
			t.Errorf("%s: %s", what, task.Error)
		}
	}
}

func TestWhatATimedOutJobSays(t *testing.T) {
	t.Parallel()
	r := newRig(t, func(cfg *config.Config) { timed(20, 20)(cfg); cfg.Tasks.MaxPluginTimeoutSeconds = 30 })
	r.write("plugins/job.bas", busy("job", "9", `return 1`))
	id := r.schedule("job", `{}`, "1h")
	r.limit(id, "1s")
	work := pluginWork("job", `{}`)
	work.TimeLimit = "1s"
	once := r.enqueue(work)
	r.advance(time.Hour)
	if got, want := r.last(id).Error, "the plugin was stopped after 1s, the time limit of schedule "+id+". To give it longer: igor -task "+id+" -set-time-limit <time>, such as 1h"; got != want {
		t.Errorf("got %q", got)
	}
	if got := r.task(once).Error; !strings.HasPrefix(got, "the plugin was stopped after 1s, the time limit of this job. To give it longer, ask igor to schedule it again") {
		t.Errorf("got %q", got)
	}
	// By the config, the schedule can still be given its own.
	usual := r.jobLimit(&tasks.Task{ScheduleID: id})
	if usual.For != 20*time.Second || !strings.Contains(usual.Says, "20 seconds, the limit set by tasks.plugin_timeout_seconds") || !strings.Contains(usual.Says, "-set-time-limit") {
		t.Errorf("got %+v", usual)
	}
	// One over the maximum, which only a file can hold, is cut to that.
	over := r.jobLimit(&tasks.Task{ScheduleID: id, Work: tasks.Work{TimeLimit: "2h"}})
	if over.For != 30*time.Second || !strings.HasPrefix(over.Says, "30s, the longest that tasks.max_plugin_timeout_seconds") || !strings.Contains(over.Says, "a time limit of 2h") {
		t.Errorf("got %+v", over)
	}
}
