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
	return Open(path, filepath.Join(dir, "workspace")), path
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
	if all[2].Allows("anywhere.com") || !strings.Contains(all[2].SentTo(), "nowhere") {
		t.Error("with no hosts it may go nowhere")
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
		`{"a": {"value": "12345678", "hosts": ["https://x.com"]}}`:         "only a host name",
		`{"a": {"value": "12345678", "hosts": ["x.com:80"]}}`:              "only a host name",
		`{"a": {"value": "12345678", "hosts": ["*.x.com"]}}`:               "only a host name",
		`{"a": {"value": "12345678", "hosts": [""]}}`:                      "only a host name",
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
	if err := Open(path, dir).Err(); err == nil || !strings.Contains(err.Error(), "inside the workspace") {
		t.Errorf("got %v", err)
	}
	// A link that leads into the workspace is no better.
	home := t.TempDir()
	link := filepath.Join(home, "secrets.json")
	if err := os.Symlink(path, link); err != nil {
		t.Skip(err)
	}
	if err := Open(link, dir).Err(); err == nil || !strings.Contains(err.Error(), "inside the workspace") {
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
	if found := s.Find("old-value-1"); found.CheckHost("y.com") != nil || found.CheckHost("x.com") == nil {
		t.Error("the hosts there are now count")
	}

	write(t, path, `{oops`)
	if _, err := s.Value("a"); err == nil || strings.Contains(err.Error(), path) {
		t.Errorf("a mistake in the file should stop its use, without naming folders: %v", err)
	}
	if s.Blank("new-value-1") != "[secret a]" {
		t.Error("blanking should go on")
	}
	os.Remove(path)
	if s.Err() != nil || len(s.List()) != 0 {
		t.Error("a file that is gone is no secrets")
	}
	if s.Blank("new-value-1") != "[secret a]" || s.Find("new-value-1").CheckHost("y.com") == nil {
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
		if found.None() || found.CheckHost("OK.com.") != nil || found.CheckHost("evil.com") == nil || found.Names() != "k" {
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
	if found.CheckHost("a.com") != nil || found.CheckHost("b.com") != nil || found.CheckHost("c.com") == nil {
		t.Error("it may go where either of them may")
	}
}
