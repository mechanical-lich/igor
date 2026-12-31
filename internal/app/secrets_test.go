package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/config"
)

const (
	key        = "s3cr3t-Value+42"
	keyPlugin  = "function manifest()\n    return {\"name\": \"issues\", \"description\": \"Count issues.\"}\nendfunction\n\nfunction run(args)\n    let r = http_request(\"GET\", \"URL\", \"\", {\"X-Key\": secret(\"token\")})\n    return r[\"body\"]\nendfunction\n"
	leakPlugin = "function manifest()\n    return {\"name\": \"issues\", \"description\": \"Leak.\"}\nendfunction\n\nfunction run(args)\n    return secret(\"token\")\nendfunction\n"
)

func runIssues(edit func(map[string]any)) any {
	args := map[string]any{"name": "issues"}
	if edit != nil {
		edit(args)
	}
	return call("run_plugin", args)
}

// keyApp is an app with one secret, a server it may be sent to that echoes it,
// and a plugin that sends it.
func keyApp(t *testing.T, steps ...any) (*App, *user, string) {
	t.Helper()
	a := newApp(t, steps...)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("got " + r.Header.Get("X-Key"))) }))
	t.Cleanup(srv.Close)
	a.cfg.HTTP.AllowPrivate = true
	os.MkdirAll(a.cfg.Home, 0o700)
	os.WriteFile(a.cfg.SecretsPath(), []byte(`{"token": {"description": "For the issue tracker", "value": "`+key+`", "hosts": ["`+strings.TrimPrefix(srv.URL, "http://")+`"]}}`), 0o600)
	u := &user{}
	a.SetApprover(u)
	code := strings.Replace(keyPlugin, "URL", srv.URL, 1)
	putPlugin(t, a, code)
	return a, u, code
}

func putPlugin(t *testing.T, a *App, code string) {
	t.Helper()
	path := filepath.Join(a.cfg.Workspace, "plugins", "issues.bas")
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(code), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (u *user) next(answers ...Decision) { u.asked, u.answers = nil, answers }

func TestApprovingASecret(t *testing.T) {
	a, u, code := keyApp(t, runIssues(nil), say("1"), runIssues(nil), say("2"), runIssues(nil), say("3"), runIssues(nil), say("4"), runIssues(nil), say("5"))
	s := newChat(t, a)

	u.next(Refuse)
	events, _ := run(t, s, "one")
	if !strings.Contains(events[1], "the user was asked and did not approve it") || len(u.asked) != 1 {
		t.Errorf("refused: %q", events)
	}
	for _, want := range []string{"The plugin issues wants to use a secret", "token: For the issue tracker", "may be sent to: 127.0.0.1:", "plugins/issues.bas", "Answer show"} {
		if !strings.Contains(u.asked[0], want) {
			t.Errorf("the question lacks %q:\n%s", want, u.asked[0])
		}
	}
	if strings.Contains(u.asked[0], "WARNING") || strings.Contains(u.asked[0], key) || strings.Contains(u.asked[0], "http_request") {
		t.Errorf("the question has too much in it:\n%s", u.asked[0])
	}

	u.next(Show, Approve)
	events, _ = run(t, s, "two")
	if !strings.HasSuffix(events[1], "got [secret token]") || len(u.asked) != 2 || !strings.Contains(u.asked[1], `    6      let r = http_request("GET"`) {
		t.Errorf("approved: %q, asked %q", events, u.asked)
	}

	u.next()
	if events, _ = run(t, s, "three"); !strings.HasSuffix(events[1], "got [secret token]") || len(u.asked) != 0 {
		t.Errorf("remembered: %q, asked %q", events, u.asked)
	}

	// Another version asks again, and shows what is different and what is wrong.
	putPlugin(t, a, leakPlugin)
	u.next(Show, Approve)
	events, _ = run(t, s, "four")
	if !strings.HasSuffix(events[1], " [secret token]") || len(u.asked) != 2 {
		t.Fatalf("changed: %q, asked %q", events, u.asked)
	}
	for _, want := range []string{"WARNING: it looks as if this plugin lets a secret, or something worked out from it, be read", `secret("token") on line 6, or something worked out from it, is returned by run`, "You approved another version of it on"} {
		if !strings.Contains(u.asked[0], want) {
			t.Errorf("the question lacks %q:\n%s", want, u.asked[0])
		}
	}
	if !strings.Contains(u.asked[1], "What is different from the version you approved") || !strings.Contains(u.asked[1], `+     return secret("token")`) {
		t.Errorf("no difference shown:\n%s", u.asked[1])
	}

	// The version from before is still approved.
	putPlugin(t, a, code)
	u.next()
	if events, _ = run(t, s, "five"); !strings.HasSuffix(events[1], "got [secret token]") {
		t.Errorf("put back: %q", events)
	}

	// The value is in nothing that was kept.
	seen := 0
	filepath.Walk(a.cfg.Home, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && path != a.cfg.SecretsPath() {
			seen++
			if data, _ := os.ReadFile(path); strings.Contains(string(data), key) {
				t.Errorf("the value is in %s", path)
			}
		}
		return nil
	})
	if seen < 4 {
		t.Errorf("looked at only %d files", seen)
	}
}

