package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
)

// bySize counts one token per character, so targets in tests are easy to read.
func bySize(msgs []llm.Message) int { return chars(msgs) }

func toolTurn(n int, question, argument, result, answer string) []llm.Message {
	args, _ := json.Marshal(map[string]any{"path": "f.txt", "content": argument})
	id := fmt.Sprintf("call%d", n)
	return []llm.Message{
		{Role: llm.RoleUser, Content: question},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: id, Type: "function",
			Function: llm.FunctionCall{Name: "write_file", Arguments: string(args)}}}},
		{Role: llm.RoleTool, ToolCallID: id, Content: result},
		{Role: llm.RoleAssistant, Content: answer},
	}
}

func conversation(turns ...[]llm.Message) []llm.Message {
	msgs := []llm.Message{{Role: llm.RoleSystem, Content: "system prompt"}}
	for _, t := range turns {
		msgs = append(msgs, t...)
	}
	return msgs
}

// wellFormed checks the rules a model server enforces: the system prompt is
// first, every tool result follows the call that asked for it, and tool-call
// arguments are still valid JSON.
func wellFormed(t *testing.T, msgs []llm.Message) {
	t.Helper()
	if len(msgs) == 0 || msgs[0].Role != llm.RoleSystem || msgs[0].Content != "system prompt" {
		t.Fatalf("the system prompt must stay first and untouched: %+v", msgs[0])
	}
	open := map[string]bool{}
	for i, m := range msgs {
		for _, c := range m.ToolCalls {
			open[c.ID] = true
			if !json.Valid([]byte(c.Function.Arguments)) {
				t.Errorf("message %d: tool-call arguments are no longer valid JSON: %s", i, c.Function.Arguments)
			}
		}
		if m.Role == llm.RoleTool {
			if !open[m.ToolCallID] {
				t.Errorf("message %d: tool result %q has no matching call before it", i, m.ToolCallID)
			}
			delete(open, m.ToolCallID)
		}
	}
	if len(open) != 0 {
		t.Errorf("tool calls left without results: %v", open)
	}
}

func TestCompactCutsOldToolOutputFirst(t *testing.T) {
	big := strings.Repeat("x", 5000)
	msgs := conversation(
		toolTurn(1, "first question", big, big, "first answer"),
		toolTurn(2, "second question", big, big, "second answer"),
		toolTurn(3, "third question", big, big, "third answer"),
	)
	original := chars(msgs)

	// Roomy target: cutting old tool output is enough, so no turn is removed.
	out, info := compact(msgs, 14000, bySize)
	wellFormed(t, out)

	if info.ResultsCut != 2 || info.ArgumentsCut != 2 || info.TurnsRemoved != 0 || info.StillOverLimit {
		t.Errorf("unexpected trimming: %+v", info)
	}
	if len(out) != len(msgs) {
		t.Errorf("no message should be removed, got %d of %d", len(out), len(msgs))
	}
	// Old results keep their opening and say what happened.
	if got := out[3].Content; !strings.HasPrefix(got, strings.Repeat("x", stubKeep)) || !strings.Contains(got, "removed to save space") {
		t.Errorf("old tool result was not stubbed properly: %.80q", got)
	}
	if !strings.Contains(out[2].ToolCalls[0].Function.Arguments, `"path":"f.txt"`) ||
		strings.Contains(out[2].ToolCalls[0].Function.Arguments, "xxxx") {
		t.Errorf("old tool call should keep small arguments and lose large ones: %s", out[2].ToolCalls[0].Function.Arguments)
	}
	// The current turn is untouched.
	last := len(out) - 4
	for i := last; i < len(out); i++ {
		if out[i].Content != msgs[i].Content || len(out[i].ToolCalls) != len(msgs[i].ToolCalls) {
			t.Errorf("current turn message %d was changed", i)
		}
	}
	if out[last+1].ToolCalls[0].Function.Arguments != msgs[last+1].ToolCalls[0].Function.Arguments {
		t.Error("current turn's tool-call arguments were changed")
	}
	// The input must not be modified: a failed turn rolls back to it.
	if chars(msgs) != original || strings.Contains(msgs[3].Content, "removed") {
		t.Error("compact modified its input")
	}
}

