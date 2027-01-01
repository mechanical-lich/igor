// Package eval measures how reliably igor completes a set of tasks.
//
// A model's output varies from run to run, so one success or failure says
// little. The harness runs each task several times, each in a fresh
// workspace, checks the final answer against known values, and counts how
// much trouble the model had on the way: plugin rewrites, load errors and
// warnings. The aim is to turn "it struggled that time" into numbers that
// show whether a change to the prompt or the language actually helped.
package eval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/mechanical-lich/igor/internal/agent"
	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/notes"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/sessionlog"
)

// Task is one question with a checkable answer.
type Task struct {
	Name   string `json:"name"`
	Prompt string `json:"prompt"`
	// Expect lists regular expressions that must all match the final answer,
	// ignoring case and Markdown formatting; see Check. Use \b around numbers
	// so 50 does not match 500.
	Expect []string `json:"expect"`
	// Uses names the existing plugins that the task is about. It cannot be
	// answered without what is in them, so they must be seeded; see
	// Options.PluginsDir.
	Uses []string `json:"uses"`

	patterns []*regexp.Regexp
}

// LoadTasks reads a JSON array of tasks and compiles their patterns.
func LoadTasks(path string) ([]Task, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var tasks []Task
	if err := json.Unmarshal(data, &tasks); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	seen := map[string]bool{}
	for i := range tasks {
		t := &tasks[i]
		if t.Name == "" || t.Prompt == "" || len(t.Expect) == 0 {
			return nil, fmt.Errorf("%s: task %d needs a name, a prompt and at least one expect pattern", path, i+1)
		}
		if seen[t.Name] {
			return nil, fmt.Errorf("%s: duplicate task name %q", path, t.Name)
		}
		seen[t.Name] = true
		if err := t.compile(); err != nil {
			return nil, fmt.Errorf("%s: task %q: %w", path, t.Name, err)
		}
	}
	return tasks, nil
}

func (t *Task) compile() error {
	t.patterns = t.patterns[:0]
	for _, expr := range t.Expect {
		re, err := regexp.Compile("(?i)" + expr)
		if err != nil {
			return fmt.Errorf("bad expect pattern %q: %w", expr, err)
		}
		t.patterns = append(t.patterns, re)
	}
	return nil
}

// Check reports whether an answer satisfies every expect pattern, either as the
// model wrote it or without its Markdown formatting. Trying both means that
// taking the formatting away can never make a right answer wrong.
func (t *Task) Check(answer string) bool {
	if len(t.patterns) != len(t.Expect) {
		if err := t.compile(); err != nil {
			return false
		}
	}
	plain := plainText(answer)
	for _, re := range t.patterns {
		if !re.MatchString(answer) && !re.MatchString(plain) {
			return false
		}
	}
	return true
}

// Result is the outcome of one run of one task.
type Result struct {
	Task   string `json:"task"`
	Run    int    `json:"run"`
	Passed bool   `json:"passed"`
	// Error is set when the turn did not produce an answer at all: the step
	// limit was reached, the model request failed, or the run timed out.
	Error  string `json:"error,omitempty"`
	Answer string `json:"answer"`

	Steps        int `json:"steps"`         // model round trips
	ToolCalls    int `json:"tool_calls"`    // tools the model asked for
	ToolFailures int `json:"tool_failures"` // tool calls that returned an error
	PluginWrites int `json:"plugin_writes"` // times the model wrote a plugin file
	LoadFailures int `json:"load_failures"` // plugin writes that did not load
	Warnings     int `json:"warnings"`      // plugin writes that drew a lint warning

	// LoadErrors holds the message of each load failure, without its position.
	LoadErrors []string `json:"load_errors,omitempty"`

	Profile    string `json:"profile,omitempty"`
	Model      string `json:"model"`
	PluginMode string `json:"plugin_mode"` // how the model was told about plugins
	Seeded     int    `json:"seeded"`      // plugins in the workspace before the run
	// FirstPrompt is the server's token count for the first request: the
	// instructions, the tool list and the question. 0 if it did not say.
	FirstPrompt    int `json:"first_prompt_tokens"`
	RunPluginCalls int `json:"run_plugin_calls"`
	DescribeCalls  int `json:"describe_plugin_calls"`
	SeededCalls    int `json:"seeded_calls"`    // calls to seeded plugins, however they were made
	SeededFailures int `json:"seeded_failures"` // those that returned an error
	// UsedSeeded is whether the run got a result from every plugin the task
	// uses, or from any seeded one if it names none. A seeded plugin that the
	// model has rewritten no longer counts as one.
	UsedSeeded bool `json:"used_seeded"`
	// DescribedFirst is whether the model looked a seeded plugin up with
	// describe_plugin before it first called it.
	DescribedFirst bool `json:"described_first"`

	Seconds float64 `json:"seconds"`
	Dir     string  `json:"dir"` // holds this run's session log and workspace
}

