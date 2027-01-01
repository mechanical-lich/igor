package secrets

import (
	"encoding/base64"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const key = `s3cr/t+Va"lue&42`

func at(address string) *url.URL {
	u, err := url.Parse(address)
	if err != nil {
		panic(err)
	}
	return u
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func open(t *testing.T, text string) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "secrets.json")
	if text != "" {
		write(t, path, text)
	}
	os.Mkdir(filepath.Join(dir, "workspace"), 0o700)
	return Open(path, filepath.Join(dir, "workspace"), false), path
}

func TestLoad(t *testing.T) {
	t.Setenv("IGOR_TEST_KEY", "from the environment")
	s, _ := open(t, `{
		"github": {"description": "Issues\n of mine", "value": "abcdefgh1", "hosts": ["API.GitHub.com.", "api.github.com", "::1"]},
		"maps": {"env": "IGOR_TEST_KEY", "hosts": ["maps.example.com"], "query": "key"},
		"unset": {"env": "IGOR_TEST_NO_SUCH_KEY"}}`)
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	all := s.List()
	if len(all) != 3 || all[0].Name != "github" || all[0].Description != "Issues of mine" || !slices.Equal(all[0].Hosts, []string{"api.github.com", "::1"}) || all[1].Query != "key" {
		t.Errorf("got %+v", all)
	}
	if v, err := s.Value("github"); v != "abcdefgh1" || err != nil {
		t.Errorf("%q, %v", v, err)
	}
	if v, err := s.Value("maps"); v != "from the environment" || err != nil {
		t.Errorf("%q, %v", v, err)
	}
	if _, err := s.Value("unset"); err == nil || !strings.Contains(err.Error(), "IGOR_TEST_NO_SUCH_KEY is not set") {
		t.Errorf("unset: %v", err)
	}
	if w := s.Warnings(); len(w) != 1 || !strings.Contains(w[0], "IGOR_TEST_NO_SUCH_KEY") {
		t.Errorf("warnings: %q", w)
	}
	if _, err := s.Get("gihub"); err == nil || !strings.Contains(err.Error(), "github, maps, unset") {
		t.Errorf("an unknown name should list those there are: %v", err)
	}
	if !all[2].Allows(at("https://anywhere.com:99")) || all[2].SentTo() != "any host" {
		t.Error("with no hosts it may go anywhere")
	}
}

func TestNoFile(t *testing.T) {
	s, _ := open(t, "")
	if s.Err() != nil || len(s.List()) != 0 || len(s.Warnings()) != 0 || s.Blank("text") != "text" || !s.Find("text").None() {
		t.Error("a missing file is no secrets, and nothing wrong")
	}
	if _, err := s.Value("x"); err == nil || !strings.Contains(err.Error(), "nor any other") {
		t.Errorf("got %v", err)
	}
}

func TestRejections(t *testing.T) {
	t.Setenv("IGOR_TEST_KEY", "short")
	for text, want := range map[string]string{
		`{"a": {"value": "1234567"}}`:                                      "shorter than 8",
		`{"a": {"env": "IGOR_TEST_KEY"}}`:                                  "fewer than 8",
		`{"a b": {"value": "12345678"}}`:                                   "simpler name",
		`{"1a": {"value": "12345678"}}`:                                    "simpler name",
		`{"a": {}}`:                                                        "either",
		`{"a": {"value": "12345678", "env": "X"}}`:                         "either",
		`{"a": {"value": "12345678", "host": ["x.com"]}}`:                  "unknown field",
		`{"a": {"value": "12345678", "hosts": ["https://x.com"]}}`:         "has to be a host name",
		`{"a": {"value": "12345678", "hosts": ["x.com:0"]}}`:               "has to be a host name",
		`{"a": {"value": "12345678", "hosts": ["*x.com"]}}`:                "has to be a host name",
		`{"a": {"value": "12345678", "hosts": [""]}}`:                      "has to be a host name",
		`{"a": {"value": "12345678", "hosts": ["x.com"], "query": "a&b"}}`: "query parameter",
		`{"a": `: "unexpected EOF",
		`{} {}`:  "after the end",
	} {
		s, _ := open(t, text)
		if err := s.Err(); err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "12345678") {
			t.Errorf("%s: %v; want %q", text, err, want)
		}
		if _, err := s.Value("a"); err == nil || len(s.List()) != 0 {
			t.Errorf("%s: should have no secrets", text)
		}
	}
}

