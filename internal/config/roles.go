package config

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/mechanical-lich/igor/internal/paths"
)

// Role is a purpose to use igor for: what the model is told of it, and which tools it
// has. It limits the model and nobody else. What a plugin does when it runs is not the
// role's business.
type Role struct {
	Name string `json:"-"`

	// Description says what the role is for, to choose by.
	Description string `json:"description"`
	// Instructions are the role's own, and InstructionsFile the name of a file in the
	// home folder that has them. There can be one of the two, or neither.
	Instructions     string `json:"instructions,omitempty"`
	InstructionsFile string `json:"instructions_file,omitempty"`
	// Tools are igor's own tools that the role has, and Plugins those of the workspace.
	// Everything in place of names stands for all there are, also those that are added
	// later. Nothing means none.
	Tools   []string `json:"tools"`
	Plugins []string `json:"plugins"`
	// WritePlugins is whether it may write and change plugins. It is no tool, because
	// that is done with write_file, which a role can have for other files.
	WritePlugins bool `json:"write_plugins"`
	// Profile is the model profile for work in this role that names none itself.
	Profile string `json:"profile,omitempty"`

	text string // the instructions, wherever they are from
}

// DefaultRole is the name of the role that igor has if nobody asks for another.
const DefaultRole = "igor"

// WritePlugins is the name of that setting of a role, for where it is asked about in one
// breath with tools.
const WritePlugins = "write_plugins"

// Everything stands for all tools, or all plugins, in the lists of a role.
const Everything = "*"

// maxRoleText is the most that the instructions of a role can be, in bytes. That is some
// 8000 tokens, which the model reads in every conversation.
const maxRoleText = 32 << 10

// BuiltinRole is igor as it is without any roles in the config. It is also written out in
// igor.example.json.
func BuiltinRole() Role {
	return Role{
		Name:         DefaultRole,
		Description:  "Can do all that igor can: work with files and the web, write plugins, and schedule work.",
		Tools:        []string{Everything},
		Plugins:      []string{Everything},
		WritePlugins: true,
	}
}

// Tools that no role names, as they come with something else.
var toolsThatCome = map[string]string{
	"run_plugin":       "it comes with plugins",
	"describe_plugin":  "it comes with plugins",
	"describe_library": "it comes with write_plugins",
	"previous_runs":    "every run of a repeating schedule has it, in any role",
}

// RoleTools returns the names that Role.Tools can have.
func RoleTools() []string {
	all := append(BuiltinTools(), hostTools...)
	all = slices.DeleteFunc(all, func(name string) bool { return toolsThatCome[name] != "" })
	slices.Sort(all)
	return all
}

func lists(list []string, name string) bool {
	return slices.Contains(list, Everything) || slices.Contains(list, name)
}

// Has reports whether the role has one of igor's own tools. Whether there is such a tool
// at the moment is another matter.
func (r *Role) Has(tool string) bool {
	switch tool {
	case "run_plugin", "describe_plugin":
		return len(r.Plugins) > 0
	case "describe_library":
		return r.WritePlugins
	case "previous_runs":
		return true
	}
	return lists(r.Tools, tool)
}

// HasPlugin reports whether the role may use a plugin of the workspace.
func (r *Role) HasPlugin(name string) bool { return lists(r.Plugins, name) }

// EveryPlugin reports whether the role may use all plugins, whatever they are.
func (r *Role) EveryPlugin() bool { return slices.Contains(r.Plugins, Everything) }

// Text is the role's own instructions.
func (r *Role) Text() string { return r.text }

// Whole reports whether the role is igor with nothing taken away and nothing added,
// whatever its name.
func (r *Role) Whole() bool {
	return r.text == "" && r.WritePlugins && r.EveryPlugin() && slices.Contains(r.Tools, Everything)
}

// Covers reports whether the role may do all that another may.
func (r *Role) Covers(other *Role) bool {
	all := func(mine, theirs []string) bool {
		return slices.Contains(mine, Everything) || !slices.ContainsFunc(theirs, func(name string) bool { return !slices.Contains(mine, name) })
	}
	return all(r.Tools, other.Tools) && all(r.Plugins, other.Plugins) && (r.WritePlugins || !other.WritePlugins)
}

