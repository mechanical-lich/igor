package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestThreadsInTheConfig(t *testing.T) {
	cfg, _, err := Load(writeConfig(t, `{"destinations": {"ops": {"plugin": "post"}}, "threads": {
		"errors": {"plugin": "watch", "args": {"id": 12345678901234567890, "path": "a"}, "events": {"do": "notify", "to": "ops"}},
		"poll": {"plugin": "poll", "description": "New ones", "events": {"do": "run", "plugin": "handle", "args": {"x": 1}}, "max_per_hour": 5},
		"gap": {"plugin": "poll", "events": {"do": "notify", "to": "post"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(cfg.Threads.Names(), " "); got != "errors poll gap" {
		t.Errorf("names: %s", got)
	}
	errs, _ := cfg.Threads.Find("errors")
	if string(errs.Args) != `{"id":12345678901234567890,"path":"a"}` || errs.Rule.To != "ops" || errs.MaxPerHour != 60 || errs.MaxRestarts != 10 {
		t.Errorf("%+v", errs)
	}
	poll, _ := cfg.Threads.Find("poll")
	if poll.Rule.Do != DoRun || poll.Rule.Plugin != "handle" || string(poll.Rule.Args) != `{"x":1}` || poll.MaxPerHour != 5 || poll.Description != "New ones" {
		t.Errorf("%+v", poll)
	}
	if len(cfg.PluginSources) != 0 {
		t.Error("those are something else")
	}
	if cfg, _, err := Load(writeConfig(t, `{"threads": null}`)); err != nil || cfg.Threads != nil {
		t.Errorf("null: %+v, %v", cfg.Threads, err)
	}
}

func TestThreadMistakes(t *testing.T) {
	// one is a thread with one of its settings replaced, or added.
	one := func(setting, value string) string {
		all := map[string]string{"plugin": `"p"`, "events": `{"do": "notify", "to": "ops"}`}
		all[setting] = value
		var parts []string
		for _, name := range []string{"plugin", "run", "Run", "events", "args", "max_per_hour", "max_restarts", "description", "Extra"} {
			if all[name] != "" {
				parts = append(parts, fmt.Sprintf("%q: %s", name, all[name]))
			}
		}
		return `{"feed": {` + strings.Join(parts, ", ") + `}}`
	}
	named := func(name string) string { return strings.Replace(one("", ""), "feed", name, 1) }
	rule := func(text string) string { return one("events", text) }
	for text, want := range map[string]string{
		`["feed"]`:        "has to be an object of names and threads",
		`{"feed": "p"}`:   "has to be an object such as",
		one("Extra", `1`): `unknown field "Extra"`,
		strings.TrimSuffix(named("a"), "}") + `, "a": {}}`: `has "a" twice`,
		`{"feed": {"plugin": "p", "Plugin": "q"}}`:         `it has "Plugin" twice`,
		named("Feed"): "small letters", named(""): "small letters", named("a b"): "small letters",
		one("plugin", ""): `needs a "plugin"`, one("plugin", `"a b"`): "must be the name of a plugin", one("plugin", `3`): "has to be an object such as",
		one("plugin", `"write_file"`): "a tool of igor's own", one("plugin", `"run_plugin"`): "a tool of igor's own", one("plugin", `"ops"`): "is a destination and not a plugin",
		one("run", `"continuous"`): "take it out, as every thread runs without end", one("run", `"5m"`): "wait(300) for every five minutes", one("Run", `null`): `there is no "run" in a thread`,
		one("args", `["a"]`):     "the args have to be an object",
		one("max_per_hour", `0`): "from 1 to 3600, got 0", one("max_per_hour", `3601`): "from 1 to 3600",
		one("max_restarts", `-1`): "from 0 to 1000", one("max_restarts", `1001`): "from 0 to 1000",
		one("description", `"`+strings.Repeat("x", 201)+`"`): "longer than 200",
		rule(""):                                "needs \"events\"",
		rule(`"notify"`):                        `"events": it is not a JSON object`,
		rule(`{}`):                              `"events" needs a "do"`,
		rule(`{"do": "ask"}`):                   `"ask" is planned, but not available yet`,
		rule(`{"do": "ask", "senders": ["x"]}`): `"ask" is planned, but not available yet`,
		rule(`{"do": "shout"}`):                 `"shout" is not something that can be done with an event`,
		rule(`{"do": "notify", "whom": "x"}`):   `unknown field "whom"`,
		rule(`{"do": "notify"}`):                `needs "to"`,
		rule(`{"do": "notify", "to": "none"}`):  `"to" must be the name`, rule(`{"do": "notify", "to": "a b"}`): `"to" must be the name`,
		rule(`{"do": "notify", "to": "ops", "plugin": "x"}`):       `go with "do": "run"`,
		rule(`{"do": "run"}`):                                      `"events": it needs a "plugin"`,
		rule(`{"do": "run", "plugin": "x", "to": "ops"}`):          `"to" goes with "do": "notify"`,
		rule(`{"do": "run", "plugin": "read_file"}`):               "a tool of igor's own",
		rule(`{"do": "run", "plugin": "x", "args": 1}`):            "the args of events have to be an object",
		rule(`{"do": "run", "plugin": "x", "args": {"Event": 1}}`): `cannot have "Event"`,
	} {
		_, _, err := Load(writeConfig(t, `{"destinations": {"ops": {"plugin": "post"}}, "threads": `+text+`}`))
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "threads") {
			t.Errorf("%.120s: %v", text, err)
		}
	}
}

func TestNoThreadsInTheWorkspace(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "home/workspace"), 0o755)
	file := filepath.Join(dir, "home/workspace/igor.json")
	os.WriteFile(file, []byte(`{"home": "..", "workspace": ".", "threads": {"a": {"plugin": "p", "events": {"do": "notify", "to": "x"}}}}`), 0o600)
	if _, _, err := Load(file); err == nil || !strings.Contains(err.Error(), "threads cannot be defined in a config file inside the workspace") {
		t.Errorf("got %v", err)
	}
}

func TestTheSectionWasCalledSources(t *testing.T) {
	for _, text := range []string{`{"sources": {"a": {"plugin": "p", "run": "continuous", "events": {"do": "notify", "to": "x"}}}}`, `{"Sources": null}`} {
		_, _, err := Load(writeConfig(t, text))
		if err == nil || !strings.Contains(err.Error(), `it is called "threads", and has no "run"`) || !strings.Contains(err.Error(), `"plugin_sources"`) {
			t.Errorf("%s: %v", text, err)
		}
	}
}
