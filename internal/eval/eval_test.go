package eval

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/commands"
	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
)

// scripted replays a fixed list of replies.
type scripted struct{ replies []llm.Message }

func (m *scripted) Chat(ctx context.Context, _ []llm.Message, _ []llm.ToolDef) (llm.Message, error) {
	if len(m.replies) == 0 {
		return llm.Message{}, errors.New("out of replies")
	}
	reply := m.replies[0]
	m.replies = m.replies[1:]
	reply.Role = llm.RoleAssistant
	return reply, nil
}

func call(id, name string, args map[string]any) llm.Message {
	raw, _ := json.Marshal(args)
	return llm.Message{ToolCalls: []llm.ToolCall{{ID: id, Type: "function",
		Function: llm.FunctionCall{Name: name, Arguments: string(raw)}}}}
}

const goodPlugin = `function manifest()
    return {"name": "count_rows", "description": "Count data rows.", "params": []}
endfunction

function run(args)
    let n = 0
    for each line in split(trim(file_read("data/rows.csv")), "\n")
        n += 1
    next
    return n - 1
endfunction
`

func write(content string) llm.Message {
	return call("w", "write_file", map[string]any{"path": "plugins/count_rows.bas", "content": content})
}

func TestTaskCheck(t *testing.T) {
	task := Task{Name: "t", Prompt: "p", Expect: []string{`\b50\b`, `\bus\b`}}
	if !task.Check("There are **50** users in the US.") {
		t.Error("expected a match")
	}
	for _, wrong := range []string{"500 users in the US", "50 users in Germany", ""} {
		if task.Check(wrong) {
			t.Errorf("%q should not match", wrong)
		}
	}
}

func TestRunCountsStruggleAndChecksAnswers(t *testing.T) {
	fixtures := t.TempDir()
	os.MkdirAll(filepath.Join(fixtures, "data"), 0o755)
	os.WriteFile(filepath.Join(fixtures, "data", "rows.csv"), []byte("id\n1\n2\n3\n"), 0o644)

	broken := strings.Replace(goodPlugin, "return n - 1", "if n == \n return n - 1", 1)
	shadowing := strings.Replace(goodPlugin, "n += 1", "let n = n + 1", 1)

	// One script per run, in the order Run executes them.
	scripts := [][]llm.Message{
		// Run 1: clean. One plugin write, right answer.
		{write(goodPlugin), call("c", "count_rows", nil), {Content: "There are 3 rows."}},
		// Run 2: a load failure, an unrelated failing call while the plugin is
		// still broken, a write that draws a warning, then a fix.
		{
			write(broken),
			call("r", "read_file", map[string]any{"path": "nope.txt"}),
			write(shadowing),
			write(goodPlugin),
			call("c", "count_rows", nil),
			{Content: "3"},
		},
		// Run 3: confident and wrong.
		{{Content: "There are 30 rows."}},
		// Run 4: never answers.
		{call("a", "list_files", nil), call("b", "list_files", nil), call("c", "list_files", nil),
			call("d", "list_files", nil), call("e", "list_files", nil), call("f", "list_files", nil)},
	}
	next := 0

	cfg := config.Default()
	cfg.Limits.MaxSteps = 6
	out := t.TempDir()
	var progress []string
	results, err := Run(context.Background(),
		[]Task{{Name: "rows", Prompt: "How many rows?", Expect: []string{`\b3\b`}}},
		Options{
			Config: cfg, FixturesDir: fixtures, OutDir: out, Runs: 4, Timeout: time.Minute,
			NewModel: func() llm.Client { next++; return &scripted{replies: scripts[next-1]} },
			Progress: func(r Result) { progress = append(progress, r.Task) },
		})
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 4 || len(progress) != 4 {
		t.Fatalf("got %d results and %d progress calls, want 4", len(results), len(progress))
	}

	clean, struggle, wrong, stuck := results[0], results[1], results[2], results[3]

	if !clean.Passed || clean.Steps != 3 || clean.PluginWrites != 1 || clean.LoadFailures != 0 || clean.Warnings != 0 {
		t.Errorf("clean run: %+v", clean)
	}
	if !struggle.Passed || struggle.PluginWrites != 3 || struggle.LoadFailures != 1 || struggle.Warnings != 1 || struggle.ToolFailures != 1 {
		t.Errorf("struggling run: %+v", struggle)
	}
	if len(struggle.LoadErrors) != 1 || strings.HasPrefix(struggle.LoadErrors[0], "line ") {
		t.Errorf("load errors should be kept without their position: %q", struggle.LoadErrors)
	}
	if wrong.Passed || wrong.Error != "" {
		t.Errorf("wrong run: %+v", wrong)
	}
	if stuck.Passed || !strings.Contains(stuck.Error, "steps") {
		t.Errorf("stuck run: %+v", stuck)
	}

	// Each run has its own workspace with the fixtures and whatever was written.
	for _, r := range results {
		if r.Seconds <= 0 {
			t.Errorf("run %d has no duration recorded", r.Run)
		}
		if _, err := os.Stat(filepath.Join(r.Dir, "workspace", "data", "rows.csv")); err != nil {
			t.Errorf("run %d is missing its fixtures: %v", r.Run, err)
		}
		logs, _ := filepath.Glob(filepath.Join(r.Dir, "session-*.jsonl"))
		if len(logs) != 1 {
			t.Errorf("run %d has %d session logs, want 1", r.Run, len(logs))
		}
	}
	if _, err := os.Stat(filepath.Join(wrong.Dir, "workspace", "plugins")); err == nil {
		t.Error("a plugin from an earlier run leaked into a later workspace")
	}

	report := Report(results)
	for _, want := range []string{"rows", "2/4", "1/4", "Plugin load errors", "wrong answer: There are 30 rows.", "no answer: stopped after"} {
		if !strings.Contains(report, want) {
			t.Errorf("report does not contain %q:\n%s", want, report)
		}
	}
	if err := SaveResults(out, results); err != nil {
		t.Fatal(err)
	}
}

