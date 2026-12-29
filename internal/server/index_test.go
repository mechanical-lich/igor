package server

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/tasks"
)

const greeter = `function manifest()
    return {"name": "greeter", "description": "Greet someone.", "params": [{"name": "who", "required": true}]}
endfunction

function run(args)
    return "Hello " + args["who"]
endfunction
`

func TestPromptTasksHonourPluginModeAndDisabledTools(t *testing.T) {
	r := newRig(t, func(cfg *config.Config) {
		cfg.PluginMode = config.PluginsIndex
		cfg.DisabledTools = []string{"http_get"}
	})
	r.write("plugins/greeter.bas", greeter)
	check := func(kind string) {
		t.Helper()
		offered := strings.Join(r.model.tools, ",")
		if strings.Contains(offered, "greeter") || strings.Contains(offered, "http_get") || !strings.Contains(offered, "describe_plugin") {
			t.Errorf("%s: tools %s", kind, offered)
		}
		if !strings.HasSuffix(r.model.system, `- greeter(who): "Greet someone."`) || !strings.Contains(r.model.system, "# Background task") {
			t.Errorf("%s: the instructions do not end with the index", kind)
		}
		if len(r.model.results) != 1 || r.model.results[0] != "Hello Ada" {
			t.Errorf("%s: results %q", kind, r.model.results)
		}
	}
	replies := func() []llm.Message {
		return []llm.Message{call("run_plugin", map[string]any{"name": "greeter", "args": map[string]any{"who": "Ada"}}), say("done")}
	}

	r.model = &scriptedModel{replies: replies()}
	id := r.enqueue(promptWork("greet Ada"))
	r.settle()
	if task := r.task(id); task.Status != tasks.Done {
		t.Fatalf("%+v", task)
	}
	check("a background task")

	r.model = &scriptedModel{replies: replies()}
	if _, err := r.store.AddSchedule(promptWork("greet Ada"), tasks.Timing{Every: "1h"}, version(""), 20); err != nil {
		t.Fatal(err)
	}
	r.advance(61 * time.Minute)
	check("a scheduled prompt")
}

func TestScheduleOfADisabledToolSaysWhy(t *testing.T) {
	r := newRig(t, func(cfg *config.Config) { cfg.DisabledTools = []string{"export_json"} })
	work := tasks.Work{Kind: tasks.KindPlugin, Title: "x", Plugin: "export_json", Args: json.RawMessage(`{}`)}
	sch, err := r.store.AddSchedule(work, tasks.Timing{Every: "1h"}, version("builtin"), 20)
	if err != nil {
		t.Fatal(err)
	}
	r.advance(61 * time.Minute)
	saved, err := r.store.Schedule(sch.ID)
	if err != nil || !saved.Paused || !strings.Contains(saved.PausedReason, "export_json is turned off by disabled_tools") {
		t.Errorf("%+v, %v", saved, err)
	}
}

func TestPromptTasksHonourWritePlugins(t *testing.T) {
	r := newRig(t, func(c *config.Config) { c.WritePlugins = false })
	r.model = &scriptedModel{replies: []llm.Message{
		call("write_file", map[string]any{"path": "plugins/tick.bas", "content": tick}),
		call("write_file", map[string]any{"path": "story.txt", "content": "Once"}),
		say("done"),
	}}
	r.enqueue(promptWork("x"))
	r.settle()
	if r.read("plugins/tick.bas") != "" || r.read("story.txt") != "Once" || !strings.Contains(r.model.system, "you cannot write, change or delete") {
		t.Errorf("plugin %q, story %q", r.read("plugins/tick.bas"), r.read("story.txt"))
	}
}
