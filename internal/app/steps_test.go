package app

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/agent"
	"github.com/mechanical-lich/igor/internal/llm"
)

func TestStepNames(t *testing.T) {
	for _, c := range []struct{ tool, args, want string }{
		{"write_file", `{"path":"plugins/haiku_writer.bas","content":"x"}`, "Writing plugin haiku_writer"},
		{"write_file", `{"content":"{\"path\": \"no\"}","path":"plugins/haiku_writer.bas"}`, "Writing plugin haiku_writer"},
		{"write_file", `{"path":"/plugins//haiku_writer.bas"}`, "Writing plugin haiku_writer"},
		{"write_file", `{"path":"./plugins/lib/words.bas"}`, "Writing shared code words"},
		{"write_file", `{"path":"notes/a.txt"}`, "Writing file notes/a.txt"},
		{"write_file", `{"path":"plugins/readme.txt"}`, "Writing file plugins/readme.txt"},
		{"write_file", `{"path":"plugins/old/x.bas"}`, "Writing file plugins/old/x.bas"},
		{"write_file", `{"path":"two\nlines.txt"}`, "Writing file two lines.txt"},
		{"write_file", `{"content":"x"}`, "write_file"},
		{"write_file", `{"path":7}`, "write_file"},
		{"write_file", `{"path":"plugins/x.b`, "write_file"},
		{"run_plugin", `{"name":"haiku_writer","args":{"n":1}}`, "Running haiku_writer"},
		{"run_plugin", `{"args":"{}","name":"haiku_writer"}`, "Running haiku_writer"},
		{"run_plugin", `{"name":"write_file","args":{"path":"plugins/a.bas"}}`, "Writing plugin a"},
		{"run_plugin", `{}`, "run_plugin"},
		{"describe_plugin", `{"name":"haiku_writer"}`, "Looking up plugin haiku_writer"},
		{"haiku_writer", ``, "Running haiku_writer"},
		{"haiku_writer", `nonsense`, "haiku_writer"},
		{"schedule_plugin", `{"plugin":"haiku_writer","every":"12h"}`, "Scheduling haiku_writer"},
		{"schedule_prompt", `{"prompt":"Write a haiku","title":"Haiku","every":"15m"}`, "Scheduling prompt Haiku"},
		{"read_file", `{"path":"a.txt"}`, "Reading a.txt"},
		{"query_csv", `{"path":"a.csv"}`, "Querying a.csv"},
		{"list_files", `{}`, "Listing files"},
		{"list_files", `{"path":"notes"}`, "Listing files in notes"},
		{"delete_file", `{"path":"plugins/a.bas"}`, "Deleting plugin a"},
		{"http_get", `{"url":"https://example.com/"}`, "Fetching https://example.com/"},
	} {
		var names StepNames
		if got := names.Name(c.tool, c.args); got != c.want {
			t.Errorf("%s %s is %q, want %q", c.tool, c.args, got, c.want)
		}
	}
}

// A tool without words of its own is called "Running" and its name, which is
// right for a plugin but not for one of igor's.
func TestEveryTaskToolHasWords(t *testing.T) {
	for _, tool := range agent.TaskToolNames() {
		var names StepNames
		args := `{"plugin":"x","title":"x","id":"x"}`
		if got := names.Name(tool, args); got == tool || strings.HasPrefix(got, "Running ") {
			t.Errorf("%s is only %q", tool, got)
		}
	}
}

func TestStepNamesFromPartOfACall(t *testing.T) {
	for args, want := range map[string]string{
		``:                            "write_file",
		`{"pa`:                        "write_file",
		`{"path":"plugins/ha`:         "write_file",
		`{"path":"plugins/haiku.bas"`: "Writing plugin haiku",
		`{"path":"plugins/haiku.bas","content":"function`:     "Writing plugin haiku",
		`{"content":"let x = \"path\"`:                        "write_file",
		`{"content":"let x = 1","path":"plugins/haiku.bas"}`:  "Writing plugin haiku",
		`{"content":["a",{"path":"b"}],"path":"notes/a.txt",`: "Writing file notes/a.txt",
	} {
		var names StepNames
		if got := names.Preparing("write_file", args); got != want {
			t.Errorf("%s is %q, want %q", args, got, want)
		}
	}
	var names StepNames
	if got := names.Preparing("run_plugin", `{"name":"haiku","args":{"n`); got != "Running haiku" {
		t.Errorf("run_plugin is %q", got)
	}
}