func TestFileInsideTheWorkspace(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "deep", "secrets.json")
	os.Mkdir(filepath.Dir(path), 0o700)
	write(t, path, `{}`)
	if err := Open(path, dir, false).Err(); err == nil || !strings.Contains(err.Error(), "inside the workspace") {
		t.Errorf("got %v", err)
	}
	// A link that leads into the workspace is no better.
	home := t.TempDir()
	link := filepath.Join(home, "secrets.json")
	if err := os.Symlink(path, link); err != nil {
		t.Skip(err)
	}
	if err := Open(link, dir, false).Err(); err == nil || !strings.Contains(err.Error(), "inside the workspace") {
		t.Errorf("symlink: %v", err)
	}
}

func TestReadableByOthers(t *testing.T) {
	s, path := open(t, `{}`)
	if len(s.Warnings()) != 0 {
		t.Error("the file is private")
	}
	os.Chmod(path, 0o644)
	if w := s.Warnings(); len(w) != 1 || !strings.Contains(w[0], "chmod 600") {
		t.Errorf("got %q", w)
	}
}

func TestReadAgainWhenChanged(t *testing.T) {
	s, path := open(t, `{"a": {"value": "old-value-1", "hosts": ["x.com"]}}`)
	write(t, path, `{"a": {"value": "new-value-1", "hosts": ["y.com"]}, "b": {"value": "another-value"}}`)
	os.Chtimes(path, time.Now(), time.Now().Add(time.Second))
	if v, _ := s.Value("a"); v != "new-value-1" || len(s.List()) != 2 {
		t.Errorf("still %q", v)
	}
	// A plugin may still have the old value.
	if got := s.Blank("old-value-1 new-value-1"); got != "[secret a] [secret a]" {
		t.Errorf("got %q", got)
	}
	if found := s.Find("old-value-1"); found.CheckHost(at("https://y.com")) != nil || found.CheckHost(at("https://x.com")) == nil {
		t.Error("the hosts there are now count")
	}

	write(t, path, `{oops`)
	if _, err := s.Value("a"); err == nil || strings.Contains(err.Error(), path) {
		t.Errorf("a mistake in the file should stop its use, without naming folders: %v", err)
	}
	if s.Blank("new-value-1") != "[secret a]" {
		t.Error("blanking should go on")
	}
	if s.Find("new-value-1").CheckHost(at("https://y.com")) == nil {
		t.Error("with a mistake in the file nothing says where it may go")
	}
	os.Remove(path)
	if s.Err() != nil || len(s.List()) != 0 {
		t.Error("a file that is gone is no secrets")
	}
	if s.Blank("new-value-1") != "[secret a]" || s.Find("new-value-1").CheckHost(at("https://y.com")) == nil {
		t.Error("a value that was read stays one")
	}
}

