package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/llm"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/tasks"
)

const key = "s3cr3t-Value+42"

func secretRig(t *testing.T, edit func(*config.Config)) (*rig, string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("got " + r.Header.Get("X-Key"))) }))
	t.Cleanup(srv.Close)
	r := newRig(t, func(cfg *config.Config) {
		cfg.HTTP.AllowPrivate = true
		if edit != nil {
			edit(cfg)
		}
	})
	os.WriteFile(r.cfg.SecretsPath(), []byte(`{"token": {"value": "`+key+`", "hosts": ["`+strings.TrimPrefix(srv.URL, "http://")+`"]}}`), 0o600)
	code := "function manifest()\nreturn {\"name\": \"issues\", \"description\": \"Count.\"}\nendfunction\nfunction run(args)\nlet r = http_request(\"GET\", \"" + srv.URL + "\", \"\", {\"X-Key\": secret(\"token\")})\nprint r[\"body\"]\nlog_write(\"done with \" + r[\"body\"])\nreturn 1\nendfunction\n"
	r.write("plugins/issues.bas", code)
	return r, code
}

func approve(t *testing.T, r *rig, code string) {
	t.Helper()
	v := plugin.Version{Scripts: []plugin.Script{{Path: "plugins/issues.bas", Text: code}}}
	v.Fingerprint = plugin.FingerprintOf(v.Scripts)
	if err := r.store.ApproveSecrets("issues", v, []string{"token"}, false); err != nil {
		t.Fatal(err)
	}
}

func TestScheduledPluginNeedsItsSecretApproved(t *testing.T) {
	r, code := secretRig(t, nil)
	id := r.schedule("issues", `{}`, "1h")
	r.advance(time.Hour)
	sch := r.sched(id)
	if task := r.task(sch.LastTaskID); task.Status != tasks.Failed || !strings.Contains(task.Error, "igor -approve issues") {
		t.Errorf("not approved: %+v", task)
	}
	inbox, _ := r.store.Inbox(tasks.Seen{})
	if text := inbox.Text(); inbox.Unapproved != 1 || !strings.Contains(text, "a run in task "+sch.LastTaskID+" was refused") {
		t.Errorf("inbox:\n%s", text)
	}

	approve(t, r, code)
	r.advance(time.Hour)
	if task := r.task(r.sched(id).LastTaskID); task.Status != tasks.Done || task.Result != "got [secret token]\n1" {
		t.Errorf("approved: %+v", task)
	}
	for _, dir := range []string{"tasks", "logs"} {
		filepath.Walk(filepath.Join(r.cfg.Home, dir), func(path string, info os.FileInfo, err error) error {
			if err == nil && !info.IsDir() {
				if data, _ := os.ReadFile(path); strings.Contains(string(data), key) {
					t.Errorf("the value is in %s", path)
				}
			}
			return nil
		})
	}
	if data, _ := os.ReadFile(filepath.Join(r.cfg.PluginLogDir(), "issues.log")); !strings.Contains(string(data), "done with got [secret token]") {
		t.Errorf("log: %q", data)
	}
}

func TestBackgroundPromptCannotApproveASecret(t *testing.T) {
	r, _ := secretRig(t, nil)
	r.model = &scriptedModel{replies: []llm.Message{call("run_plugin", map[string]any{"name": "issues"}), say("could not")}}
	r.enqueue(tasks.Work{Kind: tasks.KindPrompt, Prompt: "count"})
	r.settle()
	if len(r.model.results) != 1 || !strings.Contains(r.model.results[0], "nobody here to ask") {
		t.Errorf("results: %q", r.model.results)
	}
	if !strings.Contains(r.model.system, "# Secrets") || strings.Contains(r.model.system, key) {
		t.Error("the instructions should have the secret's name and not its value")
	}
	if inbox, _ := r.store.Inbox(tasks.Seen{}); inbox.Unapproved != 1 {
		t.Errorf("inbox:\n%s", inbox.Text())
	}
}

func TestAutoApprovedPluginChangeStillNeedsItsSecret(t *testing.T) {
	r, code := secretRig(t, func(cfg *config.Config) { cfg.Tasks.AutoApprove = []config.Change{config.PluginChanges} })
	id := r.schedule("issues", `{}`, "1h")
	approve(t, r, code)
	r.write("plugins/issues.bas", code+"' changed\n")
	r.advance(time.Hour)
	if task := r.task(r.sched(id).LastTaskID); task.Status != tasks.Failed || !strings.Contains(task.Error, "has not approved for this version") {
		t.Errorf("got %+v", task)
	}
}
