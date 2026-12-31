package plugin

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const chatCode = `function chat_send(channel, text)
    let r = http_request("POST", "", text, {}, channel)
    return r["status"]
endfunction
`

const chatManifest = `{
  "name": "chat", "version": "1.2", "description": "Send messages.",
  "functions": [{"name": "chat_send", "description": "Send one.", "params": [
    {"name": "channel", "description": "Where to", "secret": true},
    {"name": "text", "description": "What"}], "returns": "the status"}],
  "needs": {"secrets": [{"role": "channel", "description": "The address of the channel.", "address": true}]}
}`

// uses is a plugin with these imports, requires and body of run.
func uses(imports, requires, body string) string {
	code := ""
	for _, name := range strings.Fields(imports) {
		code += "import \"" + name + "\"\n"
	}
	if requires != "" {
		requires = `, "requires": ` + requires
	}
	return code + "function manifest()\nreturn {\"description\": \"P.\"" + requires + "}\nendfunction\nfunction run(args)\n" + body + "\nendfunction\n"
}

func (r *secretRig) library(name, code, manifest string) {
	r.put("plugins/lib/"+name+".bas", code)
	if manifest != "" {
		r.put("plugins/lib/"+name+".json", manifest)
	}
}

// loadError reloads and returns why p.bas does not load, or "".
func (r *secretRig) loadError() string {
	r.Reload()
	return r.Errors()["p.bas"]
}

func has(t *testing.T, what, got string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(got, want) {
			t.Errorf("%s: %q is not in: %s", what, want, got)
		}
	}
}

// simple is a manifest for a library with one function that takes nothing.
func simple(name, version, requires string) string {
	if requires != "" {
		requires = `, "requires": ` + requires
	}
	return `{"name": "` + name + `", "version": "` + version + `", "description": "D.", "functions": [{"name": "` + name + `_go", "description": "Go."}]` + requires + `}`
}

func goes(name, imports string) string {
	code := ""
	for _, lib := range strings.Fields(imports) {
		code += "import \"" + lib + "\"\n"
	}
	return code + "function " + name + "_go()\nreturn \"" + name + "\"\nendfunction\n"
}

func TestManifestOfALibrary(t *testing.T) {
	r := withSecrets(t, "")
	r.library("chat", chatCode, chatManifest)
	r.Reload()
	lib, ok := r.Library("chat")
	if !ok || lib.Problem != "" || len(lib.Warnings) != 0 || len(r.Libraries()) != 1 {
		t.Fatalf("%+v", lib)
	}
	m := lib.Manifest
	if m.Version != "1.2" || len(m.Functions) != 1 || !m.Functions[0].Params[0].Secret || m.Functions[0].Params[1].Secret || m.Functions[0].Returns != "the status" || m.ForRequires() != "1.2" {
		t.Errorf("%+v", m)
	}
	if ask := m.Ask(); ask != `channel, The address of the channel (a whole address: "address": true)` {
		t.Errorf("ask: %q", ask)
	}
	r.put("plugins/p.bas", uses("chat", `{"chat": "1.0"}`, "return 1"))
	if msg := r.loadError(); msg != "" {
		t.Fatal(msg)
	}
	if tool, _ := r.Lookup("p"); len(tool.Warnings) != 0 || tool.Requires["chat"] != "1.0" {
		t.Errorf("%+v", tool)
	}
}

