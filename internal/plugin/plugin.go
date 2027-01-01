// Package plugin turns BASIC scripts into tools the model can call.
//
// A plugin is one .bas file that defines two functions:
//
//	manifest() returns a map describing the tool:
//	    {"name": ..., "description": ..., "params": [{"name", "type", "description", "required"}]}
//	run(args)  does the work. args is a map of the parameters the model sent.
//
// Built-in plugins are compiled into igor. Further plugins are read from the
// workspace's plugins folder on every Reload, so a plugin the model writes
// becomes a tool on the next step. Shared code goes in plugins/lib and is
// pulled in with IMPORT "name"; see library.go.
package plugin

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/sandbox"
	basic "github.com/mechanical-lich/mechanical-basic/pkg/basic"
)

//go:embed builtin/*.bas
var builtinFS embed.FS

// Dir is the workspace folder that holds user and model-written plugins.
const Dir = "plugins"

// LibDir holds scripts that plugins IMPORT. They are not tools themselves.
const LibDir = Dir + "/lib"

var nameRE = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// Param describes one argument of a tool.
type Param struct {
	Name        string
	Types       []string // JSON schema types: string, number, integer, boolean, array, object
	Description string
	Required    bool
}

// Tool is a loaded plugin.
type Tool struct {
	Name        string
	Description string
	Params      []Param
	Builtin     bool
	// Notifier is set for a notification plugin; see notifier.go.
	Notifier bool
	// Replier is set for a reply plugin; see message.go.
	Replier bool
	// File is the plugin's path in the workspace; empty for a built-in.
	File string
	// Warnings are likely mistakes found when the plugin was loaded. The
	// plugin still works as a tool; these are for whoever wrote it.
	Warnings []string
	// Requires are the libraries that its manifest lists, with the lowest version of
	// each, or "" for any.
	Requires map[string]string
	// Release is the version that its manifest gives it, or "". It is only of use to
	// somebody who shares the plugin: what tells one version from another here is the
	// Fingerprint.
	Release string

	mb      *basic.MechBasic
	hash    [32]byte // of the source and everything it imports
	version Version
	output  *strings.Builder // collects PRINT output during a call
	secrets SecretUse

	commands []string
	needs    []need // Requires, and what the libraries it imports require
	wants    string // what those libraries need from the user, in words
}

// Schema returns the tool's parameters as a JSON schema object.
func (t *Tool) Schema() map[string]any {
	props := map[string]any{}
	required := []string{}
	for _, p := range t.Params {
		prop := map[string]any{"type": p.Types}
		if len(p.Types) == 1 {
			prop["type"] = p.Types[0]
		}
		if slices.Contains(p.Types, "array") {
			// Some model providers reject an array that does not describe its
			// items. Empty means anything is allowed.
			prop["items"] = map[string]any{}
		}
		if p.Description != "" {
			prop["description"] = p.Description
		}
		props[p.Name] = prop
		if p.Required {
			required = append(required, p.Name)
		}
	}
	return map[string]any{"type": "object", "properties": props, "required": required}
}

