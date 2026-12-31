//go:build unix

package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/config"
)

const secretValue = "s3cr3t-Value+42"

// withCommands opens a sandbox with these commands and the secret token.
func withCommands(t *testing.T, body string) *Sandbox {
	t.Helper()
	cfg := config.Default()
	cfg.Home = t.TempDir()
	cfg.Workspace = filepath.Join(cfg.Home, "workspace")
	os.WriteFile(cfg.SecretsPath(), []byte(`{"token": {"value": "`+secretValue+`"}, "tabbed": {"value": "with\ta tab in it"}}`), 0o600)
	if err := json.Unmarshal([]byte(body), &cfg.CommandsGiven); err != nil {
		t.Fatal(err)
	}
	if err := cfg.OpenCommands(); err != nil {
		t.Fatal(err)
	}
	sb, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sb.Close() })
	return sb
}

// script defines the command c, which runs this with sh. It takes any parameter p.
func script(text, more string) string {
	run, _ := json.Marshal([]string{"sh", "-c", text, "sh", "{p}"})
	return `{"c": {"description": "C.", "run": ` + string(run) + `, "params": {"p": {"description": "P.", "pattern": ".*", "default": ""}}` + more + `}}`
}

func TestSecretsInOutputAreBlanked(t *testing.T) {
	ctx := context.Background()
	for text, want := range map[string]string{
		"echo 'a " + secretValue + " b'":          "a [secret token] b\n",
		"printf 'with\\ta tab in it'":             "[secret tabbed]",
		"printf 's3cr3t-\\342\\200\\215Value+42'": "[secret token]", // with a zero-width joiner in it
		"printf " + secretValue + " | base64":     "[secret token]",
		"printf '\\033[2Jx\\r\\n\\ty'":            "\u241b[2Jx\n    y",
	} {
		got, err := withCommands(t, script(text, "")).RunCommand(ctx, "c", nil)
		if err != nil || !strings.Contains(got, want) || strings.Contains(got, "s3cr3t") {
			t.Errorf("%s: %q, %v", text, got, err)
		}
	}

	for text, want := range map[string]string{
		"echo out; echo 'bad " + secretValue + "\\033[2J' >&2; exit 4": "the command c failed with exit status 4. It wrote this to standard error:\nbad [secret token]",
		"echo inactive " + secretValue + "; exit 3":                    "It wrote nothing to standard error, and this to standard output:\ninactive [secret token]",
		"exit 1": "the command c failed with exit status 1, and wrote nothing",
		"i=0; while [ $i -lt 1000 ]; do printf 0123456789 >&2; i=$((i+1)); done; exit 1": "(cut here: the command wrote 10000 bytes, and this is only the beginning)",
	} {
		got, err := withCommands(t, script(text, "")).RunCommand(ctx, "c", nil)
		if got != "" || err == nil || !strings.Contains(err.Error(), want) || strings.ContainsAny(err.Error(), "\x1b") || strings.Contains(err.Error(), "s3cr3t") || len(err.Error()) > 4300 {
			t.Errorf("%s: %q, %v", text, got, err)
		}
	}
}

// Wherever the output is cut, no part of a secret is left at the end.
func TestCutOutputHoldsNoPartOfASecret(t *testing.T) {
	for max := 3; max <= 40; max++ {
		body, _ := json.Marshal(max)
		sb := withCommands(t, script("printf '12345 "+secretValue+secretValue+"'", `, "max_output_bytes": `+string(body)))
		got, err := sb.RunCommand(context.Background(), "c", nil)
		if err != nil || strings.Contains(got, "s3") {
			t.Errorf("%d: %q, %v", max, got, err)
		}
		if cut := strings.Contains(got, "cut here"); cut != (max < 36) {
			t.Errorf("%d: the mark: %v in %q", max, cut, got)
		}
	}
}

func TestASecretCannotBeGivenToACommand(t *testing.T) {
	sb := withCommands(t, script("echo ran", ""))
	for _, p := range []string{secretValue, "Bearer " + secretValue} {
		if got, err := sb.RunCommand(context.Background(), "c", map[string]any{"p": p}); err == nil || got != "" || !strings.Contains(err.Error(), "contains the secret token") {
			t.Errorf("%q, %v", got, err)
		}
	}
	// Nor is one repeated in the error about a value that is refused.
	if _, err := sb.RunCommand(context.Background(), "c", map[string]any{"p": secretValue + "\n"}); err == nil || strings.Contains(err.Error(), secretValue) {
		t.Errorf("got %v", err)
	}
	if _, err := sb.RunCommand(context.Background(), "c", map[string]any{secretValue: "x"}); err == nil || strings.Contains(err.Error(), secretValue) {
		t.Errorf("got %v", err)
	}
}

func TestConfirmingACommand(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	sb := withCommands(t, script("echo x >> "+ran+"; echo done", `, "confirm": true`))
	if _, err := sb.RunCommand(context.Background(), "c", nil); err == nil || !strings.Contains(err.Error(), "nobody here to ask") {
		t.Errorf("nobody: %v", err)
	}
	var asked CommandRun
	answer := errors.New("no")
	sb.ConfirmCommands(func(_ context.Context, run CommandRun) error { asked = run; return answer })
	if _, err := sb.RunCommand(context.Background(), "c", map[string]any{"p": "a;b"}); err != answer || !strings.HasSuffix(asked.Line, " sh 'a;b'") || !strings.HasPrefix(asked.Line, "/") {
		t.Errorf("refused: %v, %q", err, asked.Line)
	}
	asked = CommandRun{}
	if _, err := sb.RunCommand(context.Background(), "c", map[string]any{"p": "-x"}); err == nil || asked.Command != nil {
		t.Errorf("a refused value should not be asked about: %v", err)
	}
	if _, err := os.Stat(ran); err == nil {
		t.Error("it was run")
	}
	answer = nil
	if got, err := sb.RunCommand(context.Background(), "c", nil); err != nil || got != "done\n" {
		t.Errorf("approved: %q, %v", got, err)
	}
}
