package config

import (
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func loadRoles(t *testing.T, dir, roles string) (Config, error) {
	t.Helper()
	path := filepath.Join(dir, "igor.json")
	text := `{"home": "home", "profile": "one", "profiles": {"one": {"model": {"name": "m"}}, "prose": {"model": {"name": "n"}, "write_plugins": false}}, "roles": ` + roles + `}`
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, _, err := Load(path)
	return cfg, err
}

func put(t *testing.T, path, text string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o700)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestTheExampleHasTheBuiltinRole(t *testing.T) {
	cfg, _, err := Load("../../igor.example.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := cfg.FindRole("")
	if err != nil || len(cfg.Roles) != 1 || !reflect.DeepEqual(r, BuiltinRole()) {
		t.Errorf("the example has %+v, and igor %+v", r, BuiltinRole())
	}
	if cfg.ReplacesDefault() {
		t.Error("a copy of the example counts as a role of the user's")
	}
}

func TestMistakesInRoles(t *testing.T) {
	for role, want := range map[string]string{
		`{}`: "needs a description",
		`{"description": "D", "tools": ["read_fil"]}`:                                        "not one of igor's own tools",
		`{"description": "D", "tools": ["lookup_user"]}`:                                     "Plugins of the workspace go under plugins",
		`{"description": "D", "tools": ["run_plugin"]}`:                                      "it comes with plugins",
		`{"description": "D", "tools": ["previous_runs"]}`:                                   "any role",
		`{"description": "D", "tools": ["*", "read_file"]}`:                                  "has to be alone",
		`{"description": "D", "plugins": ["read_file"]}`:                                     "go under tools",
		`{"description": "D", "plugins": ["no such"]}`:                                       "cannot be the name of a plugin",
		`{"description": "D", "write_plugins": true, "plugins": ["*"]}`:                      "needs write_file and read_file",
		`{"description": "D", "write_plugins": true, "tools": ["*"], "plugins": ["a"]}`:      "needs \"plugins\"",
		`{"description": "D", "tools": ["search_plugins"]}`:                                  "both or neither",
		`{"description": "D", "tools": ["search_plugins", "install_plugin"]}`:                "needs write_plugins",
		`{"description": "D", "profile": "other"}`:                                           "no profile \"other\"",
		`{"description": "D", "instructions": "a", "instructions_file": "a.md"}`:             "not both",
		`{"description": "D", "instructions": "` + strings.Repeat("x", maxRoleText+1) + `"}`: "at most",
		`{"description": "D", "tool": []}`:                                                   "unknown field",
	} {
		_, err := loadRoles(t, t.TempDir(), `{"support": `+role+`}`)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%.100s: %v, want %q", role, err, want)
		}
	}
	if _, err := loadRoles(t, t.TempDir(), `{"a b": {"description": "D"}}`); err == nil || !strings.Contains(err.Error(), "a name may only") {
		t.Error(err)
	}
}

func TestLeftOutMeansNone(t *testing.T) {
	cfg, err := loadRoles(t, t.TempDir(), `{"bare": {"description": "D"}, "empty": {"description": "D", "tools": [], "plugins": []}}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"bare", "empty"} {
		r, err := cfg.FindRole(name)
		if err != nil {
			t.Fatal(err)
		}
		for _, tool := range append(RoleTools(), "run_plugin", "describe_plugin", "describe_library") {
			if r.Has(tool) {
				t.Errorf("%s has %s", name, tool)
			}
		}
		if r.HasPlugin("x") || r.WritePlugins || r.Whole() {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

func TestInstructionsFromAFile(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	put(t, filepath.Join(home, "roles", "story.md"), "\r\nWrite.\r\nWell.\r\n")
	put(t, filepath.Join(home, "workspace", "mine.md"), "x")
	put(t, filepath.Join(home, "secrets.json"), "{}")
	put(t, filepath.Join(home, "notes.md"), "- a")
	put(t, filepath.Join(home, "logs", "plugins", "a.log"), "x")
	put(t, filepath.Join(home, "chats", "a.json"), "x")
	put(t, filepath.Join(home, "tasks", "a.json"), "x")
	put(t, filepath.Join(home, "sources", "a.json"), "x")
	put(t, filepath.Join(dir, "outside.md"), "x")
	put(t, filepath.Join(home, "empty.md"), " \n")
	put(t, filepath.Join(home, "binary.md"), "a\xff\xfe")
	put(t, filepath.Join(home, "most.md"), strings.Repeat("x", maxRoleText))
	put(t, filepath.Join(home, "long.md"), strings.Repeat("x", maxRoleText+1))
	for link, to := range map[string]string{"out.md": "../outside.md", "in.md": "workspace/mine.md", "key.md": "secrets.json"} {
		if err := os.Symlink(to, filepath.Join(home, link)); err != nil {
			t.Skip(err)
		}
	}
	if err := os.Link(filepath.Join(home, "secrets.json"), filepath.Join(home, "hard.md")); err != nil {
		t.Skip(err)
	}
	role := func(file string) (Role, error) {
		cfg, err := loadRoles(t, dir, fmt.Sprintf(`{"writer": {"description": "D", "instructions_file": %q}}`, file))
		if err != nil {
			return Role{}, err
		}
		return cfg.FindRole("writer")
	}
	if r, err := role("roles/story.md"); err != nil || r.Text() != "Write.\nWell." {
		t.Errorf("%q, %v", r.Text(), err)
	}
	if r, err := role("most.md"); err != nil || len(r.Text()) != maxRoleText {
		t.Error(err)
	}
	for file, want := range map[string]string{
		"missing.md": "does not exist", "roles": "not an ordinary file", "empty.md": "is empty", "binary.md": "not plain text", "long.md": "at most",
		"../outside.md": "as seen from there", filepath.Join(home, "roles", "story.md"): "as seen from there",
		"out.md": "leads out of", "workspace/mine.md": "is in the workspace", "in.md": "is in the workspace",
		"secrets.json": "for something else", "key.md": "for something else", "hard.md": "for something else", "notes.md": "for something else",
		"logs/plugins/a.log": "for something else", "chats/a.json": "for something else", "tasks/a.json": "for something else", "sources/a.json": "for something else",
	} {
		if _, err := role(file); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", file, err, want)
		}
	}
}

func TestRolesNeedAConfigOutsideTheWorkspace(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "work", "igor.json")
	put(t, path, `{"home": "../home", "workspace": ".", "roles": {"a": {"description": "D"}}}`)
	if _, _, err := Load(path); err == nil || !strings.Contains(err.Error(), "roles cannot be defined") {
		t.Error(err)
	}
}

func TestARoleAndAProfileTogether(t *testing.T) {
	cfg, err := loadRoles(t, t.TempDir(), `{"reader": {"description": "D", "tools": ["read_file"]}}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		role, profile string
		write         bool
		why           string
	}{
		{"igor", "one", true, ""}, {"igor", "prose", false, "with this model"},
		{"reader", "one", false, "in this role"}, {"reader", "prose", false, "in this role"},
	} {
		// In whatever order they are applied, and again.
		first, _ := cfg.UseProfile(c.profile)
		a, errA := first.UseRole(c.role)
		second, _ := cfg.UseRole(c.role)
		b, errB := second.UseProfile(c.profile)
		for _, got := range []Config{a, b} {
			if errA != nil || errB != nil || got.WritePlugins != c.write || got.Role != c.role || got.Profile != c.profile || !c.write && got.WhyNoWriting() != c.why {
				t.Errorf("%+v: %v %s %s %v %v", c, got.WritePlugins, got.Role, got.Profile, errA, errB)
			}
			if back, err := got.UseRole("igor"); err != nil || back.WritePlugins != (c.profile == "one") {
				t.Errorf("%+v: back in the default role it is %v, %v", c, back.WritePlugins, err)
			}
		}
	}
	if _, err := cfg.UseRole("nobody"); err == nil || !strings.Contains(err.Error(), "there are: igor, reader") {
		t.Error(err)
	}
}

func TestWhatCoversWhat(t *testing.T) {
	whole := BuiltinRole()
	reader := Role{Tools: []string{"read_file"}}
	files := Role{Tools: []string{"write_file", "read_file"}, Plugins: []string{"a"}}
	for _, c := range []struct {
		a, b Role
		want bool
	}{{whole, files, true}, {files, whole, false}, {files, reader, true}, {reader, files, false}, {reader, reader, true},
		{Role{Tools: []string{"*"}, Plugins: []string{"*"}}, whole, false}} {
		if got := c.a.Covers(&c.b); got != c.want {
			t.Errorf("%+v covers %+v: %v", c.a, c.b, got)
		}
	}
}