// Registry loads plugins and runs them.
type Registry struct {
	sb     *sandbox.Sandbox
	limits config.Limits
	// destinations are the ones that notification plugins can send to; see notifier.go.
	destinations config.Destinations
	// may, if it is there, says which plugins are loaded at all.
	may func(Source) bool
	// partly is set if the latest ReloadOnly left out a script.
	partly bool
	// job is the time limit of a plugin that is run as a job. Without one it is that
	// of a tool.
	job JobLimit
	// jobsLonger is set if a job can be given more time than a tool.
	jobsLonger bool

	builtin map[string]*Tool // by tool name; loaded once
	user    map[string]*Tool // by file name; reloaded when the file changes
	errs    map[string]string
	fresh   map[string][]string // warnings for plugins loaded by the latest Reload
	loaded  map[string]*Tool    // plugins loaded or reloaded by the latest Reload, by file
	// reserved holds tool names the host keeps for itself.
	reserved map[string]bool
	disabled map[string]bool // built-in tools hidden by Disable
	// role limits what a model may see and call. It does not limit what igor does itself:
	// run a job, or send something to the user.
	role config.Role
	// noRunCommand is set if the config turns off the tool for running commands.
	noRunCommand bool

	libraries      map[string]*Library // those with a manifest, by name
	freshLibraries map[string]bool     // the ones that the latest Reload read again
	taken          map[string]bool     // names of igor's own functions

	callCtx context.Context // context of the call in progress
	allow   AllowSecrets

	running  *running // the call in progress; nil while there is none
	calls    int      // so far
	onNotify func(ctx context.Context, p Progress) error

	// The rest is for plugins that report events; see events.go.
	threads config.Threads
	onEmit  func(ctx context.Context, e Event) (Verdict, error)
	life    *Life // of a plugin that runs without end, while it does
}

// NewRegistry loads the built-in plugins. A broken built-in is a bug in igor,
// so it is returned as an error rather than skipped.
func NewRegistry(sb *sandbox.Sandbox, limits config.Limits) (*Registry, error) {
	r := &Registry{
		sb:      sb,
		limits:  limits,
		builtin: map[string]*Tool{},
		user:    map[string]*Tool{},
		errs:    map[string]string{},
		callCtx: context.Background(),
		role:    config.BuiltinRole(),
	}
	r.taken = r.ownFunctions()

	entries, err := builtinFS.ReadDir("builtin")
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		src, err := builtinFS.ReadFile("builtin/" + e.Name())
		if err != nil {
			return nil, err
		}
		tool, err := r.load(strings.TrimSuffix(e.Name(), ".bas"), string(src), nil)
		if err != nil {
			return nil, fmt.Errorf("built-in plugin %s: %w", e.Name(), err)
		}
		tool.Builtin = true
		r.builtin[tool.Name] = tool
	}
	return r, nil
}

