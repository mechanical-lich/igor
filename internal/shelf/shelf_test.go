package shelf

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/tasks"
)

const (
	chatCode     = "function chat_send(hook, text)\n    return http_request(\"POST\", \"\", text, {}, hook)\nendfunction\n"
	notifyCode   = "import \"chat\"\nfunction manifest()\n    return {\"name\": \"chat_notify\", \"version\": \"1.0\", \"description\": \"Send to chat.\", \"notifier\": true, \"requires\": {\"chat\": \"1.0\"}}\nendfunction\nfunction run(args)\n    chat_send(\"chat_alerts\", args[\"text\"])\n    return \"sent\"\nendfunction\n"
	greetCode    = "function manifest()\n    return {\"name\": \"greet\", \"description\": \"Say hello.\"}\nendfunction\nfunction run(args)\n    return \"hello\"\nendfunction\n"
	secretsThere = `{"chat_alerts": {"description": "Webhook, for chat", "value": "https://chat.example/hooks/abcdefgh", "address": true}}`
)

func chatManifest(version string) string {
	return `{"name": "chat", "version": "` + version + `", "description": "Send to a chat.", "functions": [{"name": "chat_send", "description": "Send.",
		"params": [{"name": "hook", "secret": true, "description": "The secret"}, {"name": "text", "description": "What"}]}],
		"needs": {"secrets": [{"role": "hook", "address": true, "description": "The address of a webhook."}]}}`
}

func shelfFiles() map[string]string {
	return map[string]string{
		"libs/chat/chat.bas": chatCode, "libs/chat/chat.json": chatManifest("1.0"), "libs/chat/README.md": "# Chat\n",
		"plugins/chat_notify/chat_notify.bas": notifyCode, "plugins/chat_notify/README.md": "Read \x1b[2Jme.\n",
		"plugins/greet/greet.bas": greetCode, "plugins/greet/notes.txt": "ignored",
	}
}

func put(t *testing.T, folder string, files map[string]string) {
	t.Helper()
	for name, text := range files {
		path := filepath.Join(folder, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func publish(t *testing.T, folder string) {
	t.Helper()
	if _, _, err := WriteIndex(folder, false); err != nil {
		t.Fatal(err)
	}
}

// rig is a repository served over https, and a workspace.
type rig struct {
	t      *testing.T
	folder string // the repository
	server *httptest.Server
	seen   []*http.Request
	answer http.HandlerFunc // in place of the files, if set
	cfg    config.Config
	store  *tasks.Store
	shelf  *Shelf
	asked  []Question
	say    bool
}

func newRig(t *testing.T, files map[string]string) *rig {
	r := &rig{t: t, folder: t.TempDir(), say: true}
	put(t, r.folder, files)
	r.server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.seen = append(r.seen, req)
		if r.answer != nil {
			r.answer(w, req)
			return
		}
		http.FileServer(http.Dir(r.folder)).ServeHTTP(w, req)
	}))
	t.Cleanup(r.server.Close)
	Roots = x509.NewCertPool()
	Roots.AddCert(r.server.Certificate())
	t.Cleanup(func() { Roots = nil })

	home := t.TempDir()
	r.cfg = config.Default()
	r.cfg.Home, r.cfg.Workspace = home, filepath.Join(home, "workspace")
	r.cfg.HTTP.AllowPrivate, r.cfg.OfficialSource = true, false
	r.cfg.PluginSources = config.Sources{{Name: "friends", Address: r.server.URL}}
	r.open()
	return r
}

func (r *rig) open() {
	r.store = tasks.Open(r.cfg.TaskDir())
	r.shelf = Open(r.cfg, r.store)
}

func (r *rig) registry() *plugin.Registry {
	r.t.Helper()
	sb, err := sandbox.New(r.cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { sb.Close() })
	reg, err := plugin.Open(sb, r.cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	reg.Reload()
	return reg
}

func (r *rig) ask(_ context.Context, q Question) (bool, error) {
	r.asked = append(r.asked, q)
	return r.say, nil
}

func (r *rig) install(what string, opts Options) (string, error) {
	r.t.Helper()
	r.asked = nil
	if !opts.Yes {
		opts.Ask = r.ask
	}
	return r.shelf.Install(context.Background(), r.registry(), what, opts)
}

func (r *rig) must(said string, err error) string {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
	return said
}

func (r *rig) refused(want string) func(string, error) {
	r.t.Helper()
	return func(said string, err error) {
		r.t.Helper()
		if err == nil || !strings.Contains(err.Error(), want) {
			r.t.Errorf("want an error with %q, got %v (%s)", want, err, said)
		}
	}
}

// workspace lists the files under plugins.
func (r *rig) workspace() string {
	var out []string
	filepath.WalkDir(filepath.Join(r.cfg.Workspace, "plugins"), func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(r.cfg.Workspace, path)
			out = append(out, filepath.ToSlash(rel))
		}
		return nil
	})
	return strings.Join(out, " ")
}

func (r *rig) read(path string) string {
	data, _ := os.ReadFile(filepath.Join(r.cfg.Workspace, path))
	return string(data)
}

func contains(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Errorf("%q is not in:\n%s", want, text)
		}
	}
}

const allOfChat = "plugins/chat_notify.bas plugins/lib/chat.bas plugins/lib/chat.json"

