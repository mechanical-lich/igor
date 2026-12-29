package config

import (
	"strings"
	"testing"
)

const profiles = `{
  "profile": "local",
  "plugin_mode": "index",
  "model": {"api": "ollama", "base_url": "http://box:11434/v1", "keep_alive": "2h", "draft_num_predict": 4, "temperature": 0.5,
    "api_key_env": "BOX_KEY", "context_tokens": 16384},
  "limits": {"max_steps": 9, "max_iterations": 5},
  "profiles": {
    "local": {"description": "Good at tools.", "model": {"name": "qwen"}},
    "tuned": {"model": {"name": "muse", "temperature": null, "draft_num_predict": null, "context_tokens": null, "keep_alive": null},
      "limits": {"max_steps": 30, "max_tool_output": null}, "plugin_mode": "full", "write_plugins": false},
    "hosted": {"model": {"name": "big", "api": "openai", "base_url": "https://example.com/v1", "extra_body": {"provider": {"a": 1}}}},
    "keyed": {"model": {"name": "big", "api": "openai", "base_url": "https://example.com/v1", "api_key_env": "BIG_KEY"}}
  }
}`

func TestProfiles(t *testing.T) {
	path := write(t, profiles)
	cfg, _, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	m := cfg.Model
	if cfg.Profile != "local" || cfg.Description() != "Good at tools." || m.Name != "qwen" || m.KeepAlive != "2h" || *m.DraftNumPredict != 4 ||
		m.APIKeyEnv != "BOX_KEY" || m.ContextTokens != 16384 || cfg.PluginMode != PluginsIndex || cfg.Limits.MaxSteps != 9 || !cfg.WritePlugins {
		t.Errorf("shared settings should be kept: %+v", cfg)
	}

	// Asked for by name, in place of the one in the file.
	cfg, _, err = LoadProfile(path, "tuned")
	if err != nil {
		t.Fatal(err)
	}
	m = cfg.Model
	if m.Name != "muse" || m.API != APIOllama || m.Temperature != nil || m.DraftNumPredict != nil || m.KeepAlive != "" || m.ContextTokens != 32768 || m.APIKeyEnv != "BOX_KEY" {
		t.Errorf("null should put a setting back to its default: %+v", m)
	}
	if cfg.Limits.MaxSteps != 30 || cfg.Limits.MaxToolOutput != 6000 || cfg.Limits.MaxIterations != 5 || cfg.PluginMode != PluginsFull || cfg.WritePlugins {
		t.Errorf("limits %+v, mode %s, writes plugins %v", cfg.Limits, cfg.PluginMode, cfg.WritePlugins)
	}

	// From one profile to another, nothing of the first is left. A key does not
	// follow to another server, nor settings that its API does not have.
	next, err := cfg.UseProfile("hosted")
	if err != nil {
		t.Fatal(err)
	}
	m = next.Model
	if m.APIKeyEnv != "" || m.KeepAlive != "" || m.DraftNumPredict != nil || *m.Temperature != 0.5 || string(m.ExtraBody["provider"]) != `{"a":1}` ||
		next.Limits.MaxSteps != 9 || !next.WritePlugins || next.PluginMode != PluginsIndex || next.Home != cfg.Home || next.LogDir != cfg.LogDir {
		t.Errorf("hosted: %+v", next)
	}
	if keyed, _ := next.UseProfile("keyed"); keyed.Model.APIKeyEnv != "BIG_KEY" || len(keyed.Model.ExtraBody) != 0 {
		t.Errorf("keyed: %+v", keyed.Model)
	}
	if got := next.Using(); got != "profile hosted, model big at https://example.com/v1" {
		t.Errorf("using %q", got)
	}
}

func TestProfileMistakes(t *testing.T) {
	with := func(profile string) string {
		return `{"profile": "ok", "model": {"name": "m"}, "profiles": {"ok": {}, "bad": ` + profile + `}}`
	}
	for body, want := range map[string]string{
		// Every profile is checked, not only the one in use.
		with(`{"model": {"keep_alive": "2h"}}`):                                    `profile "bad": model.keep_alive only works with`,
		with(`{"model": {"temperature": 3}}`):                                      `profile "bad": model.temperature must be`,
		with(`{"model": {"temperature": "hot"}}`):                                  `profile "bad": model.temperature has a value of the wrong kind`,
		with(`{"model": {"Base_URL": "http://elsewhere"}}`):                        `model.Base_URL cannot be set in a profile`,
		with(`{"model": {"nmae": "x"}}`):                                           `model.nmae cannot be set in a profile; these can: api,`,
		with(`{"model": {"base_url": null}}`):                                      `model.base_url cannot be null`,
		with(`{"limits": {"max_iterations": 7}}`):                                  `limits.max_iterations cannot be set in a profile; these can: max_steps, max_tool_output`,
		with(`{"limits": {"max_steps": 0}}`):                                       `limits.max_steps must be at least 1`,
		with(`{"plugin_mode": "some"}`):                                            `profile "bad": plugin_mode must be`,
		with(`{"http": {"allow_private": true}}`):                                  `unknown field "http"`,
		with(`{"write_plugin": false}`):                                            `unknown field "write_plugin"`,
		`{"write_plugins": false}`:                                                 `unknown field "write_plugins"`,
		`{"profile": "x", "profiles": {"a": {}, "b": {}}}`:                         `profile "a" does not say which model`,
		`{"profiles": {"b": {"model": {"name": "m"}}}}`:                            `does not say which to use; set profile, or start with -profile, giving one of: b`,
		`{"profile": "a"}`:                                                         `there are none`,
		`{"profile": "a", "profiles": {}}`:                                         `there are none`,
		`{"model": {"name": "m"}, "profiles": {"a b": {}}, "profile": "a b"}`:      `a name may only use`,
		`{"profile": "c", "model": {"name": "m"}, "profiles": {"a": {}, "b": {}}}`: `no profile "c" in the config; there are: a, b`,
	} {
		if _, _, err := Load(write(t, body)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s:\n got %v\nwant %s", body, err, want)
		}
	}
	if _, _, err := LoadProfile(write(t, profiles), "nope"); err == nil || !strings.Contains(err.Error(), "hosted, keyed, local, tuned") {
		t.Errorf("-profile with an unknown name: %v", err)
	}
	for _, path := range []string{write(t, `{}`), t.TempDir() + "/none.json"} {
		if _, _, err := LoadProfile(path, "a"); err == nil || !strings.Contains(err.Error(), "there are none") {
			t.Errorf("-profile without profiles: %v", err)
		}
	}
}

func TestServerIsSafeToShow(t *testing.T) {
	if got := (&Model{BaseURL: "https://me:secret@host/v1"}).Server(); strings.Contains(got, "secret") || !strings.Contains(got, "host/v1") {
		t.Error(got)
	}
}