func TestMistakesInAManifest(t *testing.T) {
	change := func(old, new string) string {
		if !strings.Contains(chatManifest, old) {
			t.Fatalf("no %q", old)
		}
		return strings.Replace(chatManifest, old, new, 1)
	}
	for what, c := range map[string]struct{ manifest, want string }{
		"not JSON":             {"{\n\"name\": \"chat\",\n}", "line 3"},
		"not an object":        {`[1]`, "a JSON object"},
		"null":                 {`null`, "a JSON object"},
		"name":                 {change(`"name": "chat"`, `"name": "chats"`), `"name" is "chats", but the file is called chat`},
		"no version":           {change(`"version": "1.2", `, ""), `"version" is ""`},
		"version":              {change(`"1.2"`, `"1"`), `"version" is "1"`},
		"version with a zero":  {change(`"1.2"`, `"1.02"`), `"version" is "1.02"`},
		"version as a number":  {change(`"1.2"`, `1.2`), `"version" has to be text in quotes, not number`},
		"no description":       {change(`"Send messages."`, `" "`), `needs a "description"`},
		"no functions":         {`{"name": "chat", "version": "1.0", "description": "D."}`, `lists no "functions"`},
		"functions as a map":   {`{"name": "chat", "version": "1.0", "description": "D.", "functions": {}}`, "a list in [ ]"},
		"function not there":   {change(`"chat_send"`, `"chat_sent"`), "there is no function chat_sent in plugins/lib/chat.bas"},
		"prefix":               {change(`"chat_send"`, `"send"`), "send has to begin with chat_"},
		"function description": {change(`"Send one."`, `""`), `chat_send needs a "description"`},
		"fewer arguments":      {change(",\n    {\"name\": \"text\", \"description\": \"What\"}", ""), "has 2 arguments in plugins/lib/chat.bas, but the manifest gives it 1"},
		"arguments swapped":    {change(`"channel", "description": "Where to"`, `"text", "description": "x"`), "are (channel, text) in plugins/lib/chat.bas"},
		"argument description": {change(`"description": "What"`, `"description": ""`), "params[1] of the function chat_send"},
		"misspelt secret":      {change(`"secret": true`, `"secrets": true`), `unknown field "secrets"`},
		"secret as text":       {change(`"secret": true`, `"secret": "yes"`), "true or false"},
		"requires itself":      {change(`"needs"`, `"requires": {"chat": ""}, "needs"`), "requires itself"},
		"requires a list":      {change(`"needs"`, `"requires": ["x"], "needs"`), `"requires" has to be a map`},
		"requires a number":    {change(`"needs"`, `"requires": {"x": 1.2}, "needs"`), "text in quotes"},
		"needs without a role": {change(`"role": "channel", `, ""), `needs.secrets[0] has to have a "role"`},
		"needs both":           {change(`"address": true`, `"address": true, "query": "k"`), `both "address" and "query"`},
	} {
		r := withSecrets(t, "")
		r.library("chat", chatCode, c.manifest)
		r.put("plugins/p.bas", uses("chat", "", "return 1"))
		has(t, what, r.loadError(), "the library chat, which it imports, cannot be used: ", c.want)
		if msg := r.LibraryProblems()["chat"]; !strings.Contains(msg, c.want) || strings.Contains(msg, "which it imports") {
			t.Errorf("%s: the library's own problem is %q", what, msg)
		}
		if len(r.Libraries()) != 0 {
			t.Errorf("%s: it is offered", what)
		}
	}

	// All at once, and the names that cannot be used.
	r := withSecrets(t, "")
	r.library("chat", chatCode, `{"name": "x", "version": "y"}`)
	r.library("http", "function http_get(u)\nendfunction\n",
		`{"name": "http", "version": "1.0", "description": "D.", "functions": [{"name": "http_get", "description": "D.", "params": [{"name": "u", "description": "U"}]}]}`)
	r.library("My-lib", "", simple("My-lib", "1.0", ""))
	r.library("broken", "function (", simple("broken", "1.0", ""))
	r.put("plugins/lib/alone.json", "not a manifest")
	r.Reload()
	all := r.LibraryProblems()
	has(t, "all", all["chat"], `"name" is "x"`, `"version" is "y"`, `"description"`, `"functions"`)
	has(t, "igor's", all["http"], "http_get is a function of igor's own")
	has(t, "library name", all["My-lib"], "small letters")
	has(t, "syntax", all["broken"], "plugins/lib/broken.bas: line 1")
	if len(all) != 4 {
		t.Errorf("%q", all)
	}
}

func TestWarningsAboutALibrary(t *testing.T) {
	r := withSecrets(t, "")
	r.library("chat", chatCode+"function helper()\nendfunction\n", strings.Replace(strings.Replace(chatManifest, `, "secret": true`, "", 1), `"needs"`, `"license": "MIT", "needs"`, 1))
	r.library("two", goes("two", "chat"), simple("two", "1.0", ""))
	r.Reload()
	got := strings.Join(r.NewLibraryWarnings()["chat"], "\n")
	has(t, "chat", got, `does not know "license"`, "helper does not begin with chat_", `chat_send uses its argument channel as the name of a secret. Give that "secret": true`)
	has(t, "two", strings.Join(r.NewLibraryWarnings()["two"], "\n"), `Add "requires": {"chat": "1.2"}`)
	if r.Reload(); len(r.NewLibraryWarnings()) != 0 {
		t.Error("told twice")
	}
}