func TestCompactFoldsOldTurnsIntoASummary(t *testing.T) {
	var turns [][]llm.Message
	for n := 1; n <= 6; n++ {
		turns = append(turns, toolTurn(n, fmt.Sprintf("question %d", n), "small", strings.Repeat("r", 500), fmt.Sprintf("answer %d", n)))
	}
	msgs := conversation(turns...)

	out, info := compact(msgs, 1500, bySize)
	wellFormed(t, out)

	if info.TurnsRemoved == 0 || info.StillOverLimit || info.After > 1500 {
		t.Fatalf("expected old turns to be removed to reach the target: %+v", info)
	}
	if !isSummary(out[1]) {
		t.Fatalf("a summary note should follow the system prompt, got %+v", out[1])
	}
	summary := out[1].Content
	for n := 1; n <= info.TurnsRemoved; n++ {
		for _, want := range []string{fmt.Sprintf("The user asked: question %d", n), fmt.Sprintf("You answered: answer %d", n), "You used: write_file"} {
			if !strings.Contains(summary, want) {
				t.Errorf("summary is missing %q:\n%s", want, summary)
			}
		}
	}
	if strings.Contains(summary, "question 6") {
		t.Error("the current turn must not be summarised")
	}
	// The current turn survives whole and last.
	if got := out[len(out)-1].Content; got != "answer 6" {
		t.Errorf("conversation should end with the current turn, got %q", got)
	}
	if n := strings.Count(summary, summaryHeader); n != 1 {
		t.Errorf("summary header appears %d times", n)
	}

	// Trimming again later extends the same note rather than adding another.
	more := append(append([]llm.Message{}, out...), toolTurn(7, "question 7", "small", strings.Repeat("r", 500), "answer 7")...)
	again, _ := compact(more, 900, bySize)
	wellFormed(t, again)
	notes := 0
	for _, m := range again {
		if isSummary(m) {
			notes++
		}
	}
	if notes != 1 || !strings.Contains(again[1].Content, "question 1") || !strings.Contains(again[1].Content, "question 6") {
		t.Errorf("expected one summary note covering turns 1 to 6, got %d note(s):\n%s", notes, again[1].Content)
	}
}

func TestCompactWithinOneLongTurnSparesTheLatestResults(t *testing.T) {
	msgs := []llm.Message{{Role: llm.RoleSystem, Content: "system prompt"}, {Role: llm.RoleUser, Content: "do a long job"}}
	for n := 1; n <= 6; n++ {
		id := fmt.Sprintf("c%d", n)
		args, _ := json.Marshal(map[string]any{"path": "p.bas", "content": strings.Repeat("s", 1000)})
		msgs = append(msgs,
			llm.Message{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{{ID: id, Type: "function",
				Function: llm.FunctionCall{Name: "write_file", Arguments: string(args)}}}},
			llm.Message{Role: llm.RoleTool, ToolCallID: id, Content: fmt.Sprintf("result %d ", n) + strings.Repeat("r", 2000)},
		)
	}

	out, info := compact(msgs, 8000, bySize)
	wellFormed(t, out)

	if info.TurnsRemoved != 0 || info.ResultsCut == 0 {
		t.Fatalf("expected tool output in the current turn to be cut: %+v", info)
	}
	if len(out) != len(msgs) {
		t.Fatal("no message may be removed from the current turn")
	}
	// The last two results, and the calls that produced them, are intact.
	for i := len(out) - 4; i < len(out); i++ {
		if out[i].Content != msgs[i].Content {
			t.Errorf("recent message %d was cut", i)
		}
		if len(out[i].ToolCalls) > 0 && out[i].ToolCalls[0].Function.Arguments != msgs[i].ToolCalls[0].Function.Arguments {
			t.Errorf("recent tool call %d lost its arguments", i)
		}
	}
	if !strings.Contains(out[3].Content, "removed to save space") {
		t.Error("the oldest result in the turn should have been cut first")
	}

	// A target nothing can reach is reported, not looped on.
	_, hopeless := compact(msgs, 100, bySize)
	if !hopeless.StillOverLimit {
		t.Error("an unreachable target should be reported as still over the limit")
	}
}

