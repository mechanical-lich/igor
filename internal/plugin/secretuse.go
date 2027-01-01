package plugin

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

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
			if t.wants != "" {
				err = fmt.Errorf("%w. %s", err, t.wants)
			}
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
	mb.SetSensitiveValues(sensitiveIn(src, libs))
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

// sensitiveIn is sensitive for one plugin. A warning lists all places where a value may go,
// so those for websockets are only among them in a plugin that uses these.
func sensitiveIn(src string, libs map[string]library) basic.SensitiveValues {
	if !usesSockets(src, libs) {
		return sensitive
	}
	more := sensitive
	more.Allowed = append(slices.Clone(more.Allowed),
		basic.AllowedArgument{Func: SendSocketFunc, Arg: 2, Name: "text"},
		basic.AllowedArgument{Func: OpenSocketFunc, Arg: 2, Name: "headers"})
	return more
}

// secretsNamed lists the secrets named in a plugin and the scripts it imports: as
// secret("x"), as the fifth argument of http_request, and in a call to a library's
// function whose manifest says that the argument is the name of a secret.
func secretsNamed(src string, libs map[string]library) []string {
	if definesOwn(sandbox.SecretFunc, src, libs) {
		return nil
	}
	return openBundle(src, libs, nil).secrets()
}

// definesOwn reports whether a plugin has a function of its own with a name.
// igor's functions go before a script's, so without asking, a new one of igor's
// would change what an existing plugin does.
func definesOwn(name, src string, libs map[string]library) bool {
	if defines(scan(src), name) {
		return true
	}
	for _, lib := range libs {
		if defines(scan(lib.source), name) {
			return true
		}
	}
	return false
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

// mayBeOwn are the functions of igor's that came after there were plugins.
var mayBeOwn = []string{sandbox.SecretFunc, sandbox.LogFunc, sandbox.CommandFunc, NotifyFunc, EmitFunc, WaitFunc, StopFunc, ClockFunc,
	OpenSocketFunc, ReadSocketFunc, SendSocketFunc, CloseSocketFunc}

// unlessOwn passes functions on to an interpreter, apart from those that the
// plugin has one of its own for.
type unlessOwn struct {
	sandbox.Registrar
	src  string
	libs map[string]library
}

func (u unlessOwn) RegisterFunc(name string, f func(args ...any) (any, error)) {
	if slices.Contains(mayBeOwn, name) && definesOwn(name, u.src, u.libs) {
		return
	}
	u.Registrar.RegisterFunc(name, f)
}
