//go:build unix

package main

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// define adds commands to the config of the test.
func (c *command) define(commands string) {
	c.write("igor.json", `{"home": "home", "model": {"base_url": "http://127.0.0.1:1", "name": "test"}, "commands": `+commands+`}`)
}

func TestListingCommands(t *testing.T) {
	c := newCommand(t)
	if stdout, _, code := c.run("", "-commands"); code != 0 || stdout != "There are no commands in the config.\n" {
		t.Errorf("none: exit %d, %q", code, stdout)
	}
	c.define(`{
		"restart": {"description": "Restarts it.", "run": ["echo", "a b"], "confirm": true},
		"log": {"description": "The log.", "run": ["echo", "{unit}", "{grep}"], "timeout_seconds": 5, "env": ["HOME"], "params": {
			"unit": {"description": "Which", "choices": ["a", "b"], "default": "a"}, "grep": {"description": "What", "pattern": ".*"}}}}`)
	stdout, stderr, code := c.run("", "-commands")
	want := `log
    description: The log.
    run: echo {unit} {grep}
    parameter unit: Which (one of "a", "b"; default "a")
    parameter grep: What (text that matches the regular expression .* as a whole)
    timeout_seconds: 5
    max_output_bytes: 100000
    env: HOME
    program: `
	if code != 0 || stderr != "" || !strings.HasPrefix(stdout, want) {
		t.Errorf("exit %d, %q\n%s", code, stderr, stdout)
	}
	for _, want := range []string{"/echo\n\nrestart\n", "    run: echo 'a b'\n", "    confirm: asks you each time\n", "\nwarning: the command \"log\": the pattern of the parameter \"grep\" lets through"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("it lacks %q:\n%s", want, stdout)
		}
	}

	c.define(`{"log": {"description": "x", "run": ["echo", "{p}"]}}`)
	if stdout, stderr, code := c.run("", "-commands"); code != 1 || stdout != "" || !strings.Contains(stderr, `igor: the command "log" has {p} in "run", but no parameter`) {
		t.Errorf("a mistake: exit %d, %q, %q", code, stdout, stderr)
	}
}

func TestConfirmingInTheLineByLineChat(t *testing.T) {
	c := newCommand(t)
	c.script(toolCall("run_command", `{"name": "back"}`), text("one"), toolCall("run_command", `{"name": "back"}`), text("two"))
	var config map[string]any
	saved, err := os.ReadFile(c.path("igor.json"))
	if err != nil {
		t.Fatal(err)
	}
	json.Unmarshal(saved, &config)
	config["commands"] = map[string]any{"back": map[string]any{"description": "B.", "run": []string{"echo", "it is back"}, "confirm": true}}
	raw, _ := json.Marshal(config)
	c.write("igor.json", string(raw))
	stdout, stderr, _ := c.run("go\nno\nagain\nyes\n")
	if stdout != "one\ntwo\n" {
		t.Errorf("stdout %q", stdout)
	}
	for _, want := range []string{"-> Running command back", "echo 'it is back'", "Type yes to run it this once, anything else to refuse: ", "<- FAILED error: the command back was not run", "<- it is back"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("it lacks %q:\n%s", want, stderr)
		}
	}
	c.script(toolCall("run_command", `{"name": "back"}`), text("three"))
	if _, stderr, _ := c.run("", "-p", "go"); !strings.Contains(stderr, "nobody here to ask") {
		t.Errorf("with -p:\n%s", stderr)
	}
}
