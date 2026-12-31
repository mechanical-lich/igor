package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func write(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "igor.json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadAppliesDefaultsAndResolvesPaths(t *testing.T) {
	path := write(t, `{"model": {"name": "qwen4"}}`)
	cfg, found, err := Load(path)
	if err != nil || !found {
		t.Fatal(found, err)
	}
	dir := filepath.Dir(path)
	if cfg.Model.Name != "qwen4" || cfg.Model.BaseURL == "" || cfg.Limits.MaxSteps != 20 {
		t.Errorf("defaults not applied: %+v", cfg)
	}
	home := filepath.Join(dir, "igor-home")
	if cfg.Home != home || cfg.Workspace != filepath.Join(home, "workspace") || cfg.LogDir != filepath.Join(home, "logs") {
		t.Errorf("folders should default to places inside home beside the config: %s, %s, %s", cfg.Home, cfg.Workspace, cfg.LogDir)
	}
	if cfg.ChatDir() != filepath.Join(home, "chats") || cfg.NotesPath() != filepath.Join(home, "notes.md") {
		t.Errorf("chats and notes should live in home: %s, %s", cfg.ChatDir(), cfg.NotesPath())
	}
}

func TestLogDirInsideWorkspaceIsRefused(t *testing.T) {
	for _, logDir := range []string{"./workspace/logs", "./workspace", "./other/../workspace/x"} {
		_, _, err := Load(write(t, `{"workspace": "./workspace", "log_dir": "`+logDir+`"}`))
		if err == nil || !strings.Contains(err.Error(), "inside the workspace") {
			t.Errorf("log_dir %q should be refused, got %v", logDir, err)
		}
	}
}

func TestEmptyLogDirDisablesLogging(t *testing.T) {
	cfg, _, err := Load(write(t, `{"log_dir": ""}`))
	if err != nil || cfg.LogDir != "" {
		t.Errorf("got %q, %v", cfg.LogDir, err)
	}
}

func TestUnknownFieldsAndMissingFile(t *testing.T) {
	if _, _, err := Load(write(t, `{"workspce": "x"}`)); err == nil {
		t.Error("a misspelt setting should be reported")
	}
	cfg, found, err := Load(filepath.Join(t.TempDir(), "none.json"))
	if err != nil || found || cfg.Workspace == "" {
		t.Errorf("a missing file should give defaults: %v %v", found, err)
	}
}

