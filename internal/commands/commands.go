// Package commands runs the programs that the user has defined in the config, by
// name. It is the one way in which plugins and the model reach anything outside
// the workspace, so it is narrow: only the config can define a command, no shell
// is involved, and a parameter accepts only what its definition says.
//
// This package knows about programs and parameters. Package sandbox decides who
// may run what, asks the user and keeps secrets out of the output.
package commands

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/mechanical-lich/igor/internal/paths"
)

const (
	defaultTimeout = 30 // seconds
	maxTimeout     = 600
	defaultOutput  = 100_000 // bytes
	maxOutput      = 1 << 20
)

// Definition is a command as it is written in the config.
type Definition struct {
	Description string `json:"description"`
	// Run is the program and its arguments. {name} in an argument stands for a
	// parameter.
	Run    []string    `json:"run"`
	Params ParamsGiven `json:"params"`
	// TimeoutSeconds and MaxOutputBytes are nil for the default.
	TimeoutSeconds *int `json:"timeout_seconds"`
	MaxOutputBytes *int `json:"max_output_bytes"`
	// Confirm has the user asked each time, for a command that changes something.
	Confirm bool `json:"confirm"`
	// Env names environment variables of igor's that the program gets as well.
	Env []string `json:"env"`
}

// ParamGiven is a parameter as it is written in the config. It has exactly one
// of Choices, Type and Pattern.
type ParamGiven struct {
	Description string `json:"description"`
	Choices     []Text `json:"choices"`
	Type        string `json:"type"`
	Pattern     string `json:"pattern"`
	Default     *Text  `json:"default"`
}

// Text is a string, or a number, which is kept as it was written.
type Text string

func (t *Text) UnmarshalJSON(raw []byte) error {
	var s string
	if json.Unmarshal(raw, &s) == nil && raw[0] == '"' {
		*t = Text(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err != nil || n == "" {
		return fmt.Errorf("%s has to be text in quotes, or a number", raw)
	}
	*t = Text(n)
	return nil
}

// Definitions and ParamsGiven are maps by name. Unlike for an ordinary map, a name
// that is there twice is an error, as only one of the two would count.
type (
	Definitions map[string]Definition
	ParamsGiven map[string]ParamGiven
)

func (d *Definitions) UnmarshalJSON(raw []byte) (err error) {
	*d, err = decodeMap[Definition](raw, "command")
	return err
}

func (p *ParamsGiven) UnmarshalJSON(raw []byte) (err error) {
	*p, err = decodeMap[ParamGiven](raw, "parameter")
	return err
}

func decodeMap[T any](raw []byte, what string) (map[string]T, error) {
	if string(raw) == "null" {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return nil, fmt.Errorf("the %ss have to be an object, with the name of each %s and what it is", what, what)
	}
	out := map[string]T{}
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return nil, err
		}
		name := key.(string) // the decoder accepts nothing else here
		for other := range out {
			if strings.EqualFold(name, other) {
				return nil, fmt.Errorf("there are two %ss named %q, or with names that differ only in upper and lower case", what, name)
			}
		}
		var one T
		if err := dec.Decode(&one); err != nil {
			return nil, fmt.Errorf("the %s %q: %w", what, name, err)
		}
		out[name] = one
	}
	return out, nil
}

// Command is one that has been checked and can be run.
type Command struct {
	Name, Description string
	Params            []*Param // in the order in which the arguments use them
	Confirm           bool
	Timeout           time.Duration
	MaxOutput         int
	Env               []string

	run  []string // as in the config
	path string   // of the program
}

// Set is every command there is. A nil one has none. It never changes, so it can
// be used from several goroutines.
type Set struct {
	all      map[string]*Command
	warnings []string
}

var (
	nameRE        = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)
	envRE         = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	placeholderRE = regexp.MustCompile(`\{([A-Za-z_][A-Za-z0-9_]*)\}`)
)

// Load checks definitions and finds their programs. taken reports whether a name
// is that of a tool of igor's. The error says what is wrong with the first one
// that cannot be used.
func Load(defs Definitions, workspace string, taken func(name string) bool) (*Set, error) {
	s := &Set{all: map[string]*Command{}}
	for _, name := range slices.Sorted(maps.Keys(defs)) {
		if !nameRE.MatchString(name) {
			return nil, fmt.Errorf("the command %q needs a simpler name: letters, digits and _ only, not starting with a digit, and 64 at most", name)
		}
		if taken(name) {
			return nil, fmt.Errorf("the command %q needs another name, as igor has a tool that is called that", name)
		}
		c, warnings, err := load(name, defs[name], workspace)
		if err != nil {
			return nil, fmt.Errorf("the command %q %w", name, err)
		}
		s.all[name] = c
		for _, w := range warnings {
			s.warnings = append(s.warnings, fmt.Sprintf("the command %q: %s", name, w))
		}
	}
	return s, nil
}

