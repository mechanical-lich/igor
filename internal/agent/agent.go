// Package agent runs igor's core loop: send the conversation to the model,
// run the tools it asks for, feed the results back, and repeat until the
// model answers without asking for a tool.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/secrets"
)

// Observer is told what happens during a turn as it happens, so a front end
// can show progress. Any field may be nil.
type Observer struct {
	// Step is called before each request to the model, with its number in this
	// turn, starting at 1. Trying a request again is not a new step.
	Step func(number int)
	// Delta is called with each piece of a reply as the model writes it. What
	// it was given is to be thrown away if Retrying is called, or if the turn
	// fails. Replies are only streamed if this is set.
	Delta func(llm.Delta)
	// Said is called with the whole of what the model wrote alongside its tool
	// calls, before the first of them is run.
	Said       func(text string)
	ToolCall   func(name, args string)
	ToolResult func(name, result string, failed bool)
	// Retrying is called when the model server failed and the request is
	// about to be sent again, after a wait. notice says all of that in words.
	Retrying func(attempt int, wait time.Duration, notice string)
	// Trimmed is called when the conversation was shortened to fit the
	// model's context window, with a one-line description of what was cut.
	Trimmed func(summary string)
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

	// The system prompt is base, the sections added to it, the libraries if there
	// are any and, in index mode, the plugin index.
	base     string
	sections []string
	index    pluginIndex
	// secrets are the user's when base was made, and secretsText what it says of them.
	secrets     []secrets.Secret
	secretsText string
	// noWriting is set if the model may not write plugins.
	noWriting bool
	// role is what the registry was opened for.
	role config.Role

	// turnTools is the tool list sent to the model for the whole of the
	// current turn. See Send for why it is not refreshed between steps.
	turnTools []llm.ToolDef
	toolChars int // size of turnTools as sent, for estimating the prompt

	// contextTokens is the model's context window; 0 turns trimming off.
	contextTokens int
	meter         meter

	// native holds tools implemented in Go rather than as plugins, for things
	// that must work outside the sandbox, such as igor's own notes.
	native      map[string]nativeTool
	nativeOrder []string
}

// ToolFunc runs a native tool with the JSON arguments the model sent and
// returns the text the model will see.
type ToolFunc func(ctx context.Context, args string) (string, error)

type nativeTool struct {
	def llm.ToolDef
	run ToolFunc
}

// AddTool gives the model a tool implemented by the host. Unlike a plugin it
// is not confined to the workspace, so it should do one narrow thing. A
// workspace plugin cannot take the same name.
//
// If it is not for the role, the model does not get it.
func (a *Agent) AddTool(name, description string, parameters map[string]any, run ToolFunc) {
	a.plugins.Reserve(name)
	if !a.role.Has(name) {
		return
	}
	if a.native == nil {
		a.native = map[string]nativeTool{}
	}
	if _, exists := a.native[name]; !exists {
		a.nativeOrder = append(a.nativeOrder, name)
	}
	a.native[name] = nativeTool{
		def: llm.ToolDef{Type: "function", Function: llm.FunctionDef{Name: name, Description: description, Parameters: parameters}},
		run: run,
	}
}

// AddToSystemPrompt appends a section to the system prompt. Call it before
// the first Send: changing the start of the prompt later makes the model
// server re-read the whole conversation.
func (a *Agent) AddToSystemPrompt(section string) {
	if strings.TrimSpace(section) != "" {
		a.sections = append(a.sections, section)
		a.messages = a.withInstructions(a.index)
	}
}

// Restore replaces the conversation with a saved one, so a chat can be
// resumed. The saved system prompt is dropped in favour of the current one,
// which may have newer instructions and notes, and lists the plugins there are
// now.
func (a *Agent) Restore(messages []llm.Message) {
	restored := []llm.Message{a.messages[0]}
	for i, m := range messages {
		if i == 0 && m.Role == llm.RoleSystem {
			continue
		}
		restored = append(restored, m)
	}
	a.messages = restored
	a.meter = newMeter()
	a.index.asked = false
	a.index = a.freshIndex()
	a.messages = a.withInstructions(a.index)
}