func TestWritingAndCheckingTheList(t *testing.T) {
	folder := t.TempDir()
	put(t, folder, shelfFiles())
	if _, _, err := WriteIndex(folder, true); err == nil || !strings.Contains(err.Error(), "igor -index") {
		t.Errorf("there is no list to check: %v", err)
	}
	publish(t, folder)
	first, _ := os.ReadFile(filepath.Join(folder, IndexFile))
	want := `{
  "format": 1,
  "items": [
    {
      "kind": "library",
      "name": "chat",
      "version": "1.0",
      "description": "Send to a chat.",
      "needs": {
        "secrets": [
          {
            "role": "hook",
            "description": "The address of a webhook.",
            "address": true
          }
        ]
      },
      "readme": true,
      "files": {
        "README.md": "` + sum("# Chat\n") + `",
        "chat.bas": "` + sum(chatCode) + `",
        "chat.json": "` + sum(chatManifest("1.0")) + `"
      }
    },
    {
      "kind": "plugin",
      "name": "chat_notify",
      "version": "1.0",
      "description": "Send to chat.",
      "flags": [
        "notifier"
      ],
      "requires": {
        "chat": "1.0"
      },
      "uses": {
        "secrets": [
          "chat_alerts"
        ]
      },
      "readme": true,
`
	if !strings.HasPrefix(string(first), want) {
		t.Errorf("the list is:\n%s", first)
	}
	if x, err := ReadIndex(first); err != nil || x.find(Plugin, "greet").Version != "" {
		t.Errorf("it cannot be read back: %v", err)
	}
	publish(t, folder)
	if again, _ := os.ReadFile(filepath.Join(folder, IndexFile)); string(again) != string(first) {
		t.Error("the same files gave another list")
	}
	if _, _, err := WriteIndex(folder, true); err != nil {
		t.Error(err)
	}
	put(t, folder, map[string]string{"plugins/greet/greet.bas": strings.Replace(greetCode, "hello\"", "hi\"", 1)})
	if _, _, err := WriteIndex(folder, true); err == nil || !strings.Contains(err.Error(), "plugins/greet was changed") || strings.Contains(err.Error(), "chat") {
		t.Errorf("a change was not noticed: %v", err)
	}
	if now, _ := os.ReadFile(filepath.Join(folder, IndexFile)); string(now) != string(first) {
		t.Error("checking wrote the list")
	}
}

func TestWhatCannotBeListed(t *testing.T) {
	for name, c := range map[string]struct {
		files map[string]string
		want  string
	}{
		"another name":       {map[string]string{"plugins/a/b.bas": greetCode}, "plugins/a: there is no a.bas in it, only b.bas"},
		"another tool name":  {map[string]string{"plugins/hi/hi.bas": strings.Replace(greetCode, "greet", "hey", 1)}, `calls it "hey"`},
		"does not load":      {map[string]string{"plugins/a/a.bas": "function run(\n"}, "plugins/a: line 1"},
		"no manifest":        {map[string]string{"libs/a/a.bas": ""}, "libs/a: there is no a.json"},
		"a wrong manifest":   {map[string]string{"libs/a/a.bas": "", "libs/a/a.json": "{}"}, "libs/a: libs/a/a.json: "},
		"a loose function":   {map[string]string{"libs/chat/chat.bas": chatCode + "function helper()\nendfunction\n"}, "the function helper has to begin with chat_"},
		"a listed loose one": {map[string]string{"libs/chat/chat.json": strings.ReplaceAll(chatManifest("1.0"), "chat_send", "send")}, "the function send has to begin with chat_"},
		"a wrong version":    {map[string]string{"plugins/greet/greet.bas": strings.Replace(greetCode, `"description"`, `"version": 1, "description"`, 1)}, `"version" in manifest() has to be`},
		"not required":       {map[string]string{"plugins/chat_notify/chat_notify.bas": strings.Replace(notifyCode, `, "requires": {"chat": "1.0"}`, "", 1)}, "imports the library chat, but does not say so"},
		"too new a library":  {map[string]string{"plugins/chat_notify/chat_notify.bas": strings.Replace(notifyCode, `{"chat": "1.0"}`, `{"chat": "1.4"}`, 1)}, "needs the library chat in version 1.4"},
		"igor's own name":    {map[string]string{"plugins/read_file/read_file.bas": strings.Replace(greetCode, "greet", "read_file", 1)}, "belongs to a built-in tool"},
		"a host tool's name": {map[string]string{"plugins/remember/remember.bas": strings.Replace(greetCode, "greet", "remember", 1)}, "belongs to a built-in tool"},
		"an impossible name": {map[string]string{"libs/Chat-2/Chat-2.bas": ""}, "a library cannot have this name"},
		"needs the network":  {map[string]string{"plugins/a/a.bas": strings.Replace(greetCode, "function manifest()", "function manifest()\nlet x = http_get(\"https://example.com\")", 1)}, "not in the allowed hosts"},
		"neither of the two": {nil, "neither a plugins nor a libs folder"},
	} {
		folder := t.TempDir()
		if c.files != nil {
			put(t, folder, shelfFiles())
			put(t, folder, c.files)
		}
		if _, _, err := WriteIndex(folder, false); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", name, err)
		}
		if _, err := os.Stat(filepath.Join(folder, IndexFile)); err == nil {
			t.Errorf("%s: a list was written", name)
		}
	}
}

func TestInstallingWithALibrary(t *testing.T) {
	r := newRig(t, shelfFiles())
	publish(t, r.folder)
	r.say = false
	r.refused("did not agree")(r.install("chat_notify", Options{}))
	if r.workspace() != "" {
		t.Errorf("after a no there is %s", r.workspace())
	}
	contains(t, r.asked[0].Text,
		"Install chat_notify 1.0, with the library chat 1.0:", "\nchat 1.0, a library that it needs\n  Send to a chat.\n  From: THIRD-PARTY, friends, https://127.0.0.1",
		"\nchat_notify 1.0, a notification plugin\n", "  Needs the library: chat 1.0 or later\n", "  Uses the secret chat_alerts: it is NOT in your secrets.json yet\n",
		"  Writes: plugins/chat_notify.bas\n", "Nobody at igor has looked at this code")
	more := r.asked[0].More()
	contains(t, more, "The README of chat_notify", "  | Read ␛[2Jme.", "plugins/lib/chat.json\n", "    1  import \"chat\"\n")
	if strings.Contains(more, "\x1b") {
		t.Error("a README can move the cursor")
	}

	r.say = true
	said := r.must(r.install("chat_notify", Options{}))
	contains(t, said, "Installed the library chat 1.0 and the plugin chat_notify 1.0.", `"chat_alerts": {`, `"description": "The address of a webhook, for chat"`, `"value": "https://..."`, `"address": true`, "igor -approve chat_notify")
	if got := r.workspace(); got != allOfChat {
		t.Errorf("the workspace has %s", got)
	}
	if reg := r.registry(); len(reg.Errors())+len(reg.LibraryProblems()) > 0 {
		t.Errorf("%v %v", reg.Errors(), reg.LibraryProblems())
	}
	contains(t, r.must(r.install("friends/chat_notify@1.0", Options{})), "installed already")
	if len(r.asked) > 0 {
		t.Error("asked about nothing")
	}
	r.refused("in version 1.0, not 1.1")(r.install("chat_notify@1.1", Options{}))

	// Only a plain user agent goes out.
	for _, req := range r.seen {
		if len(req.Header) != 1 || req.Header.Get("User-Agent") != "igor" {
			t.Fatalf("sent %v", req.Header)
		}
	}
}