const failingPlugin = `function manifest()
    return {"name": "haiku", "description": "Write a haiku.", "params": []}
endfunction
function run(args)
    return args["missing"]
endfunction
`

// write is a write_file call with the arguments in the order given.
func write(first, second string) llm.Message {
	return llm.Message{ToolCalls: []llm.ToolCall{{ID: "1", Function: llm.FunctionCall{Name: "write_file", Arguments: "{" + first + "," + second + "}"}}}}
}

func quoted(s string) string { raw, _ := json.Marshal(s); return string(raw) }

// labels takes a turn and returns the names of its steps.
func labels(t *testing.T, s *Session, text string) []string {
	t.Helper()
	turn, err := s.Start(text)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for e, ok := turn.Next(); ok; e, ok = turn.Next() {
		switch e.Kind {
		case ToolCall:
			out = append(out, e.Label)
		case TurnFailed:
			t.Fatal(e.Err)
		}
	}
	return out
}

// The whole story of a plugin, with real results: what was wrong with it is
// known only from those.
func TestStepNamesFollowAChat(t *testing.T) {
	path := `"path":"plugins/haiku_writer.bas"`
	good := `"content":` + quoted(strings.Replace(failingPlugin, `args["missing"]`, `"snow"`, 1))
	bad := `"content":` + quoted(failingPlugin)
	unreadable := `"content":"function run("`
	run := call("run_plugin", map[string]any{"name": "haiku", "args": map[string]any{}})
	a := newApp(t,
		write(path, unreadable), write(bad, path), run, say("it is broken"),
		write(good, path), run, write(good, path), say("done"),
		write(path, bad), run, write(good, path), say("done"),
		run, write(good, path), say("done"))
	s := newChat(t, a)
	defer func() { s.Close() }()
	var got []string
	for _, message := range []string{"one", "two", "three", "four"} {
		if message == "four" { // which is after leaving the chat and coming back
			s.Close()
			var err error
			if s, err = a.OpenChat(s.ID()); err != nil {
				t.Fatal(err)
			}
		}
		got = append(got, labels(t, s, message)...)
	}
	want := []string{
		"Writing plugin haiku_writer", "Fixing plugin haiku_writer", "Running haiku",
		"Changing plugin haiku_writer", "Running haiku", "Changing plugin haiku_writer",
		"Changing plugin haiku_writer", "Running haiku", "Fixing plugin haiku_writer",
		"Running haiku", "Changing plugin haiku_writer",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	var names StepNames
	if replayed := names.Replay(s.Saved().Messages); !reflect.DeepEqual(replayed, want) {
		t.Errorf("read back: %q", replayed)
	}
}

func TestReplayNamesCallsThatNeverFinished(t *testing.T) {
	var names StepNames
	got := names.Replay([]llm.Message{
		{Role: llm.RoleSystem}, {Role: llm.RoleUser, Content: "go"},
		{Role: llm.RoleAssistant, ToolCalls: []llm.ToolCall{
			{ID: "1", Function: llm.FunctionCall{Name: "write_file", Arguments: `{"path":"plugins/a.bas"}`}},
			{ID: "2", Function: llm.FunctionCall{Name: "a"}},
			{ID: "3", Function: llm.FunctionCall{Name: "write_file", Arguments: `{"path":"plugins/a.bas"}`}},
			{ID: "4", Function: llm.FunctionCall{Name: "read_file", Arguments: `{"path":"b"}`}},
		}},
		{Role: llm.RoleTool, ToolCallID: "1", Content: "wrote it"},
		{Role: llm.RoleTool, ToolCallID: "2", Content: "half\nerror: division by zero"},
		{Role: llm.RoleTool, ToolCallID: "3", Content: "wrote it\n\n" + agent.LoadFailureHeader + "\n- plugins/a.bas: oops"},
	})
	if want := []string{"Writing plugin a", "Running a", "Fixing plugin a", "Reading b"}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q", got)
	}
}