// Open is NewRegistry with the config's disabled tools hidden. Whatever runs
// plugins for the user goes through it, so that a tool turned off is off
// everywhere, and a role has what it has everywhere.
func Open(sb *sandbox.Sandbox, cfg config.Config) (*Registry, error) {
	r, err := NewRegistry(sb, cfg.Limits)
	if err != nil {
		return nil, err
	}
	r.destinations, r.threads = cfg.Destinations, cfg.Threads
	r.role = cfg.RoleInUse()
	r.jobsLonger = cfg.Tasks.MaxPluginTimeoutSeconds > cfg.Limits.ToolTimeoutSeconds
	if len(cfg.Commands.List()) > 0 {
		r.Reserve(config.RunCommandTool)
	}
	for _, name := range cfg.DisabledTools {
		if name == config.RunCommandTool { // not a plugin, so there is none to hide
			r.noRunCommand = true
		} else if err := r.Disable(name); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// MayRunCommands reports whether the model gets the tool that runs commands. If
// not, plugins can still run them.
func (r *Registry) MayRunCommands() bool {
	return !r.noRunCommand && r.role.Has(config.RunCommandTool) && len(r.sb.Commands().List()) > 0
}

// Role is the role whose tools these are.
func (r *Registry) Role() config.Role { return r.role }

// inRole reports whether the role may use a tool.
func (r *Registry) inRole(t *Tool) bool {
	if t.Builtin {
		return r.role.Has(t.Name)
	}
	return r.role.HasPlugin(t.Name)
}

// ErrNotInRole is the cause of the error for a tool that there is, but not for the role.
var ErrNotInRole = errors.New("use the tools you have, or tell the user what is missing")

// NotInRole returns an error if there is a tool with this name that the role does not
// have.
func (r *Registry) NotInRole(name string) error {
	if t := r.find(name); t != nil && !r.inRole(t) {
		return fmt.Errorf("the role %s does not have %s; %w", r.role.Name, name, ErrNotInRole)
	}
	return nil
}

// Reload rescans the workspace plugins folder. Unchanged files keep their
// loaded state; new files, and ones that changed or import something that
// changed, are loaded; deleted ones are dropped.
// Files that fail to load are recorded in Errors instead of stopping igor.
//
// Loading a plugin runs its code outside any function, and manifest(). See
// ReloadOnly for when that is too much.
func (r *Registry) Reload() {
	r.reloadLibraries()
	r.ReloadOnly(func(Source) bool { return true })
}

// ReloadOnly is Reload for the plugins that want says yes to. No code of any
// other is run, and it is as if they were not there. want is asked after the
// files have been read, and what is loaded is what was read.
func (r *Registry) ReloadOnly(want func(Source) bool) {
	r.errs = map[string]string{}
	r.fresh = map[string][]string{}
	r.loaded = map[string]*Tool{}
	r.partly = false

	names, err := r.sb.List(Dir)
	if err != nil {
		// No plugins folder yet is normal.
		r.user = map[string]*Tool{}
		return
	}

	seen := map[string]bool{}
	claimed := map[string]string{} // tool name -> file that owns it
	unmet := map[string]*needError{}
	for _, file := range names {
		if !strings.HasSuffix(file, ".bas") {
			continue
		}
		src, err := readSource(r.sb, Dir+"/"+file)
		if err != nil {
			r.errs[file] = err.Error()
			continue
		}
		if !want(src) || r.may != nil && !r.may(src) {
			r.partly = true
			continue
		}
		tool, loaded := r.user[file]
		if !loaded || tool.hash != src.hash {
			tool, err = r.load(strings.TrimSuffix(file, ".bas"), src.Scripts[0].Text, src.libs)
			if err != nil {
				delete(r.user, file)
				r.errs[file] = r.blankError(err).Error()
				if e := (*needError)(nil); errors.As(err, &e) {
					unmet[file] = e
				}
				continue
			}
			tool.hash, tool.version = src.hash, src.Version
			tool.File = Dir + "/" + file
			r.loaded[file] = tool
			if len(tool.Warnings) > 0 {
				r.fresh[file] = tool.Warnings
			}
		}

		_, isBuiltin := r.builtin[tool.Name]
		if isBuiltin || r.reserved[tool.Name] {
			delete(r.user, file)
			delete(r.fresh, file)
			delete(r.loaded, file)
			r.errs[file] = fmt.Sprintf("tool name %q belongs to a built-in tool; choose another name", tool.Name)
			continue
		}
		if _, clash := r.destinations.Find(tool.Name); clash {
			delete(r.user, file)
			delete(r.fresh, file)
			delete(r.loaded, file)
			r.errs[file] = fmt.Sprintf("tool name %q is that of a destination in the user's config; choose another name", tool.Name)
			continue
		}
		if other, clash := claimed[tool.Name]; clash {
			delete(r.user, file)
			delete(r.fresh, file)
			delete(r.loaded, file)
			r.errs[file] = fmt.Sprintf("tool name %q is already used by %s", tool.Name, other)
			continue
		}
		claimed[tool.Name] = file
		r.user[file] = tool
		seen[file] = true
	}

	for file := range r.user {
		if !seen[file] {
			delete(r.user, file)
		}
	}
	r.nameRivals(unmet)
}

// Errors returns the load failure for each plugin file that has one.
func (r *Registry) Errors() map[string]string { return r.errs }

// NewWarnings returns the warnings for plugins that the most recent Reload
// loaded or reloaded, by file name. Reporting them once, when the file
// changes, keeps a warning the author chose to ignore from repeating on
// every step.
func (r *Registry) NewWarnings() map[string][]string {
	out := map[string][]string{}
	for file, warnings := range r.fresh {
		if t := r.user[file]; t == nil || r.inRole(t) {
			out[file] = warnings
		}
	}
	return out
}

// NewTools returns the plugins that the most recent Reload loaded or
// reloaded successfully, sorted by name.
func (r *Registry) NewTools() []*Tool {
	tools := make([]*Tool, 0, len(r.loaded))
	for _, t := range r.loaded {
		if r.inRole(t) && !t.Replier {
			tools = append(tools, t)
		}
	}
	sort.Slice(tools, func(a, b int) bool { return tools[a].Name < tools[b].Name })
	return tools
}

// Disable hides built-in tools by name: they are neither listed nor callable.
// It serves the disabled_tools setting, and lets the evaluation harness measure
// what a tool costs just by being in the list. It returns an error for a name
// that is not a built-in; hiding one twice is fine.
func (r *Registry) Disable(names ...string) error {
	for _, name := range names {
		if r.disabled[name] {
			continue
		}
		if _, ok := r.builtin[name]; !ok {
			return fmt.Errorf("no built-in tool named %q", name)
		}
		delete(r.builtin, name)
		if r.disabled == nil {
			r.disabled = map[string]bool{}
		}
		r.disabled[name] = true
		// Keep the name taken, so a workspace plugin cannot slip into its place.
		r.Reserve(name)
	}
	return nil
}

// Disabled reports whether name is a built-in tool that Disable has hidden.
func (r *Registry) Disabled(name string) bool { return r.disabled[name] }

// Reserve stops workspace plugins from using a tool name the host needs.
func (r *Registry) Reserve(name string) {
	if r.reserved == nil {
		r.reserved = map[string]bool{}
	}
	r.reserved[name] = true
}

// NewRepliers returns the names of the reply plugins among them, which are no tools.
func (r *Registry) NewRepliers() []string {
	var names []string
	for _, t := range r.loaded {
		if r.inRole(t) && t.Replier {
			names = append(names, t.Name)
		}
	}
	slices.Sort(names)
	return names
}

// Tools returns every loaded tool that the role has, sorted by name. A reply plugin is not
// one.
func (r *Registry) Tools() []*Tool {
	tools := make([]*Tool, 0, len(r.builtin)+len(r.user))
	for _, t := range r.builtin {
		tools = append(tools, t)
	}
	for _, t := range r.user {
		tools = append(tools, t)
	}
	tools = slices.DeleteFunc(tools, func(t *Tool) bool { return !r.inRole(t) || t.Replier })
	sort.Slice(tools, func(a, b int) bool { return tools[a].Name < tools[b].Name })
	return tools
}

// Plugins returns every plugin of the workspace that is loaded, sorted by name, whatever
// the role and also if it is not for the model, as a reply plugin is not. It is for those
// who deal with plugins as such. What a model is offered is Tools.
func (r *Registry) Plugins() []*Tool {
	return slices.SortedFunc(maps.Values(r.user), func(a, b *Tool) int { return strings.Compare(a.Name, b.Name) })
}

// Lookup returns the loaded tool with the given name, if the role has it. That can be a
// reply plugin, which no model can call.
func (r *Registry) Lookup(name string) (*Tool, bool) {
	t := r.find(name)
	if t == nil || !r.inRole(t) {
		return nil, false
	}
	return t, true
}

// Fingerprint identifies the exact source a workspace plugin was loaded
// from. It changes whenever the plugin file, or a script it imports, is edited. Built-in tools, which
// cannot change while igor runs, report "builtin".
func (t *Tool) Fingerprint() string {
	if t.Builtin {
		return "builtin"
	}
	return fingerprint(t.hash)
}

// Version is the code the tool was loaded from.
func (t *Tool) Version() Version {
	return Version{Fingerprint: t.Fingerprint(), Scripts: t.version.Scripts}
}

// Sandbox is the workspace the registry reads plugins from.
func (r *Registry) Sandbox() *sandbox.Sandbox { return r.sb }

func (r *Registry) find(name string) *Tool {
	if t, ok := r.builtin[name]; ok {
		return t
	}
	for _, t := range r.user {
		if t.Name == name {
			return t
		}
	}
	return nil
}

// newInterpreter builds an interpreter wired to the sandbox. It can import only
// the scripts in libs. src is the plugin it is for.
func (r *Registry) newInterpreter(output *strings.Builder, src string, libs map[string]library) *basic.MechBasic {
	mb := basic.NewMechanicalBasic()
	mb.SetMaxIterations(r.limits.MaxIterations)
	mb.SetMaxCallDepth(500)
	mb.SetPrintFunc(func(v any) {
		if r.running != nil && r.life != nil {
			// It would add up for as long as the plugin runs, and nobody would read it.
			_, _ = r.sb.Log(r.callCtx, toText(v))
			return
		}
		fmt.Fprintln(output, toText(v))
	})
	mb.SetImportResolver(func(name string) (string, error) {
		if !nameRE.MatchString(name) {
			return "", fmt.Errorf("import names may only use letters, digits, _ and -")
		}
		lib, ok := libs[name]
		if !ok {
			return "", fmt.Errorf("write the import of %s plainly, as IMPORT \"%s\"", name, name)
		}
		return lib.source, lib.err
	})
	r.sb.Register(unlessOwn{mb, src, libs}, func() context.Context { return r.callCtx })
	r.registerNotify(unlessOwn{mb, src, libs})
	r.registerEvents(unlessOwn{mb, src, libs})
	r.registerSockets(unlessOwn{mb, src, libs})
	registerDataLib(mb, func() context.Context { return r.callCtx })
	if !definesOwn(sandbox.SecretFunc, src, libs) {
		mb.SetSensitiveValues(sensitiveIn(src, libs))
	}
	return mb
}

func (r *Registry) timeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, time.Duration(r.limits.ToolTimeoutSeconds)*time.Second)
}

