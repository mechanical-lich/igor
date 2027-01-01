// Package config loads igor's settings.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mechanical-lich/igor/internal/commands"
	"github.com/mechanical-lich/igor/internal/paths"
)

// Config is everything igor needs to run. Zero values are replaced by the
// defaults from Default, so a config file only has to list what it changes.
type Config struct {
	// Home is igor's working folder. Everything igor creates lives in it:
	// the workspace, session logs, saved chats and notes. Keeping it in one
	// place makes it easy to back up, move or exclude from version control.
	Home string `json:"home"`
	// Workspace is the one folder igor's plugins may read and write. Left
	// out, it is the "workspace" folder inside Home.
	Workspace string `json:"workspace"`
	// LogDir is where session logs are written. It must be outside the
	// workspace so plugins can neither read nor alter them. Left out, it is
	// the "logs" folder inside Home; set to "" it disables logging.
	LogDir string `json:"log_dir"`
	Model  Model  `json:"model"`
	HTTP   HTTP   `json:"http"`
	Limits Limits `json:"limits"`
	Tasks  Tasks  `json:"tasks"`
	// PluginMode is how the model is told about workspace plugins: PluginsFull
	// or PluginsIndex.
	PluginMode string `json:"plugin_mode"`
	// DisabledTools names built-in tools that are neither offered to the model
	// nor callable. Every tool in the list costs prompt space on every request,
	// whether it is used or not.
	DisabledTools []string `json:"disabled_tools"`

	// Profile is the name of the profile in use. Once the config is loaded, the
	// settings that depend on the model are those of that profile.
	Profile string `json:"profile"`
	// Profiles are the models to choose from. There need not be any.
	Profiles map[string]Profile `json:"profiles"`
	// ApprovedServers are model servers that chats and tasks may move to without
	// asking the user, by address. It is not among the settings for tasks
	// because it is about chats as well, and not in Tasks.AutoApprove because
	// that lists kinds of change and this lists places.
	ApprovedServers []string `json:"approved_servers"`
	// WritePlugins is whether the model may write and change plugins, which a
	// profile or a role can turn off.
	WritePlugins bool `json:"-"`
	modelWrites  bool // the same without the role; see UseRole

	// Roles are purposes to use igor for, besides the built-in one. Role is the name
	// of the one that this config is for, or empty; see UseRole.
	Roles map[string]Role `json:"roles"`
	Role  string          `json:"-"`

	// CommandsGiven are the programs that plugins and the model may run, as the
	// file has them. They can be used once OpenCommands has checked them, and are
	// in Commands then.
	CommandsGiven commands.Definitions `json:"commands"`
	Commands      *commands.Set        `json:"-"`

	// PluginSources are repositories that plugins and libraries can be installed
	// from, besides the official one, which OfficialSource turns off.
	PluginSources  Sources `json:"plugin_sources"`
	OfficialSource bool    `json:"official_source"`

	// Destinations are the places that notifications can be sent to by name.
	Destinations Destinations `json:"destinations"`

	// Threads are plugins that report events, with what is done about those. The
	// section is called "threads"; PluginSources above are something else.
	Threads Threads `json:"threads"`

	baseDir string // the folder of the config file, which relative paths start from

	shared *Config // as it was before a profile was applied; nil without profiles
}

// Values for Config.PluginMode.
const (
	// PluginsFull puts every workspace plugin in the model's tool list, with
	// all its parameters described. The list changes when a plugin does, and
	// then the model server reads the whole conversation again.
	PluginsFull = "full"
	// PluginsIndex keeps them out of the tool list, which then never changes,
	// and gives the model one line about each in its instructions instead.
	PluginsIndex = "index"
)

// builtinTools lists the tools compiled into igor, and whether igor can work
// without each. They live in package plugin, which depends on this one, so the
// names are repeated here to let a misspelt one be reported when the config
// loads; a test in that package keeps the two in step.
//
// Two cannot be turned off, because making and mending plugins is how igor does
// anything it has no tool for: write_file is the only way to create one, and
// read_file the only way to see what an existing one says before replacing it.
var builtinTools = map[string]bool{
	"delete_file":    true,
	"export_csv":     true,
	"export_json":    true,
	"http_get":       true,
	"list_files":     true,
	"mermaid_to_svg": true,
	"query_csv":      true,
	"read_file":      false,
	"svg_to_png":     true,
	"write_file":     false,
}