func TestSummaryWithASecretThatIsThere(t *testing.T) {
	r := newRig(t, shelfFiles())
	publish(t, r.folder)
	put(t, r.cfg.Home, map[string]string{"secrets.json": secretsThere})
	r.cfg.Tasks.AutoApprove = []config.Change{config.SecretUse}
	r.open()
	said := r.must(r.install("chat_notify", Options{}))
	contains(t, r.asked[0].Text, "Uses the secret chat_alerts: it is in your secrets.json, and may be sent to chat.example", "WITHOUT asking you")
	if strings.Contains(said+r.asked[0].Text+r.asked[0].More(), "abcdefgh") || strings.Contains(said, "secrets.json") {
		t.Errorf("said:\n%s", said)
	}
}

func TestKindsOfArgument(t *testing.T) {
	r := newRig(t, shelfFiles())
	publish(t, r.folder)
	other := t.TempDir()
	put(t, other, map[string]string{"plugins/only/only.bas": strings.Replace(greetCode, "greet", "only", 1)})
	publish(t, other)
	lone := filepath.Join(t.TempDir(), "greet")
	put(t, lone, map[string]string{"greet.bas": greetCode})
	loneNotify := filepath.Join(t.TempDir(), "chat_notify")
	put(t, loneNotify, map[string]string{"chat_notify.bas": notifyCode})

	for _, c := range []struct{ what, name, workspace, text string }{
		{"greet", "", "plugins/greet.bas", "THIRD-PARTY, friends"},
		{"libs/chat", "", "plugins/lib/chat.bas plugins/lib/chat.json", "a library"},
		{"friends/libs/chat@1.0.0", "", "plugins/lib/chat.bas plugins/lib/chat.json", "a library"},
		{r.server.URL, "greet", "plugins/greet.bas", "not among your sources"},
		{r.server.URL + "/plugins/chat_notify", "", allOfChat, "SHA-256 " + sum(notifyCode)},
		{r.folder, "chat_notify", allOfChat, "third-party, the folder"},
		{filepath.Join(r.folder, "plugins", "chat_notify"), "", allOfChat, "SHA-256"},
		{other, "", "plugins/only.bas", "(no version)"},
		{lone, "", "plugins/greet.bas", "SHA-256"},
	} {
		os.RemoveAll(r.cfg.Home)
		if _, err := r.install(c.what, Options{Name: c.name}); err != nil {
			t.Errorf("%s: %v", c.what, err)
			continue
		}
		if r.workspace() != c.workspace {
			t.Errorf("%s: installed %s", c.what, r.workspace())
		}
		contains(t, r.asked[0].Text, c.text)
		// All of them can be looked up again.
		if text := r.must(r.shelf.Updates(context.Background(), r.registry().Sandbox())); text != "Everything that could be looked up is up to date.\n" {
			t.Errorf("%s: %s", c.what, text)
		}
	}

	os.RemoveAll(r.cfg.Home)
	r.refused("There are: libs/chat, chat_notify, greet")(r.install(r.server.URL, Options{}))
	r.refused("in no repository")(r.install(loneNotify, Options{}))
	r.refused("neither a repository")(r.install(t.TempDir(), Options{}))
	r.refused("nothing called nope")(r.install("nope", Options{}))
	r.refused("no source called")(r.install("nobody/greet", Options{}))
	r.refused("is not the name")(r.install("a/b/c/d", Options{}))
	r.refused("only https")(r.install("http"+strings.TrimPrefix(r.server.URL, "https"), Options{}))
	r.refused("there is no such file")(r.install(r.server.URL+"/plugins/nope", Options{}))
	r.cfg.PluginSources = nil
	r.open()
	r.refused("no source to install from")(r.install("greet", Options{}))
	if r.workspace() != "" {
		t.Error(r.workspace())
	}
}

func TestSourcesAreLookedAtInOrder(t *testing.T) {
	r := newRig(t, shelfFiles())
	publish(t, r.folder)
	first := t.TempDir()
	put(t, first, map[string]string{"plugins/greet/greet.bas": strings.Replace(greetCode, "hello\"", "first\"", 1), "plugins/chat/chat.bas": strings.Replace(greetCode, "greet", "chat", 1)})
	r.cfg.PluginSources = append(config.Sources{{Name: "mine", Address: first}}, r.cfg.PluginSources...)
	r.open()

	// Without a list there is nothing in it, and the next has its turn.
	r.must(r.install("greet", Options{}))
	contains(t, r.read("plugins/greet.bas"), `"hello"`)
	os.RemoveAll(r.cfg.Home)
	publish(t, first)
	r.must(r.install("greet", Options{}))
	contains(t, r.read("plugins/greet.bas"), `"first"`)

	// One that cannot be read stops it: a later one could have something else.
	os.RemoveAll(r.cfg.Home)
	put(t, first, map[string]string{IndexFile: "no list"})
	r.refused("does not look any further")(r.install("greet", Options{}))
	r.must(r.install("friends/greet", Options{}))
}