// load compiles a plugin and reads its manifest.
func (r *Registry) load(defaultName, src string, libs map[string]library) (*Tool, error) {
	tool := &Tool{output: &strings.Builder{}}
	tool.mb = r.newInterpreter(tool.output, src, libs)

	ctx, cancel := r.timeout(context.Background())
	defer cancel()
	r.callCtx = ctx
	defer func() { r.callCtx = context.Background() }()

	imports := openBundle(src, libs, r.taken)
	if tool.mb.Validate(src) == nil { // otherwise that is the first thing to put right
		if err := imports.check(imports.own.requires); err != nil {
			return nil, err
		}
	}
	if err := tool.mb.LoadContext(ctx, src); err != nil {
		return nil, withSourceLine(err, src)
	}
	var warnings []basic.Warning
	warnings, tool.secrets = r.lint(tool.mb, src, libs)
	tool.commands = commandsNamed(src, libs)
	for _, w := range warnings {
		tool.Warnings = append(tool.Warnings, r.sb.Secrets().Blank(quoteSource(w.String(), src, w.Line, w.Column)))
	}
	if !tool.mb.HasFunction("manifest") {
		return nil, errors.New("plugin must define a manifest() function")
	}
	if !tool.mb.HasFunction("run") {
		return nil, errors.New("plugin must define a run(args) function")
	}

	raw, err := tool.mb.CallContext(ctx, "manifest")
	if err != nil {
		return nil, fmt.Errorf("manifest(): %w", err)
	}
	// manifest() may have read a file, and what it returns goes to the model.
	manifest, ok := r.sb.Secrets().BlankAll(raw).(map[string]any)
	if !ok {
		return nil, errors.New("manifest() must return a map")
	}

	tool.Name = defaultName
	if name, ok := manifest["name"].(string); ok && name != "" {
		tool.Name = name
	}
	if !nameRE.MatchString(tool.Name) {
		return nil, fmt.Errorf("tool name %q may only use letters, digits, _ and - (64 at most)", tool.Name)
	}
	tool.Description, _ = manifest["description"].(string)
	if tool.Description == "" {
		return nil, errors.New(`manifest() must include a "description"`)
	}

	if params, ok := manifest["params"].([]any); ok {
		for idx, rawParam := range params {
			pm, ok := rawParam.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("manifest params[%d] must be a map", idx)
			}
			p := Param{Types: []string{"string"}}
			p.Name, _ = pm["name"].(string)
			if p.Name == "" {
				return nil, fmt.Errorf(`manifest params[%d] needs a "name"`, idx)
			}
			switch typ := pm["type"].(type) {
			case string:
				if typ != "" {
					p.Types = []string{typ}
				}
			case []any: // a parameter that accepts several types
				var types []string
				for _, t := range typ {
					if name, ok := t.(string); ok && name != "" {
						types = append(types, name)
					}
				}
				if len(types) > 0 {
					p.Types = types
				}
			}
			p.Description, _ = pm["description"].(string)
			p.Required, _ = pm["required"].(bool)
			tool.Params = append(tool.Params, p)
		}
	}
	if given, ok := manifest["version"]; ok {
		if text, _ := given.(string); ValidVersion(text) {
			tool.Release = text
		} else {
			// Not an error, as it meant nothing for a long time and there are plugins
			// that have one.
			tool.Warnings = append(tool.Warnings, `"version" in manifest() is not one such as "1.0" or "1.0.2", in quotes, so the plugin counts as having none`)
		}
	}
	if err := tool.makeNotifier(manifest, r.destinations); err != nil {
		return nil, err
	}
	if err := tool.makeReplier(manifest); err != nil {
		return nil, err
	}
	if err := r.checkImports(tool, manifest, src, imports); err != nil {
		return nil, err
	}

	tool.output.Reset()
	return tool, nil
}