func TestForms(t *testing.T) {
	quoted := strings.ReplaceAll(key, `"`, `\"`)
	s, _ := open(t, `{"k": {"value": "`+quoted+`", "hosts": ["ok.com"]}, "longer": {"value": "`+quoted+`-and-more"}}`)
	if s.Err() != nil {
		t.Fatal(s.Err())
	}
	for name, text := range map[string]string{
		"plain":          key,
		"base64":         base64.StdEncoding.EncodeToString([]byte(key)),
		"base64 url":     base64.RawURLEncoding.EncodeToString([]byte(key)),
		"query":          url.QueryEscape(key),
		"path":           url.PathEscape(key),
		"lower-case hex": strings.NewReplacer("%2F", "%2f", "%2B", "%2b").Replace(url.QueryEscape(key)),
		"json":           quoted,
		"json with html": strings.ReplaceAll(quoted, "&", `\u0026`),
	} {
		if got := s.Blank("<" + text + ">"); got != "<[secret k]>" {
			t.Errorf("%s: got %q", name, got)
		}
		found := s.Find("x" + text + "x")
		if found.None() || found.CheckHost(at("https://OK.com.")) != nil || found.CheckHost(at("https://evil.com")) == nil || found.Names() != "k" {
			t.Errorf("%s: found %+v", name, found)
		}
	}
	// As in a Basic header, whatever length the user name has.
	for _, user := range []string{"", "a", "ab", "abc"} {
		text := base64.StdEncoding.EncodeToString([]byte(user + key + "xyz"))
		if got := s.Blank(text); !strings.Contains(got, "[secret k]") || len(got) > len("[secret k]")+12 || s.Find(text).None() {
			t.Errorf("after %q: %q became %q", user, text, got)
		}
	}
	if got := s.Blank(key + "-and-more"); got != "[secret longer]" {
		t.Errorf("the longer one goes first: %q", got)
	}
	in := map[string]any{"list": []any{key, 5, nil}, key: true}
	out := s.BlankAll(in).(map[string]any)
	if out["list"].([]any)[0] != "[secret k]" || out["[secret k]"] != true || in["list"].([]any)[0] != key {
		t.Errorf("got %v from %v", out, in)
	}
}

func TestOneKeyUnderTwoNames(t *testing.T) {
	s, _ := open(t, `{"a": {"value": "12345678", "hosts": ["a.com"]}, "b": {"value": "12345678", "hosts": ["b.com"], "query": "k"}}`)
	found := s.Find("12345678")
	if found.CheckHost(at("https://a.com")) != nil || found.CheckHost(at("https://b.com")) != nil || found.CheckHost(at("https://c.com")) == nil {
		t.Error("it may go where either of them may")
	}
}

func TestHostsAndPorts(t *testing.T) {
	for entry, c := range map[string]struct{ yes, no string }{
		"x.com":          {"https://x.com https://x.com:443 http://x.com http://X.com.:80", "https://x.com:80 http://x.com:443 https://x.com:8443 https://y.x.com"},
		"X.com.:8443":    {"https://x.com:8443 http://x.com:8443", "https://x.com https://x.com:844"},
		"x.com:443":      {"https://x.com https://x.com:443", "https://x.com:8443 http://x.com"},
		"127.0.0.1:8791": {"http://127.0.0.1:8791", "http://127.0.0.1:8792 http://127.0.0.1 http://localhost:8791"},
		"::1":            {"http://[::1] https://[0:0::1]:443", "http://[::1]:8080"},
		"[::1]":          {"http://[::1]", "http://[::1]:8080"},
		"*.X.com.": {"https://a.x.com https://a-1.b_c.x.com:443 http://A.x.com.",
			"https://x.com https://ax.com https://x.com.evil.com https://a.x.com.evil.com https://a.x.com:8443 https://.x.com https://a..x.com https://a.x.com.. https://[fe80::1%25a.x.com]"},
		"*.x.com:8443":    {"https://a.x.com:8443 http://a.x.com:8443", "https://a.x.com https://x.com:8443 https://a.x.com:844 https://a.x.com:18443"},
		"*.x.com:443":     {"https://a.x.com", "http://a.x.com"},
		"[0:0:0::1]:8080": {"http://[::1]:8080", "http://[::1] http://[::2]:8080"},
	} {
		s, _ := open(t, `{"a": {"value": "12345678", "hosts": ["`+entry+`"]}}`)
		if s.Err() != nil {
			t.Errorf("%s: %v", entry, s.Err())
			continue
		}
		found := s.Find("12345678")
		for _, address := range strings.Fields(c.yes) {
			if err := found.CheckHost(at(address)); err != nil {
				t.Errorf("%s should allow %s: %v", entry, address, err)
			}
		}
		for _, address := range strings.Fields(c.no) {
			if found.CheckHost(at(address)) == nil {
				t.Errorf("%s should not allow %s", entry, address)
			}
		}
	}
	for _, bad := range []string{"x.com:", "x.com:http", "x.com:65536", ":443", "[x.com]:443", "[127.0.0.1]:80", "[::1", "::1]:80", "a:b:c", "x.com:80/path", ".",
		"*", "*.", "*:443", "*.com", "*.com:443", "*..com", "*.*.com", "a.*.com", "*.a.*", "x*.com", "**.x.com", "*.0.0.1", "*.x.1", "*.x.com:0", "*.x.com/p", "[*.x.com]", "*.::1"} {
		if s, _ := open(t, `{"a": {"value": "12345678", "hosts": ["`+bad+`"]}}`); s.Err() == nil {
			t.Errorf("%q was accepted as %v", bad, s.List()[0].Hosts)
		}
	}
	s, _ := open(t, `{"a": {"value": "12345678", "hosts": ["x.com", "x.com:8443"]}}`)
	if err := s.Find("12345678").CheckHost(at("https://x.com:9000")); err == nil || !strings.Contains(err.Error(), "may not be sent to x.com:9000. It may be sent to: x.com, x.com:8443.") {
		t.Errorf("the error should have the ports: %v", err)
	}
	s, _ = open(t, `{"a": {"value": "12345678", "hosts": ["x.com", "*.x.com"]}}`)
	if err := s.Find("12345678").CheckHost(at("https://y.com")); err == nil || !strings.Contains(err.Error(), "It may be sent to: *.x.com, x.com.") || s.List()[0].SentTo() != "x.com, *.x.com" {
		t.Errorf("the user should see the wildcard: %v", err)
	}
}

