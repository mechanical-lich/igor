//go:build unix

package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/sandbox"
)

func withCommands(t *testing.T, commands string, edit func(*config.Config)) *secretRig {
	t.Helper()
	cfg := config.Default()
	cfg.Home = t.TempDir()
	cfg.Workspace = filepath.Join(cfg.Home, "workspace")
	os.WriteFile(filepath.Join(cfg.Home, "secrets.json"), []byte(twoSecrets), 0o600)
	if edit != nil {
		edit(&cfg)
	}
	if err := json.Unmarshal([]byte(commands), &cfg.CommandsGiven); err != nil {
		t.Fatal(err)
	}
	if err := cfg.OpenCommands(); err != nil {
		t.Fatal(err)
	}
	sb, err := sandbox.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sb.Close() })
	reg, err := Open(sb, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return &secretRig{reg, t, cfg}
}

const helloAndUnit = `{
	"hello": {"description": "Says hello.", "run": ["echo", "hello"]},
	"unit": {"description": "Shows a unit.", "run": ["printf", "<%s>", "{name}.service", "{n}"], "params": {
		"name": {"description": "Which.", "choices": ["nginx", "sshd"]}, "n": {"description": "How many.", "type": "number", "default": 5}}},
	"ask": {"description": "Asks.", "run": ["echo", "asked"], "confirm": true}}`

func TestCommandInAPlugin(t *testing.T) {
	r := withCommands(t, helloAndUnit, nil)
	for body, want := range map[string]string{
		`return command("hello")`:                            "hello\n",
		`return command("hello", {})`:                        "hello\n",
		`return COMMAND("unit", {"name": "nginx", "n": 20})`: "<nginx.service><20>",
		`return command("unit", {"name": "sshd"})`:           "<sshd.service><5>",
		"try\nreturn command(\"unit\", {\"name\": \"x\"})\ncatch e\nreturn \"caught \" + e\nend try": "caught ",
	} {
		r.plugin(body)
		if got, err := r.Call(context.Background(), "p", ""); err != nil || !strings.HasPrefix(got, want) {
			t.Errorf("%s: %q, %v", body, got, err)
		}
	}
	for body, want := range map[string]string{
		`return command("unit", {"name": "x; reboot"})`: `the parameter "name" does not accept "x; reboot". It accepts one of "nginx", "sshd"`,
		`return command("unit")`:                        `needs the parameter "name"`,
		`return command("nosuch")`:                      `no command named "nosuch". The ones there are: ask, hello, unit`,
		`return command("he" + "llo")`:                  "has to be written out in the code",
		"let n = \"hello\"\nreturn command(n)":          "has to be written out in the code",
		`return command("hello", "x")`:                  "expects the parameters as a map",
		`return command("ask")`:                         "nobody here to ask",
	} {
		r.plugin(body)
		if got, err := r.Call(context.Background(), "p", ""); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %q, %v", body, got, err)
		}
	}

	// Not while a plugin is loaded, which happens without anyone having asked.
	r.put("plugins/p.bas", "function manifest()\nreturn {\"description\": command(\"hello\")}\nendfunction\nfunction run(args)\nendfunction\n")
	r.Reload()
	if got := r.Errors()["p.bas"]; !strings.Contains(got, "only be run while run is running") {
		t.Errorf("in manifest: %q", got)
	}
	none := withCommands(t, `{}`, nil)
	none.plugin(`return command("hello")`)
	if _, err := none.Call(context.Background(), "p", ""); err == nil || !strings.Contains(err.Error(), "Only the user can add one") {
		t.Errorf("with none defined: %v", err)
	}
}