// checkImports compares what a plugin says about its libraries with what is there,
// and looks at how it uses them.
func (r *Registry) checkImports(tool *Tool, manifest map[string]any, src string, imports *bundle) (err error) {
	if tool.Requires, err = readRequires(manifest["requires"]); err != nil {
		return fmt.Errorf("manifest(): %w", err)
	}
	tool.needs, tool.wants = imports.needs(tool.Requires), imports.ask()
	if err := imports.unmet(tool.needs); err != nil {
		return err
	}
	warnings, err := imports.clashes()
	if err != nil {
		return err
	}
	if err := imports.passed(); err != nil {
		return withSourceLine(err, src)
	}
	for _, w := range append(imports.unlisted("", tool.Requires), warnings...) {
		tool.Warnings = append(tool.Warnings, r.sb.Secrets().Blank(w))
	}
	return nil
}

var syntaxErrorRE = regexp.MustCompile(`^line (\d+), column (\d+): `)

// withSourceLine adds the offending line of source to a syntax error, with a
// caret under the column. A bare line and column number leaves the model
// guessing what the parser objected to; seeing the line usually settles it.
// Only errors in the plugin's own file start with a position, so errors from
// imported files and runtime errors pass through unchanged.
func withSourceLine(err error, src string) error {
	m := syntaxErrorRE.FindStringSubmatch(err.Error())
	if m == nil {
		return err
	}
	lineNo, _ := strconv.Atoi(m[1])
	col, _ := strconv.Atoi(m[2])
	quoted := quoteSource(err.Error(), src, lineNo, col)
	if quoted == err.Error() {
		return err
	}
	return errors.New(quoted)
}

