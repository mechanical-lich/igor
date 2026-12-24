package config

import (
	"os"
	"path/filepath"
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
	if cfg.Workspace != filepath.Join(dir, "workspace") || cfg.LogDir != filepath.Join(dir, "logs") {
		t.Errorf("paths not resolved beside the config: %s, %s", cfg.Workspace, cfg.LogDir)
	}
}

func TestLogDirInsideWorkspaceIsRefused(t *testing.T) {
	for _, logDir := range []string{"./workspace/logs", "./workspace", "./other/../workspace/x"} {
		_, _, err := Load(write(t, `{"log_dir": "`+logDir+`"}`))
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
