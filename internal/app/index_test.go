package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/llm"
)

// listener answers "ok" and keeps the instructions and tools it was sent last.
type listener struct {
	prompt string
	tools  []string
}

func (m *listener) Chat(_ context.Context, messages []llm.Message, tools []llm.ToolDef) (llm.Message, error) {
	m.prompt, m.tools = messages[0].Content, nil
	for _, tool := range tools {
		m.tools = append(m.tools, tool.Function.Name)
	}
	return llm.Message{Role: llm.RoleAssistant, Content: "ok"}, nil
}

func TestChatsHonourPluginModeAndDisabledTools(t *testing.T) {
	home := t.TempDir()
	path := filepath.Join(home, "igor.json")
	os.WriteFile(path, []byte(`{"home": "home", "plugin_mode": "index", "disabled_tools": ["http_get"]}`), 0o600)
	a, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	model := &listener{}
	a.SetModel(model)
	plugins := filepath.Join(a.Config().Workspace, "plugins")
	os.MkdirAll(plugins, 0o755)
	add := func(name string) {
		text := `function manifest()
    return {"name": "` + name + `", "description": "Test.", "params": []}
endfunction
function run(args)
    return 1
endfunction
`
		if err := os.WriteFile(filepath.Join(plugins, name+".bas"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	turn := func(s *Session) {
		t.Helper()
		if _, err := s.Send(context.Background(), "hello", func(Event) {}); err != nil {
			t.Fatal(err)
		}
	}

	add("first")
	one := newChat(t, a)
	turn(one)
	offered := strings.Join(model.tools, ",")
	if !strings.Contains(offered, "describe_plugin") || strings.Contains(offered, "first") || strings.Contains(offered, "http_get") {
		t.Errorf("tools: %s", offered)
	}
	if !strings.HasSuffix(model.prompt, "- first(): \"Test.\"") {
		t.Errorf("the index should end the instructions: ...%s", model.prompt[len(model.prompt)-200:])
	}

	// Away to another chat, where the plugins change, and back.
	two := newChat(t, a)
	one.Close()
	turn(two)
	add("second")
	os.Remove(filepath.Join(plugins, "first.bas"))
	back, err := a.OpenChat(one.ID())
	if err != nil {
		t.Fatal(err)
	}
	defer back.Close()
	turn(back)
	if !strings.Contains(model.prompt, "- second()") || strings.Contains(model.prompt, "- first()") {
		t.Error("a chat that is opened again should list the plugins there are now")
	}

	tools, err := a.Tools()
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == "http_get" {
			t.Error("a disabled tool is listed")
		}
	}
}