// RunCommandTool is the tool with which the model runs a command. It is not a
// plugin, and only there if there are commands, but can be turned off like one.
const RunCommandTool = "run_command"

// hostTools are the tools of igor's that are not plugins. Package agent has them,
// and a test there keeps the two in step.
var hostTools = []string{
	RunCommandTool, "run_plugin", "describe_plugin", "previous_runs", "remember", "forget",
	"schedule_plugin", "schedule_prompt", "start_background_task", "list_tasks", "task_status", "cancel_task", "resume_schedule", "whats_new",
	"describe_library", "search_plugins", "install_plugin",
}

// HostTools returns those names, which a command cannot have.
func HostTools() []string { return slices.Clone(hostTools) }

// OpenCommands checks the commands in the config and finds their programs. igor
// and igor-server call it when they start, and igor-eval does not: without it
// there are no commands, whatever the file says.
func (c *Config) OpenCommands() error {
	set, err := commands.Load(c.CommandsGiven, c.Workspace, func(name string) bool {
		_, builtin := builtinTools[strings.ToLower(name)]
		return builtin || slices.Contains(hostTools, strings.ToLower(name))
	})
	if err != nil {
		return err
	}
	c.Commands = set
	if c.shared != nil {
		c.shared.Commands = set // for the other profiles
	}
	return nil
}

// CommandWarnings are things about the commands that the user should know, but
// that do not stop igor.
func (c *Config) CommandWarnings() []string {
	out := slices.Clone(c.Commands.Warnings())
	for _, cmd := range c.Commands.List() {
		var stopped []string
		if tool := time.Duration(c.Limits.ToolTimeoutSeconds) * time.Second; cmd.Timeout > tool {
			stopped = append(stopped, fmt.Sprintf("after %s when a model called it, the limit set by limits.tool_timeout_seconds", tool))
		}
		if job := time.Duration(c.Tasks.PluginTimeoutSeconds) * time.Second; cmd.Timeout > job {
			stopped = append(stopped, fmt.Sprintf("after %s when igor-server runs it as a job, the limit set by tasks.plugin_timeout_seconds, unless its schedule has another", job))
		}
		if len(stopped) > 0 {
			out = append(out, fmt.Sprintf("the command %q may run for %s, but a plugin that calls it is stopped %s", cmd.Name, cmd.Timeout, strings.Join(stopped, ", and ")))
		}
	}
	return out
}

// BuiltinTools returns the names that DisabledTools is checked against.
func BuiltinTools() []string { return slices.Sorted(maps.Keys(builtinTools)) }

func (c *Config) checkTools() error {
	if m := c.PluginMode; m != PluginsFull && m != PluginsIndex {
		return fmt.Errorf("plugin_mode must be %q or %q, got %q", PluginsFull, PluginsIndex, m)
	}
	for _, name := range c.DisabledTools {
		optional, known := builtinTools[name]
		if known && optional || name == RunCommandTool {
			continue
		}
		var allowed []string
		for _, tool := range BuiltinTools() {
			if builtinTools[tool] {
				allowed = append(allowed, tool)
			}
		}
		can := "; these can be turned off: " + strings.Join(append(allowed, RunCommandTool), ", ")
		if known {
			return fmt.Errorf("disabled_tools cannot contain %q, because igor needs it to write and change plugins%s", name, can)
		}
		return fmt.Errorf("disabled_tools contains %q, which is not a built-in tool that can be turned off%s", name, can)
	}
	return nil
}

