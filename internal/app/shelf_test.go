package app

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/shelf"
)

// seenModel keeps what it was sent.
type seenModel struct {
	replies []llm.Message
	prompts []string
	tools   []string
	results []string
}

func (m *seenModel) Chat(_ context.Context, messages []llm.Message, tools []llm.ToolDef) (llm.Message, error) {
	list, _ := json.Marshal(tools)
	m.prompts, m.tools = append(m.prompts, messages[0].Content), append(m.tools, string(list))
	if last := messages[len(messages)-1]; last.Role == llm.RoleTool {
		m.results = append(m.results, last.Content)
	}
	if len(m.replies) == 0 {
		return say("ok"), nil
	}
	reply := m.replies[0]
	m.replies = m.replies[1:]
	return reply, nil
}

const (
	chatLibrary  = "function chat_send(hook, text)\nreturn 1\nendfunction\n"
	chatDescribe = `{"name": "chat", "version": "1.0", "description": "Send to a chat.", "functions": [{"name": "chat_send", "description": "Send.", "params": [{"name": "hook", "secret": true, "description": "S"}, {"name": "text", "description": "T"}]}]}`
	chatPlugin   = "import \"chat\"\nfunction manifest()\nreturn {\"name\": \"chat_tell\", \"version\": \"1.0\", \"description\": \"Tell the chat.\", \"requires\": {\"chat\": \"1.0\"}}\nendfunction\nfunction run(args)\nreturn chat_send(\"token\", \"x\")\nendfunction\n"
)

// putShelf makes a repository and a source of it in the config.
func putShelf(t *testing.T, a *App) string {
	t.Helper()
	folder := t.TempDir()
	for name, text := range map[string]string{"libs/chat/chat.bas": chatLibrary, "libs/chat/chat.json": chatDescribe, "plugins/chat_tell/chat_tell.bas": chatPlugin} {
		os.MkdirAll(filepath.Dir(filepath.Join(folder, name)), 0o755)
		os.WriteFile(filepath.Join(folder, name), []byte(text), 0o644)
	}
	if _, _, err := shelf.WriteIndex(folder, false); err != nil {
		t.Fatal(err)
	}
	a.cfg.PluginSources = config.Sources{{Name: "friends", Address: folder}}
	a.cfg.OfficialSource = false
	return folder
}

func turn(t *testing.T, a *App, m *seenModel) {
	t.Helper()
	a.SetModel(m)
	s := newChat(t, a)
	if _, last := run(t, s, "go"); last.Kind != Answer {
		t.Fatalf("%+v", last)
	}
}

func TestNothingChangesForTheModelWithoutAUsableSource(t *testing.T) {
	a := newApp(t)
	before := &seenModel{}
	a.cfg.OfficialSource = false
	turn(t, a, before)
	if strings.Contains(before.prompts[0]+before.tools[0], "search_plugins") {
		t.Fatal("the tools are there with no source at all")
	}
	same := func(when string) {
		t.Helper()
		now := &seenModel{}
		turn(t, a, now)
		if now.prompts[0] != before.prompts[0] || now.tools[0] != before.tools[0] {
			t.Errorf("%s, the model is told something else", when)
		}
	}
	a.cfg.OfficialSource = true
	same("with the official source, which was never read")
	folder := putShelf(t, a)
	same("with a source that was never read")
	list := filepath.Join(folder, shelf.IndexFile)
	full, _ := os.ReadFile(list)
	os.WriteFile(list, []byte(`{"format": 1, "items": []}`), 0o644)
	a.Sources(context.Background())
	same("with an empty source")

	os.WriteFile(list, full, 0o644)
	a.Sources(context.Background())
	with := &seenModel{}
	turn(t, a, with)
	more := len(with.prompts[0]) - len(before.prompts[0]) + len(with.tools[0]) - len(before.tools[0])
	t.Logf("%d characters more: %d in the instructions, %d in the tools", more, len(with.prompts[0])-len(before.prompts[0]), len(with.tools[0])-len(before.tools[0]))
	if !strings.Contains(with.tools[0], "search_plugins") || !strings.Contains(with.tools[0], "install_plugin") || !strings.Contains(with.prompts[0], "# Plugins by others") || more > 1100 {
		t.Errorf("%d characters more:\n%s", more, with.prompts[0])
	}

	// A model that may not write plugins gets none in this way either.
	a.cfg.WritePlugins = false
	reader := &seenModel{}
	turn(t, a, reader)
	if strings.Contains(reader.prompts[0]+reader.tools[0], "search_plugins") {
		t.Error("offered to a model that may not write plugins")
	}
}

