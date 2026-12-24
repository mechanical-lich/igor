package chat

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/llm"
)

func conversation(question, answer string) []llm.Message {
	return []llm.Message{
		{Role: llm.RoleSystem, Content: "system"},
		{Role: llm.RoleUser, Content: question},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: "1", Type: "function",
			Function: llm.FunctionCall{Name: "read_file", Arguments: `{"path":"a.txt"}`}}}},
		{Role: llm.RoleTool, ToolCallID: "1", Content: "file text"},
		{Role: llm.RoleAssistant, Content: answer, Usage: &llm.Usage{PromptTokens: 99}},
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "chats")
	store := Open(dir)

	c := store.New("qwen")
	msgs := conversation("  What is in\n a.txt?  ", "It says: file text")
	if err := store.Save(c, msgs); err != nil {
		t.Fatal(err)
	}

	got, err := store.Load(c.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "What is in a.txt?" || got.Model != "qwen" || got.Turns() != 1 {
		t.Errorf("unexpected chat: title %q, model %q, turns %d", got.Title, got.Model, got.Turns())
	}
	if len(got.Messages) != len(msgs) {
		t.Fatalf("saved %d messages, loaded %d", len(msgs), len(got.Messages))
	}
	call := got.Messages[2].ToolCalls[0]
	if call.ID != "1" || call.Function.Name != "read_file" || call.Function.Arguments != `{"path":"a.txt"}` {
		t.Errorf("tool call did not survive: %+v", call)
	}
	if got.Messages[3].ToolCallID != "1" || got.Messages[4].Content != "It says: file text" {
		t.Errorf("messages did not survive: %+v", got.Messages[3:])
	}

	// The file is private and no temporary file is left behind.
	info, _ := os.Stat(filepath.Join(dir, c.ID+".json"))
	if info.Mode().Perm() != 0o600 {
		t.Errorf("chat file mode is %o, want 600", info.Mode().Perm())
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("expected only the chat file, found %d entries", len(entries))
	}

	// Saving again keeps the id and title, and replaces the messages.
	longer := append(msgs, llm.Message{Role: llm.RoleUser, Content: "and b.txt?"}, llm.Message{Role: llm.RoleAssistant, Content: "empty"})
	if err := store.Save(c, longer); err != nil {
		t.Fatal(err)
	}
	again, _ := store.Load(c.ID)
	if again.Turns() != 2 || again.Title != "What is in a.txt?" {
		t.Errorf("after a second save: turns %d, title %q", again.Turns(), again.Title)
	}
}

func TestListAndLatest(t *testing.T) {
	store := Open(filepath.Join(t.TempDir(), "chats"))
	if chats, err := store.List(); err != nil || len(chats) != 0 {
		t.Fatalf("an empty store should list nothing: %v, %v", chats, err)
	}
	if latest, err := store.Latest(); err != nil || latest != nil {
		t.Fatalf("an empty store has no latest chat: %v, %v", latest, err)
	}

	first := store.New("m")
	store.Save(first, conversation("first question", "a"))
	second := store.New("m") // same second: must still get its own id
	if second.ID == first.ID {
		t.Fatal("two chats share an id")
	}
	time.Sleep(10 * time.Millisecond)
	store.Save(second, conversation("second question", "b"))

	chats, err := store.List()
	if err != nil || len(chats) != 2 || chats[0].ID != second.ID {
		t.Fatalf("expected the most recently used chat first: %v, %v", chats, err)
	}

	// Using the older chat again moves it to the front.
	time.Sleep(10 * time.Millisecond)
	store.Save(first, conversation("first question", "a again"))
	latest, _ := store.Latest()
	if latest.ID != first.ID {
		t.Errorf("latest is %s, want the chat used last", latest.ID)
	}
}

func TestLoadRejectsBadIDsAndDamage(t *testing.T) {
	dir := t.TempDir()
	store := Open(dir)
	os.WriteFile(filepath.Join(dir, "secret.json"), []byte(`{"id":"secret"}`), 0o600)
	os.WriteFile(filepath.Join(dir, "20261224-010203.json"), []byte(`{not json`), 0o600)

	for _, id := range []string{"secret", "../secret", "20261224-010203/../secret", ""} {
		if _, err := store.Load(id); err == nil || !strings.Contains(err.Error(), "not a chat id") {
			t.Errorf("Load(%q) should refuse the id, got %v", id, err)
		}
	}
	if _, err := store.Load("20261224-999999"); err == nil || !strings.Contains(err.Error(), "no saved chat") {
		t.Errorf("a missing chat should say so, got %v", err)
	}
	if _, err := store.Load("20261224-010203"); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Errorf("a damaged chat should say so, got %v", err)
	}
	// A damaged or stray file does not break the listing.
	if chats, err := store.List(); err != nil || len(chats) != 0 {
		t.Errorf("listing should skip unreadable files: %v, %v", chats, err)
	}
}