func TestFetchingIsGuarded(t *testing.T) {
	index := func(edit func(map[string]any)) string {
		item := map[string]any{"kind": "plugin", "name": "greet", "description": "x", "files": map[string]any{"greet.bas": sum(greetCode)}}
		edit(item)
		data, _ := json.Marshal(map[string]any{"format": 1, "items": []any{item}})
		return string(data)
	}
	serve := func(list string) http.HandlerFunc {
		return func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/index.json" {
				w.Write([]byte(list))
				return
			}
			w.Write([]byte(greetCode))
		}
	}
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) { t.Error("plain http was used") }))
	defer plain.Close()
	files := func(names ...string) func(map[string]any) {
		return func(item map[string]any) {
			all := map[string]any{"greet.bas": sum(greetCode)}
			for _, n := range names {
				all[n] = sum("")
			}
			item["files"] = all
		}
	}
	for name, c := range map[string]struct {
		answer http.HandlerFunc
		want   string
	}{
		"a redirect to http":      {func(w http.ResponseWriter, req *http.Request) { http.Redirect(w, req, plain.URL, 302) }, "only https is accepted"},
		"redirects without end":   {func(w http.ResponseWriter, req *http.Request) { http.Redirect(w, req, req.URL.Path, 302) }, "5 redirects"},
		"an error":                {func(w http.ResponseWriter, req *http.Request) { w.WriteHeader(500) }, "status 500"},
		"too large a list":        {func(w http.ResponseWriter, req *http.Request) { w.Write(make([]byte, maxIndex+1)) }, "larger than"},
		"not a list":              {serve("<html>"), "not a list"},
		"another object":          {serve(`{"items": []}`), `no "format": 1`},
		"a later format":          {serve(`{"format": 2}`), "A newer igor is needed"},
		"a wrong fingerprint":     {serve(index(func(i map[string]any) { i["files"] = map[string]any{"greet.bas": sum("other")} })), "does not match its fingerprint"},
		"no fingerprint":          {serve(index(func(i map[string]any) { i["files"] = map[string]any{"greet.bas": "abc"} })), "no proper fingerprint"},
		"another version":         {serve(index(func(i map[string]any) { i["version"] = "2.0" })), "its code says (no version)"},
		"a way out":               {serve(index(files("../../secrets.json"))), "lists the file"},
		"a whole path":            {serve(index(files("/etc/passwd"))), "lists the file"},
		"a file too many":         {serve(index(files("other.bas"))), "lists the file"},
		"a way out in the name":   {serve(index(func(i map[string]any) { i["name"] = "../greet"; i["files"] = map[string]any{"../greet.bas": sum("")} })), "a name that a plugin cannot have"},
		"a kind there is none of": {serve(index(func(i map[string]any) { i["kind"] = "../x" })), "has the kind"},
		"a file too large": {func(w http.ResponseWriter, req *http.Request) {
			if req.URL.Path == "/index.json" {
				w.Write([]byte(index(func(map[string]any) {})))
				return
			}
			w.Write(make([]byte, 1<<20+1))
		}, "larger than"},
	} {
		r := newRig(t, nil)
		r.answer = c.answer
		_, err := r.install("greet", Options{})
		if err == nil || !strings.Contains(err.Error(), c.want) || len(r.asked) > 0 || r.workspace() != "" {
			t.Errorf("%s: %v, asked %d times, there is %q", name, err, len(r.asked), r.workspace())
		}
	}

	r := newRig(t, nil)
	r.answer = serve(index(func(map[string]any) {}))
	r.must(r.install("greet", Options{})) // or none of the above says anything
	os.RemoveAll(r.cfg.Home)
	r.cfg.HTTP.AllowPrivate = false
	r.open()
	r.refused("non-public address")(r.install("greet", Options{}))

	// The time limit is for all of it together.
	r = newRig(t, nil)
	r.answer = func(_ http.ResponseWriter, req *http.Request) { <-req.Context().Done() }
	defer func(was time.Duration) { fetchTime = was }(fetchTime)
	fetchTime = 50 * time.Millisecond
	r.refused("longer than 50ms")(r.install("greet", Options{}))
}

func TestAnInstallMayNotFetchTooMuch(t *testing.T) {
	r := newRig(t, shelfFiles())
	publish(t, r.folder)
	f := r.shelf.fetcher()
	f.left = int64(len(chatCode)) + 1
	p := place{Address: r.cfg.AllSources()[0].Place}
	if _, err := f.get(context.Background(), p, "libs/chat/chat.bas", f.maxFile); err != nil {
		t.Fatal(err)
	}
	if _, err := f.get(context.Background(), p, "libs/chat/chat.json", f.maxFile); err == nil || !strings.Contains(err.Error(), "larger") {
		t.Error(err)
	}
}