func TestNoHostsIsAnyHost(t *testing.T) {
	s, path := open(t, `{"a": {"value": "12345678"}, "b": {"value": "abcdefgh", "hosts": [], "query": "k"}}`)
	if s.Find("12345678 abcdefgh").CheckHost(at("http://anywhere.com:81")) != nil {
		t.Error("it may be sent anywhere")
	}
	if w := s.Warnings(); len(w) != 1 || !strings.Contains(w[0], `"b"`) {
		t.Errorf("the one with query needs a list: %q", w)
	}
	// One that the user has taken out is another matter.
	write(t, path, `{"b": {"value": "abcdefgh"}}`)
	if s.Find("12345678").CheckHost(at("https://anywhere.com")) == nil {
		t.Error("a secret that was removed may go nowhere")
	}
}

func TestSendFalseIsNowhere(t *testing.T) {
	s, _ := open(t, `{"a": {"value": "12345678", "send": false}, "b": {"value": "abcdefgh", "send": true}}`)
	if s.Err() != nil {
		t.Fatal(s.Err())
	}
	for _, address := range []string{"https://x.com", "http://127.0.0.1:8080", "http://localhost"} {
		err := s.Find("key 12345678").CheckHost(at(address))
		if err == nil || !strings.Contains(err.Error(), "may not be sent anywhere") {
			t.Errorf("%s: a secret with send false should be refused, got %v", address, err)
		}
		if err := s.Find("key abcdefgh").CheckHost(at(address)); err != nil {
			t.Errorf("%s: send true with no hosts should go anywhere: %v", address, err)
		}
	}
	for _, sec := range s.List() {
		if want := sec.Name == "a"; sec.NoSend != want || strings.HasPrefix(sec.SentTo(), "nowhere") != want {
			t.Errorf("%s: NoSend %v, SentTo %q", sec.Name, sec.NoSend, sec.SentTo())
		}
	}
	for _, bad := range []string{
		`{"a": {"value": "12345678", "send": false, "hosts": ["x.com"]}}`,
		`{"a": {"value": "12345678", "send": false, "query": "key"}}`,
	} {
		if s, _ := open(t, bad); s.Err() == nil {
			t.Errorf("accepted: %s", bad)
		}
	}
	// The same value under a second name that may be sent is allowed there.
	s, _ = open(t, `{"a": {"value": "12345678", "send": false}, "b": {"value": "12345678", "hosts": ["x.com"]}}`)
	if err := s.Find("12345678").CheckHost(at("https://x.com")); err != nil {
		t.Errorf("the second name allows x.com: %v", err)
	}
	if err := s.Find("12345678").CheckHost(at("https://y.com")); err == nil {
		t.Error("y.com is allowed by neither name")
	}
}