// What was loaded before there were manifests, and its fingerprint, are the same.
func TestALibraryWithoutAManifest(t *testing.T) {
	r := withSecrets(t, "")
	r.library("words", "function word()\nreturn \"hi\"\nendfunction\n", "")
	r.put("plugins/p.bas", uses("words", "", "return word()"))
	if msg := r.loadError(); msg != "" {
		t.Fatal(msg)
	}
	tool, _ := r.Lookup("p")
	if got, err := r.Call(context.Background(), "p", ""); err != nil || got != "hi" || len(tool.Warnings) != 0 || len(r.Libraries()) != 0 {
		t.Errorf("%q, %v, %+v", got, err, tool)
	}
	// Made by igor at 4a361cf, from these two files.
	if tool.Fingerprint() != "c78b60372599d4bc" {
		t.Errorf("approvals from before would not count: %s", tool.Fingerprint())
	}
	for _, any := range []string{`""`, `"*"`} {
		r.put("plugins/p.bas", uses("words", `{"words": `+any+`}`, "return word()"))
		if msg := r.loadError(); msg != "" {
			t.Errorf("%s: %s", any, msg)
		}
	}
	r.put("plugins/p.bas", uses("words", `{"words": "1.0"}`, "return word()"))
	has(t, "a version", r.loadError(), "needs the library words in version 1.0 or later, but below 2.0", "has no manifest", `{"words": ""}`)
}

func TestRequirements(t *testing.T) {
	for _, c := range []struct{ have, want, problem string }{
		{"1.2", "1.2", ""}, {"1.2", "1.0", ""}, {"1.10", "1.9", ""}, {"1.2.3", "1.2", ""}, {"1.2", "1.2.0", ""}, {"0.3", "0.1", ""},
		{"1.2", "", ""}, {"1.2", "*", ""},
		{"1.2", "1.3", "it needs the library lib in version 1.3 or later, but below 2.0, and the workspace has version 1.2"},
		{"1.2.3", "1.2.4", "and the workspace has version 1.2.3"},
		{"2.0", "1.2", "below 2.0, and the workspace has version 2.0"},
		{"1.9", "2.0", "in version 2.0 or later, but below 3.0"},
		{"1.2", "new", `asks for version "new" of lib`},
	} {
		r := withSecrets(t, "")
		r.library("lib", goes("lib", ""), simple("lib", c.have, ""))
		r.put("plugins/p.bas", uses("lib", `{"lib": "`+c.want+`"}`, "return lib_go()"))
		msg := r.loadError()
		if (msg == "") != (c.problem == "") || !strings.Contains(msg, c.problem) {
			t.Errorf("have %s, want %s: %q", c.have, c.want, msg)
		}
		// Repaired without a change to the plugin.
		r.library("lib", goes("lib", ""), simple("lib", c.want, ""))
		if msg := r.loadError(); parses(c.want) && msg != "" {
			t.Errorf("have %s, want it: %q", c.want, msg)
		}
	}

	r := withSecrets(t, "")
	r.put("plugins/p.bas", uses("lib", `{"lib": "1.2"}`, "return 1"))
	has(t, "missing", r.loadError(), "it needs the library lib in version 1.2 or later, but below 2.0, which cannot be read", "no such file")
	r.put("plugins/p.bas", uses("lib", "", "return 1"))
	has(t, "missing, no requires", r.loadError(), "it needs the library lib, which cannot be read")
	r.library("lib", goes("lib", ""), "")
	r.put("plugins/p.bas", uses("", `{"lib": ""}`, "return 1"))
	has(t, "not imported", r.loadError(), `does not import it. Put import "lib" at the top`)
	r.put("plugins/p.bas", uses("lib", `{"lib": 1.2}`, "return 1"))
	has(t, "a number", r.loadError(), `"lib" has to be text in quotes`)
}

func parses(v string) bool { _, ok := parseVersion(v); return ok }

