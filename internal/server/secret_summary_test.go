package server

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/tasks"
)

// secretReport schedules the plugin that uses a secret with a summary. ends is
// what replaces its return statement.
func secretReport(t *testing.T, ends string) (r *rig, id, code string) {
	t.Helper()
	r, code = secretRig(t, nil)
	code = strings.Replace(code, "return 1", ends, 1)
	r.write("plugins/issues.bas", code)
	id = r.schedule("issues", `{}`, "1h")
	r.store.UpdateSchedule(id, func(s *tasks.Schedule) error { s.Summarize = instruction; return nil })
	return r, id, code
}

// nowhere fails the test if a secret is in anything that was kept.
func (r *rig) nowhere(value string) {
	r.t.Helper()
	for _, dir := range []string{r.cfg.TaskDir(), r.cfg.LogDir} {
		files := 0
		filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() {
				files++
				if data, _ := os.ReadFile(path); strings.Contains(string(data), value) {
					r.t.Errorf("the value is in %s", path)
				}
			}
			return nil
		})
		if files == 0 {
			r.t.Errorf("nothing in %s to look at", dir)
		}
	}
	if strings.Contains(strings.Join(r.events, "\n"), value) {
		r.t.Errorf("the value is in what the server said: %q", r.events)
	}
}

func TestACollectedSecretReachesNeitherModelNorRecord(t *testing.T) {
	for name, ends := range map[string]string{
		"printed":              `return 1`,
		"returned":             `return r["body"]`,
		"in data":              `return {"notify": true, "data": [{"answer": r["body"]}]}`,
		"in a map":             `return {"answer": r["body"]}`,
		"in a key":             "let m = {}\nm[r[\"body\"]] = 1\nreturn {\"data\": m}",
		"printed and returned": "print left(r[\"body\"], 10)\nreturn r[\"body\"]",
		"nothing to report":    `return {"notify": false, "data": r["body"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			r, id, code := secretReport(t, ends)
			approve(t, r, code)
			m := r.listen("fine")
			r.advance(time.Hour)
			last := r.last(id)
			if last.Status != tasks.Done || last.Collected == nil || !strings.Contains(last.Collected.Text, "[secret token]") {
				t.Fatalf("task: %+v", last)
			}
			if asks := name != "nothing to report"; len(m.got) != map[bool]int{true: 1, false: 0}[asks] {
				t.Fatalf("%d requests", len(m.got))
			}
			for _, got := range m.got {
				if strings.Contains(got.user+got.system, key) || !strings.Contains(got.user, "[secret token]") {
					t.Errorf("request:\n%s", got.user)
				}
			}
			r.nowhere(key)
		})
	}
}

// The summary step blanks for itself, whatever the first step or an earlier
// version of igor left behind.
func TestTheSummaryStepBlanksToo(t *testing.T) {
	r := newRig(t, nil)
	r.write("data.txt", "found "+key)
	id := r.summarized("gather", gather, "1h")
	r.now = r.now.Add(time.Hour)
	r.Step(context.Background())
	r.plugins.wait()
	// Only now does the user say that this is a secret.
	os.WriteFile(r.cfg.SecretsPath(), []byte(`{"token": {"value": "`+key+`"}}`), 0o600)
	m := r.listen("it was "+key, "fail: bad request: "+key, "third")
	r.settle()
	if len(m.got) != 1 || strings.Contains(m.got[0].user, key) || !strings.Contains(m.got[0].user, "found [secret token]") {
		t.Errorf("requests: %+v", m.got)
	}
	if last := r.last(id); last.Result != "it was [secret token]" || r.sched(id).LastOutput.Text != last.Result || strings.Contains(r.inbox(), key) {
		t.Errorf("task: %+v", last)
	}

	r.advance(time.Hour)
	if last := r.last(id); last.Status != tasks.Failed || !strings.Contains(last.Error, "bad request: [secret token]") || strings.Contains(last.Collected.Text, key) {
		t.Errorf("task: %+v", last)
	}

	// A summary from before then, which would be sent as the previous one.
	r.store.UpdateTask(r.sched(id).LastOutput.TaskID, func(t *tasks.Task) error { t.Result = "it was " + key; return nil })
	r.advance(time.Hour)
	if len(m.got) != 3 || strings.Contains(m.got[2].user, key) || !strings.Contains(m.got[2].user, "it was [secret token]") {
		t.Errorf("requests: %+v", m.got)
	}
}

func TestASummaryDoesNotGetRoundApprovingTheSecret(t *testing.T) {
	r, id, code := secretReport(t, `return r["body"]`)
	m := r.listen("fine", "never")
	r.advance(time.Hour)
	last := r.last(id)
	if last.Status != tasks.Failed || !strings.Contains(last.Error, "igor -approve issues") || last.Collected != nil || len(m.got) != 0 {
		t.Errorf("not approved: %d requests, %+v", len(m.got), last)
	}
	if inbox, _ := r.store.Inbox(tasks.Seen{}); inbox.Unapproved != 1 || !strings.Contains(inbox.Text(), "a run in task "+last.ID+" was refused") {
		t.Errorf("inbox:\n%s", inbox.Text())
	}

	approve(t, r, code)
	r.advance(time.Hour)
	if last = r.last(id); last.Result != "fine" || len(m.got) != 1 {
		t.Errorf("approved: %+v", last)
	}

	// Another version has to be approved again, even if changes are accepted.
	r.cfg.Tasks.AutoApprove = append(r.cfg.Tasks.AutoApprove, "plugin_changes")
	r.write("plugins/issues.bas", code+"' changed\n")
	r.advance(time.Hour)
	if last = r.last(id); last.Status != tasks.Failed || !strings.Contains(last.Error, "has not approved for this version") || len(m.got) != 1 {
		t.Errorf("changed: %+v", last)
	}
}
