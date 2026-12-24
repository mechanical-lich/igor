package agent

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/mechanical-lich/igor/internal/llm"
)

// Conversation memory.
//
// A model can only read so much at once. When a conversation outgrows the
// context window, a local server does not report an error: it silently drops
// the oldest text, which is the system prompt and the tool instructions. igor
// therefore trims the conversation itself, in the order that loses the least:
//
//  1. Old tool output. Results from earlier turns have already been read and
//     acted on, so they are cut down to a short stub, as are large arguments
//     to old tool calls (the source of a plugin written three turns ago).
//  2. Old turns. The oldest exchanges are removed and replaced by one note
//     listing what the user asked and what igor answered.
//  3. Tool output in the current turn, oldest first, keeping the latest.
//
// Changing earlier messages makes the server re-read everything after them,
// so trimming is done rarely and in large steps. Of the space left after the
// system prompt and tool list, it starts when compactAt is in use and
// continues down to compactTo.

const (
	compactAt = 0.75 // start trimming above this share of the usable space
	compactTo = 0.50 // and trim down to this share

	stubKeep      = 200 // characters of an old tool result to keep
	stubThreshold = 600 // results shorter than this are left alone
	argThreshold  = 400 // string arguments longer than this are cut in old tool calls
	keepRecent    = 2   // tool results at the end of the current turn that are never cut

	summaryQuestion = 200 // characters kept of a removed user message
	summaryAnswer   = 300 // characters kept of a removed final answer
	summaryMaxLines = 40  // oldest summary lines beyond this are dropped

	// defaultCharsPerToken is used until the server has reported real token
	// counts. It is deliberately low: data such as CSV runs under two
	// characters per token, and overestimating is the safe direction.
	defaultCharsPerToken = 2.5
)

const (
	stubNotice    = "\n[... the rest of this earlier tool output was removed to save space. Run the tool again if you need it.]"
	argNotice     = "[removed to save space]"
	summaryHeader = "[Earlier parts of this conversation were removed to save space. Summary of what was removed:]"
)

// meter estimates how many tokens a conversation will take. It leans on the
// server's own counts wherever it has them and only guesses for text added
// since the last reply.
type meter struct {
	charsPerToken float64
	baseTokens    int // tokens the server counted for the first baseCount messages
	baseCount     int // 0 when there is no usable count
}

func newMeter() meter { return meter{charsPerToken: defaultCharsPerToken} }

// estimate returns the expected prompt size for messages plus the tool list.
func (m *meter) estimate(messages []llm.Message, toolChars int) int {
	if m.baseCount > 0 && m.baseCount <= len(messages) {
		return m.baseTokens + int(float64(chars(messages[m.baseCount:]))/m.charsPerToken)
	}
	return int(float64(toolChars+chars(messages)) / m.charsPerToken)
}

// observe records the server's count for a request. sent is what was sent,
// all is the conversation after the reply was appended.
func (m *meter) observe(usage *llm.Usage, sent, all []llm.Message, toolChars int) {
	if usage == nil || usage.PromptTokens <= 0 {
		return
	}
	ratio := float64(toolChars+chars(sent)) / float64(usage.PromptTokens)
	// Guard against a server reporting only the uncached part of the prompt.
	if ratio >= 1 && ratio <= 8 {
		m.charsPerToken = ratio
		m.baseTokens = usage.PromptTokens + usage.CompletionTokens
		m.baseCount = len(all)
	}
}

// reset forgets the server's count after the conversation has been edited.
func (m *meter) reset() { m.baseCount = 0 }

// chars is the rough amount of text in messages, with a little added per
// message for the role markers the chat template wraps around it.
func chars(messages []llm.Message) int {
	total := 0
	for _, msg := range messages {
		total += len(msg.Content) + 12
		for _, call := range msg.ToolCalls {
			total += len(call.Function.Name) + len(call.Function.Arguments) + 24
		}
	}
	return total
}