func TestLibrariesThatRequireLibraries(t *testing.T) {
	r := withSecrets(t, "")
	r.library("top", goes("top", "base"), simple("top", "1.0", `{"base": "1.1"}`))
	r.library("base", goes("base", ""), simple("base", "1.0", ""))
	r.put("plugins/p.bas", uses("top", `{"top": "1.0"}`, "return top_go()"))
	want := "needs the library base in version 1.1 or later, but below 2.0, and the workspace has version 1.0"
	has(t, "unmet", r.loadError(), "the library top, which it imports, "+want)
	if msg := r.LibraryProblems()["top"]; msg != "it "+want {
		t.Errorf("top: %q", msg)
	}
	os.Remove(filepath.Join(r.cfg.Workspace, "plugins/lib/base.json"))
	has(t, "no manifest", r.loadError(), "the library top, which it imports, needs the library base", "has no manifest")
	r.library("base", goes("base", ""), simple("base", "1.5", ""))
	if msg := r.loadError(); msg != "" {
		t.Error(msg)
	}
	// What a library brings in counts as imported.
	r.put("plugins/p.bas", uses("top", `{"top": "1.0", "base": "1.4"}`, "return base_go()"))
	if msg := r.loadError(); msg != "" {
		t.Error(msg)
	}

	r.library("base", goes("base", "top"), simple("base", "1.5", `{"top": "1.0"}`))
	has(t, "cycle", r.loadError(), "the libraries top -> base -> top need each other")
	has(t, "cycle", r.LibraryProblems()["base"], "base -> top -> base")
	// Without a manifest that works, as it did.
	os.Remove(filepath.Join(r.cfg.Workspace, "plugins/lib/base.json"))
	r.library("top", goes("top", "base"), simple("top", "1.0", ""))
	r.put("plugins/p.bas", uses("top", `{"top": "1.0"}`, "return base_go()"))
	if msg := r.loadError(); msg != "" {
		t.Error(msg)
	}
}

func TestPluginsThatNeedDifferentVersions(t *testing.T) {
	r := withSecrets(t, "")
	r.library("lib", goes("lib", ""), simple("lib", "1.0", ""))
	r.put("plugins/p.bas", uses("lib", `{"lib": "2.1"}`, "return 1"))
	r.put("plugins/q.bas", uses("lib", `{"lib": "1.0"}`, "return 1"))
	rival := "none suits everybody here: plugins/q.bas needs it in version 1.0 or later, but below 2.0"
	has(t, "one loads", r.loadError(), "it needs the library lib in version 2.1", rival)
	if r.Errors()["q.bas"] != "" {
		t.Error(r.Errors())
	}
	r.library("lib", goes("lib", ""), simple("lib", "3.0", ""))
	has(t, "neither", r.loadError(), rival)
	has(t, "neither", r.Errors()["q.bas"], "plugins/p.bas needs it in version 2.1")
	r.put("plugins/q.bas", uses("lib", `{"lib": "2.0"}`, "return 1"))
	if msg := r.loadError(); strings.Contains(msg, "q.bas") {
		t.Errorf("2.1 would suit both: %s", msg)
	}
}

func TestImportThatIsNotRequired(t *testing.T) {
	r := withSecrets(t, "")
	r.library("lib", goes("lib", ""), simple("lib", "1.2.3", ""))
	r.library("old", goes("old", ""), "")
	r.put("plugins/p.bas", uses("lib old", "", "return lib_go() + old_go()"))
	if msg := r.loadError(); msg != "" {
		t.Fatal(msg)
	}
	if w := r.NewWarnings()["p.bas"]; len(w) != 1 || !strings.Contains(w[0], `Add "requires": {"lib": "1.2"}`) {
		t.Errorf("%q", w)
	}
	r.put("plugins/p.bas", "' import \"lib\"\n"+uses("old", "", "return \"import lib\""))
	if msg := r.loadError(); msg != "" || len(r.NewWarnings()["p.bas"]) != 0 {
		t.Errorf("only a comment: %q, %q", msg, r.NewWarnings())
	}
}

