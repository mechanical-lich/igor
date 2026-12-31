package main

import (
	"os"
	"strings"
	"testing"
)

func (c *command) atTerminal(input string, args ...string) (stdout, stderr string, code int) {
	c.t.Setenv("IGOR_TEST_TERMINAL", "1")
	defer os.Unsetenv("IGOR_TEST_TERMINAL")
	return c.run(input, args...)
}

func TestInstallingFromTheCommandLine(t *testing.T) {
	c := newCommand(t)
	expect := func(what, got string, wants ...string) {
		t.Helper()
		for _, want := range wants {
			if !strings.Contains(got, want) {
				t.Errorf("%s: %q is not in:\n%s", what, want, got)
			}
		}
	}
	config, _ := os.ReadFile(c.path("igor.json"))
	c.write("igor.json", strings.Replace(string(config), "{", `{"official_source": false, `, 1))
	config, _ = os.ReadFile(c.path("igor.json"))

	c.write("shelf/plugins/greet/greet.bas", greetPlugin)
	_, stderr, code := c.run("", "-index", "shelf", "-check")
	if code != 1 {
		t.Error("a list that is not there was accepted")
	}
	expect("-check", stderr, "there is no shelf/index.json")
	stdout, _, code := c.run("", "-index", "shelf")
	if code != 0 || stdout != "Wrote shelf/index.json with 1 item.\n" {
		t.Errorf("exit %d, %q", code, stdout)
	}
	if stdout, _, code = c.run("", "-index", "-check", "shelf"); code != 0 || !strings.Contains(stdout, "fits the 1 item") {
		t.Errorf("exit %d, %q", code, stdout)
	}

	stdout, stderr, code = c.run("", "-add-source", "friends", "./shelf")
	if code != 0 {
		t.Fatal(stderr)
	}
	expect("-add-source", stdout, "Added the source friends", "third-party", `greet (no version) (plugin): "Greet."`)
	if _, stderr, code = c.run("", "-add-source", "friends", "shelf"); code != 1 || !strings.Contains(stderr, "is not an address") {
		t.Errorf("exit %d, %q", code, stderr)
	}

	// What is piped in is not a person.
	if _, stderr, code = c.run("yes\n", "-install", "greet"); code != 1 || !strings.Contains(stderr, "no terminal to ask on") {
		t.Errorf("exit %d, %q", code, stderr)
	}
	stdout, stderr, code = c.atTerminal("show\nyes\n", "-install", "greet")
	if code != 0 || !strings.Contains(stdout, "Installed the plugin greet (no version).") {
		t.Errorf("exit %d, %q", code, stdout)
	}
	expect("-install", stderr, "Install greet (no version):", "Type yes to go ahead, show to read", "greet has no README", "    1  function manifest()")
	stdout, _, _ = c.run("", "-installed")
	expect("-installed", stdout, "greet (no version), a plugin\n    from friends, ")

	c.write("shelf/plugins/greet/greet.bas", strings.Replace(greetPlugin, `"hello"`, `"good day"`, 1))
	c.run("", "-index", "shelf")
	stdout, _, _ = c.run("", "-update")
	expect("-update", stdout, "greet: (no version), changed at its source")
	stdout, stderr, _ = c.run("", "-update", "greet", "-yes")
	expect("-update greet", stdout, `  -     return "hello"`, `  +     return "good day"`, "Updated to the plugin greet")
	if stdout, stderr, code = c.atTerminal("no\n", "-uninstall", "greet"); code != 1 || !strings.Contains(stderr, "did not agree") {
		t.Errorf("exit %d, %q", code, stderr)
	}
	stdout, _, _ = c.atTerminal("yes\n", "-uninstall", "greet")
	expect("-uninstall", stdout, "Removed the plugin greet.")
	if _, err := os.Stat(c.path("home/workspace/plugins/greet.bas")); err == nil {
		t.Error("it is still there")
	}

	if _, stderr, code = c.run("", "-remove-source", "friends"); code != 0 {
		t.Error(stderr)
	}
	stdout, _, _ = c.run("", "-sources")
	expect("-sources", stdout, "There are no sources")

	for _, e := range []struct {
		args []string
		want string
	}{
		{[]string{"-yes"}, "-yes with -install"},
		{[]string{"-install", "a", "-update"}, "one at a time"},
		{[]string{"-install", "./shelf", "greet", "more"}, "a word too many: more"},
		{[]string{"-add-source", "x"}, "needs a name and an address"},
		{[]string{"-remove-source", "official"}, "built in"},
	} {
		if _, stderr, code := c.run("", e.args...); code != 1 || !strings.Contains(stderr, e.want) {
			t.Errorf("%v: exit %d, %q", e.args, code, stderr)
		}
	}
}
