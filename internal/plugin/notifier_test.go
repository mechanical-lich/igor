package plugin

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func manifestOf(name, more string) string {
	return "function manifest()\nreturn {\"name\": \"" + name + "\", \"description\": \"d\"" + more + "}\nendfunction\nfunction run(args)\nreturn args\nendfunction\n"
}

func TestNotifierMarker(t *testing.T) {
	r := withSecrets(t, "")
	r.put("plugins/plain.bas", manifestOf("plain", `, "notifier": false`))
	r.put("plugins/good.bas", manifestOf("good", `, "notifier": true, "params": [{"name": "text", "type": "integer", "required": true}, {"name": "id", "required": true}, {"name": "colour", "description": "c"}]`))
	r.put("plugins/quoted.bas", manifestOf("quoted", `, "notifier": "true"`))
	r.put("plugins/needy.bas", manifestOf("needy", `, "notifier": true, "params": [{"name": "channel", "required": true}]`))
	r.put("plugins/none.bas", manifestOf("None", `, "notifier": true`))
	r.Reload()
	for file, want := range map[string]string{
		"quoted.bas": "must be true or false", "needy.bas": `cannot require "channel"`, "none.bas": `cannot be called "None"`,
	} {
		if got := r.Errors()[file]; !strings.Contains(got, want) {
			t.Errorf("%s: %q", file, got)
		}
	}
	if len(r.Errors()) != 3 || len(r.Notifiers()) != 1 {
		t.Fatalf("errors %v, notifiers %v", r.Errors(), r.Notifiers())
	}
	good, _ := r.Lookup("good")
	schema, _ := json.Marshal(good.Schema())
	for _, want := range []string{`"required":["text"]`, `"title":{`, `"colour":{`, `"text":{"description":"What to send","type":"string"}`} {
		if !strings.Contains(string(schema), want) {
			t.Errorf("the schema lacks %s: %s", want, schema)
		}
	}
	if strings.Contains(string(schema), `"id"`) {
		t.Errorf("the model has no use for the id: %s", schema)
	}
	for name, want := range map[string]string{"plain": `has no "notifier": true. The ones there are: "good"`, "nosuch": `no notification plugin named "nosuch". The`, "needy": "needy.bas does not load"} {
		if _, err := r.Notifier(name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestCallingANotifier(t *testing.T) {
	r := withSecrets(t, "")
	r.put("plugins/good.bas", manifestOf("good", `, "notifier": true`))
	r.Reload()
	read := func(text string, err error) map[string]any {
		t.Helper()
		got := map[string]any{}
		if err != nil || json.Unmarshal([]byte(text), &got) != nil || len(got) != len(NoticeArgs) {
			t.Fatalf("%v: %s", err, text)
		}
		return got
	}
	at := time.Date(2026, 12, 24, 8, 0, 3, 0, time.UTC)
	got := read(r.Notify(context.Background(), "good", Notice{Title: "T", Text: "x", Status: NoticeFailed, ID: "t-1", Job: "j", Time: at}))
	if got["status"] != "failed" || got["id"] != "t-1" || got["job"] != "j" || got["title"] != "T" || got["time"] != "2026-12-24T08:00:03Z" {
		t.Errorf("from igor: %v", got)
	}
	// In a chat a text is enough, and it cannot pass for the outcome of a run.
	got = read(r.Call(context.Background(), "good", `{"text": "hello", "status": "failed", "id": "t-1"}`))
	if got["status"] != "message" || got["id"] != "" || got["title"] != messageTitle || got["text"] != "hello" || got["time"] == "" {
		t.Errorf("from a chat: %v", got)
	}
	if _, err := r.Call(context.Background(), "good", `{"title": "x"}`); err == nil || !strings.Contains(err.Error(), `"text"`) {
		t.Errorf("without a text: %v", err)
	}
}

func TestNoBuiltinNotifiers(t *testing.T) {
	if all := withSecrets(t, "").Notifiers(); len(all) != 0 {
		t.Errorf("igor comes with none, but has %v", all)
	}
}