// Tasks limits what can be queued and scheduled for igor-server to run
// without anyone at the prompt.
type Tasks struct {
	// MaxSchedules is how many recurring schedules may exist at once.
	MaxSchedules int `json:"max_schedules"`
	// MaxQueued is how many background prompt tasks may be waiting at once.
	// They need no approval, so without a limit a confused model could pile
	// up days of work while no server is running to show it.
	MaxQueued int `json:"max_queued"`
	// MinIntervalSeconds is the shortest allowed gap between runs of one
	// schedule, so a mistake cannot have something running every second.
	MinIntervalSeconds int `json:"min_interval_seconds"`
	// MinPromptIntervalSeconds is the same for a schedule that gives the model
	// a prompt, or has it summarize what a plugin returned. Each run can keep the model server busy for minutes, so it is
	// longer.
	MinPromptIntervalSeconds int `json:"min_prompt_interval_seconds"`
	// MaxFailures is how many runs in a row may fail before a schedule is
	// paused rather than left to fail for ever.
	MaxFailures int `json:"max_failures"`
	// ConfirmSchedules makes igor ask the user before the model creates a
	// recurring schedule. A schedule keeps acting after the chat that made
	// it has ended, so this is on by default.
	ConfirmSchedules bool `json:"confirm_schedules"`
	// AutoApprove names the kinds of change to something already approved that
	// are accepted without asking the user again. It is empty by default, and
	// says nothing about creating schedules, which ConfirmSchedules does.
	AutoApprove []Change `json:"auto_approve"`
	// KeepFinished is how many finished task records to keep; older ones
	// are deleted by the server.
	KeepFinished int `json:"keep_finished"`
	// PromptTimeoutSeconds is how long a prompt task may run in all. Requests
	// to a model have no time limit of their own, because a slow local model
	// can rightly take many minutes, so without this one stuck request would
	// hold up every schedule until someone noticed.
	PromptTimeoutSeconds int `json:"prompt_timeout_seconds"`
	// PluginTimeoutSeconds is how long a plugin may run that igor-server runs as a
	// job of its own, and not as a tool that a model called: Limits has the limit for
	// that, which has to be short, as somebody is waiting. A job may be long, but it
	// holds up every other plugin job. Left out of the config, it is the default or
	// the limit for tools, whichever is longer.
	PluginTimeoutSeconds int `json:"plugin_timeout_seconds"`
	// MaxPluginTimeoutSeconds is the most that a schedule may ask for in place of
	// that. Left out, it is the default or PluginTimeoutSeconds, whichever is longer.
	MaxPluginTimeoutSeconds int `json:"max_plugin_timeout_seconds"`
	// ChatIdleSeconds holds prompt tasks back until no chat has been used for
	// this long. On a local model a task's requests make the server forget the
	// chat it has read, so the chat's next turn has to wait while it is read
	// again. 0, the default, lets tasks start at any time.
	ChatIdleSeconds int `json:"chat_idle_seconds"`
	// Notify names the destination or notification plugin that the outcome of scheduled
	// and background work is sent to or through if the work names none. Empty means that
	// such work is not sent anywhere.
	Notify string `json:"notify"`
	// MaxProgressMessages is how many messages the plugins of one run may send with
	// notify() while it goes on, so that a loop cannot flood a channel.
	MaxProgressMessages int `json:"max_progress_messages"`
}

// NoNotify is what work gives in place of a notification plugin so that nothing is
// sent, whatever the default.
const NoNotify = "none"

// DefaultNotify is what the user gives to go back to the default.
const DefaultNotify = "default"

// NotifyThrough returns the destination or notification plugin for work that names this one, which
// may be empty, or "" if nothing is to be sent.
func (t *Tasks) NotifyThrough(named string) string {
	if named == "" {
		named = t.Notify
	}
	if named == NoNotify {
		return ""
	}
	return named
}

// toolNameRE is the same as that for the names of plugins.
var toolNameRE = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// TaskDir is where queued, running and finished tasks and schedules live.
func (c *Config) TaskDir() string { return filepath.Join(c.Home, "tasks") }

// ServerLockPath is the file a running igor-server keeps locked. It stops a
// second server from starting and tells the chat whether there is one.
func (c *Config) ServerLockPath() string { return filepath.Join(c.Home, "server.lock") }

// maxPluginTimeout is more than any job should take, and catches a value that was
// meant in milliseconds.
const maxPluginTimeout = 24 * 60 * 60