// May says in a phrase what the role can use.
func (r *Role) May() string {
	tools, plugins, write := "none of igor's own tools", "no plugins", "it cannot write plugins"
	switch {
	case slices.Contains(r.Tools, Everything):
		tools = "all of igor's own tools"
	case len(r.Tools) > 0:
		tools = strings.Join(r.Tools, ", ")
	}
	switch {
	case r.EveryPlugin():
		plugins = "every plugin"
	case len(r.Plugins) == 1:
		plugins = "the plugin " + r.Plugins[0]
	case len(r.Plugins) > 0:
		plugins = "the plugins " + strings.Join(r.Plugins, ", ")
	}
	if r.WritePlugins {
		write = "it can write plugins"
	}
	return tools + "; " + plugins + "; " + write
}

// RoleNames returns the names of the roles there are: the default first, and the others
// sorted.
func (c *Config) RoleNames() []string {
	names := []string{DefaultRole}
	for _, name := range slices.Sorted(maps.Keys(c.Roles)) {
		if name != DefaultRole {
			names = append(names, name)
		}
	}
	return names
}

// FindRole returns a role by name, which may be empty for the default.
func (c *Config) FindRole(name string) (Role, error) {
	if name == "" {
		name = DefaultRole
	}
	if r, ok := c.Roles[name]; ok {
		r.Name = name
		return r, nil
	}
	if name == DefaultRole {
		return BuiltinRole(), nil
	}
	return Role{}, fmt.Errorf("there is no role %q in the config; there are: %s", name, strings.Join(c.RoleNames(), ", "))
}

// ReplacesDefault reports whether the config has a role of its own in place of the
// built-in one. One that does the same does not count, such as that in the example.
func (c *Config) ReplacesDefault() bool {
	r, ok := c.Roles[DefaultRole]
	return ok && (!r.Whole() || r.Profile != "")
}

// UseRole returns the config for work in a role. Everything that is opened with it keeps
// to the role. It leaves the profile as it is: which one to use depends on more.
func (c *Config) UseRole(name string) (Config, error) {
	r, err := c.FindRole(name)
	if err != nil {
		return Config{}, err
	}
	out := *c
	if c.Role == "" {
		out.modelWrites = c.WritePlugins
	}
	out.Role, out.WritePlugins = r.Name, out.modelWrites && r.WritePlugins
	return out, nil
}

// RoleInUse is the role that UseRole was given. Without one it is the built-in role, even
// if the config replaces that: then the config is for something that igor does itself.
func (c *Config) RoleInUse() Role {
	if c.Role == "" {
		return BuiltinRole()
	}
	r, err := c.FindRole(c.Role)
	if err != nil {
		return Role{Name: c.Role} // which can do nothing
	}
	return r
}

// WhyNoWriting ends a sentence on why nothing in the plugins folder can be changed.
func (c *Config) WhyNoWriting() string {
	if r := c.RoleInUse(); !r.WritePlugins {
		return "in this role"
	}
	return "with this model"
}

// checkRoles looks for mistakes in the roles, and reads their instructions.
func (c *Config) checkRoles() error {
	for _, name := range slices.Sorted(maps.Keys(c.Roles)) {
		r := c.Roles[name]
		if !profileNameRE.MatchString(name) {
			return fmt.Errorf("role %q: a name may only use letters, digits, dots, _ and -, and must begin with a letter or digit", name)
		}
		if err := c.checkRole(&r); err != nil {
			return fmt.Errorf("role %q: %w", name, err)
		}
		c.Roles[name] = r
	}
	return nil
}

