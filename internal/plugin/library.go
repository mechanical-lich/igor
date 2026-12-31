package plugin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	basic "github.com/mechanical-lich/mechanical-basic/pkg/basic"
)

// A library is a script in plugins/lib that plugins import. It can have a manifest,
// in a JSON file of the same name beside it. That is not a function, as in a plugin,
// because everything a library defines ends up among the functions of the plugin that
// imports it.
//
// A library with no manifest is only a script, which igor knows nothing about. With
// one it has a version that plugins can require, the model is told that it exists,
// and it can take the name of a secret from the plugin that calls it.

// Manifest is what a library says about itself. It holds all that is needed to
// install it somewhere else.
type Manifest struct {
	Name        string            `json:"name"`
	Version     string            `json:"version"`
	Description string            `json:"description"`
	Functions   []Function        `json:"functions"`
	Requires    map[string]string `json:"requires,omitempty"` // other libraries, with the lowest version of each
	Needs       Needs             `json:"needs,omitzero"`
}

// Function is one that a library offers.
type Function struct {
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Params      []Argument `json:"params"`
	Returns     string     `json:"returns"`
}

// Argument is one argument of a Function.
type Argument struct {
	Name        string `json:"name"`
	Type        string `json:"type"`
	Description string `json:"description"`
	// Secret is set if the argument is the name of a secret. It then has to be
	// written out where the function is called, so that igor can list it.
	Secret bool `json:"secret"`
}

// Needs is what the user has to provide before a library is of use.
type Needs struct {
	Secrets []NeededSecret `json:"secrets,omitempty"`
}

// NeededSecret describes a secret without its name, which is the user's to choose.
// The hints are named as the settings in secrets.json are.
type NeededSecret struct {
	Role        string   `json:"role"`
	Description string   `json:"description"`
	Address     bool     `json:"address,omitempty"`
	Query       string   `json:"query,omitempty"`
	Hosts       []string `json:"hosts,omitempty"`
}

// function returns one of the functions that the manifest lists.
func (m *Manifest) function(name string) (Function, bool) {
	if m != nil {
		for _, f := range m.Functions {
			if strings.EqualFold(f.Name, name) {
				return f, true
			}
		}
	}
	return Function{}, false
}