func (t *Tasks) validate() error {
	for _, s := range []struct {
		name       string
		value, min int
	}{
		{"max_schedules", t.MaxSchedules, 0},
		{"max_queued", t.MaxQueued, 0},
		{"min_interval_seconds", t.MinIntervalSeconds, 1},
		{"min_prompt_interval_seconds", t.MinPromptIntervalSeconds, 1},
		{"max_failures", t.MaxFailures, 1},
		{"keep_finished", t.KeepFinished, 0},
		{"prompt_timeout_seconds", t.PromptTimeoutSeconds, 1},
		{"max_plugin_timeout_seconds", t.MaxPluginTimeoutSeconds, 1},
		{"plugin_timeout_seconds", t.PluginTimeoutSeconds, 1},
		{"chat_idle_seconds", t.ChatIdleSeconds, 0},
		{"max_progress_messages", t.MaxProgressMessages, 0},
	} {
		if s.value < s.min {
			return fmt.Errorf("tasks.%s must be at least %d, got %d", s.name, s.min, s.value)
		}
	}
	if t.PluginTimeoutSeconds > maxPluginTimeout {
		return fmt.Errorf("tasks.plugin_timeout_seconds must be at most %d, which is a day, got %d", maxPluginTimeout, t.PluginTimeoutSeconds)
	}
	if t.MaxPluginTimeoutSeconds > maxPluginTimeout {
		return fmt.Errorf("tasks.max_plugin_timeout_seconds must be at most %d, which is a day, got %d", maxPluginTimeout, t.MaxPluginTimeoutSeconds)
	}
	if t.PluginTimeoutSeconds > t.MaxPluginTimeoutSeconds {
		return fmt.Errorf("tasks.plugin_timeout_seconds is %d, which is more than tasks.max_plugin_timeout_seconds, %d", t.PluginTimeoutSeconds, t.MaxPluginTimeoutSeconds)
	}
	if t.Notify != "" && !toolNameRE.MatchString(t.Notify) {
		return fmt.Errorf("tasks.notify must be the name of a destination or a notification plugin, got %q", t.Notify)
	}
	return nil
}

// Values for Model.API.
const (
	APIOpenAI = "openai" // chat completions, as served by most model servers
	APIOllama = "ollama" // Ollama's own /api/chat
)

// Model describes a chat model endpoint.
type Model struct {
	// API is which protocol the server speaks: APIOpenAI or APIOllama. Ollama
	// serves both, but only its own accepts DraftNumPredict,
	// NumBatch and KeepAlive.
	API     string `json:"api"`
	BaseURL string `json:"base_url"`
	Name    string `json:"name"`
	// APIKeyEnv names the environment variable holding the API key, so the
	// key itself never sits in the config file. May be unset for local models.
	APIKeyEnv string `json:"api_key_env"`
	// ReasoningEffort controls how much a thinking model reasons before it
	// answers: "none" turns thinking off, and other values such as "low" or
	// "high" depend on the model. Empty leaves the model's own default.
	ReasoningEffort string `json:"reasoning_effort"`
	// Temperature and TopP control how varied the model's output is. Lower
	// values make it more repeatable. Unset leaves the server's own defaults.
	Temperature *float64 `json:"temperature"`
	TopP        *float64 `json:"top_p"`
	// ExtraBody is added to the top level of every chat request, for options of
	// a server or provider that igor has no setting for. The values are passed
	// on as they are. It needs API to be APIOpenAI, and cannot hold the fields
	// igor fills in itself.
	ExtraBody map[string]json.RawMessage `json:"extra_body"`
	// DraftNumPredict is how many tokens Ollama guesses ahead with speculative
	// decoding; 0 turns guessing off. It needs API to be APIOllama. Unset
	// leaves the model's default.
	DraftNumPredict *int `json:"draft_num_predict"`
	// NumBatch is how many prompt tokens Ollama reads at once. Larger
	// reads long text faster, but uses more memory and makes Ollama re-read
	// more of a cached prompt. It needs API to be APIOllama. Unset leaves the
	// model's default.
	NumBatch *int `json:"num_batch"`
	// KeepAlive is how long Ollama keeps the model loaded after a request: a
	// duration such as "30m", "0" to unload at once, or "-1" to keep it loaded
	// until the server restarts. It needs API to be APIOllama. Empty leaves
	// the server's default.
	KeepAlive string `json:"keep_alive"`
	// ContextTokens is the size of the model's context window. igor trims the
	// conversation to stay inside it. With APIOllama igor also tells the server
	// to use this size. The other API has no way to say so, and it has to match
	// what the server uses: too high and the server silently drops the oldest
	// text, too low and igor forgets sooner than it needs to. 0 turns trimming
	// off and leaves the size to the server.
	ContextTokens int `json:"context_tokens"`
}

