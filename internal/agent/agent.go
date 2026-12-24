// Package agent runs igor's core loop: send the conversation to the model,
// run the tools it asks for, feed the results back, and repeat until the
// model answers without asking for a tool.
package agent

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/plugin"
)

// Observer is told about tool activity as it happens, so a front end can
// show progress. Either field may be nil.
type Observer struct {
	ToolCall   func(name, args string)
	ToolResult func(name, result string, failed bool)
}

// Recorder receives a record of everything that passes between the user, the
// model and the tools, for later inspection.
type Recorder interface {
	Record(event string, fields map[string]any)
}

// Agent holds one conversation.
type Agent struct {
	recorder Recorder
	model    llm.Client
	plugins  *plugin.Registry
	limits   config.Limits
	observer Observer
	messages []llm.Message
}

// New starts a conversation with the system prompt in place.
func New(model llm.Client, plugins *plugin.Registry, limits config.Limits, observer Observer) *Agent {
	return &Agent{
		model:    model,
		plugins:  plugins,
		limits:   limits,
		observer: observer,
		messages: []llm.Message{{Role: llm.RoleSystem, Content: systemPrompt}},
	}
}

// SetRecorder makes the agent log every message, tool call and tool result.
func (a *Agent) SetRecorder(r Recorder) { a.recorder = r }

func (a *Agent) record(event string, fields map[string]any) {
	if a.recorder != nil {
		a.recorder.Record(event, fields)
	}
}

// Messages returns the conversation so far.
func (a *Agent) Messages() []llm.Message { return a.messages }

// Send adds a user message and runs the loop until the model gives a final
// answer, which is returned. If the model is still asking for tools after
// MaxSteps round trips, Send stops and says so.
func (a *Agent) Send(ctx context.Context, text string) (string, error) {
	// If the turn fails or is cancelled part-way, drop what it added. A
	// conversation that ends on an unanswered tool call would be rejected by
	// the model on the next turn.
	start := len(a.messages)
	rollback := func() { a.messages = a.messages[:start] }

	a.messages = append(a.messages, llm.Message{Role: llm.RoleUser, Content: text})
	a.record("user", map[string]any{"text": text})

	for step := 0; step < a.limits.MaxSteps; step++ {
		// Rescan every step so a plugin written a moment ago is callable now.
		a.plugins.Reload()

		reply, err := a.model.Chat(ctx, a.messages, a.toolDefs())
		if err != nil {
			a.record("error", map[string]any{"step": step + 1, "error": err.Error()})
			rollback()
			return "", err
		}
		a.messages = append(a.messages, reply)
		a.record("assistant", map[string]any{"step": step + 1, "content": reply.Content, "tool_calls": reply.ToolCalls})

		if len(reply.ToolCalls) == 0 {
			return reply.Content, nil
		}

		for _, call := range reply.ToolCalls {
			if err := ctx.Err(); err != nil {
				a.record("error", map[string]any{"step": step + 1, "error": err.Error()})
				rollback()
				return "", err
			}
			a.messages = append(a.messages, llm.Message{
				Role:       llm.RoleTool,
				ToolCallID: call.ID,
				Content:    a.runTool(ctx, call),
			})
		}
	}

	a.record("error", map[string]any{"error": "step limit reached", "max_steps": a.limits.MaxSteps})
	return "", fmt.Errorf("stopped after %d steps without a final answer", a.limits.MaxSteps)
}

func (a *Agent) toolDefs() []llm.ToolDef {
	tools := a.plugins.Tools()
	defs := make([]llm.ToolDef, len(tools))
	for i, t := range tools {
		defs[i] = llm.ToolDef{
			Type: "function",
			Function: llm.FunctionDef{
				Name:        t.Name,
				Description: t.Description,
				Parameters:  t.Schema(),
			},
		}
	}
	return defs
}

// runTool executes one tool call and returns the text the model will see.
// Failures are reported to the model as text, not returned as Go errors, so
// it can read them and try something else.
func (a *Agent) runTool(ctx context.Context, call llm.ToolCall) string {
	name, args := call.Function.Name, call.Function.Arguments
	if a.observer.ToolCall != nil {
		a.observer.ToolCall(name, args)
	}

	result, err := a.plugins.Call(ctx, name, args)
	failed := err != nil
	if failed {
		result = strings.TrimSpace(result + "\nerror: " + err.Error())
	}
	if result == "" {
		result = "(no output)"
	}
	result = truncate(result, a.limits.MaxToolOutput)

	// The call may have written or changed a plugin. Load it now so any
	// problem is reported in this result, while the model still has context.
	a.plugins.Reload()
	result += a.pluginReport()

	// Logged exactly as the model will see it, plugin load errors included.
	a.record("tool_result", map[string]any{"id": call.ID, "name": name, "failed": failed, "result": result})

	if a.observer.ToolResult != nil {
		a.observer.ToolResult(name, result, failed)
	}
	return result
}

// pluginReport describes plugins that failed to load, and likely mistakes in
// ones that were just loaded, as text to append to a tool result.
func (a *Agent) pluginReport() string {
	var b strings.Builder

	if errs := a.plugins.Errors(); len(errs) > 0 {
		b.WriteString("\n\nThese plugins failed to load and are not available as tools:")
		for _, file := range sortedKeys(errs) {
			fmt.Fprintf(&b, "\n- %s/%s: %s", plugin.Dir, file, errs[file])
		}
	}

	if warnings := a.plugins.NewWarnings(); len(warnings) > 0 {
		b.WriteString("\n\nThese plugins loaded, but probably contain a bug. Fix them before relying on their results:")
		for _, file := range sortedKeys(warnings) {
			for _, w := range warnings[file] {
				fmt.Fprintf(&b, "\n- %s/%s: %s", plugin.Dir, file, w)
			}
		}
	}
	return b.String()
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func truncate(s string, max int) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && s[cut]&0xC0 == 0x80 { // do not split a UTF-8 character
		cut--
	}
	return fmt.Sprintf("%s\n... (truncated: %d of %d bytes shown)", s[:cut], cut, len(s))
}
