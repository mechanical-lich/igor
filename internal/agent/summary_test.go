package agent

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/tasks"
)

func summarizing(edit func(args map[string]any)) llm.Message {
	return schedule(func(a map[string]any) {
		a["summarize"] = "Say what changed.\nThree lines."
		if edit != nil {
			edit(a)
		}
	})
}

func TestScheduleASummary(t *testing.T) {
	var asked string
	results, store := taskChat(t, func(o *TaskOptions) { o.Confirm = answer(true, &asked) }, summarizing(nil))
	all := store.Schedules()
	if len(all) != 1 {
		t.Fatalf("got %d schedules; tool said %q", len(all), results[0])
	}
	if sch := all[0]; sch.Kind != tasks.KindPlugin || sch.Plugin != "shout" || !sch.Summarized() || sch.Summarize != "Say what changed.\nThree lines." || len(sch.Fingerprint) != 16 {
		t.Errorf("saved %+v", sch)
	}
	for _, want := range []string{"plugins/shout.bas", "every 12h", "each time the plugin has run, the model is called once", "no tools",
		"\n  | Say what changed.\n  | Three lines.\n", "after this chat ends"} {
		if !strings.Contains(asked, want) {
			t.Errorf("the question lacks %q:\n%s", want, asked)
		}
	}

	// What hides is saved as it was shown, and nothing but blanks is no summary.
	_, store = taskChat(t, func(o *TaskOptions) { o.Confirm = answer(true, &asked) },
		summarizing(func(a map[string]any) { a["summarize"] = "x\x1b[8mhidden" }))
	if got := store.Schedules()[0].Summarize; got != "x␛[8mhidden" || !strings.Contains(asked, "| "+got) {
		t.Errorf("saved %q after asking:\n%s", got, asked)
	}
	_, store = taskChat(t, func(o *TaskOptions) { o.Confirm = answer(true, &asked) },
		summarizing(func(a map[string]any) { a["summarize"], a["every"] = " \n", "5m" }))
	if got := store.Schedules(); len(got) != 1 || got[0].Summarize != "" || strings.Contains(asked, "the model") {
		t.Errorf("a blank instruction: %+v\n%s", got, asked)
	}

	results, store = taskChat(t, func(o *TaskOptions) { o.Confirm = answer(false, &asked) }, summarizing(nil))
	if !strings.Contains(results[0], "did not approve") || len(store.Schedules()) != 0 {
		t.Errorf("declined: %q", results[0])
	}
}

func TestScheduleASummaryOnce(t *testing.T) {
	var asked string
	results, store := taskChat(t, func(o *TaskOptions) { o.Confirm = answer(true, &asked) }, summarizing(only("once", "in 1 minute")))
	all := store.Tasks()
	if len(all) != 1 || !all[0].Summarized() || !all[0].Waiting() || !strings.Contains(asked, "| Say what changed.") {
		t.Errorf("%d tasks, result %q, asked:\n%s", len(all), results, asked)
	}
}

func TestScheduleSummaryRefusals(t *testing.T) {
	for want, call := range map[string]llm.Message{
		"every 14m is too often with a summary":      summarizing(func(a map[string]any) { a["every"] = "14m" }),
		"shortest interval allowed is 15m0s":         summarizing(func(a map[string]any) { a["every"] = "5m" }),
		`"profile" is only for the model that words`: schedule(func(a map[string]any) { a["profile"] = "two" }),
		"there are no model profiles to choose from": summarizing(func(a map[string]any) { a["profile"] = "two" }),
	} {
		results, store := taskChat(t, func(*TaskOptions) {}, call)
		if !strings.Contains(results[0], "error: ") || !strings.Contains(results[0], want) || store.Pending() != 0 {
			t.Errorf("want %q, got %q", want, results[0])
		}
	}
	// The longer of the two intervals counts, whichever that is.
	results, _ := taskChat(t, func(o *TaskOptions) { o.Limits.MinIntervalSeconds, o.Limits.MinPromptIntervalSeconds = 7200, 60 },
		summarizing(func(a map[string]any) { a["every"] = "1h" }))
	if !strings.Contains(results[0], "allowed is 2h0m0s") {
		t.Errorf("got %q", results[0])
	}
}

// A chat's model has tools, so it is not shown text that outsiders may have
// written when it asks about a summary of that text.
func TestTheChatSeesTheSummaryOnly(t *testing.T) {
	store := tasks.Open(filepath.Join(t.TempDir(), "tasks"))
	task, _ := store.Enqueue(tasks.Work{Kind: tasks.KindPlugin, Title: "Logins", Plugin: "logins", Summarize: "x"}, "")
	store.UpdateTask(task.ID, func(t *tasks.Task) error {
		t.Status, t.Finished, t.Result = tasks.Done, store.Now(), "Two failed logins."
		t.Collected = &tasks.Collected{At: store.Now(), Text: "login failed: PLANTED"}
		return nil
	})
	results, _ := taskChat(t, func(o *TaskOptions) { o.Store = store },
		call("1", "task_status", map[string]any{"id": task.ID}), call("2", "list_tasks", nil), call("3", "whats_new", nil))
	for i, got := range results {
		if !strings.Contains(got, "Two failed logins.") || strings.Contains(got, "PLANTED") {
			t.Errorf("result %d:\n%s", i+1, got)
		}
	}
}