func TestTheModelProposesAnInstall(t *testing.T) {
	a := newApp(t)
	putShelf(t, a)
	a.Sources(context.Background())
	u := &user{}
	a.SetApprover(u)
	there := func() bool {
		_, err := os.Stat(filepath.Join(a.cfg.Workspace, "plugins", "chat_tell.bas"))
		return err == nil
	}
	propose := call("install_plugin", map[string]any{"name": "friends/chat_tell"})

	u.next(Refuse)
	m := &seenModel{replies: []llm.Message{call("search_plugins", map[string]any{"query": "chat"}), propose}}
	turn(t, a, m)
	if !strings.Contains(m.results[0], "friends/chat_tell 1.0 (plugin)") || !strings.Contains(m.results[1], "Do not propose it again") || there() {
		t.Errorf("%q", m.results)
	}
	u.next(Show, Approve)
	m = &seenModel{replies: []llm.Message{propose}}
	turn(t, a, m)
	if len(u.asked) != 2 || !strings.Contains(u.asked[0], "Uses the secret token: it is NOT") || !strings.Contains(u.asked[1], "    1  import \"chat\"") {
		t.Errorf("asked: %q", u.asked)
	}
	for _, want := range []string{"Installed the library chat 1.0", "These libraries are ready. A plugin must call their functions", "chat_tell (arguments: )"} {
		if !strings.Contains(m.results[0], want) {
			t.Errorf("%q is not in %s", want, m.results[0])
		}
	}
	if !there() {
		t.Error("it is not there")
	}

	// What it changes afterwards is told apart, and it cannot reach the record.
	m = &seenModel{replies: []llm.Message{
		call("write_file", map[string]any{"path": "plugins/chat_tell.bas", "content": chatPlugin + "' more\n"}),
		call("read_file", map[string]any{"path": "../sources/installed.json"}),
		call("write_file", map[string]any{"path": "../sources/installed.json", "content": "{}"}),
	}}
	turn(t, a, m)
	if list, err := a.Installed(); err != nil || !strings.Contains(list, "EDITED since it was installed: plugins/chat_tell.bas") {
		t.Errorf("%v\n%s", err, list)
	}
	if !strings.Contains(m.results[1], "error") || !strings.Contains(m.results[2], "error") {
		t.Errorf("%q", m.results[1:])
	}

	// With nobody to ask nothing is installed.
	os.RemoveAll(filepath.Join(a.cfg.Workspace, "plugins"))
	a.SetApprover(nil)
	m = &seenModel{replies: []llm.Message{propose}}
	turn(t, a, m)
	if !strings.Contains(m.results[0], "nobody to ask") || !strings.Contains(m.results[0], "igor -install friends/chat_tell") || there() {
		t.Errorf("%q", m.results)
	}
	if name := new(StepNames).Name("install_plugin", `{"name": "friends/chat_tell"}`); name != "Proposing to install friends/chat_tell" {
		t.Error(name)
	}
}

