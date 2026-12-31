package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/tasks"
)

func TestScheduleWithATimeLimit(t *testing.T) {
	limited := func(limit string, edit func(map[string]any)) (string, string, *tasks.Store) {
		asked := ""
		results, store := taskChat(t, func(o *TaskOptions) { o.Confirm = answer(true, &asked) }, schedule(func(a map[string]any) {
			a["time_limit"] = limit
			if edit != nil {
				edit(a)
			}
		}))
		return results[0], asked, store
	}
	const line = "Time limit: each run is stopped after 1h30m. Only one scheduled plugin runs at a time, so the others wait while this one does."
	_, asked, store := limited("90 minutes", nil)
	if all := store.Schedules(); len(all) != 1 || all[0].TimeLimit != "1h30m" || !strings.Contains(asked, line) {
		t.Errorf("saved %+v, asked:\n%s", all, asked)
	} else if text, _ := store.Details(all[0].ID); !strings.Contains(text, "Limit:     stopped after 1h30m") {
		t.Errorf("details:\n%s", text)
	}
	_, asked, store = limited("1h30m", func(a map[string]any) { delete(a, "every"); a["once"] = "in 10 minutes" })
	if all := store.Tasks(); len(all) != 1 || all[0].TimeLimit != "1h30m" || !strings.Contains(asked, line) {
		t.Errorf("once: %+v, asked:\n%s", all, asked)
	}
	_, asked, store = limited("2h", func(a map[string]any) { a["summarize"] = "Say it" })
	if all := store.Schedules(); len(all) != 1 || all[0].TimeLimit != "2h" || !strings.Contains(asked, "stopped after 2h") {
		t.Errorf("with a summary: %+v", all)
	}
	_, asked, store = limited("", nil)
	if all := store.Schedules(); len(all) != 1 || all[0].TimeLimit != "" || strings.Contains(asked, "Time limit") {
		t.Errorf("without: %+v, asked:\n%s", all, asked)
	}
	for limit, want := range map[string]string{
		"3h":   "a time limit of 3h is over the longest one allowed, which is 2h. Only the user can raise that, with tasks.max_plugin_timeout_seconds",
		"soon": `"soon" is not a time limit`,
	} {
		if result, asked, store := limited(limit, nil); !strings.Contains(result, want) || asked != "" || len(store.Schedules()) != 0 {
			t.Errorf("%s: %q, asked %q", limit, result, asked)
		}
	}
}

func TestSetTimeLimit(t *testing.T) {
	_, store := taskChat(t, func(o *TaskOptions) { o.Limits.ConfirmSchedules = false }, schedule(nil))
	opts := TaskOptions{Store: store, Limits: config.Default().Tasks}
	sch := store.Schedules()[0]
	waiting, _ := store.Enqueue(sch.Work, sch.ID)
	for _, c := range []struct{ given, keeps, says string }{
		{"45m", "45m", "is stopped after 45m from now on"}, {"default", "", "the usual time limit from now on, which is 10m"},
	} {
		said, err := SetTimeLimit(opts, sch.ID, c.given)
		now, _ := store.Schedule(sch.ID)
		run, _ := store.Task(waiting.ID)
		if err != nil || !strings.Contains(said, c.says) || now.TimeLimit != c.keeps || run.TimeLimit != c.keeps {
			t.Errorf("%s: %q, %v, %q, %q", c.given, said, err, now.TimeLimit, run.TimeLimit)
		}
	}
	store.UpdateTask(waiting.ID, func(t *tasks.Task) error { t.Status = tasks.Running; return nil })
	if said, err := SetTimeLimit(opts, sch.ID, "20m"); err != nil || !strings.Contains(said, "A run in progress keeps") {
		t.Errorf("%q, %v", said, err)
	}
	prompt, _ := store.Enqueue(tasks.Work{Kind: tasks.KindPrompt, Prompt: "x"}, "")
	once, _ := store.Enqueue(sch.Work, "")
	if _, err := SetTimeLimit(opts, once.ID, "20m"); err != nil {
		t.Error(err)
	}
	store.UpdateTask(once.ID, func(t *tasks.Task) error { t.Status = tasks.Running; return nil })
	for _, c := range []struct{ id, given, want string }{
		{sch.ID, "3h", "over the longest one allowed"}, {sch.ID, "x", "not a time limit"}, {prompt.ID, "20m", "tasks.prompt_timeout_seconds"},
		{once.ID, "30m", "has already started"}, {waiting.ID, "30m", "a run of schedule"},
	} {
		if _, err := SetTimeLimit(opts, c.id, c.given); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s %s: %v", c.id, c.given, err)
		}
	}
	if now, _ := store.Schedule(sch.ID); now.TimeLimit != "20m" {
		t.Errorf("a refused change left %q", now.TimeLimit)
	}
}

// The model can set a limit for something new, which the user approves, and has no
// way to change that of a schedule there is.
func TestTheModelCannotChangeATimeLimit(t *testing.T) {
	ag, _ := setup(t, &scriptedModel{}, nil)
	ag.UseTasks(TaskOptions{Limits: config.Default().Tasks})
	var with []string
	for _, def := range ag.toolDefs() {
		raw, _ := json.Marshal(def)
		if strings.Contains(string(raw), "time_limit") {
			with = append(with, def.Function.Name)
			if !strings.Contains(string(raw), "longer than 10m") || !strings.Contains(string(raw), "2h at most") {
				t.Errorf("%s", raw)
			}
		}
	}
	if len(with) != 1 || with[0] != "schedule_plugin" {
		t.Errorf("tools with it: %v", with)
	}
}

func TestToolTimeoutSaysThatJobsGetLonger(t *testing.T) {
	const long = "function manifest()\nreturn {\"name\": \"long\", \"description\": \"d\"}\nendfunction\nfunction run(args)\nwhile true\nwend\nendfunction\n"
	const sentence = "tool timed out after 1 seconds. A plugin that runs as a scheduled or background job is allowed longer than this"
	for most, want := range map[int]bool{7200: true, 1: false} {
		r := openPlugins(t, long, func(cfg *config.Config) {
			cfg.Limits.ToolTimeoutSeconds, cfg.Limits.MaxIterations, cfg.Tasks.MaxPluginTimeoutSeconds = 1, 1<<40, most
		})
		if _, err := r.Call(context.Background(), "long", "{}"); err == nil || strings.Contains(err.Error(), sentence) != want {
			t.Errorf("at most %d: %v", most, err)
		}
	}
}

// openPlugins opens a workspace with one plugin as the programs do.
func openPlugins(t *testing.T, code string, edit func(*config.Config)) *plugin.Registry {
	t.Helper()
	cfg := config.Default()
	cfg.Home = t.TempDir()
	cfg.Workspace = filepath.Join(cfg.Home, "workspace")
	edit(&cfg)
	os.MkdirAll(filepath.Join(cfg.Workspace, "plugins"), 0o755)
	os.WriteFile(filepath.Join(cfg.Workspace, "plugins/p.bas"), []byte(code), 0o600)
	sb, err := sandbox.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sb.Close() })
	r, err := plugin.Open(sb, cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.Reload()
	return r
}