func TestNamesThatClash(t *testing.T) {
	r := withSecrets(t, "")
	say := func(who string) string {
		return "function say()\nreturn \"" + who + "\"\nendfunction\n"
	}
	r.library("one", say("one")+"function through()\nreturn say()\nendfunction\n", "")
	r.library("two", say("two"), "")
	for what, c := range map[string]struct{ code, says, warns string }{
		"two libraries":        {uses("one two", "", "return through()"), "one", "the library one and the library two both have a function say"},
		"in the other order":   {uses("two one", "", "return through()"), "two", "the library two and the library one both have a function say"},
		"plugin and a library": {uses("one", "", "return through()") + say("own"), "own", "this plugin and the library one both have a function say"},
	} {
		r.put("plugins/p.bas", c.code)
		if msg := r.loadError(); msg != "" {
			t.Fatalf("%s: what worked has to go on working: %s", what, msg)
		}
		if w := r.NewWarnings()["p.bas"]; len(w) != 1 || !strings.Contains(w[0], c.warns) {
			t.Errorf("%s: %q", what, w)
		}
		if got, err := r.Call(context.Background(), "p", ""); err != nil || got != c.says {
			t.Errorf("%s: the warning is wrong about which is used: %q, %v", what, got, err)
		}
	}
	// A function that a manifest promises is an error.
	r.library("chat", chatCode, chatManifest)
	r.put("plugins/p.bas", uses("chat", `{"chat": ""}`, "return 1")+"function Chat_Send(a, b)\nendfunction\n")
	has(t, "listed", r.loadError(), "this plugin and the library chat both have a function chat_send")
}

func TestSecretNamesThroughALibrary(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		body, _ := io.ReadAll(req.Body)
		got = append(got, req.URL.Path+" "+string(body))
	}))
	defer srv.Close()
	r := withSecrets(t, `{"hook": {"value": "`+srv.URL+`/hooks/abcdefgh12345678xyz", "address": true},
		"other": {"value": "`+srv.URL+`/hooks/other-other-other-1", "address": true}, "token": {"value": "s3cr/t+Value\"42"}}`)
	var asked []string
	r.GuardSecrets(func(_ context.Context, _ string, _ Version, use SecretUse) error {
		asked = append(asked, strings.Join(use.Names, ","))
		return nil
	})
	r.library("chat", chatCode, chatManifest)
	r.library("alert", "import \"chat\"\nfunction alert_all(where, what)\nreturn chat_send(where, \"ALERT \" + what)\nendfunction\n",
		`{"name": "alert", "version": "1.0", "description": "D.", "requires": {"chat": "1.0"}, "functions": [{"name": "alert_all", "description": "D.",
		"params": [{"name": "where", "description": "W", "secret": true}, {"name": "what", "description": "W"}]}]}`)
	for what, c := range map[string]struct{ lib, body, sent string }{
		"one level":  {"chat", `return Chat_Send("hook", "hi")`, "hi"},
		"two levels": {"alert", `return alert_all("hook", "fire")`, "ALERT fire"},
	} {
		got, asked = nil, nil
		r.put("plugins/p.bas", uses(c.lib, `{"`+c.lib+`": "1.0"}`, c.body))
		if msg := r.loadError(); msg != "" {
			t.Fatalf("%s: %s", what, msg)
		}
		tool, _ := r.Lookup("p")
		if len(tool.Warnings) != 0 || !slices.Equal(tool.Secrets().Names, []string{"hook"}) || len(tool.Secrets().Warnings) != 0 {
			t.Errorf("%s: %+v, %q", what, tool.Secrets(), tool.Warnings)
		}
		if use := r.ReadSecretUse(tool.Version()); !slices.Equal(use.Names, []string{"hook"}) {
			t.Errorf("%s: read without loading: %+v", what, use)
		}
		if out, err := r.Call(context.Background(), "p", ""); err != nil || out != "200" || !slices.Equal(asked, []string{"hook"}) || !slices.Equal(got, []string{"/hooks/abcdefgh12345678xyz " + c.sent}) {
			t.Errorf("%s: %q, %v, asked %q, sent %q", what, out, err, asked, got)
		}
	}

	// It has to be written out where the function is called.
	for _, arg := range []string{`args["to"]`, `"ho" + "ok"`, `name`, `("hook")`, `""`, `where()`} {
		r.put("plugins/p.bas", uses("chat", `{"chat": "1.0"}`, "let name = \"hook\"\nreturn chat_send("+arg+", \"hi\")"))
		has(t, arg, r.loadError(), "line 7, column 8: the argument channel of chat_send is the name of a secret, so it has to be written out in quotes here", "\n    return chat_send("+arg)
	}
	// In a library it can be an argument, if that is marked too.
	r.library("alert", "import \"chat\"\nfunction alert_all(where, what)\nreturn chat_send(where, what)\nendfunction\n",
		`{"name": "alert", "version": "1.0", "description": "D.", "requires": {"chat": "1.0"}, "functions": [{"name": "alert_all", "description": "D.",
		"params": [{"name": "where", "description": "W"}, {"name": "what", "description": "W"}]}]}`)
	r.put("plugins/p.bas", uses("alert", `{"alert": "1.0"}`, `return alert_all("hook", "fire")`))
	has(t, "not marked", r.loadError(), "plugins/lib/alert.bas, line 3: the argument channel of chat_send", `once plugins/lib/alert.json says "secret": true`)
	has(t, "not marked", r.LibraryProblems()["alert"], "plugins/lib/alert.bas, line 3: ")

	// What gets past the check is refused when it runs, and nothing is sent.
	got = nil
	r.library("chat", strings.Replace(chatCode, "let r", "channel = text\nlet r", 1), chatManifest)
	r.put("plugins/p.bas", uses("chat", `{"chat": "1.0"}`, `return chat_send("hook", "other")`))
	if msg := r.loadError(); msg != "" {
		t.Fatal(msg)
	}
	if _, err := r.Call(context.Background(), "p", ""); err == nil || !strings.Contains(err.Error(), `the name of the secret "other" has to be written out`) || len(got) != 0 {
		t.Errorf("a name that was not listed: %v, sent %q", err, got)
	}

	// A secret that is not there: say what the library is after.
	r.library("chat", chatCode, chatManifest)
	r.put("plugins/p.bas", uses("chat", `{"chat": "1.0"}`, `return chat_send("nope", "x")`))
	r.Reload()
	if _, err := r.Call(context.Background(), "p", ""); err == nil {
		t.Error("there is no such secret")
	} else {
		has(t, "missing", err.Error(), "The library chat needs: channel, The address of the channel (a whole address")
	}
}