func TestMeterUsesServerCounts(t *testing.T) {
	m := newMeter()
	msgs := conversation(toolTurn(1, "q", "a", strings.Repeat("d", 1000), "done"))
	toolChars := 500

	guess := m.estimate(msgs, toolChars)
	if want := int(float64(toolChars+chars(msgs)) / defaultCharsPerToken); guess != want {
		t.Errorf("first estimate = %d, want %d", guess, want)
	}

	// The server says this text is far denser than the default assumes.
	sent := msgs
	all := append(append([]llm.Message{}, msgs...), llm.Message{Role: llm.RoleAssistant, Content: "reply"})
	m.observe(&llm.Usage{PromptTokens: 1000, CompletionTokens: 50}, sent, all, toolChars)

	if got := m.estimate(all, toolChars); got != 1050 {
		t.Errorf("with nothing added since the reply, estimate = %d, want the server's 1050", got)
	}
	added := append(all, llm.Message{Role: llm.RoleTool, Content: strings.Repeat("n", 1500)})
	// At the default 2.5 characters per token this would add about 600;
	// the server showed the text is denser than that.
	if got := m.estimate(added, toolChars); got <= 1050+int(1500/defaultCharsPerToken) {
		t.Errorf("new text should be costed at the observed density, got %d", got)
	}

	// Implausible counts (a server reporting only uncached tokens) are ignored.
	before := m
	m.observe(&llm.Usage{PromptTokens: 3}, sent, all, toolChars)
	m.observe(nil, sent, all, toolChars)
	if m != before {
		t.Error("an implausible or missing count should not change the meter")
	}
}

// usageModel replies from a script and reports a prompt size based on the
// text it was sent, like a real server.
type usageModel struct {
	scriptedModel
	prompts []int
}

func (m *usageModel) Chat(ctx context.Context, messages []llm.Message, tools []llm.ToolDef) (llm.Message, error) {
	reply, err := m.scriptedModel.Chat(ctx, messages, tools)
	if err != nil {
		return reply, err
	}
	encoded, _ := json.Marshal(tools)
	tokens := (len(encoded) + chars(messages)) / 2
	m.prompts = append(m.prompts, tokens)
	reply.Usage = &llm.Usage{PromptTokens: tokens, CompletionTokens: 10}
	return reply, nil
}