// checkExtraBody refuses extra fields that would fight with igor's own. Two
// values for one field would leave it to the server which of them counts.
func (m *Model) checkExtraBody() error {
	if len(m.ExtraBody) == 0 {
		return nil
	}
	if m.API != APIOpenAI {
		return fmt.Errorf("model.extra_body only works with OpenAI-compatible servers: set model.api to %q, or remove extra_body", APIOpenAI)
	}
	for _, name := range slices.Sorted(maps.Keys(m.ExtraBody)) {
		// Some servers do not tell upper case from lower.
		switch field := strings.ToLower(name); field {
		case "model":
			return fmt.Errorf("model.extra_body cannot contain %q: use the setting model.name instead", name)
		case "reasoning_effort", "temperature", "top_p":
			return fmt.Errorf("model.extra_body cannot contain %q: use the setting model.%s instead", name, field)
		case "messages", "tools", "stream", "stream_options":
			return fmt.Errorf("model.extra_body cannot contain %q, which igor fills in itself", name)
		}
	}
	return nil
}

// HTTP controls what plugins may reach over the network.
type HTTP struct {
	// AllowHosts limits requests to these host names. Empty allows any
	// public host.
	AllowHosts []string `json:"allow_hosts"`
	// AllowPrivate permits loopback, private-network and link-local
	// addresses. Off by default so plugins cannot reach local services.
	AllowPrivate   bool  `json:"allow_private"`
	TimeoutSeconds int   `json:"timeout_seconds"`
	MaxBodyBytes   int64 `json:"max_body_bytes"`
}

// Limits bound how much work one turn or one tool call may do.
type Limits struct {
	MaxSteps           int   `json:"max_steps"`            // model round trips per user message
	ToolTimeoutSeconds int   `json:"tool_timeout_seconds"` // wall clock per tool call
	MaxIterations      int   `json:"max_iterations"`       // loop iterations per tool call
	MaxToolOutput      int   `json:"max_tool_output"`      // characters of tool result sent to the model
	MaxFileBytes       int64 `json:"max_file_bytes"`       // largest file a plugin may read or write
}

// Change is a kind of change that Tasks.AutoApprove can name. A new kind needs a
// constant here and a place in changes.
type Change string

// PluginChanges is a scheduled plugin, or a script it imports, no longer being
// the version that was approved.
const PluginChanges Change = "plugin_changes"

// ProfileChanges is the profile of a scheduled prompt going to another server or
// model than when it was approved. Target says what counts.
const ProfileChanges Change = "profile_changes"

// SecretUse is a plugin, or a new version of one, using a secret for the first
// time. It never covers a plugin with a warning that the value could be read.
const SecretUse Change = "secret_use"

var changes = []Change{PluginChanges, ProfileChanges, SecretUse}

// AutoApproves reports whether a kind of change is accepted without asking.
func (t *Tasks) AutoApproves(kind Change) bool { return slices.Contains(t.AutoApprove, kind) }

func (t *Tasks) checkAutoApprove() error {
	for _, kind := range t.AutoApprove {
		if !slices.Contains(changes, kind) {
			var valid []string
			for _, c := range changes {
				valid = append(valid, strconv.Quote(string(c)))
			}
			return fmt.Errorf("tasks.auto_approve does not know %q; it can hold: %s", kind, strings.Join(valid, ", "))
		}
	}
	return nil
}