func TestFingerprintCoversTheManifest(t *testing.T) {
	r := withSecrets(t, "")
	r.library("chat", chatCode, "")
	r.put("plugins/p.bas", uses("chat", "", "return 1"))
	seen := map[string]string{}
	state := func(what string) *Tool {
		t.Helper()
		r.Reload()
		tool, ok := r.Lookup("p")
		if !ok {
			t.Fatal(what, r.Errors())
		}
		if was, ok := seen[tool.Fingerprint()]; ok {
			t.Errorf("%s has the fingerprint of %s", what, was)
		}
		seen[tool.Fingerprint()] = what
		if v := tool.Version(); !v.Intact() {
			t.Errorf("%s: the copy that is kept would not count", what)
		}
		return tool
	}
	state("no manifest")
	r.library("chat", chatCode, chatManifest)
	tool := state("a manifest")
	if v := tool.Version(); len(v.Scripts) != 3 || v.Scripts[2].Path != "plugins/lib/chat.json" {
		t.Errorf("%+v", v.Scripts)
	}
	r.library("chat", chatCode, strings.Replace(chatManifest, `"secret": true`, `"secret": false`, 1))
	state("no longer a secret")
	src, _ := readSource(r.sb, "plugins/p.bas")
	if !slices.Equal(src.Paths, []string{"plugins/p.bas", "plugins/lib/chat.bas", "plugins/lib/chat.json"}) {
		t.Errorf("%q", src.Paths)
	}
	// A manifest that cannot be read is not the same as none.
	os.Remove(filepath.Join(r.cfg.Workspace, "plugins/lib/chat.json"))
	os.Mkdir(filepath.Join(r.cfg.Workspace, "plugins/lib/chat.json"), 0o755)
	has(t, "a folder", r.loadError(), "is a directory")
}