func TestAddress(t *testing.T) {
	t.Setenv("IGOR_TEST_HOOK", "https://Chat.example.com:8443/hooks/abcdefgh12345678")
	s, _ := open(t, `{"hook": {"env": "IGOR_TEST_HOOK", "address": true}, "unset": {"env": "IGOR_TEST_NO_SUCH_KEY", "address": true}, "not": {"value": "https://example.com/hooks/x", "address": false}}`)
	if err := s.Err(); err != nil {
		t.Fatal(err)
	}
	all := s.List()
	if !all[0].Address || all[0].SentTo() != "chat.example.com:8443" || !all[0].Allows(at("https://chat.example.com:8443/x")) || all[0].Allows(at("https://chat.example.com/x")) {
		t.Errorf("got %+v", all[0])
	}
	if all[1].Address || all[1].SentTo() != "any host" || !strings.Contains(all[2].SentTo(), "not known") {
		t.Errorf("got %+v", all[1:])
	}
	for text, want := range map[string]string{
		"at https://Chat.example.com:8443/hooks/abcdefgh12345678.": "at [secret hook].",
		"Chat.example.com:8443/hooks/abcdefgh12345678":             "[secret hook]",
		"token abcdefgh12345678":                                   "token [secret hook]",
		"POST to chat.example.com:8443, /hooks":                    "POST to chat.example.com:8443, /hooks",
	} {
		if got := s.Blank(text); got != want {
			t.Errorf("%q became %q", text, got)
		}
	}
	if err := s.Find("abcdefgh12345678").CheckHost(at("https://other.com")); err == nil || !strings.Contains(err.Error(), "may not be sent to other.com") {
		t.Errorf("its token in another request: %v", err)
	}
}

func TestAddressRejections(t *testing.T) {
	for entry, want := range map[string]string{
		`"value": "https://e.com/hooks/x", "hosts": ["e.com"]`: "Take one or the other out",
		`"value": "https://e.com/hooks/x", "query": "k"`:       "Take one or the other out",
		`"value": "https://e.com/hooks/x", "send": false`:      "Take one or the other out",
		`"value": "just-a-token"`:                              "does not begin with https://|is not a web address",
		`"value": "ftp://e.com/PRIVATE"`:                       "does not begin with https://",
		`"value": "https://e.com/PRIVATE\n"`:                   "is not a web address",
		`"value": "https:///hooks/PRIVATE"`:                    "is not a web address",
		`"value": "https://me:PRIVATE@e.com/x"`:                "user name or password",
		`"value": "https://e.com/x#PRIVATE"`:                   "has a # in it",
		`"value": "https://example.com/"`:                      "only a host",
		`"value": "http://10.0.0.1/PRIVATE"`:                   "http.allow_private",
	} {
		s, path := open(t, `{"a": {`+entry+`, "address": true}}`)
		err := s.Err()
		if err == nil || strings.Contains(err.Error(), "PRIVATE") || !slices.ContainsFunc(strings.Split(want, "|"), func(w string) bool { return strings.Contains(err.Error(), w) }) {
			t.Errorf("%s: %v", entry, err)
		}
		_ = path
	}
	for address, ok := range map[string]bool{"http://10.0.0.1/hooks/x": true, "http://nas.local/hooks/x": true, "http://93.184.216.34/hooks/x": false} {
		path := filepath.Join(t.TempDir(), "secrets.json")
		write(t, path, `{"a": {"value": "`+address+`", "address": true}}`)
		if err := Open(path, filepath.Join(filepath.Dir(path), "w"), true).Err(); (err == nil) != ok {
			t.Errorf("%s with private addresses allowed: %v", address, err)
		}
	}
}