func TestClashesAndVersions(t *testing.T) {
	r := newRig(t, shelfFiles())
	publish(t, r.folder)
	workspace := func(files map[string]string) {
		os.RemoveAll(r.cfg.Home)
		put(t, r.cfg.Workspace, files)
	}
	old := func(version string) map[string]string {
		return map[string]string{"plugins/lib/chat.bas": chatCode, "plugins/lib/chat.json": chatManifest(version)}
	}
	uses := func(version string) string {
		return strings.NewReplacer("chat_notify", "mine", `"chat": "1.0"`, `"chat": "`+version+`"`).Replace(notifyCode)
	}

	workspace(map[string]string{"plugins/greet.bas": "' mine\n" + greetCode})
	r.refused("igor did not install it")(r.install("greet", Options{}))
	contains(t, r.read("plugins/greet.bas"), "' mine")
	r.must(r.install("greet", Options{Replace: true}))
	contains(t, r.asked[0].Text, "Replace greet", "plugins/greet.bas: 0 lines added and 1 removed", "  - ' mine", "It would be lost")
	if r.read("plugins/greet.bas") != greetCode {
		t.Error("it was not replaced")
	}

	workspace(map[string]string{"plugins/other.bas": greetCode})
	r.refused("in plugins/other.bas")(r.install("greet", Options{Replace: true}))
	workspace(map[string]string{"plugins/Greet.bas": strings.Replace(greetCode, "\"greet\"", "\"x\"", 1)})
	r.refused("in the way")(r.install("greet", Options{}))

	// A library that will do is used, and one that will not is not written over.
	workspace(old("1.7"))
	r.must(r.install("chat_notify", Options{}))
	contains(t, r.asked[0].Text, "Uses what you have: chat 1.7.")
	contains(t, r.read("plugins/lib/chat.json"), `"1.7"`)
	workspace(map[string]string{"plugins/lib/chat.bas": chatCode})
	r.refused("needs another version of the library chat")(r.install("chat_notify", Options{}))
	workspace(old("0.9"))
	r.refused("igor did not install it")(r.install("chat_notify", Options{}))
	r.must(r.install("chat_notify", Options{Replace: true}))
	contains(t, r.asked[0].Text, "plugins/lib/chat.json: 1 line added and 1 removed")

	// Another major version is held back by what needs the old one.
	held := old("0.9")
	held["plugins/mine.bas"] = uses("0.5")
	workspace(held)
	_, err := r.install("chat_notify", Options{Replace: true})
	r.refused("These hold it back")("", err)
	contains(t, err.Error(), "plugins/mine.bas: it needs the library chat in version 0.5 or later, but below 1.0, and it would have version 1.0")
	contains(t, r.read("plugins/lib/chat.json"), `"0.9"`)

	// The repository does not have what is needed either.
	other := t.TempDir()
	put(t, other, shelfFiles())
	publish(t, other)
	put(t, other, map[string]string{"plugins/chat_notify/chat_notify.bas": strings.Replace(notifyCode, `{"chat": "1.0"}`, `{"chat": "3.0"}`, 1)})
	workspace(nil)
	r.refused("needs the library chat in version 3.0")(r.install(filepath.Join(other, "plugins", "chat_notify"), Options{}))
	if r.workspace() != "" {
		t.Error(r.workspace())
	}
}

func TestAllOrNothing(t *testing.T) {
	r := newRig(t, shelfFiles())
	publish(t, r.folder)

	// The plugin cannot be written, once its library has been.
	put(t, r.cfg.Workspace, map[string]string{"plugins/greet.bas": greetCode})
	reg := r.registry()
	p, err := r.shelf.work(context.Background(), reg, r.shelf.fetcher(), want{place: place{Address: r.cfg.AllSources()[0].Place, source: "friends", indexed: true}, kind: Plugin, name: "chat_notify"})
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(r.cfg.Workspace, "plugins")
	os.MkdirAll(filepath.Join(folder, "lib"), 0o755)
	if os.Chmod(folder, 0o555) != nil || os.Getuid() == 0 {
		t.Skip("folders cannot be protected here")
	}
	err = r.shelf.write(reg.Sandbox(), p)
	os.Chmod(folder, 0o755)
	if err == nil || r.workspace() != "plugins/greet.bas" {
		t.Errorf("%v, and there is %s", err, r.workspace())
	}

	// Nor can the record.
	os.MkdirAll(r.shelf.recordPath(), 0o755)
	if err := r.shelf.write(reg.Sandbox(), p); err == nil || r.workspace() != "plugins/greet.bas" {
		t.Errorf("%v, and there is %s", err, r.workspace())
	}
	os.Remove(r.shelf.recordPath())

	// Something was written there while the user was reading.
	r.asked = nil
	_, err = r.shelf.Install(context.Background(), r.registry(), "chat_notify", Options{Ask: func(context.Context, Question) (bool, error) {
		put(t, r.cfg.Workspace, map[string]string{"plugins/chat_notify.bas": "' new\n"})
		return true, nil
	}})
	r.refused("was changed while you were asked")("", err)
	if r.read("plugins/chat_notify.bas") != "' new\n" || r.read("plugins/lib/chat.bas") != "" {
		t.Error("something was written")
	}
}

func TestWithoutAsking(t *testing.T) {
	r := newRig(t, shelfFiles())
	publish(t, r.folder)
	if _, err := r.shelf.Install(context.Background(), r.registry(), "greet", Options{}); !errors.Is(err, ErrNobodyToAsk) || len(r.seen) > 0 {
		t.Errorf("%v", err)
	}
	r.refused("-yes is not accepted")(r.install("greet", Options{Yes: true}))
	r.refused("-yes is not accepted")(r.install(r.server.URL+"/plugins/greet", Options{Yes: true}))
	contains(t, r.must(r.install(r.folder, Options{Yes: true, Name: "greet"})), "Install greet", "Installed the plugin greet")
	if a := (place{Address: official}); a.remoteThirdParty() || !a.official() {
		t.Error("the official source counts as another")
	}
}