func TestAnUpdateHasToBeApprovedAgain(t *testing.T) {
	a, u, _ := keyApp(t)
	folder := putShelf(t, a)
	os.Remove(filepath.Join(a.cfg.Workspace, "plugins", "issues.bas"))
	ctx := context.Background()
	u.next(Approve)
	if _, err := a.Install(ctx, "chat_tell", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	use := func(answers ...Decision) {
		t.Helper()
		u.next(answers...)
		turn(t, a, &seenModel{replies: []llm.Message{call("run_plugin", map[string]any{"name": "chat_tell"})}})
		if len(u.asked) != len(answers) {
			t.Errorf("asked %d times, not %d: %q", len(u.asked), len(answers), u.asked)
		}
	}
	use(Approve)
	use()
	os.WriteFile(filepath.Join(folder, "plugins/chat_tell/chat_tell.bas"), []byte(strings.Replace(strings.Replace(chatPlugin, `"version": "1.0"`, `"version": "1.1"`, 1), `"x"`, `"y"`, 1)), 0o644)
	if _, _, err := shelf.WriteIndex(folder, false); err != nil {
		t.Fatal(err)
	}
	u.next(Approve)
	if _, err := a.Update(ctx, "chat_tell", InstallOptions{}); err != nil {
		t.Fatal(err)
	}
	use(Approve)
	if !strings.Contains(u.asked[0], "You approved another version of it") {
		t.Errorf("%q", u.asked)
	}
}

// The model can find and propose a reply plugin, but it never has it as a tool.
func TestTheModelProposesAReplyPlugin(t *testing.T) {
	for _, mode := range []string{config.PluginsFull, config.PluginsIndex} {
		a := newApp(t)
		a.cfg.PluginMode, a.cfg.Limits.MaxSteps = mode, 10
		folder := putShelf(t, a)
		code := strings.NewReplacer("chat_tell", "chat_reply", `\"requires\"`, `"requires"`, `"version"`, `"replier": true, "version"`).Replace(chatPlugin)
		os.MkdirAll(filepath.Join(folder, "plugins/chat_reply"), 0o755)
		os.WriteFile(filepath.Join(folder, "plugins/chat_reply/chat_reply.bas"), []byte(code), 0o644)
		if _, _, err := shelf.WriteIndex(folder, false); err != nil {
			t.Fatal(err)
		}
		a.Sources(context.Background())
		a.SetApprover(&user{yes: true})
		m := &seenModel{replies: []llm.Message{
			call("search_plugins", map[string]any{"query": "reply"}),
			call("install_plugin", map[string]any{"name": "friends/chat_reply"}),
			call("run_plugin", map[string]any{"name": "chat_reply", "args": map[string]any{"text": "x"}}),
			call("describe_plugin", map[string]any{"name": "chat_reply"}),
			call("schedule_plugin", map[string]any{"plugin": "chat_reply", "title": "T", "every": "1h"}),
		}}
		turn(t, a, m)
		for i, want := range []string{"friends/chat_reply 1.0 (reply plugin)", "These reply plugins loaded. You cannot call them", "Only igor-server calls it", "", "Only igor-server calls it"} {
			if !strings.Contains(m.results[i], want) {
				t.Errorf("%s, %d: %q is not in %s", mode, i, want, m.results[i])
			}
		}
		if mode == config.PluginsIndex && !strings.Contains(m.results[3], "Only igor-server calls it") {
			t.Errorf("described: %s", m.results[3])
		}
		m = &seenModel{}
		turn(t, a, m)
		if strings.Contains(m.tools[0]+m.prompts[0], "chat_reply") {
			t.Errorf("%s: the model is told of it", mode)
		}
		tools, err := a.Tools()
		if err != nil || len(tools.Repliers) != 1 || tools.Repliers[0].Name != "chat_reply" {
			t.Errorf("for the user: %+v, %v", tools, err)
		}
	}
}

func TestARoleWithAReplyPlugin(t *testing.T) {
	a := newApp(t)
	os.MkdirAll(filepath.Join(a.cfg.Workspace, "plugins"), 0o755)
	os.WriteFile(filepath.Join(a.cfg.Workspace, "plugins/r1.bas"), []byte("function manifest()\nreturn {\"name\": \"r1\", \"description\": \"D\", \"replier\": true}\nendfunction\nfunction run(args)\nendfunction\n"), 0o644)
	a.cfg.Roles = map[string]config.Role{"helper": {Description: "D", Plugins: []string{"r1"}}}
	if got := strings.Join(a.Warnings(), "\n"); !strings.Contains(got, "the role helper lists r1, which is a reply plugin") {
		t.Errorf("warned: %s", got)
	}
}
