package agent

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/notes"
)

func TestNotesAreSavedOnRequestAndLoadedNextSession(t *testing.T) {
	path := filepath.Join(t.TempDir(), "home", "notes.md")

	// Session one: the user asks igor to remember something.
	first := &scriptedModel{replies: []llm.Message{
		call("1", "remember", map[string]any{"note": "Reports go in the reports/ folder"}),
		call("2", "remember", map[string]any{}),
		call("3", "forget", map[string]any{"text": "no such note"}),
		say("Noted."),
	}}
	ag, _ := setup(t, first, nil)
	ag.UseNotes(notes.Open(path))

	if strings.Contains(ag.Messages()[0].Content, "# Notes from earlier sessions") {
		t.Error("with no notes saved, the prompt should not have a notes section")
	}
	if _, err := ag.Send(context.Background(), "Remember that reports go in the reports/ folder"); err != nil {
		t.Fatal(err)
	}
	offered := strings.Join(first.tools[0], ",")
	if !strings.Contains(offered, "remember") || !strings.Contains(offered, "forget") {
		t.Errorf("notes tools were not offered: %s", offered)
	}
	if got := lastToolResult(first.seen[1]); !strings.Contains(got, "Saved") {
		t.Errorf("remember result: %q", got)
	}
	if got := lastToolResult(first.seen[2]); !strings.Contains(got, `missing required argument "note"`) {
		t.Errorf("remember without a note should fail clearly: %q", got)
	}
	if got := lastToolResult(first.seen[3]); !strings.Contains(got, "no note contains") {
		t.Errorf("forget with no match should fail clearly: %q", got)
	}

	// Session two: a new agent starts with the note in its instructions.
	second := &scriptedModel{replies: []llm.Message{
		call("1", "forget", map[string]any{"text": "reports"}),
		say("Forgotten."),
	}}
	ag2, _ := setup(t, second, nil)
	ag2.UseNotes(notes.Open(path))

	system := ag2.Messages()[0].Content
	if !strings.Contains(system, "# Notes from earlier sessions") || !strings.Contains(system, "Reports go in the reports/ folder") {
		t.Errorf("the saved note is not in the next session's instructions")
	}
	if !strings.HasPrefix(system, "You are igor") {
		t.Error("the notes must come after the main instructions, not replace them")
	}
	if _, err := ag2.Send(context.Background(), "Forget the thing about reports"); err != nil {
		t.Fatal(err)
	}
	if left, _ := notes.Open(path).List(); len(left) != 0 {
		t.Errorf("the note should be gone, still have %q", left)
	}
}

func TestPluginsCannotTakeNativeToolNames(t *testing.T) {
	model := &scriptedModel{replies: []llm.Message{
		call("1", "write_file", map[string]any{"path": "plugins/remember.bas", "content": strings.Replace(shoutPlugin, `"shout"`, `"remember"`, 1)}),
		say("ok"),
	}}
	ag, _ := setup(t, model, nil)
	ag.UseNotes(notes.Open(filepath.Join(t.TempDir(), "notes.md")))

	if _, err := ag.Send(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	if got := lastToolResult(model.seen[1]); !strings.Contains(got, "belongs to a built-in tool") {
		t.Errorf("a plugin named like a native tool should be refused: %q", got)
	}
}

func TestRestoreContinuesASavedChatUnderTheCurrentPrompt(t *testing.T) {
	saved := []llm.Message{
		{Role: llm.RoleSystem, Content: "an old system prompt from a previous version"},
		{Role: llm.RoleUser, Content: "my name is Ada"},
		{Role: llm.RoleAssistant, Content: "Hello Ada"},
	}
	model := &scriptedModel{replies: []llm.Message{say("You are Ada.")}}
	ag, _ := setup(t, model, nil)
	ag.Restore(saved)

	if _, err := ag.Send(context.Background(), "what is my name?"); err != nil {
		t.Fatal(err)
	}
	sent := model.seen[0]
	if len(sent) != 4 {
		t.Fatalf("expected system + 2 saved + 1 new message, got %d", len(sent))
	}
	if !strings.HasPrefix(sent[0].Content, "You are igor") {
		t.Error("the current system prompt should replace the saved one")
	}
	if sent[1].Content != "my name is Ada" || sent[2].Content != "Hello Ada" || sent[3].Content != "what is my name?" {
		t.Errorf("saved conversation not restored in order: %+v", sent[1:])
	}
	if len(saved) != 3 || saved[0].Content != "an old system prompt from a previous version" {
		t.Error("Restore must not modify the messages it was given")
	}
}