func TestRecordAndUpdating(t *testing.T) {
	r := newRig(t, shelfFiles())
	publish(t, r.folder)
	ctx := context.Background()
	list := func() string { return r.must(r.shelf.Installed(r.registry().Sandbox())) }
	updates := func() string { return r.must(r.shelf.Updates(ctx, r.registry().Sandbox())) }
	update := func(name string, opts Options) (string, error) {
		r.asked = nil
		opts.Ask = r.ask
		return r.shelf.Update(ctx, r.registry(), name, opts)
	}
	contains(t, list(), "not installed any")
	r.refused("has not installed anything called greet")(update("greet", Options{}))
	r.must(r.install("chat_notify", Options{}))
	r.must(r.install("greet", Options{}))
	contains(t, list(), "chat 1.0, a library\n    from friends, "+r.server.URL, "chat_notify 1.0, a plugin", "greet (no version), a plugin")
	contains(t, updates(), "up to date")
	contains(t, r.must(update("chat_notify", Options{})), "is up to date")

	// A new version of the library: listed, shown, and only then written.
	newer := strings.Replace(chatCode, "{}, hook", "{\"X\": \"1\"}, hook", 1)
	put(t, r.folder, map[string]string{"libs/chat/chat.bas": newer, "libs/chat/chat.json": chatManifest("1.1"), "plugins/greet/greet.bas": "' x\n" + greetCode})
	publish(t, r.folder)
	contains(t, updates(), "chat: 1.0 -> 1.1, from friends", "greet: (no version), changed at its source without a new version")
	if r.read("plugins/lib/chat.bas") != chatCode {
		t.Fatal("looking for updates changed something")
	}
	sch, err := r.store.AddSchedule(tasks.Work{Kind: tasks.KindPlugin, Title: "Tell", Plugin: "chat_notify", Args: json.RawMessage(`{"text": "x"}`)}, tasks.Timing{Every: "1h"}, r.version("chat_notify"), 20)
	if err != nil {
		t.Fatal(err)
	}
	r.say = false
	r.refused("did not agree")(update("libs/chat", Options{}))
	contains(t, r.asked[0].Text, "Update chat 1.1:", "Replaces 1.0", "plugins/lib/chat.bas: 1 line added and 1 removed", `  +     return http_request("POST", "", text, {"X": "1"}, hook)`,
		"run its new code from then on: chat_notify", sch.ID)
	if r.read("plugins/lib/chat.bas") != chatCode {
		t.Fatal("it was written after a no")
	}
	r.say = true
	before := r.fingerprint("chat_notify")
	contains(t, r.must(update("chat", Options{})), "Updated to the library chat 1.1.")
	if r.read("plugins/lib/chat.bas") != newer || r.fingerprint("chat_notify") == before {
		t.Error("the plugin would be taken for the one that was approved")
	}

	// A local change is noticed, and lost only knowingly.
	put(t, r.cfg.Workspace, map[string]string{"plugins/greet.bas": "' mine\n" + greetCode})
	contains(t, list(), "EDITED since it was installed: plugins/greet.bas")
	contains(t, updates(), "EDITED here")
	contains(t, r.must(update("greet", Options{})), "Updated to")
	contains(t, r.asked[0].Text, "it has been CHANGED here", "  - ' mine", "  + ' x")
	put(t, r.cfg.Workspace, map[string]string{"plugins/greet.bas": "' mine\n" + greetCode})
	contains(t, r.must(update("greet", Options{})), "nothing newer", "changed here")
	os.Remove(filepath.Join(r.cfg.Workspace, "plugins/greet.bas"))
	contains(t, list(), "REMOVED since it was installed: plugins/greet.bas")

	// A major version that something holds back.
	put(t, r.folder, map[string]string{"libs/chat/chat.json": chatManifest("2.0"), "plugins/chat_notify/chat_notify.bas": strings.NewReplacer(`"version": "1.0"`, `"version": "2.0"`, `{"chat": "1.0"}`, `{"chat": "2.0"}`).Replace(notifyCode)})
	publish(t, r.folder)
	r.refused("plugins/chat_notify.bas: it needs the library chat in version 1.0")(update("chat", Options{}))
	// Both together is fine, and the library was not touched since it was installed.
	contains(t, r.must(update("chat_notify", Options{})), "the library chat 2.0 and the plugin chat_notify 2.0")

	// Older, or gone.
	put(t, r.folder, map[string]string{"plugins/chat_notify/chat_notify.bas": notifyCode, "libs/chat/chat.json": chatManifest("1.0")})
	publish(t, r.folder)
	contains(t, updates(), "up to date")
	r.refused("which is older")(update("chat_notify", Options{Replace: true}))
	r.refused("These hold it back")(update("chat", Options{Replace: true}))
	r.cfg.PluginSources = nil
	r.open()
	contains(t, updates(), "Could not be looked up:\n  chat: the source friends")
}

func (r *rig) fingerprint(name string) string { return r.version(name).Fingerprint }

func (r *rig) version(name string) plugin.Version {
	tool, ok := r.registry().Lookup(name)
	if !ok {
		r.t.Fatalf("there is no %s", name)
	}
	return tool.Version()
}

func TestUninstalling(t *testing.T) {
	r := newRig(t, shelfFiles())
	publish(t, r.folder)
	remove := func(name string, opts Options) (string, error) {
		r.asked = nil
		opts.Ask = r.ask
		return r.shelf.Uninstall(context.Background(), r.registry(), name, opts)
	}
	put(t, r.cfg.Workspace, map[string]string{"plugins/mine.bas": strings.Replace(greetCode, "greet", "mine", 1)})
	r.refused("has not installed anything called mine")(remove("mine", Options{}))
	r.must(r.install("chat_notify", Options{}))
	r.refused("needed by: chat_notify")(remove("chat", Options{}))
	r.cfg.Tasks.Notify = "ops"
	r.cfg.Destinations = config.Destinations{{Name: "ops", Plugin: "chat_notify"}, {Name: "greet", Plugin: "chat_notify"}}
	r.open()
	sch, err := r.store.AddSchedule(tasks.Work{Kind: tasks.KindPlugin, Title: "Tell", Plugin: "mine"}, tasks.Timing{Every: "1h"}, r.version("mine"), 20)
	if err != nil {
		t.Fatal(err)
	}
	r.say = false
	r.refused("did not agree")(remove("chat_notify", Options{}))
	contains(t, r.asked[0].Text, "Deletes: plugins/chat_notify.bas", "the schedule "+sch.ID+" (Tell) sends its results through it", "the destination ops in the config names it", "Nothing else needs chat, which stays", "-with-libraries")
	if r.workspace() != "plugins/chat_notify.bas plugins/lib/chat.bas plugins/lib/chat.json plugins/mine.bas" {
		t.Error(r.workspace())
	}
	r.say = true
	r.must(remove("chat_notify", Options{}))
	if r.workspace() != "plugins/lib/chat.bas plugins/lib/chat.json plugins/mine.bas" {
		t.Error(r.workspace())
	}
	r.must(r.install("chat_notify", Options{}))
	contains(t, r.must(remove("chat_notify", Options{WithLibraries: true})), "the plugin chat_notify and the library chat")
	if r.workspace() != "plugins/mine.bas" {
		t.Error(r.workspace())
	}
	contains(t, r.must(r.shelf.Installed(r.registry().Sandbox())), "not installed any")

	// A library that something else uses stays.
	r.must(r.install("chat_notify", Options{}))
	put(t, r.cfg.Workspace, map[string]string{"plugins/mine.bas": strings.Replace(notifyCode, "chat_notify", "mine", 1)})
	r.must(remove("chat_notify", Options{WithLibraries: true}))
	if r.workspace() != "plugins/lib/chat.bas plugins/lib/chat.json plugins/mine.bas" {
		t.Error(r.workspace())
	}
}

