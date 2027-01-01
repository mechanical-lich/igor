package main

import (
	"strings"
	"testing"
)

// roles puts some in the config of the test.
func (c *command) roles(roles string) {
	c.write("igor.json", `{"home": "home", "model": {"base_url": "`+c.address+`", "name": "test"}, "roles": `+roles+`}`)
}

const twoRoles = `{"storyteller": {"description": "Writes stories.", "instructions_file": "roles/story.md", "tools": ["read_file"]},
	"support": {"description": "Looks up users.", "plugins": ["greet"]}}`

func TestListingAndShowingRoles(t *testing.T) {
	c := newCommand(t)
	stdout, stderr, code := c.run("", "-roles")
	if code != 0 || stderr != "" || !strings.HasPrefix(stdout, "igor (built-in): ") || strings.Count(stdout, "can use:") != 1 {
		t.Errorf("none: exit %d, %q\n%s", code, stderr, stdout)
	}
	c.write("home/roles/story.md", "You write stories.\n")
	c.roles(twoRoles)
	stdout, stderr, code = c.run("", "-roles")
	for _, want := range []string{
		"igor (built-in): ", "    can use: all of igor's own tools; every plugin; it can write plugins\n",
		"storyteller: Writes stories.\n    can use: read_file; no plugins; it cannot write plugins\n    instructions: 18 characters, from roles/story.md\n",
		"support: Looks up users.\n    can use: none of igor's own tools; the plugin greet; it cannot write plugins\n",
		"warning: the role support lists the plugin greet, but there is no such plugin in the workspace\n",
	} {
		if code != 0 || stderr != "" || !strings.Contains(stdout, want) {
			t.Errorf("exit %d, %q, lacks %q:\n%s", code, stderr, want, stdout)
		}
	}

	stdout, stderr, code = c.run("", "-role", "storyteller", "-show")
	if code != 0 || stderr != "" || !strings.HasPrefix(stdout, "--- Instructions of the role storyteller: ") || !strings.Contains(stdout, "\n\nYou write stories.\n\n--- Tools: 1, with definitions of ") || !strings.HasSuffix(stdout, " characters ---\n\nread_file\n") {
		t.Errorf("exit %d, %q\n%s", code, stderr, stdout)
	}
	if stdout, _, _ = c.run("", "-show"); !strings.Contains(stdout, "Instructions of the role igor") || !strings.Contains(stdout, "# Plugin language") || !strings.Contains(stdout, "\nschedule_plugin\n") {
		t.Errorf("igor:\n%s", stdout)
	}
	if stdout, _, _ = c.run("", "-role", "storyteller", "-tools"); !strings.HasPrefix(stdout, "read_file ") || strings.Count(stdout, "\n") != 1 {
		t.Errorf("-tools:\n%s", stdout)
	}
	if _, stderr, code = c.run("", "-role", "nobody", "-p", "x"); code != 1 || !strings.Contains(stderr, `no role "nobody" in the config; there are: igor, storyteller, support`) {
		t.Errorf("exit %d, %q", code, stderr)
	}
	c.mu.Lock()
	if len(c.requests) != 0 {
		t.Error("the model was asked something")
	}
	c.mu.Unlock()

	c.roles(`{"igor": {"description": "Mine.", "tools": ["read_file"]}}`)
	if stdout, _, _ = c.run("", "-roles"); !strings.Contains(stdout, "igor (from the config, in place of the built-in one): Mine.") || !strings.Contains(stdout, "warning: the role igor in the config replaces the built-in one") {
		t.Error(stdout)
	}
	if _, stderr, _ = c.run("", "-p", "x"); !strings.Contains(stderr, "warning: the role igor in the config replaces the built-in one") {
		t.Error(stderr)
	}
}

func TestUsingARole(t *testing.T) {
	c := newCommand(t)
	c.write("home/roles/story.md", "You write stories.\n")
	c.roles(twoRoles)
	told := func(want bool) {
		t.Helper()
		c.mu.Lock()
		defer c.mu.Unlock()
		if last := c.requests[len(c.requests)-1]; strings.Contains(last, "You write stories.") != want {
			t.Errorf("the model was sent %.300s", last)
		}
	}
	c.script(text("once"), text("twice"), text("thrice"))
	if stdout, stderr, code := c.run("", "-role", "storyteller", "-p", "x"); code != 0 || stdout != "once\n" {
		t.Fatalf("exit %d, %q", code, stderr)
	}
	told(true)
	if stdout, _, _ := c.run("", "-resume", "-p", "x"); stdout != "twice\n" {
		t.Error(stdout)
	}
	told(true)
	if _, stderr, _ := c.run("", "-resume", "-role", "igor", "-p", "x"); !strings.Contains(stderr, "was in the role storyteller and is now in igor") {
		t.Error(stderr)
	}
	told(false)

	c.script(text("once"), text("twice"))
	_, stderr, _ := c.run("/role\n/role storyteller\nhello\n/role nobody\n/role support\n", "-plain", "-role", "support")
	for _, want := range []string{"igor: role support, model test", "* support: Looks up users.", "  igor: ", "Now in the role storyteller.\n", `error: there is no role "nobody"`, "Now in the role support. What was said so far, in the role storyteller, stays"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("lacks %q:\n%s", want, stderr)
		}
	}
	told(true)
}
