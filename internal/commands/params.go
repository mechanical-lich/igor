package commands

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// maxValue is the most characters that a value may have.
const maxValue = 1000

// Param is a parameter of a command, and what it accepts.
type Param struct {
	Name, Description string
	Default           *string

	// One of these is set.
	choices []string
	typ     string
	pattern string

	re *regexp.Regexp // for typ and pattern
}

// types are what a parameter can have for its type.
var types = map[string]struct{ pattern, accepts string }{
	"word":   {`[A-Za-z0-9_.\-]+`, "letters, digits, _, . and - only"},
	"number": {`[0-9]+(\.[0-9]+)?`, "a number, such as 5 or 2.5"},
	"date":   {`[0-9]{4}-[0-9]{2}-[0-9]{2}`, "a date as YYYY-MM-DD"},
}

// whole makes a pattern match only all of a text.
func whole(pattern string) *regexp.Regexp { return regexp.MustCompile(`\A(?:` + pattern + `)\z`) }

func newParam(name string, given ParamGiven) (*Param, error) {
	p := &Param{Name: name, Description: oneLine(given.Description), typ: given.Type, pattern: given.Pattern}
	if p.Description == "" {
		return nil, errors.New(`needs a "description"`)
	}
	kinds := 0
	for _, set := range []bool{given.Choices != nil, p.typ != "", p.pattern != ""} {
		if set {
			kinds++
		}
	}
	if kinds != 1 {
		return nil, errors.New(`has to say what it accepts, with exactly one of "choices", "type" and "pattern"`)
	}

	switch {
	case p.typ != "":
		t, ok := types[p.typ]
		if !ok {
			return nil, fmt.Errorf(`has the type %q; there are "word", "number" and "date"`, p.typ)
		}
		p.re = whole(t.pattern)
	case p.pattern != "":
		// On its own first: something like a)|(b is a mistake, which would mean
		// anything at all inside the brackets that whole puts round it.
		if _, err := regexp.Compile(p.pattern); err != nil {
			return nil, fmt.Errorf(`has a "pattern" that is not a regular expression: %w`, err)
		}
		re, err := regexp.Compile(`\A(?:` + p.pattern + `)\z`)
		if err != nil {
			return nil, fmt.Errorf(`has a "pattern" that is not complete: %w`, err)
		}
		p.re = re
	default:
		if len(given.Choices) == 0 {
			return nil, errors.New(`has an empty list of "choices"`)
		}
		for _, c := range given.Choices {
			p.choices = append(p.choices, string(c))
		}
		for _, c := range p.choices {
			if err := p.check(c); err != nil {
				return nil, fmt.Errorf("has the choice %q, which could never be used: it %w", c, err)
			}
		}
	}
	if given.Default != nil {
		def := string(*given.Default)
		if err := p.check(def); err != nil {
			return nil, fmt.Errorf("has the default %q, which it does not accept: it %w", def, err)
		}
		p.Default = &def
	}
	return p, nil
}

// value turns what a script or the model gave into text, and checks it.
func (p *Param) value(given any) (string, error) {
	text := ""
	switch v := given.(type) {
	case string:
		text = v
	case json.Number:
		text = v.String()
		if f, err := v.Float64(); err == nil && strings.ContainsAny(text, "eE") {
			text = strconv.FormatFloat(f, 'f', -1, 64)
		}
	case int:
		text = strconv.Itoa(v)
	case int64:
		text = strconv.FormatInt(v, 10)
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return "", errors.New("is not a usable number")
		}
		text = strconv.FormatFloat(v, 'f', -1, 64)
	default:
		return "", errors.New("has to be text or a number. It accepts " + p.Accepts())
	}
	return text, p.check(text)
}

// check decides about a value. The rules before the last hold whatever the
// definition says.
func (p *Param) check(text string) error {
	switch {
	case strings.HasPrefix(text, "-"):
		return errors.New("must not start with -, as the program would take it for an option. It accepts " + p.Accepts())
	case !utf8.ValidString(text) || strings.ContainsFunc(text, func(r rune) bool { return !unicode.IsPrint(r) }):
		return errors.New("must not contain line breaks, control characters or others that do not show. It accepts " + p.Accepts())
	case utf8.RuneCountInString(text) > maxValue:
		return fmt.Errorf("is too long; %d characters is the most. It accepts %s", maxValue, p.Accepts())
	}
	ok := false
	if p.re != nil {
		ok = p.re.MatchString(text)
	} else {
		ok = slices.Contains(p.choices, text)
	}
	if ok && p.typ == "date" {
		_, err := time.Parse(time.DateOnly, text)
		ok = err == nil
	}
	if !ok {
		return fmt.Errorf("does not accept %q. It accepts %s", text, p.Accepts())
	}
	return nil
}

// Accepts says in words what the parameter accepts.
func (p *Param) Accepts() string {
	switch {
	case p.typ != "":
		return types[p.typ].accepts
	case p.pattern != "":
		return "text that matches the regular expression " + p.pattern + " as a whole"
	}
	if len(p.choices) == 1 {
		return "only " + quoted(p.choices)
	}
	return "one of " + quoted(p.choices)
}

func quoted(all []string) string {
	var out []string
	for _, s := range all {
		out = append(out, strconv.Quote(s))
	}
	return strings.Join(out, ", ")
}

// About describes the parameter in one line.
func (p *Param) About() string {
	text := p.Description + " (" + p.Accepts()
	if p.Default != nil {
		text += "; default " + strconv.Quote(*p.Default)
	}
	return text + ")"
}

// shellChars are what somebody needs to make a shell run something else than it
// was meant to, or to have it see more words than one.
const shellChars = " ;&|$`()<>\"'\\*?~!#{}[]"

// dangerous returns which of those a pattern can let through, or "". Trying it
// with a few values such as a;b would miss a pattern that wants something else as
// well, such as /var/log/.*, so this goes by everything it can match.
func (p *Param) dangerous() string {
	if p.pattern == "" {
		return ""
	}
	tree, err := syntax.Parse(p.pattern, syntax.Perl)
	if err != nil {
		return ""
	}
	var found []string
	for _, c := range shellChars {
		if canMatch(tree, c) {
			name := string(c)
			if c == ' ' {
				name = "space"
			}
			found = append(found, name)
		}
	}
	return strings.Join(found, " ")
}

// canMatch reports whether any part of a pattern takes a character.
func canMatch(tree *syntax.Regexp, c rune) bool {
	switch tree.Op {
	case syntax.OpAnyChar, syntax.OpAnyCharNotNL:
		return true
	case syntax.OpLiteral:
		return slices.Contains(tree.Rune, c)
	case syntax.OpCharClass:
		for i := 0; i+1 < len(tree.Rune); i += 2 {
			if tree.Rune[i] <= c && c <= tree.Rune[i+1] {
				return true
			}
		}
		return false
	}
	return slices.ContainsFunc(tree.Sub, func(sub *syntax.Regexp) bool { return canMatch(sub, c) })
}
