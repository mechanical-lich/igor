package plugin

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/sandbox"
)

func eventRig(t *testing.T, body string) *Registry {
	t.Helper()
	cfg := config.Default()
	cfg.Home = t.TempDir()
	cfg.Workspace = filepath.Join(cfg.Home, "workspace")
	os.MkdirAll(filepath.Join(cfg.Workspace, "plugins"), 0o755)
	os.WriteFile(cfg.SecretsPath(), []byte(`{"token": {"value": "abcdefgh12345678"}}`), 0o600)
	text := "function manifest()\nreturn {\"name\": \"p\", \"description\": \"d\"}\nendfunction\nfunction run(args)\n" + body + "\nendfunction\n"
	os.WriteFile(filepath.Join(cfg.Workspace, "plugins/p.bas"), []byte(text), 0o644)
	sb, err := sandbox.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sb.Close() })
	r, err := Open(sb, cfg)
	if err != nil {
		t.Fatal(err)
	}
	r.Reload()
	if len(r.Errors()) > 0 {
		t.Fatal(r.Errors())
	}
	return r
}

func TestWhatIsAnEvent(t *testing.T) {
	long := `let s = "0123456789"
for i = 1 to 10
s = s + s
next
`
	for body, want := range map[string]string{
		`emit("  hello\t")`:                     `hello||`,
		`emit({"text": "a", "id": 5})`:          `a|5|`,
		`emit({"text": "a", "id": "x\ny"})`:     `a|x y|`,
		`emit({"text": "a", "data": [1, "b"]})`: `a||[1,"b"]`,
		`emit({"text": "a" + chr(27) + "[2J"})`: "a␛[2J||",
		`emit("key abcdefgh12345678")`:          `key [secret token]||`,
		`emit({"text": "a", "id": "abcdefgh12345678", "data": {"k": "abcdefgh12345678"}})`: `a|[secret token]|{"k":"[secret token]"}`,
		long + `emit(s)`:                      "cut off here, after 8000 of 10240 characters",
		`emit("")`:                            "error: its text is empty",
		`emit(" \n")`:                         "error: its text is empty",
		`emit(5)`:                             "error: it has to be a text, or a map",
		`emit(["a"])`:                         "error: it has to be a text, or a map",
		`emit({"id": "a"})`:                   `error: "text" has to be a text`,
		`emit({"text": 5})`:                   `error: "text" has to be a text`,
		`emit({"text": "a", "to": "b"})`:      `error: "to" cannot be in it`,
		`emit({"text": "a", "id": 1.5})`:      `error: "id" has to be`,
		`emit({"text": "a", "id": ["b"]})`:    `error: "id" has to be`,
		long + `emit({"text": "a", "id": s})`: `error: "id" is longer than 200`,
		long + `emit({"text": "a", "data": [s, s, s, s]})`:                   `error: "data" takes`,
		`let m = {}` + "\nm[\"m\"] = m\n" + `emit({"text": "a", "data": m})`: `error: "data" is too large, or contains itself`,
		`emit()`:         "error: emit expects 1 argument",
		`emit("a", "b")`: "error: emit expects 1 argument",
	} {
		r := eventRig(t, body)
		got := "nothing"
		r.OnEmit(func(_ context.Context, e Event) (Verdict, error) {
			got = e.Text + "|" + e.ID + "|" + string(e.Data)
			return Verdict{Accepted: true}, nil
		})
		if _, err := r.Continue(context.Background(), "p", "", &Life{}); err != nil {
			got = "error: " + strings.Replace(err.Error(), "this is not an event: ", "", 1)
		}
		if !strings.HasPrefix(want, "error: ") && !strings.Contains(want, "cut off") && got != want ||
			strings.HasPrefix(want, "error: ") && (!strings.HasPrefix(got, "error: ") || !strings.Contains(got, want[len("error: "):])) || !strings.Contains(got, strings.TrimPrefix(want, "error: ")) {
			t.Errorf("%.80s: got %.300s, want %s", body, got, want)
		}
	}
}

func TestEmitTellsTheScript(t *testing.T) {
	r := eventRig(t, `return emit("a")`)
	r.OnEmit(func(context.Context, Event) (Verdict, error) { return Verdict{Reason: OverLimit}, nil })
	if got, err := r.Continue(context.Background(), "p", "", &Life{}); err != nil || got != "{\n  \"accepted\": false,\n  \"reason\": \"limit\"\n}" {
		t.Errorf("%s, %v", got, err)
	}
	r.OnEmit(func(context.Context, Event) (Verdict, error) { return Verdict{}, errors.New("disk full") })
	if _, err := r.Continue(context.Background(), "p", "", &Life{}); err == nil || !strings.Contains(err.Error(), "the event could not be taken: disk full") {
		t.Errorf("%v", err)
	}
	// Not a source: the reader of the result is told.
	r = eventRig(t, "for i = 1 to 12\nemit(\"e\" + str(i))\nnext\nreturn \"done\"")
	got, err := r.Call(context.Background(), "p", "")
	if err != nil || !strings.HasPrefix(got, "Events of this plugin. Nothing came of them") || !strings.Contains(got, `- "e10"`) || !strings.Contains(got, "- and 2 more\n") || !strings.HasSuffix(got, "done") {
		t.Errorf("%s, %v", got, err)
	}
}

func TestWait(t *testing.T) {
	for body, want := range map[string]string{
		`return wait(0.02)`: "", `wait(-1)`: "from 0 to 3600, got -1", `wait(3601)`: "from 0 to 3600", `wait("5")`: "from 0 to 3600", `wait()`: "expects 1 argument",
	} {
		r := eventRig(t, body)
		life, began := &Life{}, time.Now()
		got, err := r.Continue(context.Background(), "p", "", life)
		if want == "" && (err != nil || got != "" || time.Since(began) < 20*time.Millisecond || life.BusySince().IsZero()) || want != "" && (err == nil || !strings.Contains(err.Error(), want)) {
			t.Errorf("%s: %q, %v", body, got, err)
		}
	}
	r := eventRig(t, `wait(1)`)
	if _, err := r.Call(context.Background(), "p", ""); err == nil || !strings.Contains(err.Error(), "wait can only be used in a plugin that igor-server runs without end") {
		t.Errorf("in a chat: %v", err)
	}
}

// Plugins from before there were such functions go on as they were.
func TestAPluginWithItsOwnEmitAndWait(t *testing.T) {
	r := eventRig(t, "let wait = 5\nreturn emit(\"a\") + str(wait)\nendfunction\nfunction emit(x)\nreturn \"own \" + x\nendfunction\nfunction wait_a_bit()\nreturn 1")
	if got, err := r.Call(context.Background(), "p", ""); err != nil || got != "own a5" {
		t.Errorf("%s, %v", got, err)
	}
}