// quoteSource appends line lineNo of src to msg, with a caret under col.
// It returns msg unchanged if the position is out of range.
func quoteSource(msg, src string, lineNo, col int) string {
	lines := strings.Split(src, "\n")
	if lineNo < 1 || lineNo > len(lines) {
		return msg
	}
	line := strings.TrimRight(lines[lineNo-1], "\r")
	if len(line) > 200 {
		return msg
	}
	// Tabs would throw the caret off, so show them as single spaces.
	line = strings.ReplaceAll(line, "\t", " ")
	caret := ""
	if col >= 1 && col <= len(line)+1 {
		caret = "\n    " + strings.Repeat(" ", col-1) + "^"
	}
	return msg + "\n    " + line + caret
}

// Call runs a tool with the JSON arguments the model supplied and returns
// its result as text. Anything the plugin PRINTs comes before the return value.
//
// It is what the model reads, so it begins with the messages to the user that the
// plugin could not send. Secrets are blanked in what comes out of it; see callValue.
func (r *Registry) Call(ctx context.Context, name, argsJSON string) (string, error) {
	printed, value, note, err := r.callValue(ctx, name, argsJSON, asTool)
	if err != nil {
		return note + printed, err
	}
	return note + r.asText(printed, value), nil
}

// asText joins what a plugin printed and a value from it. Secrets are blanked once
// more, because turning a value into JSON can change how it is written.
func (r *Registry) asText(printed string, value any) string {
	return r.sb.Secrets().Blank(printed + toText(value))
}

