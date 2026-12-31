package plugin

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/mechanical-lich/igor/internal/sandbox"
	basic "github.com/mechanical-lich/mechanical-basic/pkg/basic"
)

// SecretUse is what can be told about a plugin and secrets by reading its code.
type SecretUse struct {
	// Names are the secrets that it, or a script it imports, names.
	Names []string
	// Warnings are the places where a value could be read by somebody.
	Warnings []string
}

// AllowSecrets is asked before a plugin that uses secrets is run, and returns an
// error if it may not be.
type AllowSecrets func(ctx context.Context, name string, v Version, use SecretUse) error

// GuardSecrets sets who decides whether a plugin may use secrets. Without it
// none may.
func (r *Registry) GuardSecrets(allow AllowSecrets) { r.allow = allow }

// Secrets says which secrets the tool uses.
func (t *Tool) Secrets() SecretUse { return t.secrets }

// CheckSecrets returns an error if a plugin uses secrets and may not be run. The
// user may be asked.
func (r *Registry) CheckSecrets(ctx context.Context, t *Tool) error {
	if len(t.secrets.Names) == 0 {
		return nil
	}
	for _, name := range t.secrets.Names {
		if _, err := r.sb.Secrets().Get(name); err != nil {
			return err
		}
	}
	if r.allow == nil {
		return errors.New("this plugin uses a secret, which nobody can approve here")
	}
	return r.allow(ctx, t.Name, t.Version(), t.secrets)
}

// ReadSecretUse finds out which secrets a version of a plugin uses, without
// running any of it.
func (r *Registry) ReadSecretUse(v Version) SecretUse {
	if len(v.Scripts) == 0 {
		return SecretUse{}
	}
	text, libs := v.Scripts[0].Text, v.libraries()
	tool := &Tool{output: &strings.Builder{}}
	mb := r.newInterpreter(tool.output, text, libs)
	_, use := r.lint(mb, text, libs)
	return use
}

// lint returns the warnings for a plugin and, apart from the others, those about
// secrets.
func (r *Registry) lint(mb *basic.MechBasic, src string, libs map[string]library) (warnings []basic.Warning, use SecretUse) {
	use.Names = secretsNamed(src, libs)
	all, err := mb.Lint(src)
	if err != nil {
		if len(use.Names) > 0 {
			use.Warnings = []string{"the code could not be checked: " + err.Error()}
		}
		return nil, use
	}
	if definesOwn(sandbox.SecretFunc, src, libs) {
		return all, use
	}
	// What is there only because the check is on is about secrets.
	mb.SetSensitiveValues(basic.SensitiveValues{})
	others, _ := mb.Lint(src)
	mb.SetSensitiveValues(sensitive)
	for n, w := range all {
		if i := slices.Index(others, w); i >= 0 {
			others = slices.Delete(others, i, i+1)
			continue
		}
		w.Message = orWorkedOut(w.Message)
		all[n] = w
		use.Warnings = append(use.Warnings, w.String())
	}
	return all, use
}

var aboutValueRE = regexp.MustCompile(`^the values? from (.+?) (?:is|are) (returned|printed|passed|used)\b`)

// orWorkedOut makes a warning about a secret say that it need not be the secret as
// it is. A model that returned only its length took "the value is returned" for a
// false alarm, and told the user so.
func orWorkedOut(warning string) string {
	if better := aboutValueRE.ReplaceAllString(warning, "$1, or something worked out from it, is $2"); better != warning {
		return better
	}
	return "about a secret, or something worked out from it: " + warning
}

// sensitive tells the interpreter's lint what to follow and where it may go.
var sensitive = basic.SensitiveValues{
	Sources: []string{sandbox.SecretFunc},
	Allowed: []basic.AllowedArgument{
		{Func: "http_request", Arg: 3, Name: "body"},
		{Func: "http_request", Arg: 4, Name: "headers"},
	},
	EntryFunctions: []string{"run", "manifest"},
}

