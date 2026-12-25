package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/mechanical-lich/igor/internal/llm"
)

// liveModel writes its replies when the test tells it to.
type liveModel struct {
	scriptedModel
	pieces chan llm.Delta // one with no text and no name ends the reply
}

func (m *liveModel) Stream(ctx context.Context, messages []llm.Message, tools []llm.ToolDef, onDelta func(llm.Delta)) (llm.Message, error) {
	for {
		select {
		case d := <-m.pieces:
			if d == (llm.Delta{}) {
				return m.Chat(ctx, messages, tools)
			}
			onDelta(d)
		case <-ctx.Done():
			return llm.Message{}, ctx.Err()
		}
	}
}

func (m *liveModel) thinks(text string) { m.pieces <- llm.Delta{Kind: llm.DeltaThinking, Text: text} }
func (m *liveModel) says(text string)   { m.pieces <- llm.Delta{Kind: llm.DeltaContent, Text: text} }
func (m *liveModel) calls(name, arg string) {
	m.pieces <- llm.Delta{Kind: llm.DeltaToolCall, Name: name, Text: arg}
}
func (m *liveModel) ends() { m.pieces <- llm.Delta{} }

func startLive(t *testing.T, steps ...any) (*screen, *liveModel) {
	model := &liveModel{scriptedModel{steps}, make(chan llm.Delta, 100)}
	return start(t, func(s *screen) { s.app.SetModel(model) }), model
}

func TestFollowingAReply(t *testing.T) {
	t.Parallel()
	plugin := map[string]any{"path": "plugins/haiku.bas", "content": "function run("}
	s, model := startLive(t,
		&llm.StatusError{Detail: "bad tool call"},
		remark("First a **plugin**.", call("write_file", plugin)),
		call("write_file", plugin),
		"Snow falls.\n\nThe end.")
	s.resize(110, 30)
	s.write("a haiku")
	s.press("enter")
	s.shows("step 1, waiting for the model, 0s. Esc stops it.")

	// What a failed attempt wrote goes away.
	model.thinks("wrong idea")
	s.shows("step 1, thinking, ")
	s.lacks("wrong idea")
	model.says("Forget this")
	s.shows("step 1, answering, ")
	s.shows("Forget this")
	model.ends()
	s.shows("trying again")
	s.lacks("Forget this")
	s.shows("step 1, waiting for the model, ")

	// Thinking is there for whoever asks for it.
	model.thinks("A haiku has ")
	model.thinks("three lines.")
	s.shows("step 1, thinking, ")
	s.press("ctrl+r")
	s.shows("│ A haiku has three lines.")
	s.lacks("wrong idea")
	s.press("ctrl+r")
	s.lacks("three lines")
	s.press("ctrl+r")

	// The model goes quiet to write a tool call, and says no more than that.
	model.says("\n\n")
	model.says("First a **plu")
	s.shows("First a **plu")
	s.lacks("probably writing code")
	s.m.progress.heard = time.Now().Add(-2 * time.Second)
	s.shows("step 1, preparing the next action (probably writing code), ")
	s.lacks("haiku.bas")
	model.ends()
	s.shows("step 2, waiting for the model, ")
	s.resize(71, 30) // where there is no list of views in between
	s.inOrder("> a haiku", "trying again", "A haiku has three lines.", "  First a **plugin**.\n  -> Writing plugin haiku\n  <- wrote")
	s.resize(110, 30)

	// Another server sends the call as it is written.
	model.calls("write_file", `{"content":"x`)
	s.shows("step 2, preparing the next action: write_file, ")
	model.calls("write_file", `","path":"plugins/haiku.bas"`)
	s.shows("step 2, preparing the next action: fixing plugin haiku, ")
	model.ends()
	s.shows("-> Fixing plugin haiku")

	// The answer grows in place and is there once.
	model.says("Snow ")
	model.says("falls.")
	s.shows("Snow falls.")
	s.lacks("The end.")
	model.says("\n\nThe end.")
	model.ends()
	s.idle()
	s.inOrder("Fixing plugin haiku", "Snow falls.", "The end.")
	if n := strings.Count(s.text(), "Snow falls."); n != 1 {
		t.Errorf("the answer is there %d times:\n%s", n, s.text())
	}

	// The chat looks the same when it is opened again, apart from the thinking,
	// which is not in the file.
	id := s.m.session.ID()
	raw, _ := os.ReadFile(filepath.Join(s.home, "chats", id+".json"))
	if !strings.Contains(string(raw), "Snow falls.") || strings.Contains(string(raw), "three lines") || strings.Contains(string(raw), "Forget this") {
		t.Errorf("saved:\n%s", raw)
	}
	s.press("ctrl+n")
	s.shows("This is a new chat.")
	s.run(s.m.openChat(id))
	s.shows("Continuing chat")
	s.resize(71, 30)
	s.inOrder("> a haiku", "  First a **plugin**.\n  -> Writing plugin haiku\n  <- wrote", "-> Fixing plugin haiku", "Snow falls.")
}