// The protections of a secret's value hold for one that a library fetched.
func TestLibrariesThatMisuseASecret(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		got = append(got, req.Header.Get("X"))
		w.Write([]byte("you sent " + req.Header.Get("X")))
	}))
	defer srv.Close()
	r := withSecrets(t, `{"token": {"value": "s3cr/t+Value\"42"}, "tied": {"value": "tied-to-a-host-1", "hosts": ["api.example.com"]}}`)
	manifest := `{"name": "api", "version": "1.0", "description": "D.", "functions": [{"name": "api_get", "description": "D.", "params": [{"name": "which", "description": "W", "secret": true}]}]}`
	for what, c := range map[string]struct {
		lib, body, secret string
		warns             string // "" if nothing is wrong
		out               string
	}{
		"in a header": {`let r = http_request("GET", "` + srv.URL + `", "", {"X": secret(which)})` + "\nreturn r[\"body\"]", `return api_get("token")`, "token",
			"", "you sent [secret token]"},
		"returned and used well": {`return secret(which)`, `let r = http_request("GET", "` + srv.URL + `", "", {"X": api_get("token")})` + "\nreturn r[\"status\"]", "token",
			"", "200"},
		"returned": {`return secret(which)`, `return api_get("token")`, "token",
			`secret(which) on line 2 of the imported "api", or something worked out from it, is returned by run`, "[secret token]"},
		"its length": {`return len(secret(which)) + asc(secret(which))`, `return api_get("token")`, "token",
			"is returned by run", "130"},
		"printed": {"print secret(which)\nreturn 1", `return api_get("token")`, "token",
			`is printed on line 2 of the imported "api"`, "[secret token]\n1"},
		"in an address": {`return http_get("` + srv.URL + `/" + secret(which))`, `return api_get("token")`, "token",
			"is passed to http_get as argument 1", "you sent "},
		"to another host": {`let r = http_request("GET", "` + srv.URL + `", "", {"X": secret(which)})` + "\nreturn 1", `return api_get("tied")`, "tied",
			"", "may not be sent to"},
	} {
		got = nil
		r.library("api", "function api_get(which)\n"+c.lib+"\nendfunction\n", manifest)
		r.put("plugins/p.bas", uses("api", `{"api": "1.0"}`, c.body))
		if msg := r.loadError(); msg != "" {
			t.Fatalf("%s: %s", what, msg)
		}
		tool, _ := r.Lookup("p")
		use := tool.Secrets()
		if !slices.Equal(use.Names, []string{c.secret}) {
			t.Errorf("%s: %q", what, use.Names)
		}
		if c.warns == "" && len(tool.Warnings) != 0 {
			t.Errorf("%s: a false alarm: %q", what, tool.Warnings)
		}
		if c.warns != "" && (len(use.Warnings) != 1 || !strings.Contains(use.Warnings[0], c.warns) || !strings.Contains(strings.Join(tool.Warnings, "\n"), use.Warnings[0])) {
			t.Errorf("%s: %q, %q", what, use.Warnings, tool.Warnings)
		}
		out, err := r.Call(context.Background(), "p", "")
		if err != nil {
			out = err.Error()
		}
		if out != c.out && (err == nil || !strings.Contains(out, c.out)) {
			t.Errorf("%s: %q, want %q", what, out, c.out)
		}
		if c.secret == "tied" && len(got) != 0 {
			t.Errorf("%s: it was sent: %q", what, got)
		}
	}
}

func TestLibraryReport(t *testing.T) {
	r := withSecrets(t, "")
	r.library("chat", chatCode, chatManifest)
	r.library("alert", goes("alert", "chat"), simple("alert", "1.0", `{"chat": "1.0"}`))
	r.library("words", "", "")
	r.put("plugins/lib/lost.json", simple("lost", "1.0", ""))
	r.put("plugins/a.bas", uses("chat words", `{"chat": "1.1"}`, "return 1"))
	r.put("plugins/b.bas", uses("chat", `{"chat": "3.0"}`, "return 1"))
	r.put("plugins/c.bas", uses("nowhere", `{"nowhere": "1.0"}`, "return 1"))
	r.Reload()
	all := map[string]LibraryStatus{}
	for _, s := range r.LibraryReport() {
		all[s.Name] = s
	}
	if len(all) != 5 || all["words"].Described || all["words"].Problem != "" || len(all["words"].UsedBy) != 1 {
		t.Errorf("%+v", all)
	}
	used := all["chat"].UsedBy
	if len(used) != 3 || used[0] != (LibraryUse{By: "a", Imports: true, Requires: true, Version: "1.1"}) || used[2].By != "the library alert" {
		t.Fatalf("%+v", used)
	}
	if used[1].By != "plugins/b.bas" || used[1].Version != "3.0" || !strings.Contains(used[1].Problem, "workspace has version 1.2") {
		t.Errorf("%+v", used[1])
	}
	has(t, "nowhere", all["nowhere"].Problem, "not in the workspace")
	has(t, "lost", all["lost"].Problem, "no plugins/lib/lost.bas")
}