// secretsNamed lists the secrets named in a plugin and the scripts it imports.
func secretsNamed(src string, libs map[string]library) []string {
	if definesOwn(sandbox.SecretFunc, src, libs) {
		return nil
	}
	names := scan(src).secrets
	for _, lib := range libs {
		names = append(names, scan(lib.source).secrets...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// definesOwn reports whether a plugin has a function of its own with a name.
// igor's functions go before a script's, so without asking, a new one of igor's
// would change what an existing plugin does.
func definesOwn(name, src string, libs map[string]library) bool {
	if slices.Contains(scan(src).functions, name) {
		return true
	}
	for _, lib := range libs {
		if slices.Contains(scan(lib.source).functions, name) {
			return true
		}
	}
	return false
}

type scanned struct {
	secrets   []string // named as secret("x") or as the fifth argument of http_request
	commands  []string // named as command("x")
	functions []string // defined here
}

// scan looks through a script for what scanned holds. It goes by the same marks
// as the interpreter, so that text in comments and strings does not count. It
// need not be exact: what it misses is refused when the plugin runs, and what it
// finds too much of is only asked about.
func scan(src string) (found scanned) {
	type call struct {
		name string // of the function, or "" for other brackets
		arg  int
		only string // the argument so far, if it is one string
		size int    // how many tokens it has
	}
	var open []call
	last, before := "", "" // the latest two words, if nothing came after them

	endArg := func() {
		c := &open[len(open)-1]
		if c.size == 1 && c.only != "" && (c.name == sandbox.SecretFunc && c.arg == 0 || c.name == "http_request" && c.arg == 4) {
			found.secrets = append(found.secrets, c.only)
		}
		if c.size == 1 && c.only != "" && c.name == sandbox.CommandFunc && c.arg == 0 {
			found.commands = append(found.commands, c.only)
		}
		c.arg, c.only, c.size = c.arg+1, "", 0
	}
	token := func(text string) {
		if len(open) > 0 {
			c := &open[len(open)-1]
			c.only = text
			c.size++
		}
	}
	for i := 0; i < len(src); {
		ch := src[i]
		word := ""
		switch {
		case ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n':
			i++
			continue
		case ch == '#' || ch == '\'' || ch == '/' && i+1 < len(src) && src[i+1] == '/':
			for i < len(src) && src[i] != '\n' {
				i++
			}
			continue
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
			i++
			token(text.String())
		case ch == '_' || unicode.IsLetter(rune(ch)):
			start := i
			for i < len(src) && (src[i] == '_' || unicode.IsLetter(rune(src[i])) || unicode.IsDigit(rune(src[i]))) {
				i++
			}
			if i < len(src) && src[i] == '$' {
				i++
			}
			word = strings.ToLower(src[start:i])
			if last == "function" {
				found.functions = append(found.functions, word)
			}
			token("")
		case ch == '(' || ch == '[' || ch == '{':
			token("")
			name := ""
			if ch == '(' && before != "function" {
				name = last
			}
			open = append(open, call{name: name})
			i++
		case ch == ')' || ch == ']' || ch == '}':
			if len(open) > 0 {
				endArg()
				open = open[:len(open)-1]
			}
			i++
		case ch == ',':
			if len(open) > 0 {
				endArg()
			}
			i++
		default:
			token("")
			i++
		}
		before, last = last, word
	}
	return found
}

// blankError is Blank for the text of an error. One with nothing to blank stays
// as it is, for those who look inside it.
func (r *Registry) blankError(err error) error {
	if err == nil {
		return nil
	}
	if text := r.sb.Secrets().Blank(err.Error()); text != err.Error() {
		return fmt.Errorf("%s", text)
	}
	return err
}

// unlessOwn passes functions on to an interpreter, apart from those that the
// plugin has one of its own for.
type unlessOwn struct {
	sandbox.Registrar
	src  string
	libs map[string]library
}

func (u unlessOwn) RegisterFunc(name string, f func(args ...any) (any, error)) {
	if (name == sandbox.SecretFunc || name == sandbox.LogFunc || name == sandbox.CommandFunc || name == NotifyFunc) && definesOwn(name, u.src, u.libs) {
		return
	}
	u.Registrar.RegisterFunc(name, f)
}