func TestLoadTasksRejectsBadFiles(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]string{
		"missing expect": `[{"name": "a", "prompt": "p"}]`,
		"duplicate":      `[{"name": "a", "prompt": "p", "expect": ["x"]}, {"name": "a", "prompt": "p", "expect": ["x"]}]`,
		"bad pattern":    `[{"name": "a", "prompt": "p", "expect": ["("]}]`,
	}
	for label, body := range cases {
		path := filepath.Join(dir, "tasks.json")
		os.WriteFile(path, []byte(body), 0o644)
		if _, err := LoadTasks(path); err == nil {
			t.Errorf("%s: expected an error", label)
		}
	}
}

func TestShippedTasksLoad(t *testing.T) {
	tasks, err := LoadTasks(filepath.Join("..", "..", "eval", "tasks.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(tasks) < 5 {
		t.Errorf("only %d tasks loaded", len(tasks))
	}
	if _, err := os.Stat(filepath.Join("..", "..", "eval", "fixtures", "data", "users.csv")); err != nil {
		t.Errorf("fixture data is missing: %v", err)
	}
}

// watcher answers at once and keeps what it was sent.
type watcher struct {
	prompt string
	tools  []string
}

func (m *watcher) Chat(ctx context.Context, messages []llm.Message, tools []llm.ToolDef) (llm.Message, error) {
	m.prompt = messages[0].Content
	for _, tool := range tools {
		m.tools = append(m.tools, tool.Function.Name)
	}
	return llm.Message{Role: llm.RoleAssistant, Content: "ok"}, nil
}

func TestWithoutHidesAToolAndItsInstructions(t *testing.T) {
	for _, without := range [][]string{nil, {"query_csv"}} {
		model := &watcher{}
		_, err := Run(context.Background(), []Task{{Name: "t", Prompt: "p"}}, Options{
			Config: config.Default(), OutDir: t.TempDir(), Runs: 1, Timeout: time.Minute, Without: without,
			NewModel: func() llm.Client { return model },
		})
		if err != nil {
			t.Fatal(err)
		}
		hidden := without != nil
		if strings.Contains(model.prompt, "query_csv") == hidden || slices.Contains(model.tools, "query_csv") == hidden {
			t.Errorf("without %v: tools %v, prompt %q", without, model.tools, model.prompt)
		}
	}
}

// Commands would change what is measured, and reach outside the run's folder.
func TestCommandsAreLeftOut(t *testing.T) {
	cfg := config.Default()
	cfg.CommandsGiven = commands.Definitions{"disk": {Description: "D.", Run: []string{"echo"}}}
	if err := cfg.OpenCommands(); err != nil || len(cfg.Commands.List()) != 1 {
		t.Fatal(err)
	}
	model := &watcher{}
	if _, err := Run(context.Background(), []Task{{Name: "t", Prompt: "p"}}, Options{
		Config: cfg, OutDir: t.TempDir(), Runs: 1, Timeout: time.Minute, NewModel: func() llm.Client { return model },
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(model.prompt, "Commands") || slices.Contains(model.tools, "run_command") {
		t.Errorf("tools %v, prompt %q", model.tools, model.prompt)
	}
}

func TestSettingsAreSavedWithTheResults(t *testing.T) {
	t.Setenv("SECRET_KEY", "hunter2")
	cfg := config.Default()
	draft := 1
	cfg.Profile, cfg.WritePlugins = "muse", false
	cfg.Model.Name, cfg.Model.DraftNumPredict, cfg.Model.APIKeyEnv = "muse-1.5", &draft, "SECRET_KEY"
	cfg.DisabledTools = []string{"http_get"}
	dir := t.TempDir()
	if err := SaveSettings(Options{Config: cfg, OutDir: dir, Runs: 5, Without: []string{"query_csv"}}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "settings.json"))
	var got Settings
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Profile != "muse" || got.Model.Name != "muse-1.5" || *got.Model.DraftNumPredict != 1 || got.WritePlugins || got.Runs != 5 || len(got.DisabledTools) != 2 {
		t.Errorf("saved %s", raw)
	}
	if strings.Contains(string(raw), "hunter2") {
		t.Error("the key itself was saved")
	}
	if got := Report([]Result{{Task: "a", Profile: "muse", Model: "muse-1.5"}}); !strings.HasPrefix(got, "Profile: muse (muse-1.5).\n") {
		t.Errorf("report:\n%s", got)
	}
}