// Default returns the settings used when no config file overrides them.
func Default() Config {
	return Config{
		Home:       "./igor-home",
		PluginMode: PluginsFull,

		WritePlugins: true,

		OfficialSource: true,
		Model: Model{
			API:       APIOpenAI,
			BaseURL:   "http://localhost:11434/v1",
			Name:      "qwen2.5-coder",
			APIKeyEnv: "IGOR_API_KEY",

			ContextTokens: 32768,
		},
		HTTP: HTTP{
			TimeoutSeconds: 30,
			MaxBodyBytes:   1 << 20,
		},
		Limits: Limits{
			MaxSteps:           20,
			ToolTimeoutSeconds: 60,
			MaxIterations:      1_000_000,
			MaxToolOutput:      6_000,
			MaxFileBytes:       1 << 20,
		},
		Tasks: Tasks{
			MaxSchedules:       20,
			MaxQueued:          10,
			MinIntervalSeconds: 300,
			MaxFailures:        3,
			ConfirmSchedules:   true,
			KeepFinished:       200,

			MinPromptIntervalSeconds: 900,

			PromptTimeoutSeconds: 7200,
			PluginTimeoutSeconds: 600,

			MaxPluginTimeoutSeconds: 7200,

			MaxProgressMessages: 10,
		},
	}
}

// Load reads the config at path on top of the defaults. A missing file is not
// an error: the defaults are returned and found is false.
func Load(path string) (cfg Config, found bool, err error) { return LoadProfile(path, "") }

// LoadProfile is Load with a profile to use in place of the one the file names.
// It may be empty.
func LoadProfile(path, profile string) (cfg Config, found bool, err error) {
	cfg = Default()

	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		if err := cfg.resolve(".", false); err != nil {
			return cfg, false, err
		}
		return cfg, false, cfg.chooseProfile(profile, false)
	}
	if err != nil {
		return cfg, false, err
	}

	if err := checkOldSections(data); err != nil {
		return cfg, true, fmt.Errorf("%s: %w", path, err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, true, fmt.Errorf("%s: %w", path, err)
	}

	// An empty log_dir means "no logging", which is different from leaving
	// it out, so find out which the file did.
	var present map[string]json.RawMessage
	_ = json.Unmarshal(data, &present)
	_, logDirSet := present["log_dir"]
	var model map[string]json.RawMessage
	_ = json.Unmarshal(present["model"], &model)
	_, modelNamed := model["name"]

	var given map[string]json.RawMessage
	_ = json.Unmarshal(present["tasks"], &given)
	_, maxSet := given["max_plugin_timeout_seconds"]
	if _, set := given["plugin_timeout_seconds"]; !set {
		// Before there was this setting, the other was the one to raise for a long job.
		cfg.Tasks.PluginTimeoutSeconds = max(cfg.Tasks.PluginTimeoutSeconds, min(cfg.Limits.ToolTimeoutSeconds, maxPluginTimeout))
		if maxSet {
			cfg.Tasks.PluginTimeoutSeconds = min(cfg.Tasks.PluginTimeoutSeconds, cfg.Tasks.MaxPluginTimeoutSeconds)
		}
	}
	if !maxSet {
		cfg.Tasks.MaxPluginTimeoutSeconds = max(cfg.Tasks.MaxPluginTimeoutSeconds, min(cfg.Tasks.PluginTimeoutSeconds, maxPluginTimeout))
	}

	if err := cfg.resolve(filepath.Dir(path), logDirSet); err != nil {
		return cfg, true, err
	}
	// The roles are part of what every profile shares, so they come first.
	if len(cfg.Roles) > 0 && (inside(realPath(cfg.Workspace), realPath(path)) || paths.Within(cfg.Workspace, path)) {
		return cfg, true, fmt.Errorf("roles cannot be defined in a config file inside the workspace %s, where plugins could change it; move %s somewhere else", cfg.Workspace, path)
	}
	if err := cfg.checkRoles(); err != nil {
		return cfg, true, err
	}
	if err := cfg.chooseProfile(profile, modelNamed); err != nil {
		return cfg, true, err
	}
	// Otherwise a plugin could turn them on.
	if (len(cfg.Tasks.AutoApprove) > 0 || len(cfg.ApprovedServers) > 0) && inside(realPath(cfg.Workspace), realPath(path)) {
		return cfg, true, fmt.Errorf("tasks.auto_approve and approved_servers cannot be used with a config file inside the workspace %s, where plugins could change it; move %s somewhere else", cfg.Workspace, path)
	}
	// The same goes for commands: a plugin could define one of its own.
	if len(cfg.CommandsGiven) > 0 && (inside(realPath(cfg.Workspace), realPath(path)) || paths.Within(cfg.Workspace, path)) {
		return cfg, true, fmt.Errorf("commands cannot be defined in a config file inside the workspace %s, where plugins could change it; move %s somewhere else", cfg.Workspace, path)
	}
	// And for sources: a plugin could add its own.
	if len(cfg.PluginSources) > 0 && (inside(realPath(cfg.Workspace), realPath(path)) || paths.Within(cfg.Workspace, path)) {
		return cfg, true, fmt.Errorf("plugin_sources cannot be used with a config file inside the workspace %s, where plugins could change it; move %s somewhere else", cfg.Workspace, path)
	}
	// And for destinations: a plugin could have results sent to a place of its own.
	if len(cfg.Destinations) > 0 && (inside(realPath(cfg.Workspace), realPath(path)) || paths.Within(cfg.Workspace, path)) {
		return cfg, true, fmt.Errorf("destinations cannot be defined in a config file inside the workspace %s, where plugins could change it; move %s somewhere else", cfg.Workspace, path)
	}
	// And for event threads: a plugin could have itself run without end, or choose what
	// its events do.
	if len(cfg.Threads) > 0 && (inside(realPath(cfg.Workspace), realPath(path)) || paths.Within(cfg.Workspace, path)) {
		return cfg, true, fmt.Errorf("threads cannot be defined in a config file inside the workspace %s, where plugins could change it; move %s somewhere else", cfg.Workspace, path)
	}
	return cfg, true, nil
}

