package plugin

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/pluginlog"
	"github.com/mechanical-lich/igor/internal/sandbox"
)

const key = `s3cr/t+Value"42`

type secretRig struct {
	*Registry
	t   *testing.T
	cfg config.Config
}

// withSecrets opens a registry whose user has the secrets token and maps, and
// allows every plugin to use them.
func withSecrets(t *testing.T, secrets string) *secretRig {
	t.Helper()
	cfg := config.Default()
	cfg.Home = t.TempDir()
	cfg.Workspace = filepath.Join(cfg.Home, "workspace")
	cfg.LogDir = filepath.Join(cfg.Home, "logs")
	cfg.HTTP.AllowPrivate = true
	if secrets != "" {
		if err := os.WriteFile(cfg.SecretsPath(), []byte(secrets), 0o600); err != nil {
			t.Fatal(err)
		}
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
	reg.GuardSecrets(func(context.Context, string, Version, SecretUse) error { return nil })
	return &secretRig{reg, t, cfg}
}

const twoSecrets = `{
	"token": {"value": "s3cr/t+Value\"42", "hosts": []},
	"maps": {"value": "maps-key-1", "hosts": ["127.0.0.1"], "query": "k"}}`

func (r *secretRig) put(path, text string) {
	r.t.Helper()
	full := filepath.Join(r.cfg.Workspace, path)
	os.MkdirAll(filepath.Dir(full), 0o755)
	if err := os.WriteFile(full, []byte(text), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

// plugin writes a plugin called p with this body of run, and loads it.
func (r *secretRig) plugin(body string) *Tool {
	r.t.Helper()
	r.put("plugins/p.bas", "function manifest()\nreturn {\"description\": \"P.\"}\nendfunction\nfunction run(args)\n"+body+"\nendfunction\n")
	r.Reload()
	tool, ok := r.Lookup("p")
	if !ok {
		r.t.Fatal(r.Errors())
	}
	return tool
}

func TestScan(t *testing.T) {
	for src, want := range map[string]string{
		`let a = secret("one")`:                    "one",
		`SECRET ( "one" )`:                         "one",
		`f(secret("one"), {"a": [secret("two")]})`: "one two",
		`x = secret(name)`:                         "",
		`x = secret("a" + "b")`:                    "",
		`x = secret("a" & b)`:                      "",
		`' secret("no")` + "\n" + `# secret("no")` + "\n// secret(\"no\")": "",
		`x = "secret(\"no\")"`:                                            "",
		`x = my_secret("no") + secrets("no")`:                             "",
		`x = secret` + "\n" + `("one")`:                                   "one", // too much is only asked about
		`http_request("GET", u, "", {}, "maps")`:                          "maps",
		`http_request("GET", f(a, b), "", {"a": 1, "b": [1, 2]}, "maps")`: "maps",
		`http_request("GET", u, "", {"a": secret("one")}, "maps")`:        "one maps",
		`http_request("GET", u, "", {}, which)`:                           "",
		`http_request("GET", u, "", "not this")`:                          "",
		`http_request(1, 2, 3, 4, "a" + "b")`:                             "",
		`other(1, 2, 3, 4, "maps")`:                                       "",
		`)))((( "open`:                                                    "",
	} {
		if got := strings.Join(scan(src).secrets, " "); got != want {
			t.Errorf("%s: got %q, want %q", src, got, want)
		}
	}
	var names []string
	for _, f := range scan("function Secret(x)\nend function\nfoo(1)\nfunction run (args, b)\n").functions {
		names = append(names, f.name+" "+strings.Join(f.params, ","))
	}
	if !slices.Equal(names, []string{"secret x", "run args,b"}) {
		t.Errorf("functions: %v", names)
	}
}

func TestSecretsAreListedThroughImports(t *testing.T) {
	r := withSecrets(t, twoSecrets)
	r.put("plugins/lib/deep.bas", "function auth()\nreturn {\"Authorization\": secret(\"token\")}\nendfunction\n")
	r.put("plugins/lib/api.bas", "import \"deep\"\n")
	r.put("plugins/p.bas", "import \"api\"\nfunction manifest()\nreturn {\"description\": \"P.\"}\nendfunction\nfunction run(args)\nreturn http_request(\"GET\", args[\"u\"], \"\", auth(), \"maps\")\nendfunction\n")
	r.Reload()
	tool, ok := r.Lookup("p")
	if !ok {
		t.Fatal(r.Errors())
	}
	if use := tool.Secrets(); !slices.Equal(use.Names, []string{"maps", "token"}) || len(use.Warnings) != 0 {
		t.Errorf("got %+v", use)
	}
	if use := r.ReadSecretUse(tool.Version()); !slices.Equal(use.Names, []string{"maps", "token"}) || len(use.Warnings) != 0 {
		t.Errorf("without loading: %+v", use)
	}
	if use := r.plugin(`return 1`).Secrets(); len(use.Names) != 0 {
		t.Errorf("a plugin without: %+v", use)
	}
}

func TestOnlyWhatWasListedCanBeUsed(t *testing.T) {
	r := withSecrets(t, twoSecrets)
	var asked []string
	r.GuardSecrets(func(_ context.Context, name string, v Version, use SecretUse) error {
		asked = append(asked, name+" "+strings.Join(use.Names, ","))
		return nil
	})
	r.plugin(`let n = "tok" & "en"` + "\n" + `return len(secret(n))`)
	if _, err := r.Call(context.Background(), "p", ""); err == nil || !strings.Contains(err.Error(), "written out in the code") {
		t.Errorf("a name put together: %v", err)
	}
	if len(asked) != 0 {
		t.Errorf("nothing could be asked: %v", asked)
	}
	r.plugin(`return len(secret("token"))`)
	if got, err := r.Call(context.Background(), "p", ""); err != nil || got != "15" || !slices.Equal(asked, []string{"p token"}) {
		t.Errorf("got %q, %v, asked %v", got, err, asked)
	}
	r.plugin(`return len(secret("tokn"))`)
	if _, err := r.Call(context.Background(), "p", ""); err == nil || !strings.Contains(err.Error(), "The ones there are: maps, token") || len(asked) != 1 {
		t.Errorf("an unknown name should be told before asking: %v, %v", err, asked)
	}

	// Refused, or with nobody to decide, none of it runs.
	r.plugin("file_write(\"ran\", \"x\")\nreturn len(secret(\"token\"))")
	r.GuardSecrets(func(context.Context, string, Version, SecretUse) error { return errors.New("the user said no") })
	if _, err := r.Call(context.Background(), "p", ""); err == nil || err.Error() != "the user said no" {
		t.Errorf("refused: %v", err)
	}
	r.GuardSecrets(nil)
	if _, err := r.Call(context.Background(), "p", ""); err == nil {
		t.Error("with nobody to decide it should not run")
	}
	if ok, _ := r.sb.List("."); slices.Contains(ok, "ran") {
		t.Error("the plugin was started")
	}
}

func TestNoSecretsWhileLoading(t *testing.T) {
	r := withSecrets(t, twoSecrets)
	for name, src := range map[string]string{
		"outside":  "let k = secret(\"token\")\nfunction manifest()\nreturn {\"description\": \"P.\"}\nendfunction\n",
		"manifest": "function manifest()\nreturn {\"description\": secret(\"token\")}\nendfunction\n",
	} {
		r.put("plugins/p.bas", src+"function run(args)\nendfunction\n")
		r.Reload()
		if msg := r.Errors()["p.bas"]; !strings.Contains(msg, "while run is running") {
			t.Errorf("%s: %q", name, msg)
		}
	}
}

func TestLintFollowsSecrets(t *testing.T) {
	r := withSecrets(t, twoSecrets)
	fine := `let h = {"Authorization": "Bearer " + secret("token")}
let r = http_request("POST", args["u"], secret("token"), h)
return r["body"]`
	if tool := r.plugin(fine); len(tool.Warnings) != 0 || len(tool.Secrets().Warnings) != 0 {
		t.Errorf("headers and body are fine: %q", tool.Warnings)
	}
	for what, body := range map[string]string{
		"return":  `return secret("token")`,
		"print":   `print secret("token")`,
		"error":   `error("x" + secret("token"))`,
		"address": `return http_request("GET", "http://x/" + secret("token"))`,
		"log":     `log_write(secret("token"))`,
	} {
		tool := r.plugin("let q = args[\"a\"] / 2\n" + body)
		if use := tool.Secrets(); len(use.Warnings) != 1 || !strings.Contains(use.Warnings[0], `secret("token") on line 6, or something worked out from it, is `) {
			t.Errorf("%s: %q", what, use.Warnings)
		}
		if use := tool.Secrets(); len(use.Warnings) == 1 && !strings.Contains(strings.Join(tool.Warnings, "\n"), use.Warnings[0]) {
			t.Errorf("%s: the model is told something else: %q", what, tool.Warnings)
		}
		// With the other warnings, for the model.
		if len(r.NewWarnings()["p.bas"]) != 2 {
			t.Errorf("%s: the model is told %q", what, r.NewWarnings()["p.bas"])
		}
	}
}

func TestSecretsAreBlankedWhereTextLeaves(t *testing.T) {
	r := withSecrets(t, twoSecrets)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { w.Write([]byte("you sent " + req.Header.Get("X"))) }))
	defer srv.Close()
	for what, c := range map[string]struct{ body, want string }{
		"result":       {`return "v=" + secret("token")`, "v=[secret token]"},
		"in a map":     {`return {"a": [secret("token")]}`, "{\n  \"a\": [\n    \"[secret token]\"\n  ]\n}"},
		"in a key":     {`return {secret("token"): 1}`, "{\n  \"[secret token]\": 1\n}"},
		"as JSON":      {`return json_stringify({"a": secret("token")})`, `{"a":"[secret token]"}`},
		"printed":      {`print secret("token")`, "[secret token]\n"},
		"printed map":  {`print {"a": secret("token")}`, "{\n  \"a\": \"[secret token]\"\n}\n"},
		"sent back":    {`let r = http_request("GET", "` + srv.URL + `", "", {"X": secret("token")})` + "\nreturn r[\"body\"]", "you sent [secret token]"},
		"caught error": {"try\nerror(secret(\"token\"))\ncatch e\nreturn e\nend try", "[secret token]"},
	} {
		r.plugin(c.body)
		if got, err := r.Call(context.Background(), "p", ""); err != nil || got != c.want {
			t.Errorf("%s: got %q, %v; want %q", what, got, err, c.want)
		}
	}
	for what, body := range map[string]string{
		"error":       `error("bad key " + secret("token"))`,
		"missing key": `let m = {}` + "\n" + `return m[secret("token")]`,
		"file name":   `return file_read(secret("token"))`,
	} {
		r.plugin("print secret(\"token\")\n" + body)
		out, err := r.Call(context.Background(), "p", "")
		if err == nil || strings.Contains(err.Error(), "s3cr") || !strings.Contains(err.Error(), "[secret token]") || out != "[secret token]\n" {
			t.Errorf("%s: %q, %v", what, out, err)
		}
	}

	r.plugin(`log_write("used " + secret("token"))`)
	if _, err := r.Call(context.Background(), "p", ""); err != nil {
		t.Fatal(err)
	}
	if text, _ := pluginlog.Read(r.cfg.PluginLogDir(), "p"); !strings.HasSuffix(text, "  used [secret token]\n") {
		t.Errorf("log: %q", text)
	}
}

// A value can be in the workspace because the user put it there.
func TestSecretsInFilesAreBlankedToo(t *testing.T) {
	r := withSecrets(t, twoSecrets)
	r.put("notes.txt", "the key is "+key)
	if got, err := r.Call(context.Background(), "read_file", `{"path": "notes.txt"}`); err != nil || got != "the key is [secret token]" {
		t.Errorf("got %q, %v", got, err)
	}
	r.put("plugins/p.bas", "function manifest()\nreturn {\"description\": file_read(\"notes.txt\"), \"params\": [{\"name\": \"a\", \"description\": \"maps-key-1\"}]}\nendfunction\nfunction run(args)\nlet x = \"maps-key-1\" / 2\nendfunction\n")
	r.put("plugins/q.bas", "error(\"maps-key-1\")\n")
	r.Reload()
	tool, ok := r.Lookup("p")
	if !ok {
		t.Fatal(r.Errors())
	}
	if tool.Description != "the key is [secret token]" || tool.Params[0].Description != "[secret maps]" {
		t.Errorf("manifest: %+v", tool)
	}
	if w := strings.Join(tool.Warnings, "\n"); strings.Contains(w, "maps-key-1") {
		t.Errorf("warning: %q", w)
	}
	if msg := r.Errors()["q.bas"]; strings.Contains(msg, "maps-key-1") || !strings.Contains(msg, "[secret maps]") {
		t.Errorf("load error: %q", msg)
	}
}

// Before igor had these functions a script could have its own of the same name,
// and log was, and is, the logarithm.
func TestExistingPluginsAreUnchanged(t *testing.T) {
	r := withSecrets(t, "")
	r.GuardSecrets(nil)
	r.put("plugins/p.bas", `function manifest()
return {"description": "P."}
endfunction
function secret(x)
return "own " + x
endfunction
function log_write(x)
return "log " + x
endfunction
function run(args)
return secret("a") + ", " + log_write("b") + ", " + str(log(1))
endfunction
`)
	r.Reload()
	if tool, ok := r.Lookup("p"); !ok || len(tool.Warnings) != 0 || len(tool.Secrets().Names) != 0 {
		t.Fatalf("%v %+v", r.Errors(), tool)
	}
	if got, err := r.Call(context.Background(), "p", ""); err != nil || got != "own a, log b, 0" {
		t.Errorf("got %q, %v", got, err)
	}
	if entries, _ := os.ReadDir(r.cfg.PluginLogDir()); len(entries) != 0 {
		t.Error("it is not igor's log")
	}
	r.plugin(`return secret("a")`)
	if _, err := r.Call(context.Background(), "p", ""); err == nil || !strings.Contains(err.Error(), "nor any other") {
		t.Errorf("with no secrets file: %v", err)
	}
}

func TestWarningsCoverWhatIsWorkedOut(t *testing.T) {
	r := withSecrets(t, twoSecrets)
	use := r.plugin("let k = secret(\"token\")\nreturn asc(k) + asc(mid(k, 2, 1))").Secrets()
	if len(use.Warnings) != 1 || !strings.Contains(use.Warnings[0], `secret("token") on line 5, or something worked out from it, is returned by run; it should only be passed`) {
		t.Errorf("got %q", use.Warnings)
	}
	use = r.plugin("return secret(\"token\") + secret(\"maps\")").Secrets()
	if len(use.Warnings) != 1 || !strings.Contains(use.Warnings[0], `secret("maps") on line 5, or something worked out from it, is returned`) {
		t.Errorf("two of them: %q", use.Warnings)
	}
	if got := orWorkedOut("worded in another way"); !strings.Contains(got, "or something worked out from it") {
		t.Errorf("got %q", got)
	}
}