// RunPluginTool is the name of the tool that calls a plugin by name. It is
// how the model uses a plugin it created during the current turn.
const RunPluginTool = "run_plugin"

var runPluginDef = llm.ToolDef{
	Type: "function",
	Function: llm.FunctionDef{
		Name: RunPluginTool,
		Description: "Call a plugin by name. Use this for a plugin you created or changed during the current turn; " +
			"it is not in your tool list yet, but it is ready to run.",
		Parameters: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"name": map[string]any{"type": "string", "description": "The plugin's tool name, from its manifest"},
				"args": map[string]any{"type": "object", "description": "The arguments to pass to the plugin"},
			},
			"required": []string{"name"},
		},
	},
}

// indexedRunPluginDef is the same tool in index mode, where it is how every
// plugin is called.
var indexedRunPluginDef = llm.ToolDef{
	Type: "function",
	Function: llm.FunctionDef{
		Name: RunPluginTool,
		Description: "Call a workspace plugin by name. Plugins are not in your tool list: this is how to call the ones " +
			"listed in your instructions and the ones a tool result says are ready.",
		Parameters: runPluginDef.Function.Parameters,
	},
}

// New starts a conversation with the system prompt in place. Hide any built-in
// tools before calling it, as the prompt only mentions tools that are there. The role is
// that of the registry, so that what the model is told and what it can do always agree.
func New(model llm.Client, plugins *plugin.Registry, limits config.Limits, observer Observer) *Agent {
	plugins.Reserve(RunPluginTool)
	// In both modes, so that switching does not stop a plugin from loading.
	plugins.Reserve(DescribePluginTool)
	plugins.Reserve(DescribeLibraryTool)
	plugins.Reserve(SearchPluginsTool)
	plugins.Reserve(InstallPluginTool)
	a := &Agent{
		meter:    newMeter(),
		model:    model,
		plugins:  plugins,
		limits:   limits,
		observer: observer,
		role:     plugins.Role(),
	}
	a.noWriting = !a.role.WritePlugins
	a.setBase()
	a.messages = []llm.Message{{Role: llm.RoleSystem, Content: a.base}}
	a.useCommands()
	return a
}

// SetContextTokens tells the agent how large the model's context window is,
// so it can trim the conversation before the server starts dropping text.
// 0, the default, turns trimming off.
func (a *Agent) SetContextTokens(tokens int) { a.contextTokens = tokens }

// SetRecorder makes the agent log every message, tool call and tool result.
func (a *Agent) SetRecorder(r Recorder) { a.recorder = r }

func (a *Agent) record(event string, fields map[string]any) {
	if a.recorder != nil {
		a.recorder.Record(event, fields)
	}
}