// Ask says what the library needs from the user, or "".
func (m *Manifest) Ask() string {
	var all []string
	for _, s := range m.Needs.Secrets {
		text := s.Role + ", " + strings.TrimRight(oneLine(s.Description), ".")
		if s.Address {
			text += ` (a whole address: "address": true)`
		}
		if s.Query != "" {
			text += fmt.Sprintf(` (goes in the address: "query": %q)`, s.Query)
		}
		if len(s.Hosts) > 0 {
			text += " (for " + strings.Join(s.Hosts, ", ") + ")"
		}
		all = append(all, text)
	}
	return strings.Join(all, "; ")
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// -----------------------------------------------------------------------------
// Versions
// -----------------------------------------------------------------------------

type semver [3]int

var versionRE = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})(?:\.(0|[1-9][0-9]{0,8}))?$`)

func parseVersion(text string) (v semver, ok bool) {
	m := versionRE.FindStringSubmatch(text)
	if m == nil {
		return v, false
	}
	for i := range v {
		v[i], _ = strconv.Atoi(m[i+1]) // nothing is 0
	}
	return v, true
}

// anyVersion reports whether a requirement is met by whatever there is, which
// includes a library without a manifest.
func anyVersion(want string) bool { return want == "" || want == "*" }

// meets reports whether a version is the one wanted or later, with the same first
// number. A higher first number means that something was changed or taken away.
func meets(have, want string) bool {
	if anyVersion(want) {
		return true
	}
	h, ok := parseVersion(have)
	w, _ := parseVersion(want)
	return ok && h[0] == w[0] && slices.Compare(h[:], w[:]) >= 0
}

// atOdds reports whether no version can meet both.
func atOdds(a, b string) bool {
	v, ok := parseVersion(a)
	w, also := parseVersion(b)
	return ok && also && v[0] != w[0]
}

// inWords is a requirement for an error.
func inWords(want string) string {
	v, ok := parseVersion(want)
	if !ok {
		return "in any version"
	}
	return fmt.Sprintf("in version %s or later, but below %d.0", want, v[0]+1)
}

// ForRequires is what to write to require the library as it is now.
func (m *Manifest) ForRequires() string {
	v, _ := parseVersion(m.Version)
	return fmt.Sprintf("%d.%d", v[0], v[1])
}

// readRequires checks a "requires", from a plugin or from a library.
func readRequires(raw any) (map[string]string, error) {
	if raw == nil {
		return nil, nil
	}
	const form = `"requires" has to be a map of library names and versions, such as {"discord": "1.2"}`
	m, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New(form)
	}
	out := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(m)) {
		want, ok := m[name].(string)
		if !ok {
			return nil, fmt.Errorf("%s. The version of %q has to be text in quotes", form, name)
		}
		if !nameRE.MatchString(name) {
			return nil, fmt.Errorf("%s. %q cannot be the name of a library", form, name)
		}
		if _, ok := parseVersion(want); !ok && !anyVersion(want) {
			return nil, fmt.Errorf(`"requires" asks for version %q of %s, which is not one such as "1.2" or "1.2.3", nor "" for any version`, want, name)
		}
		out[name] = want
	}
	return out, nil
}

// -----------------------------------------------------------------------------
// Reading a manifest
// -----------------------------------------------------------------------------

// A library's functions begin with its name, so that has to be the start of a name
// in BASIC. It has no capitals, as some file systems do not tell them apart.
var libraryRE = regexp.MustCompile(`^[a-z][a-z0-9_]{0,39}$`)

var roleRE = regexp.MustCompile(`^[a-zA-Z0-9_]{1,64}$`)

// readManifest reads the manifest of the library called name and compares it with
// its code. taken are the names of igor's own functions. All that is wrong is told at
// once, as a model can then put it right in one go.
func readManifest(name, text string, code scanned, taken map[string]bool) (m *Manifest, warnings []string, err error) {
	var wrong []string
	bad := func(format string, args ...any) { wrong = append(wrong, fmt.Sprintf(format, args...)) }

	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(text), &fields); err != nil || fields == nil {
		return nil, nil, fmt.Errorf("it is not a library's manifest, which is a JSON object%s", whereInJSON(err, text))
	}
	m = &Manifest{}
	var requires any
	known := map[string]any{"name": &m.Name, "version": &m.Version, "description": &m.Description, "functions": &m.Functions, "requires": &requires, "needs": &m.Needs}
	for _, field := range slices.Sorted(maps.Keys(fields)) {
		to, ok := known[field]
		if !ok {
			// Not an error, as a later igor may have more of them.
			warnings = append(warnings, fmt.Sprintf("igor does not know %q in a library's manifest, and takes no notice of it", field))
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(fields[field]))
		dec.DisallowUnknownFields() // a misspelt "secret" must not go unnoticed
		if err := dec.Decode(to); err != nil {
			bad("%s", inJSON(field, err))
		}
	}
	if len(wrong) > 0 {
		return nil, warnings, errors.New(strings.Join(wrong, "; "))
	}

	if m.Name != name {
		bad(`"name" is %q, but the file is called %s, and they have to be the same`, m.Name, name)
	}
	if !libraryRE.MatchString(name) {
		bad("the name of a library with a manifest has to begin with a small letter and have only small letters, digits and _ (40 at most), because its functions begin with it")
	}
	if _, ok := parseVersion(m.Version); !ok {
		bad(`"version" is %q, and has to be two or three numbers, such as "1.0" or "1.0.2"`, m.Version)
	}
	if strings.TrimSpace(m.Description) == "" {
		bad(`it needs a "description", of one line`)
	}
	if m.Requires, err = readRequires(requires); err != nil {
		bad("%v", err)
	}
	if _, ok := m.Requires[name]; ok {
		bad("it requires itself")
	}
	if len(m.Functions) == 0 {
		bad(`it lists no "functions"`)
	}
	seen := map[string]bool{}
	for i, f := range m.Functions {
		if f.Name == "" {
			bad(`functions[%d] needs a "name"`, i)
			continue
		}
		lower := strings.ToLower(f.Name)
		if seen[lower] {
			bad("the function %s is listed twice", f.Name)
			continue
		}
		seen[lower] = true
		if !strings.HasPrefix(lower, name+"_") || lower == name+"_" {
			bad("the function %s has to begin with %s_, because all that a plugin imports shares one set of names", f.Name, name)
		}
		if taken[lower] {
			bad("%s is a function of igor's own, which goes before the library's; choose another name", f.Name)
		}
		if strings.TrimSpace(f.Description) == "" {
			bad(`the function %s needs a "description"`, f.Name)
		}
		var params []string
		for j, p := range f.Params {
			if p.Name == "" || strings.TrimSpace(p.Description) == "" {
				bad(`params[%d] of the function %s needs a "name" and a "description"`, j, f.Name)
			}
			params = append(params, strings.ToLower(p.Name))
		}
		in, ok := code.function(lower)
		if !ok {
			bad("there is no function %s in %s", f.Name, libPath(name))
		} else if len(in.params) != len(params) {
			bad("the function %s has %s in %s, but the manifest gives it %d", f.Name, count(len(in.params), "argument"), libPath(name), len(params))
		} else if !slices.Equal(in.params, params) {
			// By name too: otherwise the mark for a secret could be on the wrong one.
			bad("the arguments of the function %s are (%s) in %s, but the manifest says (%s)", f.Name, strings.Join(in.params, ", "), libPath(name), strings.Join(params, ", "))
		}
	}
	for i, s := range m.Needs.Secrets {
		if !roleRE.MatchString(s.Role) || strings.TrimSpace(s.Description) == "" {
			bad(`needs.secrets[%d] has to have a "role", such as "webhook", and a "description"`, i)
		}
		if s.Address && s.Query != "" {
			bad(`needs.secrets[%d] has both "address" and "query", and a secret is only one of them`, i)
		}
	}
	if len(wrong) > 0 {
		return nil, warnings, errors.New(strings.Join(wrong, "; "))
	}

	for _, f := range code.functions {
		if !strings.HasPrefix(f.name, name+"_") {
			warnings = append(warnings, fmt.Sprintf("the function %s does not begin with %s_, so a plugin with a function of that name would replace it", f.name, name))
		}
	}
	for _, c := range code.calls {
		if secretArgument(c.name) < 0 {
			continue
		}
		used := c.variable(secretArgument(c.name))
		f, _ := m.function(c.in)
		for _, p := range f.Params {
			if strings.ToLower(p.Name) == used && !p.Secret {
				warnings = append(warnings, fmt.Sprintf(`%s uses its argument %s as the name of a secret. Give that "secret": true in the manifest, or the secret is refused when a plugin runs it`, f.Name, p.Name))
			}
		}
	}
	return m, warnings, nil
}

func count(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return fmt.Sprintf("%d %s", n, what)
}

// whereInJSON says where a text stops being JSON.
func whereInJSON(err error, text string) string {
	var syntax *json.SyntaxError
	if !errors.As(err, &syntax) {
		return ""
	}
	at := min(int(syntax.Offset), len(text))
	return fmt.Sprintf(": line %d: %v", 1+strings.Count(text[:at], "\n"), err)
}

// inJSON puts an error about one field in words that do not speak of Go.
func inJSON(field string, err error) string {
	var typed *json.UnmarshalTypeError
	if errors.As(err, &typed) {
		if typed.Field != "" {
			field += "." + typed.Field
		}
		want := "an object in { }"
		switch typed.Type.Kind() {
		case reflect.String:
			want = "text in quotes"
		case reflect.Bool:
			want = "true or false"
		case reflect.Slice:
			want = "a list in [ ]"
		}
		return fmt.Sprintf("%q has to be %s, not %s", field, want, typed.Value)
	}
	return fmt.Sprintf("%q: %s", field, strings.TrimPrefix(err.Error(), "json: "))
}

// -----------------------------------------------------------------------------
// A plugin with its libraries
// -----------------------------------------------------------------------------

// bundle is a script and what it imports, read but not run.
type bundle struct {
	own  scanned
	libs map[string]*imported
	// order has the libraries that are certain to be imported, in the order in which
	// that happens. libs can have more; see gather.
	order []string
}

type imported struct {
	library
	scanned
	about    *Manifest // nil if it has none, or a wrong one
	problem  error     // what is wrong with that
	warnings []string
}

func openBundle(src string, libs map[string]library, taken map[string]bool) *bundle {
	b := &bundle{own: scan(src), libs: map[string]*imported{}}
	for name, lib := range libs {
		l := &imported{library: lib}
		b.libs[name] = l
		if lib.err != nil {
			continue
		}
		l.scanned = scan(lib.source)
		if !lib.described {
			continue
		}
		if lib.unread != nil {
			l.problem = fmt.Errorf("%s: %w", manifestPath(name), lib.unread)
		} else if err := basic.NewMechanicalBasic().Validate(lib.source); err != nil {
			l.problem = fmt.Errorf("%s: %w", libPath(name), withSourceLine(err, lib.source))
		} else if l.about, l.warnings, err = readManifest(name, lib.manifest, l.scanned, taken); err != nil {
			l.problem = fmt.Errorf("%s: %w", manifestPath(name), err)
		}
	}
	var follow func([]string)
	follow = func(names []string) {
		for _, name := range names {
			if b.libs[name] != nil && !slices.Contains(b.order, name) {
				b.order = append(b.order, name)
				follow(b.libs[name].imports)
			}
		}
	}
	follow(b.own.imports)
	return b
}

// need is a library that somebody requires.
type need struct {
	by   string // the library that does, or "" for the plugin
	lib  string
	want string
}

// needError is a need that is not met.
type needError struct {
	need
	text string
	all  []need // of the same plugin
}

func (e *needError) Error() string { return e.text }

// needs lists what the plugin requires, and the libraries it imports.
func (b *bundle) needs(requires map[string]string) []need {
	var all []need
	add := func(by string, requires map[string]string) {
		for _, lib := range slices.Sorted(maps.Keys(requires)) {
			all = append(all, need{by, lib, requires[lib]})
		}
	}
	add("", requires)
	for _, name := range b.order {
		if about := b.libs[name].about; about != nil {
			add(name, about.Requires)
		}
	}
	return all
}

// from is the script that a need, or a call, is in.
func (b *bundle) from(lib string) scanned {
	if lib == "" {
		return b.own
	}
	return b.libs[lib].scanned
}

// reach lists the libraries that a script imports, directly or not.
func (b *bundle) reach(lib string) []string {
	var found []string
	var follow func([]string)
	follow = func(names []string) {
		for _, name := range names {
			if b.libs[name] != nil && !slices.Contains(found, name) {
				found = append(found, name)
				follow(b.libs[name].imports)
			}
		}
	}
	follow(b.from(lib).imports)
	return found
}

func needs(by, lib, want string) string {
	who := "it needs"
	if by != "" {
		who = "the library " + by + ", which it imports, needs"
	}
	return who + " the library " + lib + " " + inWords(want)
}

// unmet returns the first of the needs that is not met.
func (b *bundle) unmet(all []need) error {
	for _, n := range all {
		fail := func(format string, args ...any) error {
			return &needError{n, needs(n.by, n.lib, n.want) + fmt.Sprintf(format, args...), all}
		}
		if !slices.Contains(b.reach(n.by), n.lib) {
			return fail(`, but does not import it. Put import "%s" at the top, or take it out of "requires"`, n.lib)
		}
		lib := b.libs[n.lib]
		switch {
		case lib.err != nil:
			return fail(", and there is no %s in the workspace", libPath(n.lib))
		case meets(versionOf(lib.about), n.want):
		case lib.about == nil:
			return fail(`, and the one in the workspace has no manifest, so it has no version. Without one it can only be required by its name: {"%s": ""}`, n.lib)
		default:
			return fail(", and the workspace has version %s", lib.about.Version)
		}
	}
	return nil
}

func versionOf(m *Manifest) string {
	if m == nil {
		return ""
	}
	return m.Version
}

// check returns what stops the imports from working: a library that is missing, a
// manifest that is wrong, libraries that need each other, and needs of a library that
// are not met. requires is what the plugin asks for, as far as that is known.
func (b *bundle) check(requires map[string]string) error {
	importers := append([]string{""}, b.order...)
	for _, by := range importers {
		for _, name := range b.from(by).imports {
			lib := b.libs[name]
			if lib == nil || lib.err == nil {
				continue
			}
			want := ""
			if by == "" {
				want = requires[name]
			} else if about := b.libs[by].about; about != nil {
				want = about.Requires[name]
			}
			text := needs(by, name, want)
			if anyVersion(want) {
				text = strings.TrimSuffix(text, " "+inWords(want))
			}
			return &needError{need{by, name, want}, text + ", which cannot be read: " + lib.err.Error(), b.needs(requires)}
		}
	}
	for _, name := range b.order {
		if err := b.libs[name].problem; err != nil {
			return fmt.Errorf("the library %s, which it imports, cannot be used: %w", name, err)
		}
	}
	if round := b.cycle(); round != nil {
		return fmt.Errorf("the libraries %s need each other, which igor does not allow for libraries with a manifest. Move what they share to a third one", strings.Join(round, " -> "))
	}
	return b.unmet(b.needs(nil))
}

// cycle finds libraries with a manifest that import or require each other. Those
// without one could always do that, and can still.
func (b *bundle) cycle() []string {
	var path, done []string
	var visit func(string) []string
	visit = func(name string) []string {
		lib := b.libs[name]
		if lib == nil || lib.about == nil || slices.Contains(done, name) {
			return nil
		}
		if i := slices.Index(path, name); i >= 0 {
			return append(slices.Clone(path[i:]), name)
		}
		path = append(path, name)
		for _, next := range append(slices.Sorted(maps.Keys(lib.about.Requires)), lib.imports...) {
			if round := visit(next); round != nil {
				return round
			}
		}
		path, done = path[:len(path)-1], append(done, name)
		return nil
	}
	for _, name := range b.order {
		if round := visit(name); round != nil {
			return round
		}
	}
	return nil
}

// clashes looks for functions that are defined more than once. The interpreter keeps
// the plugin's own, and otherwise the one imported first, and says nothing. That one
// is then used everywhere, also inside the library that has the other.
//
// If a manifest lists the function it is an error: whoever reads that expects the
// library's, and it may be given the name of a secret. Otherwise it is a warning,
// because there are plugins from before this check that work, perhaps on purpose.
func (b *bundle) clashes() (warnings []string, err error) {
	type owner struct {
		says   string
		listed *Manifest
	}
	first := map[string]owner{}
	add := func(o owner, functions []function) {
		for _, f := range functions {
			had, clash := first[f.name]
			if !clash {
				first[f.name] = o
				continue
			}
			if had.says == o.says {
				continue
			}
			text := fmt.Sprintf("%s and %s both have a function %s. Imports share one set of names, so only that of %s is used, also by the code of the other. Give one of them another name", had.says, o.says, f.name, had.says)
			_, one := had.listed.function(f.name)
			_, other := o.listed.function(f.name)
			if (one || other) && err == nil {
				err = errors.New(text)
			}
			warnings = append(warnings, text)
		}
	}
	add(owner{says: "this plugin"}, b.own.functions)
	for _, name := range b.order {
		add(owner{"the library " + name, b.libs[name].about}, b.libs[name].functions)
	}
	return warnings, err
}

// unlisted warns about imports that a manifest should mention and does not.
func (b *bundle) unlisted(by string, requires map[string]string) (warnings []string) {
	for _, name := range b.from(by).imports {
		lib := b.libs[name]
		if lib == nil || lib.about == nil {
			continue
		}
		if _, listed := requires[name]; !listed {
			warnings = append(warnings, fmt.Sprintf(`it imports the library %s, but its manifest does not say so. Add "requires": {"%s": "%s"}, so that it is not run with a version that does not fit`, name, name, lib.about.ForRequires()))
		}
	}
	return warnings
}

// -----------------------------------------------------------------------------
// Names of secrets that are passed to a library
// -----------------------------------------------------------------------------

// marked goes through the calls in which an argument is the name of a secret because
// a library's manifest says so.
func (b *bundle) marked(from scanned, visit func(c call, n int, param string)) {
	for _, c := range from.calls {
		for _, lib := range b.libs {
			f, ok := lib.about.function(c.name)
			if !ok {
				continue
			}
			for n, p := range f.Params {
				if p.Secret && n < len(c.args) {
					visit(c, n, p.Name)
				}
			}
		}
	}
}

// secrets lists the names of all secrets that are written out.
func (b *bundle) secrets() []string {
	names := slices.Clone(b.own.secrets)
	add := func(c call, n int, _ string) {
		if name := c.literal(n); name != "" {
			names = append(names, name)
		}
	}
	b.marked(b.own, add)
	for _, lib := range b.libs {
		names = append(names, lib.secrets...)
		b.marked(lib.scanned, add)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// passed returns an error if the name of a secret is passed to a library in a way that
// igor cannot follow. It has to be written out, or be an argument that is marked in
// the same way itself, so that there is always a written-out name in the end.
//
// This is to tell the author early. What protects the secret is that a name which is
// not in the list is refused when the plugin runs.
func (b *bundle) passed() error {
	for _, by := range append([]string{""}, b.order...) {
		var wrong error
		b.marked(b.from(by), func(c call, n int, param string) {
			if wrong != nil || c.literal(n) != "" {
				return
			}
			own := Function{}
			if by != "" {
				own, _ = b.libs[by].about.function(c.in)
			}
			name := c.variable(n)
			if slices.ContainsFunc(own.Params, func(p Argument) bool { return p.Secret && strings.EqualFold(p.Name, name) }) {
				return
			}
			where := fmt.Sprintf("line %d, column %d: ", c.line, c.column)
			if by != "" {
				where = fmt.Sprintf("%s, line %d: ", libPath(by), c.line)
			}
			text := fmt.Sprintf("the argument %s of %s is the name of a secret, so it has to be written out in quotes here. Otherwise igor cannot tell the user which secret this is about", param, c.name)
			if by != "" && name != "" {
				text += fmt.Sprintf(`. If %s is an argument of %s, igor accepts it once %s says "secret": true for it`, name, c.in, manifestPath(by))
			}
			wrong = errors.New(where + text)
		})
		if wrong != nil {
			return wrong
		}
	}
	return nil
}

// ask says what the libraries need from the user, for when a secret is missing.
func (b *bundle) ask() string {
	var all []string
	for _, name := range b.order {
		if about := b.libs[name].about; about != nil && about.Ask() != "" {
			all = append(all, fmt.Sprintf("The library %s needs: %s", name, about.Ask()))
		}
	}
	return strings.Join(all, ". ")
}