// JobLimit is how long a plugin may run as a job.
type JobLimit struct {
	For time.Duration
	// Says is that in words, with where it comes from and how to change it, for the
	// error of a plugin that was stopped. It begins with the time.
	Says string
}

// LimitJobs sets the time limit for CallReport and Collect.
func (r *Registry) LimitJobs(limit JobLimit) { r.job = limit }

// callAs is what a plugin is called for.
type callAs int

const (
	asTool   callAs = iota // a model called it
	asJob                  // it is a job of igor-server's, which may take longer
	asNotice               // it is a notification plugin, and igor gives it its arguments

	asContinuous // it runs until it is stopped
	asReply      // it is a reply plugin, and igor gives it its arguments
)

// callValue is Call with what the plugin printed apart from the value it returned,
// and note about messages that were not sent; see unsentNote.
//
// This is where text leaves a plugin, so secrets are blanked here, in both and in
// the error. What is kept in chats, logs and records comes from here. Whoever
// makes text of the value uses asText. A plugin that uses secrets is run only if
// the user has approved that.
func (r *Registry) callValue(ctx context.Context, name, argsJSON string, as callAs) (printed string, value any, note string, err error) {
	tool := r.find(name)
	if tool == nil {
		return "", nil, "", fmt.Errorf("no tool named %q", name)
	}
	if as == asTool { // the rest is igor's own doing
		if err := r.NotInRole(name); err != nil {
			return "", nil, "", err
		}
	}

	if tool.Replier && as != asReply {
		return "", nil, "", OnlyForReplies(name)
	}

	args := map[string]any{}
	if strings.TrimSpace(argsJSON) != "" {
		dec := json.NewDecoder(strings.NewReader(argsJSON))
		dec.UseNumber()
		if err := dec.Decode(&args); err != nil {
			return "", nil, "", fmt.Errorf("arguments are not a JSON object: %v", err)
		}
	}
	if err := tool.checkRequired(args); err != nil {
		return "", nil, "", err
	}

	if tool.Notifier && as != asNotice {
		if err := r.asMessage(tool, args, time.Now()); err != nil {
			return "", nil, "", r.blankError(err)
		}
	}

	// Before the time limit starts, as the user may take a while to answer.
	if err := r.CheckSecrets(ctx, tool); err != nil {
		return "", nil, "", r.blankError(err)
	}

	most := time.Duration(r.limits.ToolTimeoutSeconds) * time.Second
	job := as == asJob && r.job.For > 0
	if job {
		most = r.job.For
	}
	if as == asContinuous {
		most = forever
		tool.mb.SetMaxIterations(math.MaxInt)
		defer tool.mb.SetMaxIterations(r.limits.MaxIterations)
	}
	limit := startLimit(ctx, most)
	defer limit.stop()
	ctx = sandbox.ForPlugin(limit, sandbox.Caller{Plugin: tool.Name, Secrets: tool.secrets.Names, Commands: tool.commands, Pause: limit.pause})
	r.callCtx = ctx
	r.calls++
	r.running = &running{number: r.calls, tool: tool, pause: limit.pause}
	defer func() { r.callCtx, r.running = context.Background(), nil }()

	blank := r.sb.Secrets()
	tool.output.Reset()
	value, err = tool.mb.CallContext(ctx, "run", normalize(args))
	printed, note = tool.output.String(), unsentNote(r.running)+unheardNote(r.running)
	tool.output.Reset()

	if err != nil {
		var stopped *basic.LimitError
		between := errors.As(err, &stopped) && errors.Is(err, context.DeadlineExceeded)
		switch {
		case job && errors.Is(limit.Err(), context.DeadlineExceeded):
			why := "the plugin was stopped after " + r.job.Says
			if !between { // in the middle of a request or a command
				why += ". When it was stopped: " + err.Error()
			}
			err = errors.New(why)
		case between:
			err = fmt.Errorf("tool timed out after %d seconds", r.limits.ToolTimeoutSeconds)
		}
		if as == asTool && !tool.Builtin && r.jobsLonger && errors.Is(limit.Err(), context.DeadlineExceeded) {
			// Or a model that tries out a long job looks for a mistake in it.
			err = fmt.Errorf("%w. A plugin that runs as a scheduled or background job is allowed longer than this, so for a long job this need not be a mistake in it", err)
		}
		return blank.Blank(printed), nil, note, r.blankError(err)
	}
	return blank.Blank(printed), blank.BlankAll(value), note, nil
}

