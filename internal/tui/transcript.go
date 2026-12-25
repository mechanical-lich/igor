package tui

import (
	"strings"

	"github.com/mechanical-lich/igor/internal/app"
	"github.com/mechanical-lich/igor/internal/llm"
)

type itemKind int

const (
	itemUser itemKind = iota
	itemAnswer
	itemStep     // a tool call and its result
	itemRemark   // what the model said alongside the tool calls that follow
	itemThinking // shown only if the user wants it, and never saved
	itemNotice
	itemError
)

// item is one entry in the transcript.
type item struct {
	kind itemKind
	text string

	// For itemStep. The label is what it does in words.
	label                  string
	name, args, result     string
	finished, failed, open bool

	// The lines it was last drawn as, and for what width and state.
	lines []string
	drawn drawnAs
}

type drawnAs struct {
	width                     int
	finished, open, on, valid bool
}

// set changes the text, and has it laid out again.
func (it *item) set(kind itemKind, text string) {
	it.kind, it.text, it.drawn = kind, text, drawnAs{}
}

// render lays the item out. on says that it is the selected step.
func (it *item) render(w int, on bool) []string {
	as := drawnAs{w, it.finished, it.open, on, true}
	if it.drawn == as {
		return it.lines
	}
	it.lines, it.drawn = it.layOut(w, on), as
	return it.lines
}

func (it *item) layOut(w int, on bool) []string {
	switch it.kind {
	case itemUser:
		return append([]string{""}, styleAll(indent(wrap(clean(it.text), w-2), "> ", "  "), bold)...)
	case itemAnswer:
		return append([]string{""}, markdown(it.text, w)...)
	case itemRemark:
		return append([]string{""}, styleAll(indent(wrap(clean(strings.TrimSpace(it.text)), w-2), "  ", "  "), faint)...)
	case itemThinking:
		return append([]string{""}, styleAll(indent(wrap(clean(strings.TrimSpace(it.text)), w-4), "  │ ", "  │ "), faint)...)
	case itemNotice:
		return append([]string{""}, styleAll(wrap(clean(it.text), w), faint)...)
	case itemError:
		return append([]string{""}, styleAll(wrap(clean(it.text), w), bad)...)
	}

	mark, style := "  ", faint
	if on {
		mark, style = "* ", chosen
	}
	arrow, resultStyle := "<- ", style
	if it.failed {
		arrow = "<- FAILED "
		if !on {
			resultStyle = bad
		}
	}
	if !it.open {
		lines := []string{style.Render(fit(mark+"-> "+oneLine(it.label), w))}
		if it.finished {
			lines = append(lines, resultStyle.Render(fit("  "+arrow+oneLine(it.result), w)))
		}
		return lines
	}
	lines := []string{style.Render(fit(mark+"-> "+oneLine(it.label), w))}
	lines = append(lines, indent(wrapExact("tool: "+oneLine(it.name), w-5), "     ", "     ")...)
	lines = append(lines, indent(wrapExact(clean(arguments(it.args)), w-5), "     ", "     ")...)
	if it.finished {
		lines = append(lines, resultStyle.Render("  "+strings.TrimSpace(arrow)))
		lines = append(lines, indent(wrapExact(clean(it.result), w-5), "     ", "     ")...)
	}
	return lines
}

// transcriptOf rebuilds the transcript of a saved chat, and lists what the user
// typed in it.
func transcriptOf(messages []llm.Message) (items []*item, typed []string) {
	var names app.StepNames
	labels := names.Replay(messages)
	waiting := map[string]*item{}
	for i, m := range messages {
		switch m.Role {
		case llm.RoleSystem:
			if i > 0 { // the note left in place of what was trimmed
				items = append(items, &item{kind: itemNotice, text: m.Content})
			}
		case llm.RoleUser:
			items = append(items, &item{kind: itemUser, text: m.Content})
			typed = append(typed, m.Content)
		case llm.RoleTool:
			// The file does not say whether the tool failed, but the text does.
			if step := waiting[m.ToolCallID]; step != nil {
				step.result, step.finished = m.Content, true
				delete(waiting, m.ToolCallID)
			}
		case llm.RoleAssistant:
			if len(m.ToolCalls) == 0 {
				items = append(items, &item{kind: itemAnswer, text: m.Content})
				continue
			}
			if strings.TrimSpace(m.Content) != "" {
				items = append(items, &item{kind: itemRemark, text: m.Content})
			}
			for _, call := range m.ToolCalls {
				label := labels[0]
				labels = labels[1:]
				step := &item{kind: itemStep, label: label, name: call.Function.Name, args: call.Function.Arguments}
				waiting[call.ID] = step
				items = append(items, step)
			}
		}
	}
	return items, typed
}

// layOutTranscript returns every line of the transcript, and which of them
// belong to the selected step.
func (m *model) layOutTranscript(w int) (lines []string, from, to int) {
	above := itemStep // the kind of the entry before, of those that are shown
	for i, it := range m.items {
		if it.kind == itemThinking && !m.showThinking {
			continue
		}
		on := m.browsing && i == m.step
		// A gap before the first of a run of steps, but not within one, nor
		// between them and what the model said about them.
		if it.kind == itemStep && above != itemStep && above != itemRemark {
			lines = append(lines, "")
		}
		above = it.kind
		if on {
			from = len(lines)
		}
		lines = append(lines, it.render(w, on)...)
		if on {
			to = len(lines)
		}
	}
	return lines, from, to
}

// nextStep returns the closest step to i in the given direction, or -1.
func (m *model) nextStep(i, direction int) int {
	for i += direction; i >= 0 && i < len(m.items); i += direction {
		if m.items[i].kind == itemStep {
			return i
		}
	}
	return -1
}