func TestModelSettings(t *testing.T) {
	cfg, _, err := Load(write(t, `{"model": {"api": "ollama", "temperature": 0, "top_p": 0.9, "draft_num_predict": 0, "context_tokens": 8192}}`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Model.Temperature == nil || *cfg.Model.Temperature != 0 || *cfg.Model.TopP != 0.9 || cfg.Model.ContextTokens != 8192 {
		t.Errorf("settings not read: %+v", cfg.Model)
	}

	if cfg.Model.DraftNumPredict == nil || *cfg.Model.DraftNumPredict != 0 {
		t.Errorf("draft_num_predict 0 should be kept: %v", cfg.Model.DraftNumPredict)
	}

	def, _, _ := Load(write(t, `{}`))
	if def.Model.API != APIOpenAI || def.Model.Temperature != nil || def.Model.TopP != nil || def.Model.DraftNumPredict != nil || def.Model.ContextTokens != 32768 {
		t.Errorf("unexpected defaults: %+v", def.Model)
	}

	for _, bad := range []string{`{"model": {"temperature": 3}}`, `{"model": {"temperature": -1}}`,
		`{"model": {"top_p": 0}}`, `{"model": {"top_p": 1.5}}`, `{"model": {"context_tokens": -5}}`,
		`{"model": {"api": "ollama", "draft_num_predict": -1}}`, `{"model": {"api": "ollama", "num_batch": 0}}`,
		`{"model": {"api": "ollama", "keep_alive": "forever"}}`, `{"model": {"api": "ollama", "keep_alive": "30"}}`,
		`{"model": {"api": "ollama", "keep_alive": "-5m"}}`,
		`{"model": {"api": "olama"}}`} {
		if _, _, err := Load(write(t, bad)); err == nil {
			t.Errorf("%s should be rejected", bad)
		}
	}
}

func TestOllamaSettingsNeedOllamaAPI(t *testing.T) {
	for _, body := range []string{`{"model": {"draft_num_predict": 1}}`, `{"model": {"api": "openai", "draft_num_predict": 0}}`,
		`{"model": {"num_batch": 2048}}`, `{"model": {"keep_alive": "-1"}}`} {
		_, _, err := Load(write(t, body))
		if err == nil || !strings.Contains(err.Error(), `set model.api to "ollama"`) {
			t.Errorf("%s should be refused with a hint, got %v", body, err)
		}
	}
	if _, _, err := Load(write(t, `{"model": {"api": "ollama"}}`)); err != nil {
		t.Errorf("api ollama should not need draft_num_predict: %v", err)
	}
}

func TestHomeAndExplicitFolders(t *testing.T) {
	// A config that pins the workspace keeps it, while logs follow home.
	path := write(t, `{"home": "./state", "workspace": "./work"}`)
	cfg, _, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Dir(path)
	if cfg.Workspace != filepath.Join(dir, "work") || cfg.LogDir != filepath.Join(dir, "state", "logs") {
		t.Errorf("got workspace %s, logs %s", cfg.Workspace, cfg.LogDir)
	}

	// Chats and notes sit directly in home, so home must not be reachable
	// by plugins.
	for _, bad := range []string{
		`{"home": "./work/state", "workspace": "./work"}`,
		`{"home": "./work", "workspace": "./work"}`,
	} {
		if _, _, err := Load(write(t, bad)); err == nil || !strings.Contains(err.Error(), "inside the workspace") {
			t.Errorf("%s should be refused, got %v", bad, err)
		}
	}
	if _, _, err := Load(write(t, `{"home": ""}`)); err == nil {
		t.Error("an empty home should be refused")
	}
}

func TestTaskSettings(t *testing.T) {
	cfg, _, err := Load(write(t, `{"tasks": {"max_failures": 5, "confirm_schedules": false}}`))
	if err != nil {
		t.Fatal(err)
	}
	want := Tasks{MaxSchedules: 20, MaxQueued: 10, MinIntervalSeconds: 300, MinPromptIntervalSeconds: 900, MaxFailures: 5, ConfirmSchedules: false, KeepFinished: 200, PromptTimeoutSeconds: 7200, PluginTimeoutSeconds: 600, MaxPluginTimeoutSeconds: 7200, MaxProgressMessages: 10}
	if !reflect.DeepEqual(cfg.Tasks, want) {
		t.Errorf("got %+v, want %+v", cfg.Tasks, want)
	}
	if def, _, _ := Load(write(t, `{}`)); !def.Tasks.ConfirmSchedules {
		t.Error("schedules should need confirming unless the config says otherwise")
	}
	for _, bad := range []string{`{"max_failures": 0}`, `{"min_interval_seconds": 0}`, `{"max_schedules": -1}`, `{"max_queued": -1}`, `{"keep_finished": -1}`, `{"min_prompt_interval_seconds": 0}`, `{"prompt_timeout_seconds": 0}`, `{"chat_idle_seconds": -1}`} {
		if _, _, err := Load(write(t, `{"tasks": `+bad+`}`)); err == nil || !strings.Contains(err.Error(), "tasks.") {
			t.Errorf("%s should be refused, got %v", bad, err)
		}
	}
}

func TestWorkspaceMustNotReachTheTasksFolder(t *testing.T) {
	for _, workspace := range []string{"./igor-home/tasks", "./igor-home/tasks/schedules"} {
		if _, _, err := Load(write(t, `{"workspace": "`+workspace+`"}`)); err == nil || !strings.Contains(err.Error(), "tasks folder") {
			t.Errorf("workspace %s should be refused, got %v", workspace, err)
		}
	}
}

func TestKeepAliveAndNumBatch(t *testing.T) {
	for _, keep := range []string{"30m", "1h30m", "0", "-1", ""} {
		cfg, _, err := Load(write(t, `{"model": {"api": "ollama", "num_batch": 2048, "keep_alive": "`+keep+`"}}`))
		if err != nil {
			t.Errorf("keep_alive %q: %v", keep, err)
			continue
		}
		if cfg.Model.KeepAlive != keep || cfg.Model.NumBatch == nil || *cfg.Model.NumBatch != 2048 {
			t.Errorf("settings not read: %+v", cfg.Model)
		}
	}
}

func TestExtraBody(t *testing.T) {
	const provider = `{"data_collection": "deny", "order": ["b", "a"], "n": 12345678901234567890}`
	cfg, _, err := Load(write(t, `{"model": {"extra_body": {"provider": `+provider+`, "reasoning": {"effort": "low"}}}}`))
	if err != nil || len(cfg.Model.ExtraBody) != 2 || string(cfg.Model.ExtraBody["provider"]) != provider {
		t.Errorf("got %s, %v", cfg.Model.ExtraBody, err)
	}
	for field, want := range map[string]string{
		"model": "model.name", "messages": "fills in itself", "tools": "fills in itself", "stream": "fills in itself", "stream_options": "fills in itself",
		"reasoning_effort": "model.reasoning_effort", "temperature": "model.temperature", "top_p": "model.top_p",
		"Model": "model.name", "Temperature": "model.temperature", // the same to a server that ignores case
	} {
		_, _, err := Load(write(t, `{"model": {"extra_body": {"provider": {}, "`+field+`": null}}}`))
		if err == nil || !strings.Contains(err.Error(), `"`+field+`"`) || !strings.Contains(err.Error(), want) {
			t.Errorf("%s should be refused, got %v", field, err)
		}
	}
	if _, _, err := Load(write(t, `{"model": {"api": "ollama", "extra_body": {"provider": {}}}}`)); err == nil || !strings.Contains(err.Error(), `set model.api to "openai"`) {
		t.Errorf("Ollama's own API should be refused with a hint, got %v", err)
	}
	// As in the example config, where there is nothing to misunderstand.
	for _, empty := range []string{"{}", "null"} {
		if _, _, err := Load(write(t, `{"model": {"api": "ollama", "extra_body": `+empty+`}}`)); err != nil {
			t.Errorf("%s: %v", empty, err)
		}
	}
	if _, _, err := Load(write(t, `{"model": {"extra_body": [1]}}`)); err == nil {
		t.Error("a list should be refused")
	}
	if _, _, err := Load("../../igor.example.json"); err != nil {
		t.Errorf("the example config: %v", err)
	}
}

func TestPluginModeAndDisabledTools(t *testing.T) {
	cfg, _, err := Load(write(t, `{}`))
	if err != nil || cfg.PluginMode != PluginsFull || len(cfg.DisabledTools) != 0 {
		t.Errorf("defaults: %q, %v, %v", cfg.PluginMode, cfg.DisabledTools, err)
	}
	cfg, _, err = Load(write(t, `{"plugin_mode": "index", "disabled_tools": ["http_get", "svg_to_png"]}`))
	if err != nil || cfg.PluginMode != PluginsIndex || len(cfg.DisabledTools) != 2 {
		t.Errorf("got %q, %v, %v", cfg.PluginMode, cfg.DisabledTools, err)
	}

	for body, want := range map[string]string{
		`{"plugin_mode": "list"}`:            `plugin_mode must be "full" or "index", got "list"`,
		`{"disabled_tools": ["htp_get"]}`:    `"htp_get", which is not a built-in tool that can be turned off; these can be turned off: delete_file, `,
		`{"disabled_tools": ["run_plugin"]}`: `"run_plugin", which is not a built-in tool that can be turned off`,
		`{"disabled_tools": ["write_file"]}`: `cannot contain "write_file", because igor needs it`,
		`{"disabled_tools": ["read_file"]}`:  `cannot contain "read_file", because igor needs it`,
	} {
		if _, _, err := Load(write(t, body)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %s", body, err, want)
		}
	}
}

func TestAutoApprove(t *testing.T) {
	for body, want := range map[string]bool{
		`{}`: false, `{"tasks": {"auto_approve": []}}`: false, `{"tasks": {"auto_approve": null}}`: false,
		`{"tasks": {"auto_approve": ["plugin_changes"]}}`: true,
	} {
		cfg, _, err := Load(write(t, body))
		if err != nil || cfg.Tasks.AutoApproves(PluginChanges) != want || !cfg.Tasks.ConfirmSchedules {
			t.Errorf("%s: %v, %+v", body, err, cfg.Tasks)
		}
	}
	for _, bad := range []string{`["plugin_change"]`, `["plugin_changes", "all"]`, `[""]`} {
		_, _, err := Load(write(t, `{"tasks": {"auto_approve": `+bad+`}}`))
		if err == nil || !strings.Contains(err.Error(), `it can hold: "plugin_changes", "profile_changes"`) {
			t.Errorf("%s: %v", bad, err)
		}
	}
	for _, bad := range []string{`true`, `"plugin_changes"`} {
		if _, _, err := Load(write(t, `{"tasks": {"auto_approve": `+bad+`}}`)); err == nil {
			t.Errorf("%s is not a list and should be refused", bad)
		}
	}

	// A plugin could change a config file in the workspace, under any name.
	dir := t.TempDir()
	config := filepath.Join(dir, "work", "igor.json")
	os.MkdirAll(filepath.Dir(config), 0o755)
	os.WriteFile(config, []byte(`{"home": "../home", "workspace": ".", "tasks": {"auto_approve": ["plugin_changes"]}}`), 0o600)
	link := filepath.Join(dir, "igor.json")
	os.Symlink(config, link)
	os.WriteFile(filepath.Join(dir, "x"), nil, 0o600)
	if _, _, err := Load(config); err == nil || !strings.Contains(err.Error(), "inside the workspace") {
		t.Errorf("in the workspace: %v", err)
	}
	os.WriteFile(config, []byte(`{"home": "home", "workspace": "work", "tasks": {"auto_approve": ["plugin_changes"]}}`), 0o600)
	if _, _, err := Load(link); err == nil || !strings.Contains(err.Error(), "inside the workspace") {
		t.Errorf("through a link: %v", err)
	}
}

func TestSecretUseCanBeAutoApproved(t *testing.T) {
	cfg, _, err := Load(write(t, `{"tasks": {"auto_approve": ["secret_use"]}}`))
	if err != nil || !cfg.Tasks.AutoApproves(SecretUse) || cfg.Tasks.AutoApproves(PluginChanges) {
		t.Errorf("%v, %v", cfg.Tasks.AutoApprove, err)
	}
}

func TestFilesForSecretsAndPluginLogs(t *testing.T) {
	cfg, _, err := Load(write(t, `{"home": "h"}`))
	if err != nil || cfg.SecretsPath() != filepath.Join(cfg.Home, "secrets.json") || cfg.PluginLogDir() != filepath.Join(cfg.Home, "logs", "plugins") {
		t.Errorf("%s, %s, %v", cfg.SecretsPath(), cfg.PluginLogDir(), err)
	}
	if cfg, _, _ := Load(write(t, `{"log_dir": ""}`)); cfg.PluginLogDir() != "" {
		t.Errorf("with logging off: %q", cfg.PluginLogDir())
	}
	if _, _, err := Load(write(t, `{"home": "h", "workspace": "h/logs/plugins"}`)); err == nil {
		t.Error("plugins could read each other's logs there")
	}
}

func TestNotify(t *testing.T) {
	path := filepath.Join(t.TempDir(), "igor.json")
	for name, ok := range map[string]bool{"": true, "discord_notify": true, "none": true, "two words": false} {
		os.WriteFile(path, []byte(`{"tasks": {"notify": "`+name+`"}}`), 0o600)
		if _, _, err := Load(path); (err == nil) != ok {
			t.Errorf("%q: %v", name, err)
		}
	}
	tk := Tasks{Notify: "a"}
	if tk.NotifyThrough("") != "a" || tk.NotifyThrough("b") != "b" || tk.NotifyThrough("none") != "" {
		t.Error("wrong plugin")
	}
}

func TestPluginTimeout(t *testing.T) {
	for text, want := range map[string]int{
		`{}`: 600,
		`{"tasks": {"plugin_timeout_seconds": 20}}`:                                           20,
		`{"limits": {"tool_timeout_seconds": 1800}}`:                                          1800, // raised for long jobs, before there was this
		`{"limits": {"tool_timeout_seconds": 1800}, "tasks": {"plugin_timeout_seconds": 20}}`: 20,
		`{"limits": {"tool_timeout_seconds": 1800}, "tasks": {"max_failures": 2}}`:            1800,
		`{"tasks": {"plugin_timeout_seconds": 86400}}`:                                        86400,
		`{"tasks": {"plugin_timeout_seconds": 0}}`:                                            -1,
		`{"tasks": {"plugin_timeout_seconds": 600000}}`:                                       -1,
	} {
		cfg, _, err := Load(write(t, text))
		if want < 0 {
			if err == nil || !strings.Contains(err.Error(), "tasks.plugin_timeout_seconds must be at") {
				t.Errorf("%s: %v", text, err)
			}
		} else if err != nil || cfg.Tasks.PluginTimeoutSeconds != want {
			t.Errorf("%s: %d, %v", text, cfg.Tasks.PluginTimeoutSeconds, err)
		}
	}
}

func TestMaxPluginTimeout(t *testing.T) {
	for text, want := range map[string][2]int{ // the usual limit and the longest, or a zero for an error
		`{}`: {600, 7200},
		`{"tasks": {"plugin_timeout_seconds": 9000}}`:                                   {9000, 9000},
		`{"limits": {"tool_timeout_seconds": 9000}}`:                                    {9000, 9000},
		`{"tasks": {"max_plugin_timeout_seconds": 300}}`:                                {300, 300},
		`{"tasks": {"max_plugin_timeout_seconds": 20000}}`:                              {600, 20000},
		`{"tasks": {"plugin_timeout_seconds": 900, "max_plugin_timeout_seconds": 300}}`: {},
		`{"tasks": {"max_plugin_timeout_seconds": 0}}`:                                  {},
		`{"tasks": {"max_plugin_timeout_seconds": 90000}}`:                              {},
	} {
		cfg, _, err := Load(write(t, text))
		if want[0] == 0 {
			if err == nil || !strings.Contains(err.Error(), "tasks.max_plugin_timeout_seconds") {
				t.Errorf("%s: %v", text, err)
			}
		} else if got := [2]int{cfg.Tasks.PluginTimeoutSeconds, cfg.Tasks.MaxPluginTimeoutSeconds}; err != nil || got != want {
			t.Errorf("%s: %v, %v", text, got, err)
		}
	}
}