func TestSecretsWithNobodyToAsk(t *testing.T) {
	a, u, _ := keyApp(t, runIssues(nil), say("1"), runIssues(nil), say("2"))
	a.approver = nil
	s := newChat(t, a)
	events, _ := run(t, s, "one")
	if !strings.Contains(events[1], "nobody here to ask") || !strings.Contains(events[1], "igor -approve issues") {
		t.Errorf("got %q", events)
	}
	inbox, _ := a.Inbox()
	if text := inbox.Text(); inbox.News != 1 || inbox.Unapproved != 1 || !strings.Contains(text, "Plugins that need your approval to use a secret") || !strings.Contains(text, "issues: uses token") {
		t.Errorf("inbox: %d new\n%s", inbox.News, text)
	}

	// Seen, but still there until it is dealt with.
	a.MarkSeen(inbox)
	a.seen = a.tasks.Seen()
	if inbox, _ = a.Inbox(); inbox.News != 0 || inbox.Unapproved != 1 {
		t.Errorf("%d new, %d waiting", inbox.News, inbox.Unapproved)
	}

	a.SetApprover(u)
	u.next(Approve)
	if said, err := a.ApproveSecrets(context.Background(), "issues"); err != nil || !strings.Contains(said, "may now use token") || len(u.asked) != 1 {
		t.Errorf("%q, %v", said, err)
	}
	if inbox, _ = a.Inbox(); !inbox.Empty() {
		t.Errorf("inbox: %s", inbox.Text())
	}
	a.approver = nil
	if events, _ := run(t, s, "two"); !strings.HasSuffix(events[1], "got [secret token]") {
		t.Errorf("after approving: %q", events)
	}
	if said, err := a.ApproveSecrets(context.Background(), "issues"); err != nil || !strings.Contains(said, "may already use token") {
		t.Errorf("again: %q, %v", said, err)
	}
}

func TestApproveSecretsRunsNothing(t *testing.T) {
	a, u, code := keyApp(t)
	putPlugin(t, a, "file_write(\"ran.txt\", \"x\")\n"+code)
	u.next(Refuse)
	if _, err := a.ApproveSecrets(context.Background(), "issues"); !errors.Is(err, ErrDeclined) {
		t.Errorf("declined: %v", err)
	}
	u.next(Approve)
	if _, err := a.ApproveSecrets(context.Background(), "issues"); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(a.cfg.Workspace, "ran.txt")); err == nil {
		t.Error("the plugin was run")
	}
	for name, want := range map[string]string{"nosuch": "no plugin named", "read_file": "built into igor"} {
		if _, err := a.ApproveSecrets(context.Background(), name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	putPlugin(t, a, strings.Replace(code, `secret("token")`, `"x"`, 1))
	if _, err := a.ApproveSecrets(context.Background(), "issues"); err == nil || !strings.Contains(err.Error(), "uses no secrets") {
		t.Errorf("none used: %v", err)
	}
}

func TestAutoApproveSecretUse(t *testing.T) {
	a, u, _ := keyApp(t, runIssues(nil), say("1"), runIssues(nil), say("2"))
	a.cfg.Tasks.AutoApprove = []config.Change{config.SecretUse}
	s := newChat(t, a)
	u.next()
	if events, _ := run(t, s, "one"); !strings.HasSuffix(events[1], "got [secret token]") || len(u.asked) != 0 {
		t.Errorf("got %q, asked %q", events, u.asked)
	}
	if inbox, _ := a.Inbox(); !strings.Contains(inbox.Text(), "allowed to use a secret automatically") {
		t.Errorf("inbox:\n%s", inbox.Text())
	}
	// Never with a warning.
	putPlugin(t, a, leakPlugin)
	u.next(Refuse)
	if events, _ := run(t, s, "two"); !strings.Contains(events[1], "did not approve") || len(u.asked) != 1 || !strings.Contains(u.asked[0], "WARNING") {
		t.Errorf("with a warning: %q, asked %q", events, u.asked)
	}
}

func TestSchedulingAPluginThatUsesASecret(t *testing.T) {
	schedule := call("schedule_plugin", map[string]any{"plugin": "issues", "every": "12h", "title": "Count"})
	a, u, _ := keyApp(t, schedule, say("1"), schedule, say("2"))
	s := newChat(t, a)
	u.next(Refuse)
	if events, _ := run(t, s, "one"); !strings.Contains(events[1], "the schedule was not created: ") || len(a.tasks.Schedules()) != 0 {
		t.Errorf("without the secret: %q", events)
	}
	u.next(Approve)
	u.yes = true
	run(t, s, "two")
	if len(u.asked) != 2 || !strings.Contains(u.asked[1], "Uses secret: token (For the issue tracker), which may be sent to: 127.0.0.1:") || !strings.Contains(u.asked[1], "\n  How often:") || len(a.tasks.Schedules()) != 1 {
		t.Errorf("asked %q", u.asked)
	}
	// With no summary nothing is sent to the model, so there is no note about it.
	if strings.Contains(u.asked[1], "sent to the model") {
		t.Errorf("a plugin with no summary got the note about one:\n%s", u.asked[1])
	}
}

func TestSecretsFileIsCheckedAtStart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "igor.json")
	os.WriteFile(path, []byte(`{"home": "home"}`), 0o600)
	os.Mkdir(filepath.Join(dir, "home"), 0o700)
	os.WriteFile(filepath.Join(dir, "home", "secrets.json"), []byte(`{"a": {"value": "short"}}`), 0o644)
	if _, err := Open(path); err == nil || !strings.Contains(err.Error(), "shorter than 8") {
		t.Errorf("got %v", err)
	}
	os.WriteFile(filepath.Join(dir, "home", "secrets.json"), []byte(`{"a": {"value": "long enough"}}`), 0o644)
	if a, err := Open(path); err != nil || len(a.Warnings()) != 1 {
		t.Errorf("a file others can read should warn: %v", err)
	}
}

