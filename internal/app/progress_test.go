package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestNotifyInAChat(t *testing.T) {
	var mu sync.Mutex
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		got = append(got, string(body))
	}))
	defer srv.Close()
	const sender = "function manifest()\nreturn {\"name\": \"post\", \"description\": \"d\", \"notifier\": true}\nendfunction\nfunction run(args)\n" +
		"return http_request(\"POST\", \"ADDRESS\", args[\"title\"] + \"/\" + args[\"status\"] + \"/\" + args[\"id\"] + \": \" + args[\"text\"])\nendfunction\n"
	const job = "function manifest()\nreturn {\"name\": \"issues\", \"description\": \"d\"}\nendfunction\nfunction run(args)\nlet a = notify(\"started\")\nlet b = notify(\"half way\")\nreturn str(a) + str(b)\nendfunction\n"
	for name, c := range map[string]struct {
		def, sender string
		sent        int
		says        string
	}{
		"a default":     {"post", strings.Replace(sender, "ADDRESS", srv.URL, 1), 2, ""},
		"no default":    {"", strings.Replace(sender, "ADDRESS", srv.URL, 1), 0, "\"started\": this is not a scheduled or background run, and the user has set no default"},
		"no plugin":     {"post", "", 0, `there is no notification plugin named "post"`},
		"not approved":  {"post", strings.Replace(strings.Replace(sender, "ADDRESS", "", 1), `args["text"])`, `args["text"], {}, "hook")`, 1), 0, "igor -approve post"},
		"a small limit": {"post", strings.Replace(sender, "ADDRESS", srv.URL, 1), 1, "\"half way\": one run may send 1 messages"},
	} {
		got = nil
		a := newApp(t, runIssues(nil), say("ok"), runIssues(nil), say("ok"))
		a.cfg.HTTP.AllowPrivate, a.cfg.Tasks.Notify = true, c.def
		if name == "a small limit" {
			a.cfg.Tasks.MaxProgressMessages = 1
		}
		u := &user{}
		a.SetApprover(u)
		os.MkdirAll(a.cfg.Home, 0o700)
		os.WriteFile(a.cfg.SecretsPath(), []byte(`{"hook": {"value": "`+srv.URL+`/hooks/abcdefgh12345678", "address": true}}`), 0o600)
		putPlugin(t, a, job)
		if c.sender != "" {
			os.WriteFile(filepath.Join(a.cfg.Workspace, "plugins", "post.bas"), []byte(c.sender), 0o600)
		}
		s := newChat(t, a)
		events, _ := run(t, s, "go")
		if len(got) != c.sent || c.sent > 0 && got[0] != "issues/progress/: started" || len(u.asked) != 0 {
			t.Errorf("%s: sent %q, asked %q", name, got, u.asked)
		}
		if noted := strings.Contains(events[1], "that were NOT sent:"); noted != (c.sent < 2) || !strings.Contains(events[1], c.says) {
			t.Errorf("%s: the result was %q", name, events[1])
		}
		run(t, s, "again") // another run, with a count of its own
		if len(got) != 2*c.sent {
			t.Errorf("%s: the second run sent %q", name, got[c.sent:])
		}
	}
}
