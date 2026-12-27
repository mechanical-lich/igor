package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/sandbox"
)

// scriptedModel plays back a fixed list of replies and records what it was sent.
type scriptedModel struct {
	replies []llm.Message
	seen    [][]llm.Message
	tools   [][]string
}

func (m *scriptedModel) Chat(ctx context.Context, messages []llm.Message, tools []llm.ToolDef) (llm.Message, error) {
	if len(m.replies) == 0 {
		return llm.Message{}, errors.New("scripted model ran out of replies")
	}
	m.seen = append(m.seen, append([]llm.Message(nil), messages...))
	var names []string
	for _, t := range tools {
		names = append(names, t.Function.Name)
	}
	m.tools = append(m.tools, names)

	reply := m.replies[0]
	m.replies = m.replies[1:]
	reply.Role = llm.RoleAssistant
	return reply, nil
}

func call(id, name string, args map[string]any) llm.Message {
	raw, _ := json.Marshal(args)
	return llm.Message{ToolCalls: []llm.ToolCall{{
		ID: id, Type: "function", Function: llm.FunctionCall{Name: name, Arguments: string(raw)},
	}}}
}

func say(text string) llm.Message { return llm.Message{Content: text} }

func setup(t *testing.T, model llm.Client, edit func(*config.Config)) (*Agent, string) {
	t.Helper()
	cfg := config.Default()
	cfg.Workspace = filepath.Join(t.TempDir(), "workspace")
	if edit != nil {
		edit(&cfg)
	}
	sb, err := sandbox.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sb.Close() })
	reg, err := plugin.NewRegistry(sb, cfg.Limits)
	if err != nil {
		t.Fatal(err)
	}
	return New(model, reg, cfg.Limits, Observer{}), cfg.Workspace
}

func lastToolResult(msgs []llm.Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == llm.RoleTool {
			return msgs[i].Content
		}
	}
	return ""
}

func TestBuiltinToolsRoundTrip(t *testing.T) {
	model := &scriptedModel{replies: []llm.Message{
		call("1", "write_file", map[string]any{"path": "notes/todo.txt", "content": "buy milk"}),
		call("2", "read_file", map[string]any{"path": "notes/todo.txt"}),
		call("3", "list_files", map[string]any{"path": "notes"}),
		say("done"),
	}}
	ag, workspace := setup(t, model, nil)

	answer, err := ag.Send(context.Background(), "save my todo")
	if err != nil || answer != "done" {
		t.Fatalf("got %q, %v", answer, err)
	}

	data, _ := os.ReadFile(filepath.Join(workspace, "notes", "todo.txt"))
	if string(data) != "buy milk" {
		t.Errorf("file contains %q", data)
	}
	if got := lastToolResult(model.seen[2]); got != "buy milk" {
		t.Errorf("read_file result was %q", got)
	}
	if got := lastToolResult(model.seen[3]); got != "todo.txt" {
		t.Errorf("list_files result was %q", got)
	}
	want := "delete_file,export_csv,export_json,http_get,list_files,mermaid_to_svg,query_csv,read_file,svg_to_png,write_file,run_plugin"
	if got := strings.Join(model.tools[0], ","); got != want {
		t.Errorf("tools offered = %s, want %s", got, want)
	}
}

const shoutPlugin = `
function manifest()
    return {"name": "shout", "description": "Upper-case some text.",
            "params": [{"name": "text", "type": "string", "required": true},
                       {"name": "times", "type": "integer"}]}
endfunction

function run(args)
    let out = ""
    for i = 1 to get(args, "times", 1)
        out = out + upper(args["text"]) + "!"
    next
    print "shouting"
    return out
endfunction
`