func load(name string, d Definition, workspace string) (c *Command, warnings []string, err error) {
	c = &Command{Name: name, Description: oneLine(d.Description), Confirm: d.Confirm, run: d.Run}
	if c.Description == "" {
		return nil, nil, errors.New(`needs a "description", which is what the model goes by`)
	}
	if len(d.Run) == 0 || d.Run[0] == "" {
		return nil, nil, errors.New(`needs "run": the program and its arguments, as a list such as ["ssh", "web1", "uptime"]`)
	}
	if c.path, err = findProgram(d.Run[0], workspace); err != nil {
		return nil, nil, err
	}

	for _, arg := range d.Run[1:] {
		if strings.ContainsRune(arg, 0) {
			return nil, nil, errors.New("has an argument with a zero byte in it")
		}
		for _, m := range placeholderRE.FindAllStringSubmatch(arg, -1) {
			if c.param(m[1]) != nil {
				continue
			}
			given, ok := d.Params[m[1]]
			if !ok {
				return nil, nil, fmt.Errorf(`has {%s} in "run", but no parameter of that name in "params"`, m[1])
			}
			p, err := newParam(m[1], given)
			if err != nil {
				return nil, nil, fmt.Errorf("has a parameter %q that %w", m[1], err)
			}
			if through := p.dangerous(); through != "" {
				warnings = append(warnings, fmt.Sprintf("the pattern of the parameter %q lets through characters that mean something to a shell: %s. "+
					"If the command is read by one, as with ssh, they can be used to run something else", p.Name, through))
			}
			c.Params = append(c.Params, p)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(d.Params)) {
		if c.param(name) == nil {
			return nil, nil, fmt.Errorf(`has a parameter %q that no argument in "run" uses. Write {%s} where its value goes`, name, name)
		}
	}

	seconds, err := setting("timeout_seconds", d.TimeoutSeconds, defaultTimeout, maxTimeout)
	if err != nil {
		return nil, nil, err
	}
	c.Timeout = time.Duration(seconds) * time.Second
	if c.MaxOutput, err = setting("max_output_bytes", d.MaxOutputBytes, defaultOutput, maxOutput); err != nil {
		return nil, nil, err
	}

	for _, v := range d.Env {
		if !envRE.MatchString(v) {
			return nil, nil, fmt.Errorf(`has %q in "env", which has to be the name of an environment variable, without a value`, v)
		}
		if _, set := os.LookupEnv(v); !set {
			warnings = append(warnings, fmt.Sprintf("the environment variable %s is not set for this program", v))
		}
		c.Env = append(c.Env, v)
	}
	slices.Sort(c.Env)
	c.Env = slices.Compact(c.Env)
	return c, warnings, nil
}

func setting(name string, given *int, normal, most int) (int, error) {
	if given == nil {
		return normal, nil
	}
	if *given < 1 || *given > most {
		return 0, fmt.Errorf("has %s set to %d; it can be from 1 to %d", name, *given, most)
	}
	return *given, nil
}

// findProgram returns the full path of a program. It is looked up once, when igor
// starts, so that what runs later does not depend on what else has appeared.
func findProgram(name, workspace string) (string, error) {
	if placeholderRE.MatchString(name) {
		return "", fmt.Errorf("has a parameter in the name of its program, %q. Parameters can only be in the arguments", name)
	}
	if strings.ContainsAny(name, `/\`) && !filepath.IsAbs(name) {
		return "", fmt.Errorf("has the program %q, which has to be a plain name, such as ssh, or a full path", name)
	}
	path, err := exec.LookPath(name)
	if err != nil || !filepath.IsAbs(path) {
		if filepath.IsAbs(name) {
			return "", fmt.Errorf("has the program %q, which does not exist or cannot be run", name)
		}
		return "", fmt.Errorf("has the program %q, which was not found in any folder of PATH. Give its full path", name)
	}
	if paths.Within(workspace, path) {
		return "", fmt.Errorf("has the program %s, which is inside the workspace, where plugins and the model could change it", path)
	}
	return path, nil
}

func (c *Command) param(name string) *Param {
	for _, p := range c.Params {
		if p.Name == name {
			return p
		}
	}
	return nil
}

// Warnings are things the user should know that do not stop igor.
func (s *Set) Warnings() []string {
	if s == nil {
		return nil
	}
	return s.warnings
}

// List returns the commands, sorted by name.
func (s *Set) List() []*Command {
	if s == nil {
		return nil
	}
	var out []*Command
	for _, name := range slices.Sorted(maps.Keys(s.all)) {
		out = append(out, s.all[name])
	}
	return out
}

// Get returns one command, or an error that names those there are.
func (s *Set) Get(name string) (*Command, error) {
	if s == nil || len(s.all) == 0 {
		return nil, fmt.Errorf("there is no command named %q, nor any other. Only the user can add one, in igor's config file", name)
	}
	if c, ok := s.all[name]; ok {
		return c, nil
	}
	return nil, fmt.Errorf("there is no command named %q. The ones there are: %s", name, strings.Join(slices.Sorted(maps.Keys(s.all)), ", "))
}

// Fill puts values in place of the parameters and returns the arguments of the
// program. Nothing in a value is looked at again, so one that contains a
// placeholder, or anything else, arrives as it is.
func (c *Command) Fill(given map[string]any) (args []string, err error) {
	values := map[string]string{}
	for _, p := range c.Params {
		v, ok := given[p.Name]
		if !ok || v == nil {
			if p.Default == nil {
				return nil, fmt.Errorf("the command %s needs the parameter %q: %s", c.Name, p.Name, p.Accepts())
			}
			values[p.Name] = *p.Default
			continue
		}
		if values[p.Name], err = p.value(v); err != nil {
			return nil, fmt.Errorf("the command %s was not run: the parameter %q %w", c.Name, p.Name, err)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(given)) {
		if c.param(name) != nil {
			continue
		}
		takes := "it takes none"
		if len(c.Params) > 0 {
			var names []string
			for _, p := range c.Params {
				names = append(names, p.Name)
			}
			takes = "it takes: " + strings.Join(names, ", ")
		}
		return nil, fmt.Errorf("the command %s was not run: it has no parameter %q; %s", c.Name, name, takes)
	}
	for _, arg := range c.run[1:] {
		args = append(args, placeholderRE.ReplaceAllStringFunc(arg, func(p string) string { return values[p[1:len(p)-1]] }))
	}
	return args, nil
}

// Line writes the command with these arguments the way it would be typed in a
// shell, for a person to read. The program has its full path, which is what runs.
func (c *Command) Line(args []string) string { return line(append([]string{c.path}, args...)) }

// Path is where the program is.
func (c *Command) Path() string { return c.path }

// RunLine is the command as it is in the config, with its placeholders.
func (c *Command) RunLine() string { return line(c.run) }

var plainRE = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./{}-]+$`)

func line(words []string) string {
	var out []string
	for _, w := range words {
		switch {
		case plainRE.MatchString(w):
		case strings.ContainsFunc(w, func(r rune) bool { return !unicode.IsPrint(r) }):
			w = strconv.QuoteToGraphic(w)
		default:
			w = "'" + strings.ReplaceAll(w, "'", `'\''`) + "'"
		}
		out = append(out, w)
	}
	return strings.Join(out, " ")
}

// Fingerprint identifies the definition: it changes with anything in it, but not
// with how the config is laid out. A program found through PATH counts by its name.
func (c *Command) Fingerprint() string {
	type param struct {
		Name, Description, Type, Pattern string
		Choices                          []string
		Default                          *string
	}
	var params []param
	for _, p := range c.Params {
		params = append(params, param{p.Name, p.Description, p.typ, p.pattern, p.choices, p.Default})
	}
	text, _ := json.Marshal([]any{c.Name, c.Description, c.run, params, c.Timeout, c.MaxOutput, c.Confirm, c.Env})
	sum := sha256.Sum256(text)
	return hex.EncodeToString(sum[:8])
}

// About describes the definition for a person, a line for each part.
func (c *Command) About() []string {
	out := []string{"description: " + c.Description, "run: " + c.RunLine()}
	for _, p := range c.Params {
		out = append(out, "parameter "+p.Name+": "+p.About())
	}
	out = append(out, "timeout_seconds: "+strconv.Itoa(int(c.Timeout/time.Second)), "max_output_bytes: "+strconv.Itoa(c.MaxOutput))
	if len(c.Env) > 0 {
		out = append(out, "env: "+strings.Join(c.Env, ", "))
	}
	if c.Confirm {
		out = append(out, "confirm: asks you each time")
	}
	return out
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) && !unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)), " ")
}