// ChatDir is where saved conversations are kept.
func (c *Config) ChatDir() string { return filepath.Join(c.Home, "chats") }

// ConversationDir is where the conversations of one thread are kept, with the people who
// write to igor through it. They are not among the user's own chats.
func (c *Config) ConversationDir(thread string) string {
	return filepath.Join(c.Home, "conversations", thread)
}

// NotesPath is the file holding what the user has asked igor to remember.
func (c *Config) NotesPath() string { return filepath.Join(c.Home, "notes.md") }

// SecretsPath is the file in which the user keeps keys that plugins may use.
func (c *Config) SecretsPath() string { return filepath.Join(c.Home, "secrets.json") }

// PluginLogDir is where the lines that plugins log are kept. It is empty if
// logging is turned off.
func (c *Config) PluginLogDir() string {
	if c.LogDir == "" {
		return ""
	}
	return filepath.Join(c.LogDir, "plugins")
}

// inside reports whether path is dir itself or somewhere beneath it.
func inside(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}

// realPath is where a path leads once symlinks are followed, as far as it exists.
func realPath(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	if full, err := filepath.Abs(path); err == nil {
		path = full
	}
	return path
}

// resolve fills in the folders that default to places inside Home, makes
// every path absolute relative to the config file, and checks that nothing
// igor needs to keep from plugins sits inside the workspace. logDirSet says
// whether the config file gave log_dir explicitly.
func (c *Config) resolve(baseDir string, logDirSet bool) error {
	if c.Home == "" {
		return errors.New("home must not be empty")
	}
	var err error
	c.baseDir = baseDir
	if c.Home, err = absolute(baseDir, c.Home); err != nil {
		return err
	}
	if c.Workspace == "" {
		c.Workspace = filepath.Join(c.Home, "workspace")
	} else if c.Workspace, err = absolute(baseDir, c.Workspace); err != nil {
		return err
	}
	// Plugins can read and write everything in the workspace, so chats and
	// notes, which live directly in Home, must not be reachable from it.
	if inside(c.Workspace, c.Home) {
		return fmt.Errorf("home %s is inside the workspace %s; plugins could read saved chats and notes there", c.Home, c.Workspace)
	}
	// The same goes for a workspace pointed at the tasks folder or above or
	// below it: a plugin that could write a schedule could approve itself.
	if inside(c.Workspace, c.TaskDir()) || inside(c.TaskDir(), c.Workspace) {
		return fmt.Errorf("the workspace %s overlaps the tasks folder %s; plugins could schedule work there", c.Workspace, c.TaskDir())
	}
	// And what people write to igor through a chat service is not for plugins to change.
	if all := filepath.Dir(c.ConversationDir("x")); inside(c.Workspace, all) || inside(all, c.Workspace) {
		return fmt.Errorf("the workspace %s overlaps the folder %s, where igor keeps what people write to it; plugins could change that there", c.Workspace, all)
	}
	// And for the record of what was installed from where.
	if inside(c.Workspace, c.SourceDir()) || inside(c.SourceDir(), c.Workspace) {
		return fmt.Errorf("the workspace %s overlaps the folder %s, where igor keeps what it knows of plugin sources; plugins could change that there", c.Workspace, c.SourceDir())
	}
	if err := c.checkSources(); err != nil {
		return err
	}
	if err := c.Tasks.validate(); err != nil {
		return err
	}
	if err := c.Tasks.checkAutoApprove(); err != nil {
		return err
	}
	if err := c.checkServers(); err != nil {
		return err
	}
	if err := c.checkTools(); err != nil {
		return err
	}
	if err := c.checkDestinations(); err != nil {
		return err
	}
	if err := c.checkThreads(); err != nil {
		return err
	}
	if !logDirSet && c.LogDir == "" {
		c.LogDir = filepath.Join(c.Home, "logs")
	}
	if c.LogDir == "" {
		return nil
	}
	if c.LogDir, err = absolute(baseDir, c.LogDir); err != nil {
		return err
	}
	if inside(c.Workspace, c.LogDir) {
		return fmt.Errorf("log_dir %s is inside the workspace; plugins could read and change the logs there", c.LogDir)
	}
	if inside(c.PluginLogDir(), c.Workspace) {
		return fmt.Errorf("the workspace %s is inside the folder for plugin logs, %s; plugins could read and change them there", c.Workspace, c.PluginLogDir())
	}
	return nil
}

