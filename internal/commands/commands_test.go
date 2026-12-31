package commands

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func define(t *testing.T, body string) (*Set, error) {
	t.Helper()
	var defs Definitions
	if err := json.Unmarshal([]byte(body), &defs); err != nil {
		return nil, err
	}
	return Load(defs, filepath.Join(t.TempDir(), "workspace"), func(name string) bool { return name == "read_file" })
}

func set(t *testing.T, body string) *Set {
	t.Helper()
	s, err := define(t, body)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// one returns the command c, defined with these fields besides a description.
func one(t *testing.T, fields string) *Command {
	t.Helper()
	c, err := set(t, `{"c": {"description": "C.", `+fields+`}}`).Get("c")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestMistakesInDefinitions(t *testing.T) {
	param := func(fields string) string {
		return `{"c": {"description": "C.", "run": ["echo", "{p}"], "params": {"p": {"description": "P.", ` + fields + `}}}}`
	}
	for body, want := range map[string]string{
		`[]`: "have to be an object",
		`{"a b": {"description": "x", "run": ["echo"]}}`:                                           "needs a simpler name",
		`{"1a": {"description": "x", "run": ["echo"]}}`:                                            "needs a simpler name",
		`{"read_file": {"description": "x", "run": ["echo"]}}`:                                     "igor has a tool that is called that",
		`{"a": {"description": "x", "run": ["echo"]}, "a": {"description": "y", "run": ["echo"]}}`: `two commands named "a"`,
		`{"a": {"description": "x", "run": ["echo"]}, "A": {"description": "y", "run": ["echo"]}}`: `two commands named "A"`,
		`{"c": {"run": ["echo"]}}`:                                                                 `needs a "description"`,
		`{"c": {"description": "x"}}`:                                                              `needs "run"`,
		`{"c": {"description": "x", "run": []}}`:                                                   `needs "run"`,
		`{"c": {"description": "x", "run": "echo hi"}}`:                                            "cannot unmarshal string",
		`{"c": {"description": "x", "run": ["echo"], "shell": 1}}`:                                 "shell",
		`{"c": {"description": "x", "run": ["no-such-program-x"]}}`:                                "was not found in any folder of PATH",
		`{"c": {"description": "x", "run": ["/no/such/program"]}}`:                                 "does not exist or cannot be run",
		`{"c": {"description": "x", "run": ["./echo"]}}`:                                           "plain name, such as ssh, or a full path",
		`{"c": {"description": "x", "run": ["{p}"], "params": {}}}`:                                "a parameter in the name of its program",
		`{"c": {"description": "x", "run": ["echo", "a\u0000b"]}}`:                                 "zero byte",
		`{"c": {"description": "x", "run": ["echo", "{p}"]}}`:                                      `has {p} in "run", but no parameter`,
		`{"c": {"description": "x", "run": ["echo"], "params": {"p": {"type": "word"}}}}`:          `no argument in "run" uses`,
		`{"c": {"description": "x", "run": ["echo", "{p}"], "params": {"p": {}, "p": {}}}}`:        `two parameters named "p"`,
		`{"c": {"description": "x", "run": ["echo", "{p}"], "params": {"p": {"type": "word"}}}}`:   `"p" that needs a "description"`,
		`{"c": {"description": "x", "run": ["echo"], "timeout_seconds": 0}}`:                       "timeout_seconds set to 0; it can be from 1 to 600",
		`{"c": {"description": "x", "run": ["echo"], "timeout_seconds": 601}}`:                     "from 1 to 600",
		`{"c": {"description": "x", "run": ["echo"], "max_output_bytes": 1048577}}`:                "from 1 to 1048576",
		`{"c": {"description": "x", "run": ["echo"], "env": ["A=b"]}}`:                             "without a value",
		param(`"default": "x"`):                                                                    `exactly one of "choices", "type" and "pattern"`,
		param(`"type": "word", "pattern": "a"`):                                                    "exactly one of",
		param(`"type": "word", "choices": ["a"]`):                                                  "exactly one of",
		param(`"type": "path"`):                                                                    `the type "path"; there are`,
		param(`"choices": []`):                                                                     "empty list",
		param(`"choices": ["a", "-b"]`):                                                            `the choice "-b", which could never be used`,
		param(`"choices": [true]`):                                                                 "has to be text in quotes, or a number",
		param(`"choices": ["a"], "default": "b"`):                                                  `the default "b", which it does not accept`,
		param(`"type": "date", "default": "2026-02-30"`):                                           "which it does not accept",
		param(`"type": "number", "default": -1`):                                                   "must not start with -",
		param(`"pattern": "a("`):                                                                   "not a regular expression",
		param(`"pattern": "a)|(b"`):                                                                "not a regular expression",
		param(`"pattern": "\\Qa"`):                                                                 "not complete",
		param(`"type": "word", "defualt": "b"`):                                                    "defualt",
	} {
		if _, err := define(t, body); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s\n got %v\nwant %s", body, err, want)
		}
	}
}

func TestAProgramInTheWorkspaceIsRefused(t *testing.T) {
	dir := t.TempDir()
	workspace := filepath.Join(dir, "workspace")
	os.Mkdir(workspace, 0o755)
	script := filepath.Join(workspace, "x")
	os.WriteFile(script, []byte("#!/bin/sh\n"), 0o755)
	link := filepath.Join(dir, "link")
	os.Symlink(script, link)
	for _, path := range []string{script, link} {
		defs := Definitions{"c": {Description: "C.", Run: []string{path}}}
		if _, err := Load(defs, workspace, func(string) bool { return false }); err == nil || !strings.Contains(err.Error(), "inside the workspace") {
			t.Errorf("%s: %v", path, err)
		}
	}
	t.Setenv("PATH", workspace+":"+os.Getenv("PATH"))
	if _, err := Load(Definitions{"c": {Description: "C.", Run: []string{"x"}}}, workspace, func(string) bool { return false }); err == nil || !strings.Contains(err.Error(), "inside the workspace") {
		t.Errorf("through PATH: %v", err)
	}
}

func TestWhatParametersAccept(t *testing.T) {
	for fields, values := range map[string]map[any]string{ // value -> what arrives, or "" if refused
		`"choices": ["nginx", "a b", 5]`: {"nginx": "nginx", "a b": "a b", "5": "5", 5: "5", "Nginx": "", "ngin": "", "": ""},
		`"type": "word"`:                 {"web-1.example_x": "web-1.example_x", "a b": "", "a/b": "", "a;b": "", "é": "", "": "", 12: "12"},
		`"type": "number"`: {"12": "12", "2.50": "2.50", 7: "7", 2.5: "2.5", 100000000.0: "100000000", json.Number("1e3"): "1000",
			json.Number("12345678901234567890"): "12345678901234567890", "1e3": "", "x": "", ".5": "", "": "", -3: "", math.Inf(1): "", math.NaN(): ""},
		`"type": "date"`:          {"2026-12-31": "2026-12-31", "2026-02-30": "", "2026-1-1": "", "2026-12-31T10:00": ""},
		`"pattern": "[a-c]+|xyz"`: {"abc": "abc", "xyz": "xyz", "abcd": "", "wxyz": "", "xyz1": ""},
		// Whatever the declaration says:
		`"pattern": "(?s).*"`: {"a;b $(c)": "a;b $(c)", "-rf": "", "a\nb": "", "a\tb": "", "a\x1b[2J": "", "a\x00": "", "a\u202eb": "", "a\u2028b": "", "a\xff": "",
			strings.Repeat("é", maxValue): strings.Repeat("é", maxValue), strings.Repeat("a", maxValue+1): "", true: ""},
	} {
		c := one(t, `"run": ["echo", "{p}"], "params": {"p": {"description": "P.", `+fields+`}}`)
		for value, want := range values {
			args, err := c.Fill(map[string]any{"p": value})
			switch {
			case want == "" && (err == nil || !strings.Contains(err.Error(), `the parameter "p" `)):
				t.Errorf("%s: %#v gave %q, %v", fields, value, args, err)
			case want == "" && value == value && !strings.Contains(err.Error(), "accepts") && value != math.Inf(1):
				t.Errorf("%s: the error does not say what is allowed: %v", fields, err)
			case want != "" && (err != nil || args[0] != want):
				t.Errorf("%s: %#v gave %q, %v", fields, value, args, err)
			}
		}
	}
	c := one(t, `"run": ["echo", "{p}"], "params": {"p": {"description": "P.", "choices": ["a"]}}`)
	for _, value := range []any{[]any{"a"}, map[string]any{"a": 1}} {
		if _, err := c.Fill(map[string]any{"p": value}); err == nil || !strings.Contains(err.Error(), "has to be text or a number") {
			t.Errorf("%v: %v", value, err)
		}
	}
}

func TestFillingIn(t *testing.T) {
	c := one(t, `"run": ["echo", "--since={day}", "{unit}.service", "{a}{b}{a}", "{ not }", "$HOME"], "params": {
		"day": {"description": "D.", "type": "date", "default": "2026-01-01"},
		"unit": {"description": "U.", "type": "word"},
		"a": {"description": "A.", "pattern": ".*"}, "b": {"description": "B.", "pattern": ".*", "default": "+"}}`)
	args, err := c.Fill(map[string]any{"unit": "nginx", "a": "{b} {unit}", "day": nil})
	want := []string{"--since=2026-01-01", "nginx.service", "{b} {unit}+{b} {unit}", "{ not }", "$HOME"}
	if err != nil || !reflect.DeepEqual(args, want) {
		t.Errorf("got %q, %v", args, err)
	}
	if got := c.Line([]string{"a b", "it's", "x=1", "", "a\nb"}); !strings.HasSuffix(got, `/echo 'a b' 'it'\''s' x=1 '' "a\nb"`) {
		t.Errorf("line: %s", got)
	}
	if _, err := c.Fill(map[string]any{"a": "x"}); err == nil || !strings.Contains(err.Error(), `needs the parameter "unit": letters`) {
		t.Errorf("missing: %v", err)
	}
	if _, err := c.Fill(map[string]any{"a": "x", "unit": "x", "host": "y"}); err == nil || !strings.Contains(err.Error(), `no parameter "host"; it takes: day, unit, a, b`) {
		t.Errorf("unknown: %v", err)
	}
	if _, err := one(t, `"run": ["echo"]`).Fill(map[string]any{"x": 1}); err == nil || !strings.Contains(err.Error(), "it takes none") {
		t.Errorf("none: %v", err)
	}
}

func TestWarningsAboutPatterns(t *testing.T) {
	for pattern, want := range map[string]string{
		`[a-z0-9.-]+`:            "",
		`[a-z]+;[a-z]+`:          ": ;.",
		`\\$\\(x\\)`:             ": $ ( ).",
		`[a-z ]+`:                ": space.",
		"[a-z`]+":                ": `.",
		`a\\|b`:                  ": |.",
		`/var/log/.+`:            ": space ; & | $",
		`(x|(y[^a]){2,3})?`:      ": space ; & | $",
		`/var/log/[a-z/]+\\.log`: "",
	} {
		s := set(t, `{"c": {"description": "C.", "run": ["echo", "{p}"], "params": {"p": {"description": "P.", "pattern": "`+pattern+`"}}}}`)
		got := strings.Join(s.Warnings(), "\n")
		if (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("%s: %q, want %q", pattern, got, want)
		}
	}
	// The other two kinds need no warning: one is safe, and the other is what the
	// user wrote.
	s := set(t, `{"c": {"description": "C.", "run": ["echo", "{p}", "{q}"], "env": ["IGOR_TEST_NOT_SET"], "params": {
		"p": {"description": "P.", "type": "word"}, "q": {"description": "Q.", "choices": ["a; b"]}}}}`)
	if w := s.Warnings(); len(w) != 1 || !strings.Contains(w[0], "IGOR_TEST_NOT_SET is not set") {
		t.Errorf("got %q", w)
	}
}

func TestNoCommands(t *testing.T) {
	var none *Set
	if len(none.List())+len(none.Warnings()) != 0 || none.Unusable(nil) != "" || none.Changed(nil, nil, false) != nil {
		t.Error("a nil set should be empty")
	}
	if _, err := none.Get("x"); err == nil || !strings.Contains(err.Error(), "nor any other") {
		t.Errorf("got %v", err)
	}
	if _, err := set(t, `{"b": {"description": "B", "run": ["echo"]}, "a": {"description": "A", "run": ["echo"]}}`).Get("x"); err == nil || !strings.Contains(err.Error(), "The ones there are: a, b") {
		t.Errorf("got %v", err)
	}
}

func TestChangedDefinitions(t *testing.T) {
	const base = `{"c": {"description": "C.", "run": ["echo", "{p}", "s3cret-one"], "params": {"p": {"description": "P.", "type": "word"}}}}`
	blank := func(s string) string {
		return strings.NewReplacer("s3cret-one", "[secret]", "s3cret-two", "[secret]").Replace(s)
	}
	before := set(t, base)
	approved := before.Approve([]string{"c", "gone"}, blank)
	if len(approved) != 1 || strings.Contains(strings.Join(approved[0].About, "\n"), "s3cret") {
		t.Fatalf("approved: %+v", approved)
	}
	// It is read back from a file.
	raw, _ := json.Marshal(approved)
	approved = nil
	json.Unmarshal(raw, &approved)

	same := set(t, `{"c": {"params": {"p": {"type": "word", "description": "P."}}, "timeout_seconds": 30, "confirm": false, "env": [],
		"run": ["echo", "{p}", "s3cret-one"], "description": "C."}}`)
	if got := same.Changed(approved, []string{"c"}, false); len(got) != 0 {
		t.Errorf("only the layout is different: %q", got)
	}
	for from, to := range map[string][2]string{
		`"word"`:         {`"number"`, "+ parameter p: P. (a number"},
		`"C."`:           {`"D."`, "+ description: D."},
		`["echo"`:        {`["printf"`, "- run: echo {p} [secret]\n  + run: printf {p} [secret]"},
		`"run"`:          {`"timeout_seconds": 31, "run"`, "- timeout_seconds: 30\n  + timeout_seconds: 31"},
		`"run":`:         {`"max_output_bytes": 5, "run":`, "+ max_output_bytes: 5"},
		`"run": `:        {`"confirm": true, "run": `, "+ confirm: asks you each time"},
		`"run": [`:       {`"env": ["HOME"], "run": [`, "+ env: HOME"},
		`"type": "word"`: {`"type": "word", "default": "x"`, `default "x"`},
		`"s3cret-one"`:   {`"s3cret-two"`, "the difference is in a secret"},
		`"c"`:            {`"other"`, "c is not in the config any more"},
	} {
		now := set(t, strings.Replace(base, from, to[0], 1))
		changed := now.Changed(approved, []string{"c"}, false)
		if len(changed) != 1 {
			t.Errorf("%s: not noticed", to[0])
			continue
		}
		if got := now.Differences(approved, changed, blank); !strings.Contains(got, to[1]) || strings.Contains(got, "s3cret") {
			t.Errorf("%s: want %q in\n%s", to[0], to[1], got)
		}
	}
	if got := before.Changed(nil, []string{"c"}, false); len(got) != 1 || !strings.Contains(before.Differences(nil, got, blank), "was not part of what you approved") {
		t.Errorf("one that was never approved: %q", got)
	}
	if got := before.Changed(nil, []string{"c"}, true); len(got) != 0 {
		t.Errorf("one that was added: %q", got)
	}
}
