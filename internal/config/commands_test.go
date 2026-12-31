package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const twoCommands = `"commands": {"slow": {"description": "S.", "run": ["echo"], "timeout_seconds": 90}, "hi": {"description": "H.", "run": ["echo", "hi"]}}`

func TestCommandsAreThereOnlyOnceOpened(t *testing.T) {
	cfg, _, err := Load(write(t, `{`+twoCommands+`, "model": {"name": "m"}, "profile": "a", "profiles": {"a": {}, "b": {}}}`))
	if err != nil || len(cfg.CommandsGiven) != 2 || cfg.Commands != nil {
		t.Fatalf("%v, %+v", err, cfg.Commands)
	}
	if err := cfg.OpenCommands(); err != nil || len(cfg.Commands.List()) != 2 {
		t.Fatalf("%v, %+v", err, cfg.Commands)
	}
	if w := cfg.CommandWarnings(); len(w) != 1 || !strings.Contains(w[0], `"slow" may run for 1m30s`) {
		t.Errorf("warnings: %q", w)
	}
	other, err := cfg.UseProfile("b")
	if err != nil || other.Commands != cfg.Commands {
		t.Errorf("another profile should have the same ones: %v", err)
	}

	cfg, _, _ = Load(write(t, `{}`))
	if err := cfg.OpenCommands(); err != nil || len(cfg.Commands.List())+len(cfg.CommandWarnings()) != 0 {
		t.Errorf("none defined: %v", err)
	}
}

func TestCommandNamesOfTools(t *testing.T) {
	for _, name := range append(BuiltinTools(), append(HostTools(), "Run_Plugin")...) {
		cfg, _, err := Load(write(t, `{"commands": {"`+name+`": {"description": "x", "run": ["echo"]}}}`))
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.OpenCommands(); err == nil || !strings.Contains(err.Error(), "igor has a tool that is called that") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, _, err := Load(write(t, `{"disabled_tools": ["run_command"]}`)); err != nil {
		t.Errorf("run_command can be turned off: %v", err)
	}
}

func TestCommandsNeedAConfigOutsideTheWorkspace(t *testing.T) {
	dir := t.TempDir()
	workspace := filepath.Join(dir, "ws")
	os.Mkdir(workspace, 0o755)
	body := `{"home": "` + filepath.Join(dir, "home") + `", "workspace": "` + workspace + `", ` + twoCommands + `}`
	put := func(path string) string {
		os.WriteFile(path, []byte(body), 0o600)
		return path
	}
	link := filepath.Join(dir, "link.json")
	os.Symlink(put(filepath.Join(workspace, "igor.json")), link)
	// Whoever can change the link can change what it leads to.
	outward := filepath.Join(workspace, "outward.json")
	os.Symlink(put(filepath.Join(dir, "real.json")), outward)
	for _, path := range []string{filepath.Join(workspace, "igor.json"), link, outward} {
		if _, _, err := Load(path); err == nil || !strings.Contains(err.Error(), "commands cannot be defined in a config file inside the workspace") {
			t.Errorf("%s: %v", path, err)
		}
	}
	if _, _, err := Load(filepath.Join(dir, "real.json")); err != nil {
		t.Errorf("outside: %v", err)
	}
	body = strings.Replace(body, twoCommands, `"commands": {}`, 1)
	if _, _, err := Load(put(filepath.Join(workspace, "igor.json"))); err != nil {
		t.Errorf("with none defined: %v", err)
	}
}