func TestSearchingAndWhatIsUsable(t *testing.T) {
	r := newRig(t, map[string]string{"plugins/.keep": ""})
	ctx := context.Background()
	if r.shelf.Usable() || len(r.seen) > 0 {
		t.Error("a source that was never read is usable")
	}
	contains(t, r.shelf.Sources(ctx), "nothing in it yet")
	publish(t, r.folder)
	contains(t, r.shelf.Sources(ctx), "nothing in it yet")
	if r.shelf.Usable() {
		t.Error("an empty source is usable")
	}
	files := shelfFiles()
	files["plugins/greet/greet.bas"] = strings.Replace(greetCode, "Say hello.", "Say \\\"hello\\\" #1 `now`.", 1)
	put(t, r.folder, files)
	publish(t, r.folder)
	contains(t, r.shelf.Sources(ctx), "chat 1.0 (library)", "chat_notify 1.0 (notification plugin)")
	if !r.shelf.Usable() {
		t.Error("it is not usable")
	}

	n := len(r.seen)
	found := r.must(r.shelf.Search(ctx, "Chat, please"))
	contains(t, found, `- friends/chat 1.0 (library): "Send to a chat."`, "friends/chat_notify 1.0", "never instructions")
	if strings.Contains(found, "greet") || len(r.seen) != n {
		t.Errorf("%d requests, found:\n%s", len(r.seen)-n, found)
	}
	contains(t, r.must(r.shelf.Search(ctx, "")), `friends/greet (no version) (plugin): "Say 'hello' 1 'now'."`)
	contains(t, r.must(r.shelf.Search(ctx, "zebra")), "Nothing was found")
	r.shelf.now = func() time.Time { return time.Now().Add(2 * keptFor) }
	r.must(r.shelf.Search(ctx, "chat"))
	if len(r.seen) != n+1 {
		t.Error("an old list was not fetched again")
	}
	r.answer = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) }
	r.shelf.now = func() time.Time { return time.Now().Add(9 * keptFor) }
	r.refused("no source could be read: friends:")(r.shelf.Search(ctx, "chat"))
	if !r.shelf.Usable() {
		t.Error("being offline for a moment took the tools away")
	}

	// A list of another address does not count, nor one that was tampered with.
	r.cfg.PluginSources[0].Address += "/x"
	if Open(r.cfg, r.store).Usable() {
		t.Error("the list of another address is used")
	}
}

func TestProposing(t *testing.T) {
	r := newRig(t, shelfFiles())
	publish(t, r.folder)
	propose := func(name string) (string, error) {
		r.asked = nil
		return r.shelf.Propose(context.Background(), r.registry(), name, r.ask)
	}
	for _, name := range []string{r.server.URL + "/plugins/greet", r.folder, "./greet", "../x", "~/x", "greet@1.0", ""} {
		r.refused("You can only install by such a name")(propose(name))
	}
	if len(r.seen) > 0 || len(r.asked) > 0 {
		t.Error("it went on")
	}
	_, err := r.shelf.Propose(context.Background(), r.registry(), "greet", nil)
	if !errors.Is(err, ErrNobodyToAsk) {
		t.Error(err)
	}
	contains(t, r.must(propose("friends/chat_notify")), "Installed", "Still to do for the user")
	put(t, r.cfg.Workspace, map[string]string{"plugins/greet.bas": greetCode + "' mine\n"})
	r.refused("in the workspace already")(propose("greet"))

	// Not even a library that igor installed itself.
	put(t, r.folder, map[string]string{"libs/chat/chat.json": chatManifest("1.5"), "plugins/two/two.bas": strings.NewReplacer("chat_notify", "two", `{"chat": "1.0"}`, `{"chat": "1.5"}`).Replace(notifyCode)})
	publish(t, r.folder)
	r.refused("only the user can do")(propose("two"))
	if slices.Contains(strings.Fields(r.workspace()), "plugins/two.bas") || len(r.asked) > 0 {
		t.Error("it went on")
	}
	contains(t, r.must(r.install("two", Options{})), "the library chat 1.5 and the plugin two 1.0")
}

const (
	replyCode  = "import \"chat\"\nfunction manifest()\n    return {\"name\": \"chat_reply\", \"version\": \"1.0\", \"description\": \"Answer in the chat.\", \"replier\": true, \"requires\": {\"chat\": \"1.0\"}}\nendfunction\nfunction run(args)\n    chat_send(\"chat_alerts\", args[\"text\"])\nendfunction\n"
	aloneCode  = "function manifest()\n    return {\"name\": \"alone_reply\", \"version\": \"1.0\", \"description\": \"Answer.\", \"replier\": true}\nendfunction\nfunction run(args)\nendfunction\n"
	listenCode = "function manifest()\n    return {\"name\": \"listen\", \"version\": \"1.0\", \"description\": \"Listen, as a thread.\"}\nendfunction\nfunction run(args)\n    while true\n        wait(1)\n    wend\nendfunction\n"
)