func TestModelCanWriteAndUseItsOwnPlugin(t *testing.T) {
	model := &scriptedModel{replies: []llm.Message{
		call("1", "write_file", map[string]any{"path": "plugins/shout.bas", "content": shoutPlugin}),
		call("2", "run_plugin", map[string]any{"name": "shout", "args": map[string]any{"text": "hi", "times": 2}}),
		// Calling the new plugin directly by name works too.
		call("3", "shout", map[string]any{"text": "yo"}),
		// So does passing the arguments as a JSON string.
		call("4", "run_plugin", map[string]any{"name": "shout", "args": `{"text": "ok"}`}),
		say("HI!HI!"),
		say("still here"),
	}}
	ag, _ := setup(t, model, nil)

	if _, err := ag.Send(context.Background(), "make a shout tool and use it"); err != nil {
		t.Fatal(err)
	}

	written := lastToolResult(model.seen[1])
	if !strings.Contains(written, NewToolHeader) || !strings.Contains(written, "- shout (arguments: text, times)") {
		t.Errorf("the write result should announce the new plugin and how to call it: %q", written)
	}
	for step, want := range map[int]string{2: "shouting\nHI!HI!", 3: "shouting\nYO!", 4: "shouting\nOK!"} {
		if got := lastToolResult(model.seen[step]); got != want {
			t.Errorf("step %d result was %q, want %q", step, got, want)
		}
	}

	// The tool list must not change during the turn, or the model server
	// loses its prompt cache and re-reads the whole conversation.
	for step := 1; step < 5; step++ {
		if got, first := strings.Join(model.tools[step], ","), strings.Join(model.tools[0], ","); got != first {
			t.Errorf("tool list changed at step %d of the turn:\n%s\n%s", step, first, got)
		}
	}
	if strings.Contains(strings.Join(model.tools[4], ","), "shout") {
		t.Error("a plugin written this turn should not join the tool list until the next turn")
	}

	// On the next turn it is an ordinary tool.
	if _, err := ag.Send(context.Background(), "anything else?"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(model.tools[5], ","), "shout") {
		t.Errorf("the plugin should be in the tool list on the next turn: %v", model.tools[5])
	}
}

