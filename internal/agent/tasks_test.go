package agent

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// taskChat runs one turn in which the model makes the given tool calls, after
// writing the shout plugin, and returns the result of each.
func taskChat(t *testing.T, edit func(*TaskOptions), calls ...llm.Message) ([]string, *tasks.Store) {
	t.Helper()
	replies := append([]llm.Message{call("0", "write_file", map[string]any{"path": "plugins/shout.bas", "content": shoutPlugin})}, calls...)
	model := &scriptedModel{replies: append(replies, say("done"))}
	ag, _ := setup(t, model, nil)
	opts := TaskOptions{
		Store:         tasks.Open(filepath.Join(t.TempDir(), "tasks")),
		Limits:        config.Default().Tasks,
		ServerRunning: func() bool { return true },
		Confirm: func(context.Context, string) (bool, error) {
			t.Error("the user was asked when they should not have been")
			return false, nil
		},
	}
	edit(&opts)
	ag.UseTasks(opts)
	if _, err := ag.Send(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	var results []string
	for _, seen := range model.seen[2:] {
		results = append(results, lastToolResult(seen))
	}
	return results, opts.Store
}

func schedule(edit func(args map[string]any)) llm.Message {
	args := map[string]any{"plugin": "shout", "args": map[string]any{"text": "hi"}, "every": "12h", "title": "Morning shout"}
	if edit != nil {
		edit(args)
	}
	return call("s", "schedule_plugin", args)
}

func answer(yes bool, asked *string) func(context.Context, string) (bool, error) {
	return func(_ context.Context, question string) (bool, error) {
		*asked = question
		return yes, nil
	}
}

func TestSchedulePluginAsksAndSaves(t *testing.T) {
	var asked string
	results, store := taskChat(t, func(o *TaskOptions) { o.Confirm = answer(true, &asked) }, schedule(nil))

	for _, want := range []string{"shout", "plugins/shout.bas", `{"text":"hi"}`, "every 12h", "starting one interval from now", "after this chat ends"} {
		if !strings.Contains(asked, want) {
			t.Errorf("the question lacks %q:\n%s", want, asked)
		}
	}
	all := store.Schedules()
	if len(all) != 1 {
		t.Fatalf("got %d schedules; tool said %q", len(all), results[0])
	}
	sch := all[0]
	if sch.Plugin != "shout" || sch.ArgsText() != `{"text":"hi"}` || sch.Every != "12h" || sch.Title != "Morning shout" || sch.Kind != tasks.KindPlugin {
		t.Errorf("saved %+v", sch)
	}
	if len(sch.Fingerprint) != 16 {
		t.Errorf("no fingerprint: %q", sch.Fingerprint)
	}
	if !strings.Contains(results[0], sch.ID) || !strings.Contains(results[0], "igor-server is running") {
		t.Errorf("result: %q", results[0])
	}
}

func TestSchedulePluginDeclinedOrNobodyToAsk(t *testing.T) {
	var asked string
	results, store := taskChat(t, func(o *TaskOptions) { o.Confirm = answer(false, &asked) }, schedule(nil))
	if !strings.Contains(results[0], "did not approve") || len(store.Schedules()) != 0 {
		t.Errorf("declined: %q, %d schedules", results[0], len(store.Schedules()))
	}

	for name, confirm := range map[string]func(context.Context, string) (bool, error){
		"no callback": nil,
		"one-shot":    func(context.Context, string) (bool, error) { return false, ErrNobodyToAsk },
	} {
		results, store := taskChat(t, func(o *TaskOptions) { o.Confirm = confirm }, schedule(nil))
		if !strings.Contains(results[0], "interactive chat") || len(store.Schedules()) != 0 {
			t.Errorf("%s: %q, %d schedules", name, results[0], len(store.Schedules()))
		}
	}
}

func TestSchedulePluginWithoutConfirmation(t *testing.T) {
	// The default Confirm in taskChat fails the test if it is called.
	_, store := taskChat(t, func(o *TaskOptions) { o.Limits.ConfirmSchedules = false },
		schedule(func(a map[string]any) { a["args"] = `{"text": "as a string"}` }),
		schedule(func(a map[string]any) { a["plugin"] = "list_files"; delete(a, "args") }))
	all := store.Schedules()
	if len(all) != 2 {
		t.Fatalf("got %d schedules", len(all))
	}
	for _, sch := range all {
		if sch.Plugin == "shout" && sch.ArgsText() != `{"text":"as a string"}` {
			t.Errorf("arguments: %s", sch.ArgsText())
		}
		if sch.Plugin == "list_files" && sch.Fingerprint != "builtin" {
			t.Errorf("fingerprint: %s", sch.Fingerprint)
		}
	}
}

func TestSchedulePluginRefusals(t *testing.T) {
	set := func(key string, value any) func(map[string]any) {
		return func(a map[string]any) { a[key] = value }
	}
	for _, c := range []struct {
		edit func(map[string]any)
		want string
	}{
		{set("plugin", "nosuch"), `no plugin named "nosuch"`},
		{set("plugin", "remember"), "no plugin named"}, // not a plugin at all
		{set("plugin", ""), `missing required argument "plugin"`},
		{set("every", ""), `missing required argument "every"`},
		{set("every", "daily"), "is not an interval"},
		{set("every", "4m59s"), "shortest interval allowed is 5m0s"},
		{set("args", map[string]any{"times": 2}), `needs the argument "text"`},
		{set("args", []int{1}), "must be a JSON object"},
	} {
		results, store := taskChat(t, func(*TaskOptions) {}, schedule(c.edit))
		if !strings.Contains(results[0], "error: ") || !strings.Contains(results[0], c.want) || len(store.Schedules()) != 0 {
			t.Errorf("want %q, got %q", c.want, results[0])
		}
	}
}

func TestScheduleCountLimit(t *testing.T) {
	results, store := taskChat(t, func(o *TaskOptions) { o.Limits.ConfirmSchedules, o.Limits.MaxSchedules = false, 1 },
		schedule(nil), schedule(nil))
	if !strings.Contains(results[1], "limit is 1") || len(store.Schedules()) != 1 {
		t.Errorf("got %q, %d schedules", results[1], len(store.Schedules()))
	}
}

func TestBackgroundTaskListStatusAndCancel(t *testing.T) {
	store := tasks.Open(filepath.Join(t.TempDir(), "tasks"))
	old, err := store.Enqueue(tasks.Work{Kind: tasks.KindPrompt, Title: "Earlier job", Prompt: "Do it"}, "")
	if err != nil {
		t.Fatal(err)
	}
	store.UpdateTask(old.ID, func(task *tasks.Task) error {
		task.Status, task.Error = tasks.Failed, "the disk is full"
		return nil
	})
	queued, _ := store.Enqueue(tasks.Work{Kind: tasks.KindPrompt, Title: "Waiting job", Prompt: "Wait"}, "")

	results, _ := taskChat(t, func(o *TaskOptions) {
		o.Store = store
		o.ServerRunning = func() bool { return false }
	},
		call("1", "start_background_task", map[string]any{"prompt": "Summarise data.csv into summary.md", "title": "Summary"}),
		call("2", "start_background_task", map[string]any{"title": "No prompt"}),
		call("3", "list_tasks", nil),
		call("4", "task_status", map[string]any{"id": old.ID}),
		call("5", "task_status", map[string]any{"id": "../igor"}),
		call("6", "cancel_task", map[string]any{"id": queued.ID}),
		call("7", "cancel_task", map[string]any{"id": queued.ID}),
	)
	for i, want := range [][]string{
		{"Queued as t-", "NOT running"},
		{`missing required argument "prompt"`},
		{"Earlier job", "Waiting job", "Summary", "the disk is full", "NOT running"},
		{"Status:    failed", "the disk is full", "NOT running"},
		{"is not a task id", "list_tasks"},
		{"before it started", "NOT running"},
		{"already finished"},
	} {
		for _, w := range want {
			if !strings.Contains(results[i], w) {
				t.Errorf("call %d lacks %q:\n%s", i+1, w, results[i])
			}
		}
	}
	all := store.Tasks()
	if last := all[len(all)-1]; last.Kind != tasks.KindPrompt || last.Prompt != "Summarise data.csv into summary.md" || last.Status != tasks.Queued {
		t.Errorf("queued %+v", last)
	}
}

func TestTaskToolNamesAndInstructions(t *testing.T) {
	model := &scriptedModel{replies: []llm.Message{
		call("1", "write_file", map[string]any{"path": "plugins/x.bas", "content": strings.Replace(shoutPlugin, `"shout"`, `"list_tasks"`, 1)}),
		say("ok"),
	}}
	ag, _ := setup(t, model, nil)
	if strings.Contains(ag.Messages()[0].Content, "schedule_plugin") {
		t.Error("an agent without the tools should not be told about them")
	}
	ag.UseTasks(TaskOptions{Store: tasks.Open(t.TempDir()), ServerRunning: func() bool { return false }})
	if !strings.Contains(ag.Messages()[0].Content, "schedule_plugin") {
		t.Error("the instructions should explain the tools")
	}
	if _, err := ag.Send(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	offered := strings.Join(model.tools[0], ",")
	for _, name := range taskToolNames {
		if !strings.Contains(offered, name) {
			t.Errorf("%s was not offered", name)
		}
	}
	if got := lastToolResult(model.seen[1]); !strings.Contains(got, "belongs to a built-in tool") {
		t.Errorf("a plugin named like a task tool should be refused: %q", got)
	}
}

func TestFirstRunIsOneIntervalAway(t *testing.T) {
	_, store := taskChat(t, func(o *TaskOptions) { o.Limits.ConfirmSchedules = false }, schedule(nil))
	sch := store.Schedules()[0]
	if got := sch.NextRun.Sub(sch.Created); got != 12*time.Hour {
		t.Errorf("first run is %v after creation", got)
	}
}

func TestResumeSchedule(t *testing.T) {
	edited := call("e", "write_file", map[string]any{"path": "plugins/shout.bas", "content": shoutPlugin + "\n' fixed\n"})
	pause := func(store *tasks.Store) string {
		sch := store.Schedules()[0]
		store.UpdateSchedule(sch.ID, func(sch *tasks.Schedule) error {
			sch.Paused, sch.PausedReason, sch.Failures = true, "it failed", 3
			return nil
		})
		return sch.ID
	}
	// Each case resumes a schedule made in an earlier chat.
	for name, c := range map[string]struct {
		paused, edit, confirm bool
		reply                 func(context.Context, string) (bool, error) // nil: must not be asked
		want                  string
		active                bool
	}{
		"unchanged":            {paused: true, confirm: true, want: "is active", active: true},
		"changed, approved":    {paused: true, edit: true, confirm: true, reply: func(context.Context, string) (bool, error) { return true, nil }, want: "is active", active: true},
		"changed, declined":    {paused: true, edit: true, confirm: true, reply: func(context.Context, string) (bool, error) { return false, nil }, want: "not resumed: the user was asked"},
		"changed, nobody":      {paused: true, edit: true, confirm: true, reply: func(context.Context, string) (bool, error) { return false, ErrNobodyToAsk }, want: "not resumed: a recurring schedule needs"},
		"changed, no confirm":  {paused: true, edit: true, want: "is active", active: true},
		"edited before paused": {edit: true, confirm: true, reply: func(context.Context, string) (bool, error) { return true, nil }, want: "is active", active: true},
		"nothing to resume":    {confirm: true, want: "nothing to resume", active: true},
	} {
		t.Run(name, func(t *testing.T) {
			_, store := taskChat(t, func(o *TaskOptions) { o.Limits.ConfirmSchedules = false }, schedule(nil))
			id := store.Schedules()[0].ID
			before := store.Schedules()[0].Fingerprint
			if c.paused {
				pause(store)
			}
			var calls []llm.Message
			if c.edit {
				calls = append(calls, edited)
			}
			calls = append(calls, call("r", "resume_schedule", map[string]any{"id": id}))
			results, _ := taskChat(t, func(o *TaskOptions) {
				o.Store, o.Limits.ConfirmSchedules = store, c.confirm
				if c.reply != nil {
					o.Confirm = func(ctx context.Context, question string) (bool, error) {
						if !strings.Contains(question, "not the version you approved") {
							t.Errorf("question: %s", question)
						}
						return c.reply(ctx, question)
					}
				}
			}, calls...)
			if got := results[len(results)-1]; !strings.Contains(got, c.want) {
				t.Errorf("want %q, got %q", c.want, got)
			}
			sch := store.Schedules()[0]
			if sch.Paused == c.active {
				t.Errorf("schedule: %+v", sch)
			}
			if c.active && c.paused && sch.Failures != 0 {
				t.Error("the failure count should start afresh")
			}
			if accepted := sch.Fingerprint != before; accepted != (c.edit && c.active) {
				t.Errorf("fingerprint went from %s to %s", before, sch.Fingerprint)
			}
		})
	}
}

func TestResumeRefusals(t *testing.T) {
	store := tasks.Open(filepath.Join(t.TempDir(), "tasks"))
	gone, _ := store.AddSchedule(tasks.Work{Kind: tasks.KindPlugin, Plugin: "gone"}, "1h", "f", 5)
	noArgs, _ := store.AddSchedule(tasks.Work{Kind: tasks.KindPlugin, Plugin: "shout"}, "1h", "f", 5)
	results, _ := taskChat(t, func(o *TaskOptions) { o.Store = store },
		call("1", "resume_schedule", map[string]any{"id": gone.ID}),
		call("2", "resume_schedule", map[string]any{"id": noArgs.ID}),
		call("3", "resume_schedule", map[string]any{"id": "s-20200101-000000-0000"}))
	for i, want := range []string{"does not exist or fails to load", `needs the argument "text"`, "list_tasks shows the ids"} {
		if !strings.Contains(results[i], want) {
			t.Errorf("want %q, got %q", want, results[i])
		}
	}
}

func TestBackgroundTaskLimitIsExplained(t *testing.T) {
	job := call("1", "start_background_task", map[string]any{"prompt": "Do it", "title": "Job"})
	results, store := taskChat(t, func(o *TaskOptions) { o.Limits.MaxQueued = 1 }, job, job)
	if !strings.Contains(results[0], "Queued as") || !strings.Contains(results[1], "limit is 1") || len(store.Tasks()) != 1 {
		t.Errorf("got %q", results)
	}
}

func TestModelIsToldThatPromptTasksWait(t *testing.T) {
	job := call("1", "start_background_task", map[string]any{"prompt": "Do it", "title": "Job"})
	results, _ := taskChat(t, func(o *TaskOptions) { o.Limits.ChatIdleSeconds = 300 }, job)
	if !strings.Contains(results[0], "no chat has been used for 5m0s") {
		t.Errorf("got %q", results[0])
	}
	results, _ = taskChat(t, func(*TaskOptions) {}, job)
	if strings.Contains(results[0], "no chat has been used") {
		t.Errorf("the wait is off by default: %q", results[0])
	}
}
