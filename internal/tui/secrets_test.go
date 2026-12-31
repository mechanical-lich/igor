package tui

import (
	"path/filepath"
	"strings"
	"testing"
)

const secretPlugin = "function manifest()\n    return {\"name\": \"issues\", \"description\": \"Count.\"}\nendfunction\n\nfunction run(args)\n    log_write(\"counted\")\n    return len(secret(\"token\"))\nendfunction\n"

func withSecret(s *screen) {
	write(s.t, filepath.Join(s.home, "secrets.json"), `{"token": {"value": "s3cr3t-Value", "hosts": ["example.com"]}}`)
	write(s.t, filepath.Join(s.home, "workspace", "plugins", "issues.bas"), secretPlugin)
}

func TestApprovingASecretOnTheScreen(t *testing.T) {
	t.Parallel()
	s := start(t, withSecret, call("run_plugin", map[string]any{"name": "issues"}), "It is 12.")
	s.shows("This is a new chat.")
	s.write("count")
	s.press("enter")
	s.shows("Let this plugin use a secret?")
	s.inOrder("The plugin issues wants to use a secret", "token", "may be sent to: example.com")
	s.write("show")
	s.press("enter")
	s.shows("All of its code:")
	s.lacks("show shows the code first")
	s.press("pgdown", "pgdown", "pgdown", "pgdown")
	s.shows(`return len(secret("token"))`)
	s.write("yes")
	s.press("enter")
	s.idle()
	s.shows("It is 12.")
	s.lacks("FAILED")
}

func TestApprovingASecretFromTheInbox(t *testing.T) {
	t.Parallel()
	s := start(t, func(s *screen) {
		withSecret(s)
		if err := s.store.WaitForApproval("issues", "0123456789abcdef", []string{"token"}, ""); err != nil {
			s.t.Fatal(err)
		}
	})
	s.shows("While you were away: 1 plugin needs your approval to use")
	s.open(viewInbox)
	s.shows("Plugins that need your approval")
	s.press("enter")
	s.shows("Let this plugin use a secret?")
	s.press("esc")
	s.shows("Not approved, so the plugin issues does not run.")
	s.until("the entry to go", func() bool { return !strings.Contains(s.text(), "Plugins that need your approval") })
}
