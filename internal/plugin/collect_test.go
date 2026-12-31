package plugin

import (
	"context"
	"testing"
)

func TestWhatIsPassedOn(t *testing.T) {
	r := withSecrets(t, "")
	for _, c := range []struct {
		back, print   string
		text          string // with a summary, and without one unless plain is given
		plain         string
		quiet, silent bool
	}{
		{back: `"just text"`, text: "just text"},
		{back: `{"notify": true, "text": "1 new"}`, text: "1 new"},
		{back: `{"notify": true, "message": "1 new"}`, text: "1 new"},
		{back: `{"notify": true, "data": "1 new"}`, text: "1 new"},
		{back: `{"notify": true, "text": "1 new"}`, print: "looked", text: "looked\n1 new"},
		{back: `{"notify": true, "count": 3}`, text: "{\n  \"count\": 3\n}"},
		{back: `{"notify": true, "text": ["a"]}`, text: "[\n  \"a\"\n]"},
		{back: `{"notify": true, "text": "x", "n": 1}`, text: "{\n  \"n\": 1,\n  \"text\": \"x\"\n}"},
		{back: `{"notify": true, "data": "d", "n": 1}`, text: "d"},
		{back: `{"notify": true, "data": "", "text": "x"}`, text: "{\n  \"data\": \"\",\n  \"text\": \"x\"\n}"},
		{back: `{"notify": true}`, text: "{\n  \"notify\": true\n}"},
		{back: `{"notify": true}`, print: "looked", text: "looked\n{}"},
		{back: `{"notify": false}`, text: "{\n  \"notify\": false\n}", quiet: true},
		{back: `{"notify": false, "text": "all well"}`, text: "all well", quiet: true},
		// Without the signal a plain result stays as it is.
		{back: `{"text": "x"}`, text: "{\n  \"text\": \"x\"\n}"},
		{back: `{"data": "d", "n": 1}`, text: "d", plain: "{\n  \"data\": \"d\",\n  \"n\": 1\n}"},
		{back: `[]`, text: "[]", silent: true},
	} {
		out := ""
		if c.print != "" {
			out = "print \"" + c.print + "\"\n"
		}
		r.put("plugins/p.bas", "function manifest()\nreturn {\"name\": \"p\", \"description\": \"d\"}\nendfunction\nfunction run(args)\n"+out+"return "+c.back+"\nendfunction\n")
		r.Reload()
		text, report, err := r.Collect(context.Background(), "p", "{}")
		if err != nil || text != c.text || report != !(c.quiet || c.silent) {
			t.Errorf("%s with a summary: %q, %v, %v", c.back, text, report, err)
		}
		if c.plain == "" {
			c.plain = c.text
		}
		text, quiet, silent, err := r.CallReport(context.Background(), "p", "{}")
		if err != nil || text != c.plain || quiet != c.quiet || silent != c.silent {
			t.Errorf("%s without: %q, %v, %v, %v", c.back, text, quiet, silent, err)
		}
	}
}