// checkModel looks for mistakes in the model settings.
func (c *Config) checkModel() error {
	if t := c.Model.Temperature; t != nil && (*t < 0 || *t > 2) {
		return fmt.Errorf("model.temperature must be between 0 and 2, got %v", *t)
	}
	if p := c.Model.TopP; p != nil && (*p <= 0 || *p > 1) {
		return fmt.Errorf("model.top_p must be above 0 and at most 1, got %v", *p)
	}
	if a := c.Model.API; a != APIOpenAI && a != APIOllama {
		return fmt.Errorf("model.api must be %q or %q, got %q", APIOpenAI, APIOllama, a)
	}
	for _, s := range []struct {
		name string
		set  bool
	}{
		{"draft_num_predict", c.Model.DraftNumPredict != nil},
		{"num_batch", c.Model.NumBatch != nil},
		{"keep_alive", c.Model.KeepAlive != ""},
	} {
		if s.set && c.Model.API != APIOllama {
			return fmt.Errorf("model.%s only works with Ollama's own API: set model.api to %q, or remove %s", s.name, APIOllama, s.name)
		}
	}
	if err := c.Model.checkExtraBody(); err != nil {
		return err
	}
	if d := c.Model.DraftNumPredict; d != nil && *d < 0 {
		return fmt.Errorf("model.draft_num_predict must not be negative, got %d", *d)
	}
	if b := c.Model.NumBatch; b != nil && *b < 1 {
		return fmt.Errorf("model.num_batch must be at least 1, got %d", *b)
	}
	if k := c.Model.KeepAlive; k != "" && k != "0" && k != "-1" {
		if d, err := time.ParseDuration(k); err != nil || d < 0 {
			return fmt.Errorf(`model.keep_alive must be a duration such as "30m", "0" to unload at once, or "-1" to stay loaded, got %q`, k)
		}
	}
	if c.Model.ContextTokens < 0 {
		return fmt.Errorf("model.context_tokens must not be negative")
	}
	return nil
}

func absolute(baseDir, path string) (string, error) {
	if !filepath.IsAbs(path) {
		path = filepath.Join(baseDir, path)
	}
	return filepath.Abs(path)
}
