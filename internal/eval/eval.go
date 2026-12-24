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
	// ignoring case. Use \b around numbers so 50 does not match 500.
	Expect []string `json:"expect"`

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

// Check reports whether an answer satisfies every expect pattern.
func (t *Task) Check(answer string) bool {
	if len(t.patterns) != len(t.Expect) {
		if err := t.compile(); err != nil {
			return false
		}
	}
	for _, re := range t.patterns {
		if !re.MatchString(answer) {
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

	Seconds float64 `json:"seconds"`
	Dir     string  `json:"dir"` // holds this run's session log and workspace
}

// Options configure a batch of runs.
type Options struct {
	Config      config.Config // model and limits; Workspace and LogDir are replaced per run
	FixturesDir string        // copied into every workspace; may be empty
	OutDir      string        // receives one folder per run
	Runs        int           // repeats of each task
	Timeout     time.Duration // limit for one run
	// Without lists built-in tools to hide for these runs, to measure what
	// their presence in the tool list costs.
	Without []string
	// NewModel returns the client for a run. A fresh client per run keeps
	// runs independent.
	NewModel func() llm.Client
	// Progress, if set, is called after each run.
	Progress func(Result)
}

// Run executes every task Runs times, one after another, and returns the
// results so far if ctx is cancelled.
func Run(ctx context.Context, tasks []Task, opts Options) ([]Result, error) {
	if opts.Runs < 1 {
		return nil, errors.New("runs must be at least 1")
	}
	if err := os.MkdirAll(opts.OutDir, 0o755); err != nil {
		return nil, err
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

func runOne(ctx context.Context, task *Task, run int, opts Options) Result {
	res := Result{Task: task.Name, Run: run}
	res.Dir = filepath.Join(opts.OutDir, fmt.Sprintf("%s-%d", task.Name, run))
	start := time.Now()

	fail := func(err error) Result {
		res.Error = err.Error()
		res.Seconds = time.Since(start).Seconds()
		return res
	}

	cfg := opts.Config
	cfg.Workspace = filepath.Join(res.Dir, "workspace")
	if err := os.MkdirAll(cfg.Workspace, 0o755); err != nil {
		return fail(err)
	}
	if opts.FixturesDir != "" {
		if err := os.CopyFS(cfg.Workspace, os.DirFS(opts.FixturesDir)); err != nil {
			return fail(fmt.Errorf("copy fixtures: %w", err))
		}
	}

	sb, err := sandbox.New(cfg)
	if err != nil {
		return fail(err)
	}
	defer sb.Close()
	plugins, err := plugin.NewRegistry(sb, cfg.Limits)
	if err != nil {
		return fail(err)
	}
	if err := plugins.Disable(opts.Without...); err != nil {
		return fail(err)
	}

	rec := &recorder{}
	if log, err := sessionlog.Create(res.Dir); err == nil {
		rec.log = log
		defer log.Close()
		log.Record("session", map[string]any{"model": cfg.Model.Name, "task": task.Name, "run": run})
	}

	ag := agent.New(opts.NewModel(), plugins, cfg.Limits, agent.Observer{})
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

	for _, ev := range r.events {
		switch ev.kind {
		case "assistant":
			res.Steps++
			calls, _ := ev.fields["tool_calls"].([]llm.ToolCall)
			for _, call := range calls {
				res.ToolCalls++
				if file := pluginWritten(call); file != "" {
					res.PluginWrites++
					wrote[call.ID] = file
				}
			}

		case "tool_result":
			if failed, _ := ev.fields["failed"].(bool); failed {
				res.ToolFailures++
			}
			id, _ := ev.fields["id"].(string)
			file, ok := wrote[id]
			if !ok {
				continue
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

// SaveResults writes the raw results as JSON beside the run folders.
func SaveResults(outDir string, results []Result) error {
	data, err := json.MarshalIndent(results, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(outDir, "results.json"), data, fs.FileMode(0o644))
}
