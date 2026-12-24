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

// Model describes an OpenAI-compatible chat completions endpoint.
type Model struct {
	BaseURL string `json:"base_url"`
	Name    string `json:"name"`
	// APIKeyEnv names the environment variable holding the API key, so the
	// key itself never sits in the config file. May be unset for local models.
	APIKeyEnv string `json:"api_key_env"`
	// ReasoningEffort controls how much a thinking model reasons before it
	// answers: "none" turns thinking off, and other values such as "low" or
	// "high" depend on the model. Empty leaves the model's own default.
	ReasoningEffort string `json:"reasoning_effort"`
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
			BaseURL:   "http://localhost:11434/v1",
			Name:      "qwen2.5-coder",
			APIKeyEnv: "IGOR_API_KEY",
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