// Options configure a batch of runs.
type Options struct {
	Config      config.Config // model and limits; Workspace and LogDir are replaced per run
	FixturesDir string        // copied into every workspace; may be empty
	// PluginsDir is copied into every workspace's plugins folder, so that a run
	// starts with plugins from earlier sessions; may be empty. How the model is
	// told about them is Config.PluginMode.
	PluginsDir string
	OutDir     string        // receives one folder per run
	Runs       int           // repeats of each task
	Timeout    time.Duration // limit for one run
	// Without lists built-in tools to hide for these runs, besides those the
	// config disables, to measure what their presence in the tool list costs.
	Without []string
	// NewModel returns the client for a run. A fresh client per run keeps
	// runs independent.
	NewModel func() llm.Client
	// Before, if set, is called once, just before the first run and after
	// everything that can be wrong with the options has been checked.
	Before func(context.Context)
	// Progress, if set, is called after each run.
	Progress func(Result)
}

// Run executes every task Runs times, one after another, and returns the
// results so far if ctx is cancelled.
func Run(ctx context.Context, tasks []Task, opts Options) ([]Result, error) {
	if opts.Runs < 1 {
		return nil, errors.New("runs must be at least 1")
	}
	if err := checkSeeds(tasks, opts); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(opts.OutDir, 0o755); err != nil {
		return nil, err
	}
	// Before the runs, so that it is there if they are cut short.
	if err := SaveSettings(opts); err != nil {
		return nil, err
	}

	if opts.Before != nil {
		opts.Before(ctx)
	}

	var results []Result
	// Go round the tasks once per repeat rather than finishing one task
	// first, so stopping early still leaves a spread across tasks.
	for run := 1; run <= opts.Runs; run++ {
		for i := range tasks {
			if ctx.Err() != nil {
				return results, ctx.Err()
			}
			res := runOne(ctx, &tasks[i], run, opts)
			results = append(results, res)
			if opts.Progress != nil {
				opts.Progress(res)
			}
		}
	}
	return results, nil
}

// checkSeeds finds out before any time is spent whether the seeded plugins all
// load and are the ones the tasks need.
func checkSeeds(tasks []Task, opts Options) error {
	seeded := map[string]string{}
	if opts.PluginsDir != "" {
		dir, err := os.MkdirTemp("", "igor-eval")
		if err != nil {
			return err
		}
		defer os.RemoveAll(dir)
		cfg := opts.Config
		cfg.Workspace = dir
		cfg.Home = filepath.Join(dir, "home") // no secrets of the user's
		cfg.Commands = nil                    // nor commands
		cfg.Destinations = nil
		if err := seed(cfg, opts.PluginsDir); err != nil {
			return err
		}
		sb, err := sandbox.New(cfg)
		if err != nil {
			return err
		}
		defer sb.Close()
		plugins, err := plugin.Open(sb, cfg)
		if err != nil {
			return err
		}
		plugins.Reload()
		for file, msg := range plugins.Errors() {
			return fmt.Errorf("%s in %s does not load: %s", file, opts.PluginsDir, msg)
		}
		if seeded = workspacePlugins(plugins); len(seeded) == 0 {
			return fmt.Errorf("there are no plugins in %s", opts.PluginsDir)
		}
	}
	for _, task := range tasks {
		for _, name := range task.Uses {
			if seeded[name] == "" {
				return fmt.Errorf("task %q is about the plugin %s, which is not in the workspace; seed the folder that has it, such as eval/plugins", task.Name, name)
			}
		}
	}
	return nil
}

// seed copies plugins into a run's workspace.
func seed(cfg config.Config, dir string) error {
	if err := os.CopyFS(filepath.Join(cfg.Workspace, plugin.Dir), os.DirFS(dir)); err != nil {
		return fmt.Errorf("copy plugins: %w", err)
	}
	return nil
}

// workspacePlugins returns the file name of each plugin that is not built in,
// by tool name.
func workspacePlugins(plugins *plugin.Registry) map[string]string {
	files := map[string]string{}
	for _, t := range plugins.Tools() {
		if !t.Builtin {
			files[t.Name] = strings.TrimPrefix(t.File, plugin.Dir+"/")
		}
	}
	return files
}