// checkRequired names every required argument that is missing. A null counts as
// missing: that is how some models fill in an argument they are unsure about.
// The error also says what the tool does take, because the usual cause is an
// argument given under another name.
func (t *Tool) checkRequired(args map[string]any) error {
	var missing []string
	for _, p := range t.Params {
		if p.Required && args[p.Name] == nil {
			missing = append(missing, strconv.Quote(p.Name))
		}
	}
	if len(missing) == 0 {
		return nil
	}
	msg := "missing required argument "
	if len(missing) > 1 {
		msg = "missing required arguments "
	}
	msg += strings.Join(missing, ", ")
	if unknown := t.Unknown(args); len(unknown) > 0 {
		msg += "; it has no argument " + strings.Join(unknown, ", ")
	}
	return errors.New(msg + "; " + t.Takes())
}

// Unknown returns the arguments that the tool's manifest does not mention,
// quoted and in order.
func (t *Tool) Unknown(args map[string]any) []string {
	var unknown []string
	for _, name := range slices.Sorted(maps.Keys(args)) {
		if !slices.ContainsFunc(t.Params, func(p Param) bool { return p.Name == name }) {
			unknown = append(unknown, strconv.Quote(name))
		}
	}
	return unknown
}

// Takes says in a phrase which arguments the tool has.
func (t *Tool) Takes() string {
	if len(t.Params) == 0 {
		return t.Name + " takes no arguments"
	}
	params := make([]string, len(t.Params))
	for i, p := range t.Params {
		params[i] = strconv.Quote(p.Name)
		if p.Required {
			params[i] += " (required)"
		}
	}
	return t.Name + " takes " + strings.Join(params, ", ")
}

// normalize converts decoded JSON into the value types scripts expect:
// whole numbers become ints, everything else passes through.
func normalize(v any) any {
	switch val := v.(type) {
	case json.Number:
		if n, err := val.Int64(); err == nil && n >= math.MinInt && n <= math.MaxInt {
			return int(n)
		}
		f, _ := val.Float64()
		return f
	case map[string]any:
		for k, item := range val {
			val[k] = normalize(item)
		}
		return val
	case []any:
		for i, item := range val {
			val[i] = normalize(item)
		}
		return val
	}
	return v
}

// toText renders a script value for the model: strings as they are, nothing
// for null, JSON for everything structured.
func toText(v any) string {
	switch val := v.(type) {
	case nil:
		return ""
	case string:
		return val
	case map[string]any, []any:
		out, err := json.MarshalIndent(val, "", "  ")
		if err == nil {
			return string(out)
		}
	}
	return fmt.Sprint(v)
}
