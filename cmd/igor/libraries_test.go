package main

import (
	"strings"
	"testing"
)

func TestLibrariesFromTheCommandLine(t *testing.T) {
	c := newCommand(t)
	if stdout, _, code := c.run("", "-libraries"); code != 0 || !strings.Contains(stdout, "There are no libraries in plugins/lib") {
		t.Errorf("exit %d, %q", code, stdout)
	}
	plugin := func(requires string) string {
		return "import \"chat\"\nfunction manifest()\nreturn {\"description\": \"P.\", \"requires\": {\"chat\": \"" + requires + "\"}}\nendfunction\nfunction run(args)\nendfunction\n"
	}
	c.write("home/workspace/plugins/lib/chat.bas", "function chat_go()\nendfunction\n")
	c.write("home/workspace/plugins/lib/chat.json", `{"name": "chat", "version": "1.2", "description": "Chat\u001b[2J.", "functions": [{"name": "chat_go", "description": "Go."}],
		"needs": {"secrets": [{"role": "hook", "description": "Where to", "address": true}]}}`)
	c.write("home/workspace/plugins/lib/words.bas", "function word()\nendfunction\n")
	c.write("home/workspace/plugins/lib/bad.bas", "")
	c.write("home/workspace/plugins/lib/bad.json", "{}")
	c.write("home/workspace/plugins/good.bas", plugin("1.1"))
	c.write("home/workspace/plugins/late.bas", plugin("2.0"))
	stdout, stderr, code := c.run("", "-libraries")
	if code != 0 || stderr != "" || strings.Contains(stdout, "\x1b") {
		t.Errorf("exit %d, %q", code, stderr)
	}
	for _, want := range []string{
		"chat 1.2: Chat", "    needs a secret: hook, Where to (a whole address", "    used by good: requires 1.1 or later\n",
		"    used by plugins/late.bas: requires 2.0 or later\n        DOES NOT LOAD: it needs the library chat in version 2.0 or later, but below 3.0, and the workspace has version 1.2. A workspace has one version",
		"words (no manifest)\n    not used by any plugin\n", "bad\n    PROBLEM: plugins/lib/bad.json: ",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("%q is not in:\n%s", want, stdout)
		}
	}
}