// compaction describes what one trimming pass did.
type compaction struct {
	Before, After  int // estimated tokens
	ResultsCut     int // tool results reduced to a stub
	ArgumentsCut   int // tool calls whose large arguments were removed
	TurnsRemoved   int
	StillOverLimit bool
}

func (c compaction) changed() bool {
	return c.ResultsCut > 0 || c.ArgumentsCut > 0 || c.TurnsRemoved > 0
}

func (c compaction) String() string {
	var parts []string
	if c.ResultsCut > 0 {
		parts = append(parts, fmt.Sprintf("%d old tool result(s) shortened", c.ResultsCut))
	}
	if c.ArgumentsCut > 0 {
		parts = append(parts, fmt.Sprintf("%d old tool call(s) shortened", c.ArgumentsCut))
	}
	if c.TurnsRemoved > 0 {
		parts = append(parts, fmt.Sprintf("%d earlier turn(s) summarised", c.TurnsRemoved))
	}
	s := fmt.Sprintf("about %d to %d tokens: %s", c.Before, c.After, strings.Join(parts, ", "))
	if c.StillOverLimit {
		s += "; still above the target, because the current turn alone is that large"
	}
	return s
}

// compact returns a trimmed copy of messages whose estimated size is at most
// target tokens, or as close as it can get. messages itself is not modified.
// size estimates a candidate conversation.
func compact(messages []llm.Message, target int, size func([]llm.Message) int) ([]llm.Message, compaction) {
	out := make([]llm.Message, len(messages))
	copy(out, messages)
	result := compaction{Before: size(out)}
	fits := func() bool { return size(out) <= target }

	current := lastUserIndex(out) // the current turn starts here

	// 1. Tool output and bulky arguments from earlier turns.
	for i := 1; i < current && i < len(out); i++ {
		result.cut(out, i)
	}

	// 2. Whole earlier turns, oldest first, folded into a summary note.
	for !fits() {
		start, end := oldestTurn(out)
		if start < 0 || end > lastUserIndex(out) {
			break
		}
		out = foldTurn(out, start, end)
		result.TurnsRemoved++
	}

	// 3. Tool output inside the current turn, oldest first, sparing the latest.
	if !fits() {
		current = lastUserIndex(out)
		var results []int
		for i := current + 1; i < len(out); i++ {
			if out[i].Role == llm.RoleTool {
				results = append(results, i)
			}
		}
		spare := len(out)
		if len(results) > keepRecent {
			spare = results[len(results)-keepRecent]
		} else if len(results) > 0 {
			spare = results[0]
		}
		// Spare the tool call that produced the first spared result too:
		// step back over its sibling results to the assistant message.
		for spare-1 > current && out[spare-1].Role == llm.RoleTool {
			spare--
		}
		if spare-1 > current && out[spare-1].Role == llm.RoleAssistant {
			spare--
		}
		for i := current + 1; i < spare && !fits(); i++ {
			result.cut(out, i)
		}
	}

	result.After = size(out)
	result.StillOverLimit = result.After > target
	return out, result
}

// cut shortens message i in place if it is a bulky tool result or a tool
// call with bulky arguments.
func (c *compaction) cut(messages []llm.Message, i int) {
	msg := &messages[i]
	switch {
	case msg.Role == llm.RoleTool:
		if len(msg.Content) > stubThreshold && !strings.HasSuffix(msg.Content, stubNotice) {
			msg.Content = clip(msg.Content, stubKeep) + stubNotice
			c.ResultsCut++
		}
	case msg.Role == llm.RoleAssistant && len(msg.ToolCalls) > 0:
		// The slice is shared with the caller's copy, so replace it.
		calls := make([]llm.ToolCall, len(msg.ToolCalls))
		copy(calls, msg.ToolCalls)
		changed := false
		for k := range calls {
			if shorter, ok := shortenArguments(calls[k].Function.Arguments); ok {
				calls[k].Function.Arguments = shorter
				changed = true
			}
		}
		if changed {
			msg.ToolCalls = calls
			c.ArgumentsCut++
		}
	}
}