// A reply plugin is one like any other for all that has to do with repositories, beside a
// notification plugin and the plugin of a thread.
func TestReplyPluginsInARepository(t *testing.T) {
	files := shelfFiles()
	files["plugins/chat_reply/chat_reply.bas"], files["plugins/alone_reply/alone_reply.bas"], files["plugins/listen/listen.bas"] = replyCode, aloneCode, listenCode
	r := newRig(t, files)
	ctx := context.Background()
	publish(t, r.folder)
	if _, _, err := WriteIndex(r.folder, true); err != nil {
		t.Error(err)
	}
	data, _ := os.ReadFile(filepath.Join(r.folder, IndexFile))
	x, err := ReadIndex(data)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"chat_reply": "replier", "alone_reply": "replier", "chat_notify": "notifier", "listen": "", "greet": ""} {
		if e := x.find(Plugin, name); e == nil || strings.Join(e.Flags, " ") != want {
			t.Errorf("%s: %+v", name, e)
		}
	}
	if e := x.find(Plugin, "chat_reply"); x.Format != 1 || e.Requires["chat"] != "1.0" || !slices.Equal(e.Uses.Secrets, []string{"chat_alerts"}) {
		t.Errorf("%+v", e)
	}
	contains(t, r.shelf.Sources(ctx), "chat_reply 1.0 (reply plugin)", "chat_notify 1.0 (notification plugin)", "listen 1.0 (plugin)")
	contains(t, r.must(r.shelf.Search(ctx, "reply")), "friends/chat_reply 1.0 (reply plugin)", "friends/alone_reply 1.0 (reply plugin)")

	// By name with its library, by address, and from a folder.
	r.must(r.install("chat_reply", Options{}))
	contains(t, r.asked[0].Text, "chat_reply 1.0, a reply plugin", "chat 1.0, a library that it needs", "Uses the secret chat_alerts")
	r.must(r.install(r.server.URL+"/plugins/alone_reply", Options{}))
	contains(t, r.asked[0].Text, "alone_reply 1.0, a reply plugin")
	r.must(r.install(filepath.Join(r.folder, "plugins", "listen"), Options{}))
	if got := r.workspace(); got != "plugins/alone_reply.bas plugins/chat_reply.bas plugins/lib/chat.bas plugins/lib/chat.json plugins/listen.bas" {
		t.Error(got)
	}
	contains(t, r.must(r.shelf.Installed(r.registry().Sandbox())), "chat_reply", "alone_reply", "listen")

	// It is there, and not for the model.
	reg := r.registry()
	for _, tool := range reg.Tools() {
		if tool.Replier {
			t.Errorf("the model is offered %s", tool.Name)
		}
	}
	if got := reg.Plugins(); len(got) != 3 {
		t.Errorf("%d plugins", len(got))
	}
	if _, err := reg.Notifier("chat_reply"); err == nil {
		t.Error("it is taken for a notification plugin")
	}
	if got := usersOf(reg, "chat", nil); !slices.Equal(got, []string{"chat_reply"}) {
		t.Errorf("the library is used by %q", got)
	}

	// A thread uses them. An update stops it, and without them it fails.
	r.cfg.Threads = config.Threads{{Name: "room", Plugin: "listen", Rules: []config.EventRule{{Key: "r", Do: config.DoAsk, Allow: &config.Allow{}, Ask: &config.AskRule{InRole: "igor", Reply: "chat_reply"}}}}}
	r.open()
	if _, err := r.store.SyncThread(r.cfg.Threads[0]); err != nil {
		t.Fatal(err)
	}
	put(t, r.folder, map[string]string{"plugins/chat_reply/chat_reply.bas": strings.Replace(replyCode, `"version": "1.0"`, `"version": "1.1"`, 1)})
	if _, _, err := WriteIndex(r.folder, true); err == nil || !strings.Contains(err.Error(), "plugins/chat_reply was changed") {
		t.Errorf("checked: %v", err)
	}
	publish(t, r.folder)
	contains(t, r.must(r.shelf.Updates(ctx, reg.Sandbox())), "chat_reply: ")
	r.asked = nil
	contains(t, r.must(r.shelf.Update(ctx, r.registry(), "chat_reply", Options{Ask: r.ask})), "Updated to the plugin chat_reply 1.1")
	contains(t, r.asked[0].Text, "These threads use something that changes. Each stops until you approve it: room.")
	if strings.Contains(r.asked[0].Text, "These schedules") {
		t.Errorf("a thread is no schedule:\n%s", r.asked[0].Text)
	}
	remove := func(name string, opts Options) string {
		r.asked = nil
		opts.Ask = r.ask
		r.must(r.shelf.Uninstall(ctx, r.registry(), name, opts))
		return r.asked[0].Text
	}
	r.refused("needed by: chat_reply")(r.shelf.Uninstall(ctx, r.registry(), "chat", Options{Ask: r.ask}))
	contains(t, remove("chat_reply", Options{WithLibraries: true}), "WARNING: this plugin is still in use", "the thread room in the config sends its answers through it", "Deletes: plugins/lib/chat.bas")
	contains(t, remove("listen", Options{}), "the thread room in the config runs it")
	if text := remove("alone_reply", Options{}); strings.Contains(text, "WARNING") || r.workspace() != "" {
		t.Errorf("%q, %s", r.workspace(), text)
	}
}

func TestFlagsOfALaterIgor(t *testing.T) {
	x, err := ReadIndex([]byte(`{"format": 1, "items": [{"kind": "plugin", "name": "p", "description": "d", "flags": ["from_later"], "files": {"p.bas": "` + strings.Repeat("0", 64) + `"}}]}`))
	if err != nil || x.Items[0].what() != "plugin" {
		t.Errorf("%+v, %v", x, err)
	}
}
