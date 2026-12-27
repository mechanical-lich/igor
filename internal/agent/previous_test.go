package agent

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/tasks"
)

func TestPreviousRuns(t *testing.T) {
	now := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	store := tasks.Open(filepath.Join(t.TempDir(), "tasks"))
	store.SetClock(func() time.Time { return now })
	const id = "s-20261224-090000-0001"
	run := func(status tasks.Status, text string) {
		t.Helper()
		task, err := store.Enqueue(tasks.Work{Kind: tasks.KindPrompt, Prompt: "x"}, id)
		if err != nil {
			t.Fatal(err)
		}
		store.UpdateTask(task.ID, func(task *tasks.Task) error {
			task.Status, task.Started, task.Finished = status, now, now
			if status == tasks.Done {
				task.Result = text
			} else {
				task.Error = text
			}
			return nil
		})
		now = now.Add(time.Hour)
	}
	ask := func(args map[string]any) string {
		t.Helper()
		model := &scriptedModel{replies: []llm.Message{call("1", "previous_runs", args), say("ok")}}
		ag, _ := setup(t, model, nil)
		ag.UsePreviousRuns(store, id)
		if _, err := ag.Send(context.Background(), "go"); err != nil {
			t.Fatal(err)
		}
		return lastToolResult(model.seen[1])
	}

	for i := range 25 {
		run(tasks.Done, fmt.Sprintf("answer %d.", i))
	}
	run(tasks.Cancelled, "cancelled by the user")
	run(tasks.Failed, "disk full")
	run(tasks.Queued, "")
	got := ask(nil)
	if strings.Count(got, "--- Run of") != 5 || !strings.Contains(got, "already has from earlier runs, newest first. Give a new one, not one of these, and do not comment on them unless the job asks for a comparison.\n\n--- Run of Fri 2026-12-25 11:00 ---\nThis run failed: disk full\n\n--- Run of Fri 2026-12-25 09:00 ---\nanswer 24.\n") || strings.Contains(got, "cancelled") {
		t.Errorf("by default:\n%s", got)
	}
	for count, want := range map[any]int{2: 2, "3": 3, 20: 20, 1000: 20} {
		if n := strings.Count(ask(map[string]any{"count": count}), "--- Run of"); n != want {
			t.Errorf("count %v showed %d runs, want %d", count, n, want)
		}
	}
	for _, bad := range []any{0, -1, "many", true} {
		if got := ask(map[string]any{"count": bad}); !strings.Contains(got, "error: ") || !strings.Contains(got, `{"count": 5}`) {
			t.Errorf("count %v: %q", bad, got)
		}
	}

	// Long answers share the room, so that none of the runs is lost.
	for i := range 5 {
		run(tasks.Done, fmt.Sprintf("long %d ", i)+strings.Repeat("é", 20_000))
	}
	got = ask(nil)
	for i := range 5 {
		if !strings.Contains(got, fmt.Sprintf("long %d ", i)) {
			t.Errorf("run %d is missing from %d characters", i, len(got))
		}
	}
	if strings.Count(got, "(cut short)") != 5 {
		t.Errorf("%d runs cut", strings.Count(got, "(cut short)"))
	}
}

func TestPreviousRunsNameIsKeptFree(t *testing.T) {
	results, _ := taskChat(t, func(*TaskOptions) {},
		call("w", "write_file", map[string]any{"path": "plugins/x.bas", "content": strings.Replace(shoutPlugin, `"shout"`, `"previous_runs"`, 1)}))
	if !strings.Contains(results[0], "belongs to a built-in tool") {
		t.Errorf("got %q", results[0])
	}
}