func (c *Config) checkRole(r *Role) error {
	if strings.TrimSpace(r.Description) == "" {
		return errors.New("it needs a description that says what it is for. You and the model choose by that")
	}
	for what, list := range map[string][]string{"tools": r.Tools, "plugins": r.Plugins} {
		if slices.Contains(list, Everything) && len(list) > 1 {
			return fmt.Errorf("%q in %s already stands for all of them, so it has to be alone", Everything, what)
		}
	}
	known := RoleTools()
	for _, name := range r.Tools {
		if name == Everything || slices.Contains(known, name) {
			continue
		}
		if why := toolsThatCome[name]; why != "" {
			return fmt.Errorf("leave %q out of tools: %s", name, why)
		}
		return fmt.Errorf("tools contains %q, which is not one of igor's own tools. Plugins of the workspace go under plugins. The tools are: %s", name, strings.Join(known, ", "))
	}
	for _, name := range r.Plugins {
		switch _, builtin := builtinTools[name]; {
		case name == Everything:
		case builtin || slices.Contains(hostTools, name):
			return fmt.Errorf("plugins contains %q, which is one of igor's own tools. Those go under tools", name)
		case !toolNameRE.MatchString(name):
			return fmt.Errorf("plugins contains %q, which cannot be the name of a plugin", name)
		}
	}
	if r.WritePlugins {
		if !r.Has("write_file") || !r.Has("read_file") {
			return errors.New("write_plugins needs write_file and read_file in tools, as plugins are written and changed with those")
		}
		if !r.EveryPlugin() {
			return fmt.Errorf("write_plugins needs \"plugins\": [%q]. A role that can change every plugin is not limited by a list of them", Everything)
		}
	}
	if !slices.Contains(r.Tools, Everything) {
		search, install := r.Has("search_plugins"), r.Has("install_plugin")
		if search != install {
			return errors.New("search_plugins and install_plugin only work together: give the role both or neither")
		}
		if install && !r.WritePlugins {
			return errors.New("install_plugin needs write_plugins, as what it installs goes in the plugins folder")
		}
	}
	if _, ok := c.Profiles[r.Profile]; r.Profile != "" && !ok {
		return fmt.Errorf("there is no profile %q in the config", r.Profile)
	}
	return c.readInstructions(r)
}

func (c *Config) readInstructions(r *Role) error {
	from, text := "instructions", r.Instructions
	if r.InstructionsFile != "" {
		if r.Instructions != "" {
			return errors.New("give it instructions or an instructions_file, not both")
		}
		var err error
		from = "instructions_file " + r.InstructionsFile
		if text, err = c.readRoleFile(r.InstructionsFile); err != nil {
			return fmt.Errorf("instructions_file %q %w", r.InstructionsFile, err)
		}
	}
	if len(text) > maxRoleText {
		return fmt.Errorf("the %s must be at most %d bytes. The model reads all of it in every conversation", from, maxRoleText)
	}
	r.text = strings.TrimSpace(strings.ReplaceAll(text, "\r\n", "\n"))
	return nil
}

// readRoleFile reads a file in the home folder. It must not be one that a model or a
// plugin can write to, or that holds keys.
func (c *Config) readRoleFile(name string) (string, error) {
	if !filepath.IsLocal(name) {
		return "", fmt.Errorf("must be the path of a file in igor's home folder, %s, as seen from there", c.Home)
	}
	path, err := filepath.EvalSymlinks(filepath.Join(c.Home, name))
	if errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("does not exist in igor's home folder, %s", c.Home)
	}
	if err != nil {
		return "", fmt.Errorf("cannot be read: %w", err)
	}
	if !inside(realPath(c.Home), path) {
		return "", fmt.Errorf("leads out of igor's home folder, %s", c.Home)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("cannot be read: %w", err)
	}
	in := func(place string) bool {
		if place == "" {
			return false
		}
		its, err := os.Stat(place)
		// Some file systems do not tell upper from lower case, and a file can have two names.
		return inside(realPath(place), path) || paths.Within(place, path) || err == nil && os.SameFile(its, info)
	}
	if in(c.Workspace) {
		return "", errors.New("is in the workspace, where the model and its plugins could change it")
	}
	for _, own := range []string{c.LogDir, c.ChatDir(), filepath.Join(c.Home, "conversations"), c.TaskDir(), c.SourceDir(), c.NotesPath(), c.SecretsPath(), c.ServerLockPath()} {
		if in(own) {
			return "", errors.New("is a file that igor keeps for something else. Put the instructions in a file of their own")
		}
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("is not an ordinary file")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("cannot be read: %w", err)
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxRoleText+1)) // the caller looks at the size
	if err != nil {
		return "", fmt.Errorf("cannot be read: %w", err)
	}
	if len(data) <= maxRoleText && !utf8.Valid(data) {
		return "", errors.New("is not plain text")
	}
	if strings.TrimSpace(string(data)) == "" {
		return "", errors.New("is empty")
	}
	return string(data), nil
}
