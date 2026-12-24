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
)

// Config is everything igor needs to run. Zero values are replaced by the
// defaults from Default, so a config file only has to list what it changes.
type Config struct {
	// Workspace is the one folder igor's plugins may read and write.
	Workspace string `json:"workspace"`
	// LogDir is where session logs are written. It must be outside the
	// workspace so plugins can neither read nor alter them. Empty disables
	// logging.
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
	// serves both, but only its own accepts DraftNumPredict.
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
		Workspace: "./workspace",
		LogDir:    "./logs",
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
		return cfg, false, cfg.resolve(".")
	}
	if err != nil {
		return cfg, false, err
	}

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return cfg, true, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, true, cfg.resolve(filepath.Dir(path))
}

// resolve makes the workspace and log paths absolute, relative to the config
// file, and checks that the log folder is not inside the workspace.
func (c *Config) resolve(baseDir string) error {
	if c.Workspace == "" {
		return errors.New("workspace must not be empty")
	}
	var err error
	if c.Workspace, err = absolute(baseDir, c.Workspace); err != nil {
		return err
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
	if d := c.Model.DraftNumPredict; d != nil {
		if c.Model.API != APIOllama {
			return fmt.Errorf("model.draft_num_predict only works with Ollama's own API: set model.api to %q, or remove draft_num_predict", APIOllama)
		}
		if *d < 0 {
			return fmt.Errorf("model.draft_num_predict must not be negative, got %d", *d)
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
	if rel, err := filepath.Rel(c.Workspace, c.LogDir); err == nil && filepath.IsLocal(rel) {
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