func TestResumingAChangedPluginAsksAboutItsSecret(t *testing.T) {
	a, u, code := keyApp(t, call("schedule_plugin", map[string]any{"plugin": "issues", "every": "12h", "title": "Count"}), say("1"))
	u.yes = true
	run(t, newChat(t, a), "go")
	id := a.tasks.Schedules()[0].ID
	putPlugin(t, a, code+"' changed\n")

	u.yes = false
	u.next(Approve, Refuse) // the new version, but not the secret
	if _, err := a.ResumeSchedule(context.Background(), id); !errors.Is(err, ErrDeclined) || len(u.asked) != 2 {
		t.Errorf("%v, asked %q", err, u.asked)
	}
	u.next(Approve, Approve)
	if _, err := a.ResumeSchedule(context.Background(), id); err != nil || len(u.asked) != 2 || !strings.Contains(u.asked[0], "Uses secret: token") {
		t.Errorf("%v, asked %q", err, u.asked)
	}
}

func TestAskingAboutASecretForAnyHost(t *testing.T) {
	a, u, _ := keyApp(t)
	os.WriteFile(a.cfg.SecretsPath(), []byte(`{"token": {"value": "`+key+`"}}`), 0o600)
	u.next(Approve)
	if _, err := a.ApproveSecrets(context.Background(), "issues"); err != nil || !strings.Contains(u.asked[0], "  token\n    may be sent to: any host\n") {
		t.Errorf("%v, asked %q", err, u.asked)
	}
}

// Creating a schedule with a summary asks about the secret first, and then about
// the schedule, naming both the secret and what the model is asked.
func TestSchedulingASummaryOfAPluginWithASecret(t *testing.T) {
	step := func() any {
		return call("schedule_plugin", map[string]any{"plugin": "issues", "every": "1h", "title": "Issues", "summarize": "what is new"})
	}
	a, u, _ := keyApp(t, step(), say("1"), step(), say("2"))
	s := newChat(t, a)

	u.next(Refuse)
	run(t, s, "one")
	if len(u.asked) != 1 || !strings.Contains(u.asked[0], "wants to use a secret") || len(a.tasks.Schedules()) != 0 {
		t.Fatalf("refused: %d schedules, asked %q", len(a.tasks.Schedules()), u.asked)
	}

	u.next(Approve)
	u.yes = true // to the schedule
	run(t, s, "two")
	all := a.tasks.Schedules()
	if len(u.asked) != 2 || len(all) != 1 || !all[0].Summarized() {
		t.Fatalf("approved: %+v, asked %q", all, u.asked)
	}
	for _, want := range []string{"Uses secret: token", "Summary:", "no tools", "| what is new",
		"NOTE:       what this plugin fetches with its secrets is sent to the model on every run"} {
		if !strings.Contains(u.asked[1], want) {
			t.Errorf("the question lacks %q:\n%s", want, u.asked[1])
		}
	}
}
