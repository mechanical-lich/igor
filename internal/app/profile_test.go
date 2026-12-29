package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAProfileThatMayNotWritePlugins(t *testing.T) {
	path := filepath.Join(t.TempDir(), "igor.json")
	os.WriteFile(path, []byte(`{"home": "home", "profile": "coder", "model": {"name": "m"},
		"profiles": {"coder": {}, "writer": {"write_plugins": false}}}`), 0o600)
	for profile, may := range map[string]bool{"": true, "writer": false} {
		a, err := OpenProfile(path, profile)
		if err != nil {
			t.Fatal(err)
		}
		writePlugin(t, a, greet)
		a.SetModel(&scriptedModel{steps: []any{
			call("write_file", map[string]any{"path": "plugins/new.bas", "content": greet}),
			call("write_file", map[string]any{"path": "story.txt", "content": "Once"}),
			call("greet", nil),
			say("done"),
		}})
		s := newChat(t, a)
		events, _ := run(t, s, "go")
		_, err = os.Stat(filepath.Join(a.cfg.Workspace, "plugins", "new.bas"))
		if (err == nil) != may {
			t.Errorf("profile %q: wrote a plugin %v, want %v: %q", profile, err == nil, may, events)
		}
		if raw, _ := os.ReadFile(filepath.Join(a.cfg.Workspace, "story.txt")); string(raw) != "Once" {
			t.Errorf("profile %q: other files should be writable: %q", profile, events)
		}
		if all := strings.Join(events, "\n"); !strings.Contains(all, "hello") {
			t.Errorf("profile %q: plugins should still run: %s", profile, all)
		}
		os.Remove(filepath.Join(a.cfg.Workspace, "plugins", "new.bas"))
	}
}

// Putting an approved version back is the user's doing, whatever the model of
// the chat they are asked in may do.
func TestRestoringWithAModelThatMayNotWritePlugins(t *testing.T) {
	c := newChanged(t)
	script := c.get("plugins/greet.bas")
	c.put("plugins/greet.bas", greet+"' new\n")
	c.cfg.WritePlugins = false
	c.SetModel(&scriptedModel{steps: []any{call("resume_schedule", map[string]any{"id": c.id}), say("ok")}})
	c.u.answers = []Decision{Restore, Approve}
	run(t, newChat(t, c.App), "resume it")
	if c.get("plugins/greet.bas") != script || c.sched().Paused {
		t.Errorf("not restored: %+v", c.sched())
	}
}