func TestWhichCommandsAPluginUses(t *testing.T) {
	r := withCommands(t, helloAndUnit, nil)
	r.put("plugins/lib/a.bas", "import \"b\"\nfunction greet()\nreturn command(\"hello\")\nendfunction\n")
	r.put("plugins/lib/b.bas", "function both()\nreturn command(\"unit\", {\"name\": \"nginx\"})\nendfunction\n")
	tool := r.plugin("' command(\"ask\")\nlet x = \"command(\\\"ask\\\")\"\nreturn greet() + both() + command(\"hello\")")
	if len(tool.Commands()) != 1 {
		t.Errorf("without the import: %q", tool.Commands())
	}
	r.put("plugins/p.bas", "import \"a\"\n"+mustText(tool))
	r.Reload()
	tool, _ = r.Lookup("p")
	if want := []string{"hello", "unit"}; !slices.Equal(tool.Commands(), want) || !slices.Equal(CommandsOf(tool.Version()), want) {
		t.Errorf("got %q and %q", tool.Commands(), CommandsOf(tool.Version()))
	}
	if got, err := r.Call(context.Background(), "p", ""); err != nil || got != "hello\n<nginx.service><5>hello\n" {
		t.Errorf("got %q, %v", got, err)
	}
	if v := r.WithCommands(tool.Version()); len(v.Commands) != 2 || v.Commands[0].Name != "hello" || !v.Intact() {
		t.Errorf("got %+v", v.Commands)
	}

	// A plugin from before there were commands may have a function of that name.
	own := r.plugin("return command(\"ask\")\nendfunction\nfunction command(x)\nreturn \"own \" + x")
	if got, err := r.Call(context.Background(), "p", ""); err != nil || got != "own ask" || len(own.Commands()) != 0 {
		t.Errorf("its own: %q, %v, %q", got, err, own.Commands())
	}
}

func mustText(t *Tool) string { return t.Version().Scripts[0].Text }

func TestTheTimeToAnswerIsNotThePlugins(t *testing.T) {
	r := withCommands(t, helloAndUnit, func(cfg *config.Config) { cfg.Limits.ToolTimeoutSeconds = 1 })
	r.Sandbox().ConfirmCommands(func(ctx context.Context, run sandbox.CommandRun) error {
		if run.Plugin != "p" {
			t.Errorf("asked for %q", run.Plugin)
		}
		time.Sleep(1300 * time.Millisecond)
		return ctx.Err()
	})
	r.plugin(`return command("ask")`)
	if got, err := r.Call(context.Background(), "p", ""); err != nil || got != "asked\n" {
		t.Errorf("got %q, %v", got, err)
	}
	// Afterwards it goes on.
	r.plugin("let x = command(\"ask\")\nwhile true\nwend")
	start := time.Now()
	if _, err := r.Call(context.Background(), "p", ""); err == nil || time.Since(start) > 5*time.Second {
		t.Errorf("after %s: %v", time.Since(start), err)
	}
	// Whoever stops the turn is not waited for.
	ctx, cancel := context.WithCancel(context.Background())
	r.Sandbox().ConfirmCommands(func(ctx context.Context, _ sandbox.CommandRun) error { cancel(); <-ctx.Done(); return ctx.Err() })
	r.plugin(`return command("ask")`)
	if _, err := r.Call(ctx, "p", ""); !errors.Is(err, context.Canceled) {
		t.Errorf("stopped: %v", err)
	}
}

func TestACommandIsStoppedAtThePluginsLimit(t *testing.T) {
	r := withCommands(t, `{"slow": {"description": "S.", "run": ["sleep", "30"]}}`, func(cfg *config.Config) { cfg.Limits.ToolTimeoutSeconds = 1 })
	r.plugin(`return command("slow")`)
	start := time.Now()
	if _, err := r.Call(context.Background(), "p", ""); err == nil || time.Since(start) > 10*time.Second {
		t.Errorf("after %s: %v", time.Since(start), err)
	} else {
		t.Log(err)
	}
}

func TestReservingTheCommandTool(t *testing.T) {
	const own = "function manifest()\nreturn {\"name\": \"run_command\", \"description\": \"Mine.\"}\nendfunction\nfunction run(args)\nreturn 1\nendfunction\n"
	for commands, loads := range map[string]bool{`{}`: true, helloAndUnit: false} {
		r := withCommands(t, commands, nil)
		r.put("plugins/mine.bas", own)
		r.Reload()
		if _, ok := r.Lookup("run_command"); ok != loads || r.MayRunCommands() == loads {
			t.Errorf("%.20s: loaded %v, may run %v", commands, ok, r.MayRunCommands())
		}
	}
	if r := withCommands(t, helloAndUnit, func(cfg *config.Config) { cfg.DisabledTools = []string{"run_command", "http_get"} }); r.MayRunCommands() || !r.Disabled("http_get") {
		t.Error("it should be off, and the others as well")
	}
}
