package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const wordsManifest = `{"name": "words", "version": "1.0", "description": "Words.", "functions": [{"name": "words_go", "description": "Go."}]}`

// A manifest that was added since is a part of the plugin, so putting the approved
// version back takes it away.
func TestPuttingBackAVersionWithoutTheManifest(t *testing.T) {
	c := newChanged(t)
	was := c.sched()
	c.put("plugins/lib/words.bas", "function word()\n    return \"hello\"\nendfunction\nfunction words_go()\nendfunction\n")
	c.put("plugins/lib/words.json", wordsManifest)
	if text, err := c.TaskDetails(c.id); err != nil || !strings.Contains(text, "plugins/lib/words.json: newly imported") {
		t.Errorf("%v\n%s", err, text)
	}
	if said, err := c.resume(Restore, Approve); err != nil {
		t.Fatalf("%q, %v", said, err)
	}
	if q := c.u.asked[1]; !strings.Contains(q, "delete     plugins/lib/words.json") || !strings.Contains(q, "overwrites or deletes") {
		t.Errorf("asked %s", q)
	}
	if now := c.sched(); now.Paused || now.Fingerprint != was.Fingerprint || c.get("plugins/lib/words.json") != "(none)" {
		t.Errorf("%+v", now)
	}

	// And the other way round.
	c.put("plugins/lib/words.bas", "function word()\n    return \"hello\"\nendfunction\nfunction words_go()\nendfunction\n")
	c.put("plugins/lib/words.json", wordsManifest)
	if _, err := c.resume(Approve); err != nil {
		t.Fatal(err)
	}
	was = c.sched()
	c.put("plugins/lib/words.json", strings.Replace(wordsManifest, "1.0", "1.1", 1))
	if _, err := c.resume(Restore, Approve); err != nil {
		t.Fatal(err)
	}
	if now := c.sched(); now.Paused || now.Fingerprint != was.Fingerprint || c.get("plugins/lib/words.json") != wordsManifest {
		t.Errorf("%+v", now)
	}
}

func TestApprovingASecretThatIsPassedToALibrary(t *testing.T) {
	a, u, _ := keyApp(t, runIssues(nil), say("1"), runIssues(nil), say("2"), runIssues(nil), say("3"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("got " + r.Header.Get("X-Key"))) }))
	defer srv.Close()
	c := &changedPlugin{App: a, t: t}
	c.put("../secrets.json", `{"token": {"description": "For the issue tracker", "value": "`+key+`"}}`)
	c.put("plugins/lib/api.bas", "function api_get(which)\nlet r = http_request(\"GET\", \""+srv.URL+"\", \"\", {\"X-Key\": secret(which)})\nreturn r[\"body\"]\nendfunction\n")
	const manifest = `{"name": "api", "version": "1.0", "description": "D.", "functions": [{"name": "api_get", "description": "D.", "params": [{"name": "which", "description": "W", "secret": true}]}]}`
	c.put("plugins/lib/api.json", manifest)
	putPlugin(t, a, "import \"api\"\nfunction manifest()\nreturn {\"name\": \"issues\", \"description\": \"Count.\", \"requires\": {\"api\": \"1.0\"}}\nendfunction\nfunction run(args)\nreturn api_get(\"token\")\nendfunction\n")

	s := newChat(t, a)
	u.next(Show, Approve)
	if events, _ := run(t, s, "one"); !strings.HasSuffix(events[1], "got [secret token]") || len(u.asked) != 2 {
		t.Fatalf("%q, asked %q", events, u.asked)
	}
	for _, want := range []string{"The plugin issues wants to use a secret", "token: For the issue tracker"} {
		if !strings.Contains(u.asked[0], want) {
			t.Errorf("the question lacks %q:\n%s", want, u.asked[0])
		}
	}
	if strings.Contains(u.asked[0], "WARNING") {
		t.Errorf("a false alarm:\n%s", u.asked[0])
	}
	if !strings.Contains(u.asked[1], "plugins/lib/api.json") || !strings.Contains(u.asked[1], `"secret": true`) {
		t.Errorf("the manifest is not among the code:\n%s", u.asked[1])
	}
	u.next()
	if run(t, s, "two"); len(u.asked) != 0 {
		t.Errorf("asked again: %q", u.asked)
	}
	c.put("plugins/lib/api.json", strings.Replace(manifest, `"W"`, `"Which"`, 1))
	u.next(Refuse)
	if run(t, s, "three"); len(u.asked) != 1 || !strings.Contains(u.asked[0], "It has been changed since") {
		t.Errorf("a change to the manifest: %q", u.asked)
	}
	// Nothing to decide about a plugin that does not load.
	c.put("plugins/lib/api.json", strings.Replace(manifest, "1.0", "2.0", 1))
	u.next()
	if _, err := a.ApproveSecrets(context.Background(), "issues"); err == nil || !strings.Contains(err.Error(), "does not load") || !strings.Contains(err.Error(), "the workspace has version 2.0") || len(u.asked) != 0 {
		t.Errorf("%v, asked %q", err, u.asked)
	}
}

func TestStepNamesOfLibraries(t *testing.T) {
	var s StepNames
	for want, c := range map[string][2]string{
		"Writing the manifest of library words": {"write_file", `{"path": "plugins/lib/words.json"}`},
		"Looking up library words":              {"describe_library", `{"name": "words"}`},
		"Writing file plugins/words.json":       {"write_file", `{"path": "plugins/words.json"}`},
	} {
		if got := s.Name(c[0], c[1]); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}