// Each request is waited for afresh, however long the turn has taken.
func TestALongWaitForTheModel(t *testing.T) {
	t.Parallel()
	const long = "waiting for the model (it may be writing code), "
	s, model := startLive(t, &llm.StatusError{Code: 500}, call("list_files", nil), "Done.")
	s.resize(110, 30)
	s.write("go")
	s.press("enter")
	waits := func(step string) {
		t.Helper()
		s.shows(step + ", waiting for the model, ")
		s.m.turnBegan = time.Now().Add(-time.Minute)
		s.lacks("may be writing code")
		s.m.progress.heard = time.Now().Add(-longWait)
		s.shows(step + ", " + long)
	}
	waits("step 1")
	model.ends()
	s.shows("trying again")
	waits("step 1")
	model.ends()
	waits("step 2")
	model.says("Done.")
	s.shows("step 2, answering, ")
	model.ends()
	s.idle()
}

func TestStoppingAndFailingWhileAnswering(t *testing.T) {
	t.Parallel()
	s, model := startLive(t, &llm.StatusError{Code: 400, Detail: "no"})
	s.write("one")
	s.press("enter")
	model.says("Half an ans")
	s.shows("Half an ans")
	model.ends()
	s.shows("Error: ")
	s.idle()
	s.lacks("Half an ans")

	// What the user stopped is still there to read.
	s.write("two")
	s.press("enter")
	model.says("Half a tale")
	s.shows("Half a tale")
	s.press("esc")
	s.idle()
	s.inOrder("Half a tale", "Stopped. igor will not remember this message.")
}

func TestTheStatusRuleFits(t *testing.T) {
	t.Parallel()
	now := time.Now()
	m := &model{turnBegan: now.Add(-41 * time.Second)}
	for _, c := range []struct {
		progress progress
		w        int
		below    string
		want     string
	}{
		{progress{heard: now}, 80, "", "waiting for the model, 41s. Esc stops it."},
		{progress{step: 3, heard: now.Add(-longWait + 1)}, 80, "", "step 3, waiting for the model, 41s. Esc stops it."},
		{progress{step: 3, heard: now.Add(-longWait)}, 80, "", "step 3, waiting for the model (it may be writing code), 41s. Esc stops it."},
		// What a window of 80 columns leaves for it.
		{progress{step: 12, heard: now.Add(-longWait)}, 54, "", "step 12, waiting (may be writing code), 41s."},
		{progress{step: 3, doing: running, heard: now.Add(-time.Minute), action: "writing plugin haiku_writer"}, 80, "", "step 3, writing plugin haiku_writer, 41s. Esc stops it."},
		{progress{step: 3, doing: answering, heard: now.Add(-time.Second)}, 80, "", "step 3, answering, 41s. Esc stops it."},
		{progress{step: 3, doing: thinking, heard: now.Add(-2 * time.Second)}, 80, "", "step 3, preparing the next action (probably writing code), 41s. Esc stops it."},
		{progress{step: 3, doing: thinking, heard: now.Add(-2 * time.Second)}, 54, "", "step 3, probably writing code, 41s. Esc stops it."},
		{progress{step: 3, doing: preparing, action: "writing plugin haiku_writer"}, 60, "", "step 3, preparing: writing plugin haiku_writer, 41s."},
		{progress{step: 12, doing: running, action: "fetching https://example.com/a/very/long/address"}, 50, "9 more lines below.", "…, 41s. 9 more lines below."},
	} {
		m.progress = c.progress
		got := m.turnRule(c.w, now, c.below)

		if !strings.HasSuffix(got, c.want) || ansi.StringWidth(got) > c.w {
			t.Errorf("in %d cells: %q, want %q", c.w, got, c.want)
		}
	}
}