// ContextUse estimates how many tokens the next request would take: the
// instructions, the tool list and the conversation. It leans on the server's
// own count once there is one. Like everything else here it must not be
// called from another goroutine during a turn, except from an Observer.
func (a *Agent) ContextUse() int {
	if a.toolChars == 0 {
		// Before the first turn, so there is no list to go by yet.
		if encoded, err := json.Marshal(a.toolDefs()); err == nil {
			a.toolChars = len(encoded)
		}
	}
	return a.meter.estimate(a.messages, a.toolChars)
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
	// Trimming may rewrite earlier messages, so keep the whole state rather
	// than just a length.
	savedMessages, savedMeter, savedIndex := a.messages, a.meter, a.index
	rollback := func() { a.messages, a.meter, a.index = savedMessages, savedMeter, savedIndex }

	a.messages = append(a.messages, llm.Message{Role: llm.RoleUser, Content: text})
	a.record("user", map[string]any{"text": text})

	// The tool list is fixed for the length of the turn. Model servers cache
	// the prompt they have already read, and the tool list sits at the very
	// start of it, so adding a tool mid-turn throws the cache away and the
	// whole conversation is read again: tens of seconds on a local model.
	// A plugin written during the turn is called through run_plugin instead,
	// and joins the list at the start of the next turn. In index mode it never
	// does; see index.go.
	a.turnTools = a.startTurn()
	if encoded, err := json.Marshal(a.turnTools); err == nil {
		a.toolChars = len(encoded)
	}

	for step := 0; step < a.limits.MaxSteps; step++ {
		// Rescan every step so a plugin written a moment ago is callable now.
		a.plugins.Reload()

		a.fitContext()

		if a.observer.Step != nil {
			a.observer.Step(step + 1)
		}
		a.index.asked = true
		sent := a.messages
		reply, err := a.chat(ctx, sent, step+1)
		if err != nil {
			a.record("error", map[string]any{"step": step + 1, "error": err.Error()})
			rollback()
			return "", err
		}
		a.messages = append(a.messages, reply)
		a.meter.observe(reply.Usage, sent, a.messages, a.toolChars)
		entry := map[string]any{"step": step + 1, "content": reply.Content, "tool_calls": reply.ToolCalls}
		if reply.Usage != nil {
			// The server's own counts: useful for seeing how full the
			// context window is and where a slow step spent its time.
			entry["prompt_tokens"] = reply.Usage.PromptTokens
			entry["completion_tokens"] = reply.Usage.CompletionTokens
		}
		a.record("assistant", entry)

		if len(reply.ToolCalls) == 0 {
			return reply.Content, nil
		}
		if a.observer.Said != nil && strings.TrimSpace(reply.Content) != "" {
			a.observer.Said(reply.Content)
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

func (a *Agent) startTurn() []llm.ToolDef {
	a.plugins.Reload()
	a.startTurnIndex()
	return a.toolDefs()
}

// Preview returns the instructions and the tools that the next turn would begin with.
func (a *Agent) Preview() (instructions string, tools []llm.ToolDef) {
	tools = a.startTurn()
	return a.messages[0].Content, tools
}

// maxAttempts is how many times one model request is tried before the turn
// is given up. maxRetryWait is the longest wait a server can ask for between
// two of them: enough for a limit that counts by the minute, but not so long
// that igor seems to hang.
const (
	maxAttempts  = 3
	maxRetryWait = time.Minute
)

// Variables so that tests need not wait.
var (
	retryDelay = time.Second
	pause      = func(ctx context.Context, wait time.Duration) error {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-timer.C:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
)

// retryWait is how long to wait after a failed attempt. If the server does not
// say, it is longer each time, and longer for a rate limit, which takes more
// than a moment to pass. The random part keeps a chat and a background task that
// were refused together from coming back together.
func retryWait(failure *llm.StatusError, attempt int) time.Duration {
	if failure.RetryAfter > 0 {
		return failure.RetryAfter
	}
	wait := retryDelay * time.Duration(attempt)
	if failure.RateLimited() {
		wait *= 5
	}
	return wait + time.Duration(rand.Float64()*float64(wait)/2)
}

// retryNotice tells the user why nothing is happening.
func retryNotice(failure *llm.StatusError, wait time.Duration) string {
	in := fmt.Sprintf("trying again in %s: %s", max(wait.Round(time.Second), time.Second), failure)
	switch {
	case failure.RateLimited():
		return "rate limited by the model server, " + in
	case failure.RetryAfter > 0:
		return "the model server failed and asked for a wait, " + in
	}
	return "the model server failed, trying again: " + failure.Error()
}

// chat sends one request to the model, trying again if the server fails in
// a way that another attempt could fix. Without this, one malformed tool
// call from the model, rejected by the server, would end the whole turn.
func (a *Agent) chat(ctx context.Context, messages []llm.Message, step int) (llm.Message, error) {
	for attempt := 1; ; attempt++ {
		reply, err := llm.Chat(ctx, a.model, messages, a.turnTools, a.observer.Delta)
		if err == nil {
			return reply, nil
		}
		var status *llm.StatusError
		if attempt >= maxAttempts || !errors.As(err, &status) || !status.Retryable() || ctx.Err() != nil {
			return reply, err
		}

		wait := retryWait(status, attempt)
		if wait > maxRetryWait {
			return reply, fmt.Errorf("%w (the server asked for a wait of %s before another attempt, and igor waits %s at most)",
				err, wait.Round(time.Second), maxRetryWait)
		}
		notice := retryNotice(status, wait)
		a.record("retry", map[string]any{"step": step, "attempt": attempt, "error": err.Error(), "notice": notice, "wait_seconds": wait.Seconds()})
		if a.observer.Retrying != nil {
			a.observer.Retrying(attempt, wait, notice)
		}
		if err := pause(ctx, wait); err != nil {
			return reply, err
		}
	}
}

// fitContext trims the conversation if the next request would crowd the
// model's context window. See memory.go for the strategy.
func (a *Agent) fitContext() {
	if a.contextTokens <= 0 {
		return
	}
	// The system prompt and tool list are sent every time and cannot be
	// trimmed, so the thresholds apply to the space that is left after them.
	// Measuring against the whole window would set an unreachable target on
	// a small window and trim on every step.
	fixed := int(float64(a.toolChars+chars(a.messages[:1])) / a.meter.charsPerToken)
	usable := float64(a.contextTokens - fixed)
	if usable <= 0 {
		return // the window cannot even hold the instructions; nothing to gain
	}
	if a.meter.estimate(a.messages, a.toolChars) <= fixed+int(compactAt*usable) {
		return
	}

	// Trimming can cut the tool result that announced a plugin, so the index is
	// brought up to date with it. The new one may be longer.
	index := a.freshIndex()
	messages := a.withInstructions(index)
	fixed += int(float64(chars(messages[:1])-chars(a.messages[:1])) / a.meter.charsPerToken)
	if usable = float64(a.contextTokens - fixed); usable <= 0 {
		return
	}

	// Once messages are edited the server's last count no longer describes
	// them, so candidates are sized by text alone.
	m := a.meter
	m.reset()
	size := func(msgs []llm.Message) int { return m.estimate(msgs, a.toolChars) }

	trimmed, info := compact(messages, fixed+int(compactTo*usable), size)
	if !info.changed() {
		return
	}
	a.messages, a.meter, a.index = trimmed, m, index

	a.record("trim", map[string]any{
		"tokens_before": info.Before, "tokens_after": info.After,
		"results_cut": info.ResultsCut, "arguments_cut": info.ArgumentsCut,
		"turns_removed": info.TurnsRemoved, "still_over": info.StillOverLimit,
	})
	if a.observer.Trimmed != nil {
		a.observer.Trimmed(info.String())
	}
}

func (a *Agent) toolDefs() []llm.ToolDef {
	tools := a.plugins.Tools()
	defs := make([]llm.ToolDef, 0, len(tools)+1)
	for _, t := range tools {
		if a.index.on && !t.Builtin {
			continue
		}
		defs = append(defs, llm.ToolDef{
			Type: "function",
			Function: llm.FunctionDef{
				Name:        t.Name,
				Description: a.describe(t),
				Parameters:  t.Schema(),
			},
		})
	}
	for _, name := range a.nativeOrder {
		defs = append(defs, a.native[name].def)
	}
	switch {
	case !a.told().runsPlugins():
	case a.index.on:
		defs = append(defs, indexedRunPluginDef, describePluginDef)
	default:
		defs = append(defs, runPluginDef)
	}
	if a.index.libraryText != "" {
		defs = append(defs, describeLibraryDef)
	}
	return defs
}

// describe is a tool's description for the model. Some of igor's own suggest something
// else to use, which is no help to a role that does not have it.
func (a *Agent) describe(t *plugin.Tool) string {
	text := t.Description
	if t.Builtin && !a.role.WritePlugins {
		text = strings.Replace(text, orWritePlugin, "", 1)
	}
	if t.Builtin && !a.role.Has("svg_to_png") {
		text = strings.Replace(text, thenToPNG, "", 1)
	}
	return text
}

const (
	orWritePlugin = ", or write a plugin that processes the whole file"
	thenToPNG     = " For a PNG, pass the resulting file to svg_to_png."
)

// UnwrapRunPlugin turns a run_plugin call into the plugin name and JSON
// arguments it asks for.
func UnwrapRunPlugin(rawArgs string) (name, args string, err error) {
	var req struct {
		Name string          `json:"name"`
		Args json.RawMessage `json:"args"`
	}
	if strings.TrimSpace(rawArgs) != "" {
		if err := json.Unmarshal([]byte(rawArgs), &req); err != nil {
			return "", "", fmt.Errorf("arguments are not a JSON object: %v", err)
		}
	}
	if req.Name == "" {
		return "", "", errors.New(`run_plugin needs a "name"`)
	}
	if req.Name == RunPluginTool {
		return "", "", errors.New("run_plugin cannot call itself")
	}
	if given := strings.Join(strings.Fields(string(req.Args)), ""); given == "" || given == "null" || given == "{}" {
		// Arguments beside "args" instead of in it would be dropped without a
		// word, and a plugin whose arguments are all optional would then answer
		// another question than the one asked.
		var all map[string]json.RawMessage
		_ = json.Unmarshal([]byte(rawArgs), &all)
		var stray []string
		for _, key := range sortedKeys(all) {
			if !strings.EqualFold(key, "name") && !strings.EqualFold(key, "args") {
				stray = append(stray, strconv.Quote(key))
			}
		}
		if len(stray) > 0 {
			return "", "", fmt.Errorf(`run_plugin takes only "name" and "args", but was given %s; put the plugin's arguments inside "args", as in {"name": "word_count", "args": {"path": "notes.txt"}}`, strings.Join(stray, ", "))
		}
	}
	args = strings.TrimSpace(string(req.Args))
	if args == "null" {
		args = ""
	}
	// Some models send the arguments as a JSON string holding an object.
	var quoted string
	if json.Unmarshal(req.Args, &quoted) == nil {
		args = quoted
	}
	return req.Name, args, nil
}

// notInRole returns an error if name is a tool of igor's that the role does not have. For
// plugins, built in or not, the registry does this.
func (a *Agent) notInRole(name string) error {
	if !slices.Contains(config.HostTools(), name) {
		return nil
	}
	has := a.role.Has(name)
	if name == RunPluginTool || name == DescribePluginTool {
		has = a.told().runsPlugins()
	}
	if has {
		return nil
	}
	return fmt.Errorf("the role %s does not have %s; %w", a.role.Name, name, plugin.ErrNotInRole)
}

// runTool executes one tool call and returns the text the model will see.
// Failures are reported to the model as text, not returned as Go errors, so
// it can read them and try something else.
func (a *Agent) runTool(ctx context.Context, call llm.ToolCall) string {
	name, args := call.Function.Name, call.Function.Arguments
	if a.observer.ToolCall != nil {
		a.observer.ToolCall(name, args)
	}

	// A plugin called directly by name works whether or not it is in this
	// turn's tool list, so a model that skips run_plugin is still served.
	var result, note string
	var err error
	callPlugin := func(name, args string) {
		result, err = a.plugins.Call(ctx, name, args)
		note, err = a.afterPluginCall(name, args, err)
	}
	if refused := a.notInRole(name); refused != nil {
		err = refused
	} else if name == RunPluginTool {
		var inner, innerArgs string
		if inner, innerArgs, err = UnwrapRunPlugin(args); err == nil {
			callPlugin(inner, innerArgs)
		}
	} else if tool, ok := a.native[name]; ok {
		result, err = tool.run(ctx, args)
	} else if name == DescribePluginTool && a.index.on {
		result, err = a.describePlugin(ctx, args)
	} else if name == DescribeLibraryTool && a.knowsLibraries() {
		result, err = a.describeLibrary(args)
	} else {
		callPlugin(name, args)
	}
	failed := err != nil
	if failed {
		result = strings.TrimSpace(result + "\nerror: " + err.Error())
	}
	if result == "" {
		result = "(no output)"
	}
	result = a.truncate(result) + note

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

// Headings for the sections pluginReport can add to a tool result.
// Exported so the evaluation harness can find them in session records.
const (
	LoadFailureHeader = "These plugins failed to load and are not available as tools:"
	NewToolHeader     = "These plugins loaded and are ready. Call them now with run_plugin, giving the name and an args object:"
	ReplierHeader     = "These reply plugins loaded. You cannot call them: igor-server does, to answer messages that come in through a thread in the user's config:"
	WarningHeader     = "These plugins loaded, with warnings. Each describes code that runs without an error but often does the wrong thing; check it, and fix it unless it is what you intended:"
)

// pluginReport describes plugins that failed to load, and likely mistakes in
// ones that were just loaded, as text to append to a tool result.
func (a *Agent) pluginReport() string {
	var b strings.Builder
	b.WriteString(a.libraryReport())

	errs := maps.Clone(a.plugins.Errors())
	maps.DeleteFunc(errs, func(file, _ string) bool { return !a.role.HasPlugin(strings.TrimSuffix(file, ".bas")) })
	if len(errs) > 0 {
		b.WriteString("\n\n" + LoadFailureHeader)
		for _, file := range sortedKeys(errs) {
			fmt.Fprintf(&b, "\n- %s/%s: %s", plugin.Dir, file, errs[file])
		}
	}

	tools, removed := a.plugins.NewTools(), []string(nil)
	if a.index.on {
		tools, removed = a.indexNews()
	}
	if len(tools) > 0 && a.told().runsPlugins() {
		b.WriteString("\n\n" + NewToolHeader)
		for _, t := range tools {
			params := make([]string, len(t.Params))
			for i, p := range t.Params {
				params[i] = p.Name
			}
			fmt.Fprintf(&b, "\n- %s (arguments: %s)", t.Name, strings.Join(params, ", "))
			b.WriteString(notifyNews(t, a.told()))
		}
	}

	if names := a.plugins.NewRepliers(); len(names) > 0 && a.role.WritePlugins {
		b.WriteString("\n\n" + ReplierHeader + "\n- " + strings.Join(names, "\n- "))
	}

	if warnings := a.plugins.NewWarnings(); len(warnings) > 0 && a.role.WritePlugins {
		b.WriteString("\n\n" + WarningHeader)
		for _, file := range sortedKeys(warnings) {
			for _, w := range warnings[file] {
				fmt.Fprintf(&b, "\n- %s/%s: %s", plugin.Dir, file, w)
			}
		}
	}

	if len(removed) > 0 {
		b.WriteString("\n\n" + RemovedHeader + "\n- " + strings.Join(removed, "\n- "))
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

// truncate cuts a tool result to the length the model is given.
func (a *Agent) truncate(result string) string {
	advice := "to work with all of it, write a plugin that processes it and returns only what is needed"
	if a.noWriting {
		advice = "to work with all of it, use a tool that returns only the part that is needed, if there is one"
	}
	return truncate(result, a.limits.MaxToolOutput, advice)
}

func truncate(s string, max int, advice string) string {
	if max <= 0 || len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && s[cut]&0xC0 == 0x80 { // do not split a UTF-8 character
		cut--
	}
	return fmt.Sprintf("%s\n... (cut off: the first %d of %d characters are shown. Do not guess at the rest; %s)", s[:cut], cut, len(s), advice)
}
