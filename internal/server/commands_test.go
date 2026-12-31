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
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/tasks"
)

const oneCommand = `{"disk": {"description": "Free space.", "run": ["echo", "80% full"]}}`

// define gives the server these commands, as if it had been started with them.
func (r *rig) define(text string) {
	r.t.Helper()
	r.cfg.CommandsGiven = nil
	if err := json.Unmarshal([]byte(text), &r.cfg.CommandsGiven); err != nil {
		r.t.Fatal(err)
	}
	if err := r.cfg.OpenCommands(); err != nil {
		r.t.Fatal(err)
	}
}

func commandRig(t *testing.T, edit func(*config.Config)) *rig {
	r := newRig(t, edit)
	r.define(oneCommand)
	r.write("plugins/report.bas", source("report", `return "disk: " + command("disk")`))
	return r
}

// approved is what the user approves of a plugin, with the commands of a config.
func (r *rig) approved(name string) plugin.Version {
	r.t.Helper()
	sb, err := sandbox.New(r.cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	defer sb.Close()
	reg, err := plugin.Open(sb, r.cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	v, ok := plugin.Read(sb, name, "")
	if !ok {
		r.t.Fatalf("no plugin %s", name)
	}
	return reg.WithCommands(v)
}

func (r *rig) scheduleApproved(name string) string {
	r.t.Helper()
	sch, err := r.store.AddSchedule(pluginWork(name, `{}`), tasks.Timing{Every: "1h"}, r.approved(name), 20)
	if err != nil {
		r.t.Fatal(err)
	}
	return sch.ID
}

func TestAScheduledPluginRunsItsCommand(t *testing.T) {
	r := commandRig(t, nil)
	id := r.scheduleApproved("report")
	r.advance(time.Hour)
	if last := r.last(id); last.Status != tasks.Done || last.Result != "disk: 80% full\n" {
		t.Errorf("got %+v", last)
	}
}

func TestAChangedCommandPausesTheSchedule(t *testing.T) {
	for name, c := range map[string]struct{ now, want string }{
		"changed": {`{"disk": {"description": "Free space.", "run": ["echo", "other"]}}`, "the command disk, which its plugin uses, is not defined in the config as it was when the schedule was approved. If the config was changed since igor-server started, restart it."},
		"removed": {`{}`, "its plugin uses the command disk, which is not in the config."},
		"confirm": {`{"disk": {"description": "Free space.", "run": ["echo", "80% full"], "confirm": true}}`, `has "confirm" in the config`},
	} {
		t.Run(name, func(t *testing.T) {
			r := commandRig(t, func(cfg *config.Config) { cfg.Tasks.AutoApprove = []config.Change{config.PluginChanges} })
			id := r.scheduleApproved("report")
			r.define(c.now)
			r.advance(time.Hour)
			sch := r.sched(id)
			if !sch.Paused || !strings.Contains(sch.PausedReason, c.want) || !strings.Contains(sch.PausedReason, "resume the schedule") || sch.Runs != 0 {
				t.Errorf("got %+v", sch)
			}
			for _, task := range r.store.Tasks() {
				if task.Status != tasks.Cancelled || task.Result != "" {
					t.Errorf("task: %+v", task)
				}
			}
		})
	}
	// The other way round: the user approved the new one, and this server is still
	// running with the old one.
	r := commandRig(t, nil)
	r.define(`{"disk": {"description": "Free space.", "run": ["echo", "other"]}}`)
	id := r.scheduleApproved("report")
	r.define(oneCommand)
	r.advance(time.Hour)
	if sch := r.sched(id); !sch.Paused || !strings.Contains(sch.PausedReason, "restart it") {
		t.Errorf("an older server: %+v", sch)
	}
	// A change to a command it does not use is nothing to it.
	r = commandRig(t, nil)
	id = r.scheduleApproved("report")
	r.define(strings.Replace(oneCommand, `{"disk"`, `{"other": {"description": "O.", "run": ["echo"]}, "disk"`, 1))
	r.advance(time.Hour)
	if last := r.last(id); last.Status != tasks.Done {
		t.Errorf("got %+v", last)
	}
}

func TestASingleRunWithAChangedCommandFails(t *testing.T) {
	r := commandRig(t, nil)
	add := func() string {
		task, err := r.store.AddOnce(pluginWork("report", `{}`), r.now.Add(time.Hour), r.approved("report"), 20)
		if err != nil {
			t.Fatal(err)
		}
		return task.ID
	}
	id := add()
	r.advance(time.Hour)
	if task := r.task(id); task.Status != tasks.Done {
		t.Errorf("unchanged: %+v", task)
	}
	id = add()
	r.define(`{"disk": {"description": "Free space.", "run": ["echo", "other"]}}`)
	r.advance(time.Hour)
	if task := r.task(id); task.Status != tasks.Failed || !strings.Contains(task.Error, "not run: the command disk") || task.Result != "" {
		t.Errorf("changed: %+v", task)
	}
}

func TestAScheduleWrittenByHandIsHeldToItsCommands(t *testing.T) {
	r := commandRig(t, nil)
	id := r.scheduleApproved("report")
	bare := func(s *tasks.Schedule) error { s.Fingerprint, s.Commands = "", nil; return nil }
	r.store.UpdateSchedule(id, bare)
	r.advance(time.Hour)
	if sch := r.sched(id); sch.Paused || sch.Fingerprint == "" || len(sch.Commands) != 1 || r.last(id).Status != tasks.Done {
		t.Fatalf("first run: %+v", sch)
	}
	r.define(`{"disk": {"description": "Free space.", "run": ["echo", "other"]}}`)
	r.advance(time.Hour)
	if !r.sched(id).Paused {
		t.Error("it should have been held to the first definition")
	}
	r.define(strings.Replace(oneCommand, `"run"`, `"confirm": true, "run"`, 1))
	id = r.scheduleApproved("report")
	r.store.UpdateSchedule(id, bare)
	r.advance(time.Hour)
	if sch := r.sched(id); !sch.Paused || !strings.Contains(sch.PausedReason, `"confirm"`) {
		t.Errorf("one that has to be confirmed: %+v", sch)
	}

	// One from before the commands were recorded was never approved for any.
	r.define(oneCommand)
	id = r.scheduleApproved("report")
	r.store.UpdateSchedule(id, func(s *tasks.Schedule) error { s.Commands = nil; return nil })
	r.advance(time.Hour)
	if !r.sched(id).Paused {
		t.Error("a command that was not approved was run")
	}
}

func TestAnAcceptedPluginChangeAndCommands(t *testing.T) {
	r := commandRig(t, func(cfg *config.Config) { cfg.Tasks.AutoApprove = []config.Change{config.PluginChanges} })
	const both = `{"disk": {"description": "Free space.", "run": ["echo", "80% full"]}, "load": {"description": "L.", "run": ["echo", "0.5"]}}`
	r.define(both)
	id := r.scheduleApproved("report")
	r.write("plugins/report.bas", source("report", `return command("disk") + command("load")`))
	r.advance(time.Hour)
	if sch := r.sched(id); sch.Paused || sch.Accepted == nil || len(sch.Commands) != 2 || r.last(id).Result != "80% full\n0.5\n" {
		t.Fatalf("with another command: %+v", sch)
	}
	// Changes to plugins are accepted, and not changes to commands.
	r.define(strings.Replace(both, "80% full", "other", 1))
	r.write("plugins/report.bas", source("report", `return command("disk")`))
	r.advance(time.Hour)
	if sch := r.sched(id); !sch.Paused || !strings.Contains(sch.PausedReason, "the command disk") {
		t.Errorf("with a changed command: %+v", sch)
	}
}

func TestBackgroundPromptsAndCommands(t *testing.T) {
	r := commandRig(t, nil)
	r.define(`{"disk": {"description": "Free space.", "run": ["echo", "80% full"]}, "restart": {"description": "R.", "run": ["echo", "done"], "confirm": true}}`)
	r.model = &scriptedModel{replies: []llm.Message{call("run_command", map[string]any{"name": "disk"}), call("run_command", map[string]any{"name": "restart"}), say("ok")}}
	r.enqueue(promptWork("look"))
	r.settle()
	if len(r.model.results) != 2 || r.model.results[0] != "80% full\n" || !strings.Contains(r.model.results[1], "nobody here to ask") {
		t.Errorf("results: %q", r.model.results)
	}
	if !strings.Contains(r.model.system, "# Commands") || strings.Contains(r.model.system, "For a recurring report") {
		t.Error("it should be told about commands, and not about scheduling")
	}

	r.cfg.DisabledTools = []string{"run_command"}
	r.model = &scriptedModel{replies: []llm.Message{call("run_command", map[string]any{"name": "disk"}), say("ok")}}
	r.enqueue(promptWork("look"))
	r.settle()
	if strings.Contains(strings.Join(r.model.tools, " "), "run_command") || !strings.Contains(r.model.results[0], "no tool named") || strings.Contains(r.model.system, "run_command") {
		t.Errorf("turned off: %q, %q", r.model.tools, r.model.results)
	}
}

// Every way in which the output of a command is kept or passed on.
func TestASecretInTheOutputOfACommandIsNowhere(t *testing.T) {
	r := newRig(t, nil)
	os.WriteFile(r.cfg.SecretsPath(), []byte(`{"token": {"value": "`+key+`"}}`), 0o600)
	r.define(`{
		"good": {"description": "G.", "run": ["echo", "found ` + key + `"]},
		"bad": {"description": "B.", "run": ["sh", "-c", "echo 'bad ` + key + `' >&2; exit 2"]},
		"short": {"description": "S.", "run": ["echo", "found ` + key + `"], "max_output_bytes": 15}}`)
	r.write("plugins/report.bas", source("report", "let x = command(\"good\")\nprint x\nlog_write(x)\nfile_write(\"out.txt\", x)\nreturn {\"data\": [x, command(\"short\")]}"))
	r.write("plugins/fails.bas", source("fails", `return command("bad")`))
	m := r.listen("it was " + key)
	id := r.scheduleApproved("report")
	r.store.UpdateSchedule(id, func(s *tasks.Schedule) error { s.Summarize = instruction; return nil })
	bad := r.scheduleApproved("fails")
	r.advance(time.Hour)

	if last := r.last(id); last.Result != "it was [secret token]" || strings.Count(last.Collected.Text, "found [secret token]") != 2 || !strings.Contains(last.Collected.Text, "cut here") {
		t.Errorf("report: %+v, %+v", last, last.Collected)
	}
	if last := r.last(bad); last.Status != tasks.Failed || !strings.Contains(last.Error, "exit status 2") || !strings.Contains(last.Error, "bad [secret token]") {
		t.Errorf("fails: %+v", last)
	}
	if len(m.got) != 1 || strings.Contains(m.got[0].user, "s3cr") || len(m.got[0].tools) != 0 {
		t.Errorf("requests: %+v", m.got)
	}
	if text := r.read("out.txt"); !strings.Contains(text, "found [secret token]") {
		t.Errorf("file: %q", text)
	}
	// Paused, so that a reason is written down too.
	r.define(`{"good": {"description": "G.", "run": ["echo", "` + key + ` ` + key + `"]}}`)
	r.advance(time.Hour)
	if !r.sched(id).Paused {
		t.Error("not paused")
	}

	scripted := &scriptedModel{replies: []llm.Message{call("run_command", map[string]any{"name": "good"}), say("ok")}}
	r.model = scripted
	r.newModel = func(config.Config) llm.Client { return scripted }
	r.enqueue(promptWork("look"))
	r.settle()
	if len(scripted.results) != 1 || scripted.results[0] != "[secret token] [secret token]\n" {
		t.Errorf("results: %q", scripted.results)
	}
	r.nowhere(key)
	r.nowhere(key[:9])
}

func TestCancellingATaskStopsItsCommand(t *testing.T) {
	r := newRig(t, nil)
	r.define(`{"slow": {"description": "S.", "run": ["sleep", "50"]}}`)
	r.write("plugins/wait.bas", source("wait", `return command("slow")`))
	id := r.enqueue(pluginWork("wait", `{}`))
	start := time.Now()
	r.Step(context.Background())
	for r.task(id).Status != tasks.Running {
		time.Sleep(time.Millisecond)
	}
	if _, err := r.store.Cancel(id); err != nil {
		t.Fatal(err)
	}
	r.plugins.wait()
	if task := r.task(id); task.Status != tasks.Cancelled || time.Since(start) > 20*time.Second {
		t.Errorf("after %s: %+v", time.Since(start), task)
	}
}