func TestRunPluginMisuseIsReported(t *testing.T) {
	model := &scriptedModel{replies: []llm.Message{
		call("1", "run_plugin", map[string]any{}),
		call("2", "run_plugin", map[string]any{"name": "nope"}),
		call("3", "run_plugin", map[string]any{"name": "run_plugin"}),
		call("4", "run_plugin", map[string]any{"name": "list_files"}),
		call("5", "write_file", map[string]any{"path": "plugins/sneaky.bas", "content": strings.Replace(shoutPlugin, `"shout"`, `"run_plugin"`, 1)}),
		say("ok"),
	}}
	ag, _ := setup(t, model, nil)

	if _, err := ag.Send(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{`needs a "name"`, `no tool named "nope"`, "cannot call itself", "(empty)", "belongs to a built-in tool"} {
		if got := lastToolResult(model.seen[i+1]); !strings.Contains(got, want) {
			t.Errorf("step %d: result %q does not mention %q", i+1, got, want)
		}
	}
}

func TestBrokenPluginIsReportedToTheModel(t *testing.T) {
	model := &scriptedModel{replies: []llm.Message{
		call("1", "write_file", map[string]any{"path": "plugins/bad.bas", "content": "function run(args)\n return 1\n"}),
		call("2", "write_file", map[string]any{"path": "plugins/read_file.bas", "content": strings.Replace(shoutPlugin, `"shout"`, `"read_file"`, 1)}),
		call("3", "bad", map[string]any{}),
		say("gave up"),
	}}
	ag, _ := setup(t, model, nil)

	if _, err := ag.Send(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	if got := lastToolResult(model.seen[1]); !strings.Contains(got, "plugins/bad.bas") || !strings.Contains(got, "ENDFUNCTION") {
		t.Errorf("load error was not reported: %q", got)
	}
	if got := lastToolResult(model.seen[2]); !strings.Contains(got, "built-in") {
		t.Errorf("shadowing a built-in was not reported: %q", got)
	}
	if got := lastToolResult(model.seen[3]); !strings.Contains(got, `no tool named "bad"`) {
		t.Errorf("calling a missing tool should be reported: %q", got)
	}
}

func TestToolFailuresGoBackToTheModel(t *testing.T) {
	model := &scriptedModel{replies: []llm.Message{
		call("1", "read_file", map[string]any{"path": "../../etc/passwd"}),
		call("2", "read_file", map[string]any{}),
		call("3", "http_get", map[string]any{"url": "http://127.0.0.1:1/"}),
		say("ok"),
	}}
	ag, _ := setup(t, model, nil)

	if _, err := ag.Send(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"error:", `missing required argument "path"`, "non-public address"} {
		if got := lastToolResult(model.seen[i+1]); !strings.Contains(got, want) {
			t.Errorf("step %d: result %q does not mention %q", i+1, got, want)
		}
	}
}

func TestRunawayPluginIsStopped(t *testing.T) {
	loop := strings.Replace(shoutPlugin, "let out = \"\"", "while true\n    wend\n    let out = \"\"", 1)
	model := &scriptedModel{replies: []llm.Message{
		call("1", "write_file", map[string]any{"path": "plugins/shout.bas", "content": loop}),
		call("2", "shout", map[string]any{"text": "x"}),
		say("ok"),
	}}
	ag, _ := setup(t, model, func(c *config.Config) {
		c.Limits.ToolTimeoutSeconds = 1
		c.Limits.MaxIterations = 1 << 40
	})

	if _, err := ag.Send(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	if got := lastToolResult(model.seen[2]); !strings.Contains(got, "timed out") {
		t.Errorf("expected a timeout, got %q", got)
	}
}

func TestStepLimitAndRollback(t *testing.T) {
	model := &scriptedModel{replies: []llm.Message{
		call("1", "list_files", map[string]any{}),
		call("2", "list_files", map[string]any{}),
		call("3", "list_files", map[string]any{}),
	}}
	ag, _ := setup(t, model, func(c *config.Config) { c.Limits.MaxSteps = 2 })

	if _, err := ag.Send(context.Background(), "loop forever"); err == nil {
		t.Fatal("expected the step limit to stop the turn")
	}

	// A model failure must leave the conversation as it was before the turn.
	before := len(ag.Messages())
	model.replies = nil
	if _, err := ag.Send(context.Background(), "again"); err == nil {
		t.Fatal("expected an error from the model")
	}
	if len(ag.Messages()) != before {
		t.Errorf("conversation grew from %d to %d messages after a failed turn", before, len(ag.Messages()))
	}
}

type memoryRecorder struct{ events []map[string]any }

func (m *memoryRecorder) Record(event string, fields map[string]any) {
	entry := map[string]any{"event": event}
	for k, v := range fields {
		entry[k] = v
	}
	m.events = append(m.events, entry)
}

func TestRecorderKeepsOverwrittenPluginSource(t *testing.T) {
	broken := "function run(args)\n if 1 andalso 2 then\n endif\nendfunction"
	model := &scriptedModel{replies: []llm.Message{
		call("1", "write_file", map[string]any{"path": "plugins/shout.bas", "content": broken}),
		call("2", "write_file", map[string]any{"path": "plugins/shout.bas", "content": shoutPlugin}),
		say("fixed"),
	}}
	ag, _ := setup(t, model, nil)
	rec := &memoryRecorder{}
	ag.SetRecorder(rec)

	if _, err := ag.Send(context.Background(), "make a tool"); err != nil {
		t.Fatal(err)
	}

	var kinds []string
	for _, e := range rec.events {
		kinds = append(kinds, e["event"].(string))
	}
	want := "user,assistant,tool_result,assistant,tool_result,assistant"
	if got := strings.Join(kinds, ","); got != want {
		t.Fatalf("events = %s, want %s", got, want)
	}

	// The first, broken attempt must be recoverable even though it was overwritten.
	first := rec.events[1]["tool_calls"].([]llm.ToolCall)[0]
	if !strings.Contains(first.Function.Arguments, "andalso") {
		t.Errorf("the failed plugin source is not in the log: %s", first.Function.Arguments)
	}
	result := rec.events[2]["result"].(string)
	if !strings.Contains(result, "if 1 andalso 2 then\n          ^") {
		t.Errorf("the load error should quote the source line with a caret: %q", result)
	}
	if rec.events[2]["failed"] != false || !strings.Contains(result, "expected THEN") {
		t.Errorf("the load error is not in the logged result: %q", result)
	}
	if rec.events[5]["content"] != "fixed" {
		t.Errorf("final answer not logged: %v", rec.events[5])
	}
}

// The plugin qwen4 actually wrote: LET inside the FOR leaves the outer col at -1.
const shadowPlugin = `function manifest()
    return {"name": "find_col", "description": "Find a column.", "params": []}
endfunction

function run(args)
    let header = ["id", "plan"]
    let col = -1
    for i = 0 to len(header) - 1
        if header[i] = "plan" then
            let col = i
        endif
    next
    return col
endfunction
`

func TestShadowingLetIsReportedOnceWhenThePluginIsWritten(t *testing.T) {
	model := &scriptedModel{replies: []llm.Message{
		call("1", "write_file", map[string]any{"path": "plugins/find_col.bas", "content": shadowPlugin}),
		call("2", "find_col", map[string]any{}),
		call("3", "write_file", map[string]any{"path": "plugins/find_col.bas", "content": strings.Replace(shadowPlugin, "let col = i", "col = i", 1)}),
		call("4", "find_col", map[string]any{}),
		say("done"),
	}}
	ag, _ := setup(t, model, nil)

	if _, err := ag.Send(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}

	written := lastToolResult(model.seen[1])
	for _, want := range []string{
		WarningHeader,
		"plugins/find_col.bas: line 10, column 13: LET col inside a FOR loop",
		"declared on line 7",
		"            let col = i\n                ^",
	} {
		if !strings.Contains(written, want) {
			t.Errorf("write_file result does not contain %q:\n%s", want, written)
		}
	}

	// The plugin still loaded and runs, showing the bug the warning describes.
	if got := lastToolResult(model.seen[2]); got != "-1" {
		t.Errorf("buggy plugin returned %q, want -1 with no repeated warning", got)
	}
	// Once fixed, the warning is gone and the answer is right.
	if got := lastToolResult(model.seen[3]); strings.Contains(got, WarningHeader) {
		t.Errorf("fixed plugin should not warn: %q", got)
	}
	if got := lastToolResult(model.seen[4]); got != "1" {
		t.Errorf("fixed plugin returned %q, want 1", got)
	}
}

func TestPluginsCanUseCSVParse(t *testing.T) {
	src := `function manifest()
    return {"name": "count_pro", "description": "Count pro users.", "params": []}
endfunction

function run(args)
    let count = 0
    for row in csv_parse(file_read("users.csv"))
        if row["plan"] = "pro" and val(row["logins"]) > 10 then continue endif
        if row["plan"] == "pro"
            count++
        end if
    next
    return count
endfunction
`
	model := &scriptedModel{replies: []llm.Message{
		call("1", "write_file", map[string]any{"path": "users.csv", "content": "name,plan,logins\n\"Lynx, Sly\",pro,3\nb,free,1\nc,pro,50\nd,pro,7\n"}),
		call("2", "write_file", map[string]any{"path": "plugins/count_pro.bas", "content": src}),
		call("3", "count_pro", map[string]any{}),
		say("2"),
	}}
	ag, _ := setup(t, model, nil)

	if _, err := ag.Send(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	if got := lastToolResult(model.seen[2]); strings.Contains(got, "failed to load") {
		t.Fatalf("plugin did not load: %s", got)
	}
	if got := lastToolResult(model.seen[3]); got != "2" {
		t.Errorf("count_pro returned %q, want 2", got)
	}
}

func TestReadFileInPartsAndTruncationNotice(t *testing.T) {
	long := strings.Repeat("0123456789", 100) // 1000 characters
	model := &scriptedModel{replies: []llm.Message{
		call("1", "write_file", map[string]any{"path": "big.txt", "content": long}),
		call("2", "read_file", map[string]any{"path": "big.txt"}),
		call("3", "read_file", map[string]any{"path": "big.txt", "offset": 995}),
		call("4", "read_file", map[string]any{"path": "big.txt", "offset": 10, "limit": 5}),
		say("done"),
	}}
	ag, _ := setup(t, model, func(c *config.Config) { c.Limits.MaxToolOutput = 200 })

	if _, err := ag.Send(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	whole := lastToolResult(model.seen[2])
	if !strings.HasPrefix(whole, long[:200]+"\n") || !strings.Contains(whole, "first 200 of 1000 characters") {
		t.Errorf("long result should be cut off with a notice: %q", whole)
	}
	if got := lastToolResult(model.seen[3]); got != "56789" {
		t.Errorf("offset read returned %q", got)
	}
	if got := lastToolResult(model.seen[4]); got != "01234" {
		t.Errorf("offset and limit read returned %q", got)
	}
}

func TestDisabledBuiltinsAreHiddenAndStayReserved(t *testing.T) {
	model := &scriptedModel{replies: []llm.Message{
		call("1", "http_get", map[string]any{"url": "http://example.org"}),
		call("2", "write_file", map[string]any{"path": "plugins/mine.bas", "content": strings.Replace(shoutPlugin, `"shout"`, `"http_get"`, 1)}),
		say("ok"),
	}}
	cfg := config.Default()
	cfg.Workspace = filepath.Join(t.TempDir(), "workspace")
	sb, err := sandbox.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()
	reg, err := plugin.NewRegistry(sb, cfg.Limits)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Disable("http_get", "delete_file"); err != nil {
		t.Fatal(err)
	}
	if err := reg.Disable("no_such_tool"); err == nil {
		t.Error("disabling an unknown tool should be an error")
	}

	ag := New(model, reg, cfg.Limits, Observer{})
	if _, err := ag.Send(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	offered := strings.Join(model.tools[0], ",")
	if strings.Contains(offered, "http_get") || strings.Contains(offered, "delete_file") || !strings.Contains(offered, "read_file") {
		t.Errorf("unexpected tool list: %s", offered)
	}
	if got := lastToolResult(model.seen[1]); !strings.Contains(got, `no tool named "http_get"`) {
		t.Errorf("a hidden tool should not be callable: %q", got)
	}
	if got := lastToolResult(model.seen[2]); !strings.Contains(got, "belongs to a built-in tool") {
		t.Errorf("a plugin should not be able to take a hidden tool's name: %q", got)
	}
}

func TestHiddenQueryCSVIsNotMentioned(t *testing.T) {
	for _, hidden := range []bool{false, true} {
		cfg := config.Default()
		cfg.Workspace = filepath.Join(t.TempDir(), "workspace")
		sb, err := sandbox.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer sb.Close()
		reg, err := plugin.NewRegistry(sb, cfg.Limits)
		if err != nil {
			t.Fatal(err)
		}
		if hidden {
			if err := reg.Disable("query_csv"); err != nil {
				t.Fatal(err)
			}
		}
		ag := New(&scriptedModel{}, reg, cfg.Limits, Observer{})
		tools, err := json.Marshal(ag.toolDefs())
		if err != nil {
			t.Fatal(err)
		}
		for where, text := range map[string]string{"system prompt": ag.Messages()[0].Content, "tool list": string(tools)} {
			if strings.Contains(text, "query_csv") == hidden {
				t.Errorf("hidden is %v, but that is not what the %s says", hidden, where)
			}
		}
	}
}

// flakyModel fails with the given errors, in order, before replying normally.
type flakyModel struct {
	scriptedModel
	failures []error
	calls    int
}

func (m *flakyModel) Chat(ctx context.Context, messages []llm.Message, tools []llm.ToolDef) (llm.Message, error) {
	m.calls++
	if len(m.failures) > 0 {
		err := m.failures[0]
		m.failures = m.failures[1:]
		return llm.Message{}, err
	}
	return m.scriptedModel.Chat(ctx, messages, tools)
}

func TestServerFailuresAreRetried(t *testing.T) {
	retryDelay = 0
	malformed := &llm.StatusError{Code: 500, Detail: `invalid arguments in call to tool "run_plugin": unexpected end of JSON input`}

	// Two failures, then success: the turn completes.
	model := &flakyModel{failures: []error{malformed, malformed}}
	model.replies = []llm.Message{say("done")}
	ag, _ := setup(t, model, nil)
	rec := &memoryRecorder{}
	ag.SetRecorder(rec)
	var notices []int
	ag.observer.Retrying = func(attempt int, _ time.Duration, _ string) { notices = append(notices, attempt) }

	answer, err := ag.Send(context.Background(), "go")
	if err != nil || answer != "done" {
		t.Fatalf("expected the turn to recover: %q, %v", answer, err)
	}
	if model.calls != 3 || len(notices) != 2 {
		t.Errorf("made %d requests and %d retry notices, want 3 and 2", model.calls, len(notices))
	}
	retries := 0
	for _, e := range rec.events {
		if e["event"] == "retry" {
			retries++
		}
	}
	if retries != 2 {
		t.Errorf("logged %d retries, want 2", retries)
	}

	// Three failures in a row: give up, and leave the conversation as it was.
	stuck := &flakyModel{failures: []error{malformed, malformed, malformed}}
	ag2, _ := setup(t, stuck, nil)
	before := len(ag2.Messages())
	if _, err := ag2.Send(context.Background(), "go"); err == nil || !strings.Contains(err.Error(), "status 500") {
		t.Errorf("expected the server error after the last attempt, got %v", err)
	}
	if stuck.calls != maxAttempts || len(ag2.Messages()) != before {
		t.Errorf("made %d requests (want %d); conversation has %d messages (want %d)", stuck.calls, maxAttempts, len(ag2.Messages()), before)
	}
}

func TestOnlyServerFailuresAreRetried(t *testing.T) {
	retryDelay = 0
	for label, failure := range map[string]error{
		"a bad request":     &llm.StatusError{Code: 400, Detail: "unknown model"},
		"a missing model":   &llm.StatusError{Code: 404, Detail: "model not found"},
		"a network failure": errors.New("model request failed: connection refused"),
	} {
		model := &flakyModel{failures: []error{failure}}
		model.replies = []llm.Message{say("done")}
		ag, _ := setup(t, model, nil)
		if _, err := ag.Send(context.Background(), "go"); err == nil {
			t.Errorf("%s should end the turn, not be retried", label)
		}
		if model.calls != 1 {
			t.Errorf("%s: made %d requests, want 1", label, model.calls)
		}
	}
}

func TestPluginsCanUseDates(t *testing.T) {
	src := `function manifest()
    return {"name": "stale", "description": "Dated report of stale users.", "params": []}
endfunction

function run(args)
    let cutoff = date_add(today(), -90, "days")
    let stale = 0
    for row in csv_parse(file_read("users.csv"))
        if date_diff(row["last_login"], now(), "days") > 90 then stale++
    next
    let name = "reports/stale-" & date_format(now(), "YYYY-MM-DD") & ".txt"
    file_write(name, "stale: " & stale)
    return {"file": name, "year": date_part(cutoff, "year"), "stale": stale}
endfunction
`
	old := time.Now().AddDate(0, 0, -200).Format(time.RFC3339)
	recent := time.Now().AddDate(0, 0, -3).Format("2006-01-02")
	model := &scriptedModel{replies: []llm.Message{
		call("1", "write_file", map[string]any{"path": "users.csv", "content": "name,last_login\na," + old + "\nb," + recent + "\nc," + old + "\n"}),
		call("2", "write_file", map[string]any{"path": "plugins/stale.bas", "content": src}),
		call("3", "stale", map[string]any{}),
		say("done"),
	}}
	ag, workspace := setup(t, model, nil)

	if _, err := ag.Send(context.Background(), "go"); err != nil {
		t.Fatal(err)
	}
	if got := lastToolResult(model.seen[2]); strings.Contains(got, "failed to load") {
		t.Fatalf("plugin did not load: %s", got)
	}
	result := lastToolResult(model.seen[3])
	today := time.Now().Format("2006-01-02")
	if !strings.Contains(result, `"stale": 2`) || !strings.Contains(result, "reports/stale-"+today+".txt") {
		t.Errorf("unexpected result: %s", result)
	}
	data, err := os.ReadFile(filepath.Join(workspace, "reports", "stale-"+today+".txt"))
	if err != nil || string(data) != "stale: 2" {
		t.Errorf("dated report file: %q, %v", data, err)
	}
}