func runOne(ctx context.Context, task *Task, run int, opts Options) Result {
	res := Result{Task: task.Name, Run: run, PluginMode: opts.Config.PluginMode, Profile: opts.Config.Profile, Model: opts.Config.Model.Name}
	res.Dir = filepath.Join(opts.OutDir, fmt.Sprintf("%s-%d", task.Name, run))
	start := time.Now()

	fail := func(err error) Result {
		res.Error = err.Error()
		res.Seconds = time.Since(start).Seconds()
		return res
	}

	cfg := opts.Config
	cfg.Workspace = filepath.Join(res.Dir, "workspace")
	// Not the user's own, so that their secrets are neither used nor in the prompt,
	// where they would change what is measured.
	cfg.Home, cfg.LogDir = res.Dir, ""
	cfg.Commands = nil // for the same reason
	cfg.Destinations = nil
	if err := os.MkdirAll(cfg.Workspace, 0o755); err != nil {
		return fail(err)
	}
	if opts.FixturesDir != "" {
		if err := os.CopyFS(cfg.Workspace, os.DirFS(opts.FixturesDir)); err != nil {
			return fail(fmt.Errorf("copy fixtures: %w", err))
		}
	}
	if opts.PluginsDir != "" {
		if err := seed(cfg, opts.PluginsDir); err != nil {
			return fail(err)
		}
	}

	sb, err := sandbox.New(cfg)
	if err != nil {
		return fail(err)
	}
	defer sb.Close()
	if !cfg.WritePlugins {
		sb.Protect(plugin.Dir, cfg.WhyNoWriting())
	}
	plugins, err := plugin.Open(sb, cfg)
	if err != nil {
		return fail(err)
	}
	if err := plugins.Disable(opts.Without...); err != nil {
		return fail(err)
	}

	plugins.Reload()
	seeded := workspacePlugins(plugins)
	res.Seeded = len(seeded)

	rec := &recorder{seeded: seeded, uses: task.Uses}
	if log, err := sessionlog.Create(res.Dir); err == nil {
		rec.log = log
		defer log.Close()
		log.Record("session", map[string]any{"model": cfg.Model.Name, "task": task.Name, "run": run, "plugin_mode": cfg.PluginMode, "seeded": len(seeded)})
	}

	ag := agent.New(opts.NewModel(), plugins, cfg.Limits, agent.Observer{})
	ag.SetWritePlugins(cfg.WritePlugins)
	ag.SetPluginMode(cfg.PluginMode)
	ag.SetRecorder(rec)
	ag.SetContextTokens(cfg.Model.ContextTokens)
	// Give each run the notes tools a real session has, with its own empty
	// notes file. The task tools are left out: a run has no server, and
	// nothing it queued would ever happen.
	ag.UseNotes(notes.Open(filepath.Join(res.Dir, "notes.md")))

	runCtx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	answer, err := ag.Send(runCtx, task.Prompt)

	rec.fill(&res)
	res.Answer = answer
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		res.Error = fmt.Sprintf("timed out after %s", opts.Timeout)
	case err != nil:
		res.Error = err.Error()
	default:
		res.Passed = task.Check(answer)
	}
	res.Seconds = time.Since(start).Seconds()
	return res
}

// -----------------------------------------------------------------------------
// Metrics from the session record
// -----------------------------------------------------------------------------

// recorder keeps the events of one run for counting, and passes them on to
// the session log on disk.
type recorder struct {
	log    *sessionlog.Log
	events []event
	seeded map[string]string // the plugins there were at the start, by name, with their files
	uses   []string          // the seeded plugins the task is about
}

type event struct {
	kind   string
	fields map[string]any
}

func (r *recorder) Record(kind string, fields map[string]any) {
	r.events = append(r.events, event{kind, fields})
	if r.log != nil {
		r.log.Record(kind, fields)
	}
}

var positionRE = regexp.MustCompile(`^line \d+, column \d+: `)

