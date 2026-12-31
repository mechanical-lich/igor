package plugin

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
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

func withDestinations(t *testing.T) *secretRig {
	r := withSecrets(t, "")
	r.destinations = config.Destinations{
		{Name: "ops", Plugin: "good", Fields: []config.Field{{Name: "channel", Value: "123"}, {Name: "thread", Value: json.Number("1234567890123456789")}, {Name: "silent", Value: true}}},
		{Name: "me", Plugin: "good"},
		{Name: "elsewhere", Plugin: "other"},
		{Name: "lost", Plugin: "gone"},
		{Name: "odd", Plugin: "plain"},
	}
	r.put("plugins/good.bas", manifestOf("good", `, "notifier": true`))
	r.put("plugins/other.bas", manifestOf("other", `, "notifier": true, "params": [{"name": "to", "description": "Anybody"}]`))
	r.put("plugins/plain.bas", manifestOf("plain", ""))
	r.Reload()
	return r
}

const opsFields = `"to": {
    "channel": "123",
    "silent": true,
    "thread": 1234567890123456789
  }`

func TestWhatANotifierIsToldOfADestination(t *testing.T) {
	r := withDestinations(t)
	ctx := context.Background()
	got, err := r.Notify(ctx, "ops", Notice{Text: "x", Status: NoticeDone})
	if err != nil || !strings.Contains(got, `"destination": "ops"`) || !strings.Contains(got, opsFields) || !strings.Contains(got, `"status": "done"`) {
		t.Errorf("%v: %s", err, got)
	}
	if got, err := r.Notify(ctx, "me", Notice{Text: "x"}); err != nil || !strings.Contains(got, `"destination": "me"`) || !strings.Contains(got, `"to": {}`) {
		t.Errorf("without fields: %v: %s", err, got)
	}
	if got, err := r.Notify(ctx, "good", Notice{Text: "x"}); err != nil || strings.Contains(got, `"to"`) || strings.Contains(got, "destination") {
		t.Errorf("a plugin: %v: %s", err, got)
	}
	for name, want := range map[string]string{
		"lost":   `the destination lost cannot be used: there is no notification plugin named "gone"`,
		"odd":    "the destination odd cannot be used: plain is not a notification plugin",
		"nosuch": `there is no destination or notification plugin named "nosuch". The notification plugins are: "good", "other". The destinations are: "ops", "me", "elsewhere", "lost", "odd"`,
	} {
		if _, err := r.Notify(ctx, name, Notice{Text: "x"}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Whoever calls the plugin other than igor may name a destination and no more, in a chat
// and as a job alike.
func TestADestinationCannotBeForged(t *testing.T) {
	r := withDestinations(t)
	for how, call := range map[string]func(name, args string) (string, error){
		"chat": func(name, args string) (string, error) { return r.Call(context.Background(), name, args) },
		"job": func(name, args string) (string, error) {
			text, _, _, err := r.CallReport(context.Background(), name, args)
			return text, err
		},
		"summary": func(name, args string) (string, error) {
			text, _, err := r.Collect(context.Background(), name, args)
			return text, err
		},
	} {
		if got, err := call("good", `{"text": "x", "destination": " ops "}`); err != nil || !strings.Contains(got, `"destination": "ops"`) || !strings.Contains(got, opsFields) {
			t.Errorf("%s: %v: %s", how, err, got)
		}
		for _, args := range []string{`{"text": "x"}`, `{"text": "x", "destination": "", "to": null}`, `{"text": "x", "destination": null, "to": {}}`} {
			if got, err := call("good", args); err != nil || strings.Contains(got, `"to"`) || strings.Contains(got, "destination") {
				t.Errorf("%s: %s: %v: %s", how, args, err, got)
			}
		}
		for args, want := range map[string]string{
			`{"text": "x", "to": {"channel": "666"}}`:                       `"to" cannot be given. Give the name of one as "destination" instead. Those of good are: ops, me`,
			`{"text": "x", "to": "666"}`:                                    `"to" cannot be given`,
			`{"text": "x", "destination": "ops", "to": {"channel": "666"}}`: `"to" cannot be given`,
			`{"text": "x", "destination": "nosuch"}`:                        `good has no destination "nosuch". Those of good are: ops, me`,
			`{"text": "x", "destination": "elsewhere"}`:                     `good has no destination "elsewhere"`,
			`{"text": "x", "destination": {"channel": "666"}}`:              `good has no destination {"channel":"666"}`,
		} {
			if got, err := call("good", args); err == nil || !strings.Contains(err.Error(), "nothing was sent: ") || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: %s: %v: %s", how, args, err, got)
			}
		}
		// Declaring the argument does not open it.
		if _, err := call("other", `{"text": "x", "to": "666"}`); err == nil || !strings.Contains(err.Error(), `"to" cannot be given`) {
			t.Errorf("%s: %v", how, err)
		}
	}
	r.destinations = nil
	if _, err := r.Call(context.Background(), "good", `{"text": "x", "to": {"channel": "666"}}`); err == nil || !strings.Contains(err.Error(), "The user has defined no destinations for good") {
		t.Errorf("with none: %v", err)
	}
}

func TestDestinationsAndTheManifest(t *testing.T) {
	r := withDestinations(t)
	schema := func(name string) string {
		tool, _ := r.Lookup(name)
		data, _ := json.Marshal(tool.Schema())
		return string(data)
	}
	if got := schema("good"); !strings.Contains(got, `"destination":{"description":"Where to: ops, me","type":"string"}`) || strings.Contains(got, "123") || strings.Contains(got, `"to"`) {
		t.Errorf("schema: %s", got)
	}
	if got := schema("other"); strings.Contains(got, `"to"`) || !strings.Contains(strings.Join(r.NewWarnings()["other.bas"], " "), `"to" in the params of manifest() does nothing`) {
		t.Errorf("schema: %s, warnings %v", got, r.NewWarnings())
	}
	// A plugin cannot take the place of a destination.
	r.put("plugins/x.bas", manifestOf("ops", `, "notifier": true`))
	r.Reload()
	if _, there := r.Lookup("ops"); there || !strings.Contains(r.Errors()["x.bas"], `"ops" is that of a destination in the user's config`) {
		t.Errorf("errors: %v", r.Errors())
	}
	r = withSecrets(t, "")
	r.put("plugins/good.bas", manifestOf("good", `, "notifier": true`))
	r.Reload()
	if got := schema("good"); strings.Contains(got, "destination") {
		t.Errorf("with none: %s", got)
	}
}
