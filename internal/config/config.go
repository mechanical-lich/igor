// Package config loads igor's settings.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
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
	// ContextTokens is the size of the model's context window as the server
	// runs it. igor trims the conversation to stay inside it. It should match
	// the server: too high and the server silently drops the oldest text,
	// too low and igor forgets sooner than it needs to. 0 turns trimming off.
	ContextTokens int `json:"context_tokens"`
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

// Default returns the settings used when no config file overrides them.
func Default() Config {
	return Config{
		Home: "./igor-home",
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
	}
}

// Load reads the config at path on top of the defaults. A missing file is not
// an error: the defaults are returned and found is false.
func Load(path string) (cfg Config, found bool, err error) {
	cfg = Default()

	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return cfg, false, cfg.resolve(".", false)
	}
	if err != nil {
		return cfg, false, err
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

	return cfg, true, cfg.resolve(filepath.Dir(path), logDirSet)
}

// ChatDir is where saved conversations are kept.
func (c *Config) ChatDir() string { return filepath.Join(c.Home, "chats") }

// NotesPath is the file holding what the user has asked igor to remember.
func (c *Config) NotesPath() string { return filepath.Join(c.Home, "notes.md") }

// inside reports whether path is dir itself or somewhere beneath it.
func inside(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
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
	if !logDirSet && c.LogDir == "" {
		c.LogDir = filepath.Join(c.Home, "logs")
	}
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
	if c.LogDir == "" {
		return nil
	}
	if c.LogDir, err = absolute(baseDir, c.LogDir); err != nil {
		return err
	}
	if inside(c.Workspace, c.LogDir) {
		return fmt.Errorf("log_dir %s is inside the workspace; plugins could read and change the logs there", c.LogDir)
	}
	return nil
}

func absolute(baseDir, path string) (string, error) {
	if !filepath.IsAbs(path) {
		path = filepath.Join(baseDir, path)
	}
	return filepath.Abs(path)
}
