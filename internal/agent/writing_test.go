package agent

import (
	"context"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/tasks"
)

func TestInstructionsWithoutWritingPlugins(t *testing.T) {
	prompt := func(write bool, mode string) string {
		ag, _ := setup(t, &scriptedModel{}, nil)
		ag.SetWritePlugins(write)
		ag.SetPluginMode(mode)
		ag.UseTasks(TaskOptions{Store: tasks.Open(t.TempDir()), ServerRunning: func() bool { return false }})
		return ag.Messages()[0].Content
	}
	for _, mode := range []string{config.PluginsFull, config.PluginsIndex} {
		with, without := prompt(true, mode), prompt(false, mode)
		for _, text := range []string{with, without} {
			if strings.Contains(text, "<<") || strings.Contains(text, ">>") || strings.Contains(text, "{{") || !strings.Contains(text, "# Remembering things") || !strings.Contains(text, "call schedule_plugin") && !strings.Contains(text, "Call schedule_plugin") {
				t.Errorf("%s: instructions are not whole:\n%s", mode, text)
			}
		}
		for _, only := range []string{"function manifest()", "# Plugin language", "Write a plugin", "edit it, test it with run_plugin"} {
			if !strings.Contains(with, only) || strings.Contains(without, only) {
				t.Errorf("%s: %q should only be there for a model that writes plugins", mode, only)
			}
		}
		if !strings.Contains(without, "you cannot write, change or delete anything in that folder") || strings.Contains(with, "you cannot write, change") {
			t.Errorf("%s: it should be told that it cannot", mode)
		}
		if len(without) > len(with)*2/3 {
			t.Errorf("%s: %d characters instead of %d", mode, len(without), len(with))
		}
	}
}

func TestCutResultsDoNotSuggestAPluginToOneWhoCannotWriteIt(t *testing.T) {
	for _, write := range []bool{true, false} {
		model := &scriptedModel{replies: []llm.Message{call("1", "write_file", map[string]any{"path": "a.txt", "content": strings.Repeat("x", 9000)}),
			call("2", "read_file", map[string]any{"path": "a.txt"}), say("done")}}
		ag, _ := setup(t, model, nil)
		ag.SetWritePlugins(write)
		if _, err := ag.Send(context.Background(), "go"); err != nil {
			t.Fatal(err)
		}
		got := lastToolResult(model.seen[2])
		if !strings.Contains(got, "cut off") || strings.Contains(got, "write a plugin") != write {
			t.Errorf("writes plugins %v: %.300s", write, got[len(got)-300:])
		}
	}
}
