package plugin

import (
	"strings"
	"unicode"

	"github.com/mechanical-lich/igor/internal/sandbox"
)

// token is a word, a string or a single character of a script.
type token struct {
	kind         byte   // 'w' for a word, 's' for a string, or 0
	text         string // words are in lower case
	line, column int
	first        bool // the first on its line
}

func (t token) is(text string) bool { return t.kind != 's' && t.text == text }

// tokens takes a script apart by the same marks as the interpreter, so that text in
// comments and strings is not taken for code.
func tokens(src string) []token {
	var out []token
	line, start, first := 1, 0, true
	add := func(at int, kind byte, text string) {
		out = append(out, token{kind, text, line, at - start + 1, first})
		first = false
	}
	for i := 0; i < len(src); {
		ch := src[i]
		at := i
		switch {
		case ch == '\n':
			i++
			line, start, first = line+1, i, true
		case ch == ' ' || ch == '\t' || ch == '\r':
			i++
		case ch == '#' || ch == '\'' || ch == '/' && i+1 < len(src) && src[i+1] == '/':
			for i < len(src) && src[i] != '\n' {
				i++
			}
		case ch == '"':
			var text strings.Builder
			for i++; i < len(src) && src[i] != '"' && src[i] != '\n'; i++ {
				if src[i] == '\\' && i+1 < len(src) {
					i++
					switch src[i] {
					case 'n':
						text.WriteByte('\n')
						continue
					case 't':
						text.WriteByte('\t')
						continue
					case 'r':
						text.WriteByte('\r')
						continue
					}
				}
				text.WriteByte(src[i])
			}
			add(at, 's', text.String())
			if i < len(src) && src[i] == '"' {
				i++
			}
		case ch == '_' || unicode.IsLetter(rune(ch)):
			for i < len(src) && (src[i] == '_' || unicode.IsLetter(rune(src[i])) || unicode.IsDigit(rune(src[i]))) {
				i++
			}
			if i < len(src) && src[i] == '$' {
				i++
			}
			add(at, 'w', strings.ToLower(src[at:i]))
		default:
			i++
			add(at, 0, string(ch))
		}
	}
	return out
}

// scanned is what there is to know about a script without running it.
type scanned struct {
	secrets   []string // named as secret("x") or as the fifth argument of http_request
	commands  []string // named as command("x")
	functions []function
	calls     []call
	imports   []string
	// requires is what its manifest() says it requires, if that is written out
	// there. It is only for a better error: what counts is what manifest() returns.
	requires map[string]string
}

// function is one that a script defines.
type function struct {
	name   string
	params []string
}

// call is a place where a function is called.
type call struct {
	name         string
	in           string // the function it is in, or ""
	args         []argument
	line, column int
}

// argument is one argument of a call, as far as it is a single string or name.
type argument struct {
	text string
	name string
	size int // in tokens
}

// literal returns the argument if it is one string that is written out.
func (c call) literal(n int) string {
	if n >= 0 && n < len(c.args) && c.args[n].size == 1 {
		return c.args[n].text
	}
	return ""
}

// variable returns the name if the argument is nothing but that.
func (c call) variable(n int) string {
	if n >= 0 && n < len(c.args) && c.args[n].size == 1 {
		return c.args[n].name
	}
	return ""
}

// secretArgument is which argument of one of igor's own functions is the name of a
// secret, or -1.
func secretArgument(function string) int {
	switch function {
	case sandbox.SecretFunc:
		return 0
	case "http_request":
		return 4
	}
	return -1
}

func (s scanned) function(name string) (function, bool) {
	for _, f := range s.functions {
		if f.name == name {
			return f, true
		}
	}
	return function{}, false
}

func defines(s scanned, name string) bool { _, ok := s.function(name); return ok }

// scan looks through a script for what scanned holds. It need not be exact: a secret
// or command that it misses is refused when the plugin runs, and one that it finds
// too much is only asked about.
func scan(src string) (found scanned) {
	all := tokens(src)
	type bracket struct {
		call
		now argument
	}
	var open []bracket
	in := ""

	// defined reports whether the word at i is the name of a function that starts
	// there. After END FUNCTION it is something else.
	defined := func(i int) bool {
		return i > 0 && all[i-1].is("function") && !(i > 1 && all[i-2].is("end") && !all[i-1].first)
	}
	endArg := func() {
		b := &open[len(open)-1]
		b.args, b.now = append(b.args, b.now), argument{}
	}
	add := func(a argument) {
		if len(open) > 0 {
			b := &open[len(open)-1]
			a.size = b.now.size + 1
			b.now = a
		}
	}
	for i, t := range all {
		var before token
		if i > 0 {
			before = all[i-1]
		}
		switch {
		case t.kind == 's':
			if before.is("import") {
				found.imports = append(found.imports, t.text)
			}
			if t.text == "requires" && in == "manifest" && found.requires == nil {
				found.requires = textMap(all[i+1:])
			}
			add(argument{text: t.text})
		case t.is("endfunction"), t.is("function") && before.is("end") && !t.first:
			in = ""
			add(argument{})
		case t.kind == 'w':
			if defined(i) {
				f := function{name: t.text}
				for _, p := range all[min(i+2, len(all)):] {
					if p.is(")") {
						break
					}
					if p.kind == 'w' {
						f.params = append(f.params, p.text)
					}
				}
				in = f.name
				found.functions = append(found.functions, f)
			}
			add(argument{name: t.text})
		case t.is("("), t.is("["), t.is("{"):
			add(argument{})
			b := bracket{call: call{in: in, line: t.line, column: t.column}}
			if t.is("(") && before.kind == 'w' && !defined(i-1) {
				b.name, b.line, b.column = before.text, before.line, before.column
			}
			open = append(open, b)
		case t.is(")"), t.is("]"), t.is("}"):
			if len(open) == 0 {
				continue
			}
			if b := open[len(open)-1]; len(b.args) > 0 || b.now.size > 0 {
				endArg()
			}
			c := open[len(open)-1].call
			open = open[:len(open)-1]
			if c.name == "" {
				continue
			}
			found.calls = append(found.calls, c)
			if name := c.literal(secretArgument(c.name)); secretArgument(c.name) >= 0 && name != "" {
				found.secrets = append(found.secrets, name)
			}
			if name := c.literal(0); c.name == sandbox.CommandFunc && name != "" {
				found.commands = append(found.commands, name)
			}
		case t.is(","):
			if len(open) > 0 {
				endArg()
			}
		default:
			add(argument{})
		}
	}
	return found
}

// textMap reads : {"a": "b", "c": "d"} if that is what comes next, with nothing
// worked out.
func textMap(next []token) map[string]string {
	if len(next) < 2 || !next[0].is(":") || !next[1].is("{") {
		return nil
	}
	found := map[string]string{}
	for next = next[2:]; len(next) > 0 && !next[0].is("}"); {
		if len(next) < 4 || next[0].kind != 's' || !next[1].is(":") || next[2].kind != 's' {
			return nil
		}
		found[next[0].text] = next[2].text
		if next = next[3:]; next[0].is(",") {
			next = next[1:]
		} else if !next[0].is("}") {
			return nil
		}
	}
	return found
}