// shortenArguments replaces long string values in a tool call's JSON
// arguments, keeping the JSON valid so the model server still accepts the
// message. ok is false when nothing needed shortening.
func shortenArguments(raw string) (string, bool) {
	if len(raw) <= argThreshold {
		return raw, false
	}
	var args map[string]any
	if json.Unmarshal([]byte(raw), &args) != nil {
		return raw, false
	}
	if !shortenValues(args) {
		return raw, false
	}
	out, err := json.Marshal(args)
	if err != nil {
		return raw, false
	}
	return string(out), true
}

func shortenValues(m map[string]any) bool {
	changed := false
	for key, value := range m {
		switch v := value.(type) {
		case string:
			if len(v) > argThreshold {
				m[key] = argNotice
				changed = true
			}
		case map[string]any:
			if shortenValues(v) {
				changed = true
			}
		}
	}
	return changed
}

func lastUserIndex(messages []llm.Message) int {
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == llm.RoleUser {
			return i
		}
	}
	return len(messages)
}

func isSummary(msg llm.Message) bool {
	return msg.Role == llm.RoleSystem && strings.HasPrefix(msg.Content, summaryHeader)
}

// oldestTurn finds the first turn after the system prompt and any summary
// note: the half-open range from its user message up to the next one.
func oldestTurn(messages []llm.Message) (start, end int) {
	start = -1
	for i := 1; i < len(messages); i++ {
		if messages[i].Role != llm.RoleUser {
			continue
		}
		if start < 0 {
			start = i
			continue
		}
		return start, i
	}
	if start < 0 {
		return -1, -1
	}
	return start, len(messages)
}

// foldTurn removes messages[start:end] and adds a line about them to the
// summary note, creating the note after the system prompt if needed.
func foldTurn(messages []llm.Message, start, end int) []llm.Message {
	question := clip(oneLine(messages[start].Content), summaryQuestion)
	answer := ""
	tools := map[string]bool{}
	for _, msg := range messages[start:end] {
		if msg.Role != llm.RoleAssistant {
			continue
		}
		for _, call := range msg.ToolCalls {
			tools[call.Function.Name] = true
		}
		if msg.Content != "" && len(msg.ToolCalls) == 0 {
			answer = clip(oneLine(msg.Content), summaryAnswer)
		}
	}

	line := "- The user asked: " + question
	if len(tools) > 0 {
		line += "\n  You used: " + strings.Join(sortedKeys(tools), ", ")
	}
	if answer != "" {
		line += "\n  You answered: " + answer
	}

	out := make([]llm.Message, 0, len(messages)-(end-start)+1)
	out = append(out, messages[:start]...)
	out = append(out, messages[end:]...)

	for i := range out {
		if isSummary(out[i]) {
			entries := strings.Split(strings.TrimPrefix(out[i].Content, summaryHeader+"\n"), "\n- ")
			entries = append(entries, strings.TrimPrefix(line, "- "))
			if len(entries) > summaryMaxLines {
				entries = entries[len(entries)-summaryMaxLines:]
			}
			entries[0] = strings.TrimPrefix(entries[0], "- ")
			out[i].Content = summaryHeader + "\n- " + strings.Join(entries, "\n- ")
			return out
		}
	}

	note := llm.Message{Role: llm.RoleSystem, Content: summaryHeader + "\n" + line}
	at := 1
	if len(out) == 0 || out[0].Role != llm.RoleSystem {
		at = 0
	}
	out = append(out, llm.Message{})
	copy(out[at+1:], out[at:])
	out[at] = note
	return out
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// clip cuts s to at most max bytes without splitting a UTF-8 character.
func clip(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut] + "..."
}