func TestAgentKeepsLongSessionsInsideTheContextWindow(t *testing.T) {
	const window = 16000
	bulk := strings.Repeat("0123456789", 400) // 4000 characters, about 2000 tokens

	model := &usageModel{}
	for n := 1; n <= 8; n++ {
		model.replies = append(model.replies,
			call(fmt.Sprintf("w%d", n), "write_file", map[string]any{"path": fmt.Sprintf("f%d.txt", n), "content": bulk}),
			call(fmt.Sprintf("r%d", n), "read_file", map[string]any{"path": fmt.Sprintf("f%d.txt", n)}),
			say(fmt.Sprintf("saved file %d", n)),
		)
	}

	var notices []string
	ag, _ := setup(t, model, func(c *config.Config) { c.Limits.MaxToolOutput = 5000 })
	ag.observer.Trimmed = func(s string) { notices = append(notices, s) }
	ag.SetContextTokens(window)
	rec := &memoryRecorder{}
	ag.SetRecorder(rec)

	for n := 1; n <= 8; n++ {
		answer, err := ag.Send(context.Background(), fmt.Sprintf("save file number %d", n))
		if err != nil || answer != fmt.Sprintf("saved file %d", n) {
			t.Fatalf("turn %d: %q, %v", n, answer, err)
		}
		wellFormedAgent(t, ag.Messages())
	}

	if len(notices) == 0 {
		t.Fatal("the conversation was never trimmed")
	}
	for i, tokens := range model.prompts {
		if tokens > window {
			t.Errorf("request %d was about %d tokens, over the %d-token window", i+1, tokens, window)
		}
	}
	trims := 0
	for _, e := range rec.events {
		if e["event"] == "trim" {
			trims++
		}
	}
	if trims != len(notices) {
		t.Errorf("%d trims logged but %d notices shown", trims, len(notices))
	}
	// The first turn is still remembered, either in place or in the summary
	// note, but the bulk from early turns is gone.
	msgs := ag.Messages()
	remembered, bulky := false, 0
	for _, m := range msgs {
		if strings.Contains(m.Content, "save file number 1") {
			remembered = true
		}
		text := m.Content
		for _, c := range m.ToolCalls {
			text += c.Function.Arguments
		}
		if strings.Contains(text, bulk) {
			bulky++
		}
	}
	if !remembered {
		t.Error("the first turn should still be remembered, in place or in the summary")
	}
	if bulky > 4 {
		t.Errorf("%d messages still carry a full file; early ones should have been cut", bulky)
	}
}

func wellFormedAgent(t *testing.T, msgs []llm.Message) {
	t.Helper()
	if msgs[0].Role != llm.RoleSystem || !strings.HasPrefix(msgs[0].Content, "You are igor") {
		t.Fatal("the system prompt must stay first and untouched")
	}
	open := map[string]bool{}
	for i, m := range msgs {
		for _, c := range m.ToolCalls {
			open[c.ID] = true
			if !json.Valid([]byte(c.Function.Arguments)) {
				t.Errorf("message %d: invalid tool-call arguments", i)
			}
		}
		if m.Role == llm.RoleTool {
			if !open[m.ToolCallID] {
				t.Errorf("message %d: tool result without its call", i)
			}
			delete(open, m.ToolCallID)
		}
	}
}

func TestTrimmingIsOffWithoutAContextSize(t *testing.T) {
	model := &usageModel{}
	model.replies = []llm.Message{
		call("1", "write_file", map[string]any{"path": "a.txt", "content": strings.Repeat("z", 5000)}),
		say("one"), say("two"),
	}
	ag, _ := setup(t, model, nil)
	trimmed := false
	ag.observer.Trimmed = func(string) { trimmed = true }

	ag.Send(context.Background(), "first")
	ag.Send(context.Background(), "second")
	if trimmed {
		t.Error("nothing should be trimmed when no context size is set")
	}
}

func TestFailedTurnRestoresTheConversationEvenAfterTrimming(t *testing.T) {
	bulk := strings.Repeat("0123456789", 400)
	model := &usageModel{}
	model.replies = []llm.Message{
		call("1", "write_file", map[string]any{"path": "a.txt", "content": bulk}), say("one"),
		call("2", "write_file", map[string]any{"path": "b.txt", "content": bulk}), say("two"),
	}
	ag, _ := setup(t, model, nil)
	ag.SetContextTokens(3000)
	ag.Send(context.Background(), "first")
	ag.Send(context.Background(), "second")

	before := append([]llm.Message{}, ag.Messages()...)
	// The script is exhausted, so this turn fails after any trimming it did.
	if _, err := ag.Send(context.Background(), "third"); err == nil {
		t.Fatal("expected the turn to fail")
	}
	after := ag.Messages()
	if len(after) != len(before) {
		t.Fatalf("conversation has %d messages after a failed turn, had %d", len(after), len(before))
	}
	for i := range before {
		if before[i].Content != after[i].Content {
			t.Errorf("message %d changed after a failed turn", i)
		}
	}
}