// fill counts what happened during the run.
func (r *recorder) fill(res *Result) {
	// The plugin file each pending tool call wrote, by call id.
	wrote := map[string]string{}
	// What each pending call was for, and what became of the seeded plugins.
	pending := map[string]llm.FunctionCall{}
	rewritten := map[string]bool{} // by file
	described, called, answered := map[string]bool{}, map[string]bool{}, map[string]bool{}

	for _, ev := range r.events {
		switch ev.kind {
		case "assistant":
			res.Steps++
			if tokens, _ := ev.fields["prompt_tokens"].(int); res.Steps == 1 {
				res.FirstPrompt = tokens
			}
			calls, _ := ev.fields["tool_calls"].([]llm.ToolCall)
			for _, call := range calls {
				res.ToolCalls++
				switch call.Function.Name {
				case agent.RunPluginTool:
					res.RunPluginCalls++
				case agent.DescribePluginTool:
					res.DescribeCalls++
				}
				call = unwrap(call)
				pending[call.ID] = call.Function
				if file := pluginWritten(call); file != "" {
					res.PluginWrites++
					wrote[call.ID] = file
				}
			}

		case "tool_result":
			failed, _ := ev.fields["failed"].(bool)
			if failed {
				res.ToolFailures++
			}
			id, _ := ev.fields["id"].(string)
			call := pending[id]
			if file, ok := r.seeded[call.Name]; ok && !rewritten[file] {
				res.SeededCalls++
				if failed {
					res.SeededFailures++
				} else {
					answered[call.Name] = true
				}
				if described[call.Name] && !called[call.Name] {
					res.DescribedFirst = true
				}
				called[call.Name] = true
			}
			if call.Name == agent.DescribePluginTool && !failed {
				var about struct {
					Name string `json:"name"`
				}
				_ = json.Unmarshal([]byte(call.Arguments), &about)
				described[strings.TrimSpace(about.Name)] = true
			}
			file, ok := wrote[id]
			if !ok {
				continue
			}
			if !failed {
				rewritten[file] = true
			}
			// A broken plugin stays in every later tool result until it is
			// fixed. Counting it only against the write that produced it
			// gives one failure per bad attempt.
			text, _ := ev.fields["result"].(string)
			failures, warnings := splitReport(text)
			if msg, found := entryFor(failures, file); found {
				res.LoadFailures++
				res.LoadErrors = append(res.LoadErrors, positionRE.ReplaceAllString(msg, ""))
			}
			if _, found := entryFor(warnings, file); found {
				res.Warnings++
			}
		}
	}

	res.UsedSeeded = len(answered) > 0
	for _, name := range r.uses {
		res.UsedSeeded = res.UsedSeeded && answered[name]
	}
}

// unwrap turns a call made through run_plugin into the call it stands for.
func unwrap(call llm.ToolCall) llm.ToolCall {
	if call.Function.Name == agent.RunPluginTool {
		if name, args, err := agent.UnwrapRunPlugin(call.Function.Arguments); err == nil {
			call.Function = llm.FunctionCall{Name: name, Arguments: args}
		}
	}
	return call
}

// pluginWritten returns the plugin file name if call is a write_file to the
// top level of the plugins folder, and "" otherwise.
func pluginWritten(call llm.ToolCall) string {
	if call.Function.Name != "write_file" {
		return ""
	}
	var args struct {
		Path string `json:"path"`
	}
	if json.Unmarshal([]byte(call.Function.Arguments), &args) != nil {
		return ""
	}
	path := strings.TrimLeft(filepath.ToSlash(filepath.Clean(args.Path)), "/")
	dir, file := filepath.Split(path)
	if filepath.Clean(dir) != plugin.Dir || !strings.HasSuffix(file, ".bas") {
		return ""
	}
	return file
}

// splitReport pulls the load-failure and warning sections out of a tool result.
func splitReport(text string) (failures, warnings string) {
	if i := strings.Index(text, agent.WarningHeader); i >= 0 {
		warnings = text[i+len(agent.WarningHeader):]
		text = text[:i]
	}
	if i := strings.Index(text, agent.NewToolHeader); i >= 0 {
		text = text[:i]
	}
	if i := strings.Index(text, agent.LoadFailureHeader); i >= 0 {
		failures = text[i+len(agent.LoadFailureHeader):]
	}
	return failures, warnings
}

// entryFor finds the first line of the report entry for a plugin file.
func entryFor(section, file string) (string, bool) {
	prefix := "- " + plugin.Dir + "/" + file + ": "
	for _, line := range strings.Split(section, "\n") {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			return rest, true
		}
	}
	return "", false
}

// Settings is what a batch was run with, so that it can be compared with
// another later, whatever has become of the config by then.
type Settings struct {
	Profile       string        `json:"profile,omitempty"`
	Model         config.Model  `json:"model"` // names the variable with the API key, not the key
	Limits        config.Limits `json:"limits"`
	PluginMode    string        `json:"plugin_mode"`
	WritePlugins  bool          `json:"write_plugins"`
	DisabledTools []string      `json:"disabled_tools"` // by the config or -without
	PluginsDir    string        `json:"seeded_from,omitempty"`
	Runs          int           `json:"runs"`
}

// SaveSettings writes what the runs are done with beside the run folders.
func SaveSettings(opts Options) error {
	cfg := opts.Config
	data, err := json.MarshalIndent(Settings{
		Profile: cfg.Profile, Model: cfg.Model, Limits: cfg.Limits, PluginMode: cfg.PluginMode, WritePlugins: cfg.WritePlugins,
		DisabledTools: append(append([]string{}, cfg.DisabledTools...), opts.Without...), PluginsDir: opts.PluginsDir, Runs: opts.Runs,
	}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(opts.OutDir, "settings.json"), data, 0o644)
}

// SaveResults writes the raw results as JSON beside the run folders.
func SaveResults(outDir string, results []Result) error {
	data, err := json.MarshalIndent(results, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(outDir, "results.json"), data, fs.FileMode(0o644))
}
