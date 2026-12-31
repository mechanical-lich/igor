package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDestinationsInTheConfig(t *testing.T) {
	cfg, _, err := Load(writeConfig(t, `{"destinations": {
		"ops": {"plugin": "post", "description": "The team", "channel": "123", "thread": 1234567890123456789, "silent": true, "volume": 0.5},
		"me": {"plugin": "post"}}, "tasks": {"notify": "ops"}}`))
	if err != nil {
		t.Fatal(err)
	}
	ops, ok := cfg.Destinations.Find("ops")
	if !ok || len(cfg.Destinations) != 2 || cfg.Destinations[0].Name != "ops" || ops.Plugin != "post" || ops.Description != "The team" {
		t.Fatalf("got %+v", cfg.Destinations)
	}
	if got := ops.Details(); got != `channel "123", thread 1234567890123456789, silent true, volume 0.5` {
		t.Errorf("details: %s", got)
	}
	if to, _ := json.Marshal(ops.To()); string(to) != `{"channel":"123","silent":true,"thread":1234567890123456789,"volume":0.5}` {
		t.Errorf("fields: %s", to)
	}
	if me, _ := cfg.Destinations.Find("me"); me.To() == nil || len(me.To()) != 0 || me.Details() != "" {
		t.Errorf("without fields: %+v", me)
	}
	if cfg.Destinations.PluginOf("ops") != "post" || cfg.Destinations.PluginOf("other") != "other" {
		t.Error("PluginOf")
	}
	if cfg, _, err := Load(writeConfig(t, `{"destinations": null}`)); err != nil || cfg.Destinations != nil {
		t.Errorf("null: %+v, %v", cfg.Destinations, err)
	}
}

func TestDestinationMistakes(t *testing.T) {
	one := func(name, rest string) string { return fmt.Sprintf(`{%q: {"plugin": "post"%s}}`, name, rest) }
	for text, want := range map[string]string{
		`["ops"]`:                                                     "has to be an object of names",
		`{"ops": "post"}`:                                             `has to be an object with a "plugin"`,
		`{"ops": {"channel": "1"}}`:                                   `needs a "plugin"`,
		`{"ops": {"plugin": ""}}`:                                     `needs a "plugin"`,
		`{"ops": {"plugin": 3}}`:                                      `"plugin" has to be text`,
		`{"ops": {"plugin": null}}`:                                   `"plugin" has to be text`,
		`{"ops": {"plugin": "a b"}}`:                                  `must be the name of a notification plugin`,
		`{"ops": {"Plugin": "post"}}`:                                 `write "plugin" in small letters`,
		`{"a": {"plugin": "b"}, "b": {"plugin": "post"}}`:             `which is another destination`,
		`{"a": {"plugin": "post"}, "a": {"plugin": "other"}}`:         `has "a" twice`,
		one("ops", `, "to": "1", "to": "2"`):                          `it has "to" twice`,
		one("ops", `, "description": 1`):                              `"description" has to be text`,
		one("ops", `, "description": "`+strings.Repeat("x", 201)+`"`): "longer than 200",
		one("ops", `, "to": {"id": 1}`):                               `the field "to" has to be text, a number`,
		one("ops", `, "to": ["1"]`):                                   `the field "to" has to be`,
		one("ops", `, "to": null`):                                    `the field "to" has to be`,
		one("ops", `, "to": 12345678901234567890`):                    "too many digits: put it in quotes",
		one("ops", `, "to": 1e999`):                                   "too large",
		one("ops", `, "a b": "1"`):                                    "cannot be the name of a field",
		one("ops", `, "to": "`+strings.Repeat("x", 4000)+`"`):         "and the most is 4000",
		one("post", ""):                                               "its own",
		one("Ops", ""):                                                "small letters",
		one("", ""):                                                   "small letters",
		one("a b", ""):                                                "small letters",
		one("none", ""):                                               "means something else",
		one("default", ""):                                            "means something else",
		one("write_file", ""):                                         "a tool of igor's",
		one("schedule_plugin", ""):                                    "a tool of igor's",
		one("run_command", ""):                                        "a tool of igor's",
	} {
		_, _, err := Load(writeConfig(t, `{"destinations": `+text+`}`))
		if err == nil || !strings.Contains(err.Error(), want) || !strings.Contains(err.Error(), "destinations") {
			t.Errorf("%.80s: %v", text, err)
		}
	}
}

func TestNoDestinationsInTheWorkspace(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "home/workspace"), 0o755)
	file := filepath.Join(dir, "home/workspace/igor.json")
	os.WriteFile(file, []byte(`{"home": "..", "workspace": ".", "destinations": {"ops": {"plugin": "post"}}}`), 0o600)
	if _, _, err := Load(file); err == nil || !strings.Contains(err.Error(), "destinations cannot be defined in a config file inside the workspace") {
		t.Errorf("got %v", err)
	}
}
