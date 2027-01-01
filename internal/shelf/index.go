// Package shelf gets plugins and libraries that other people wrote from a repository
// into the workspace, and looks after them there.
//
// All that comes from a repository is data from outside. Names are checked against
// what the layout allows before they become a part of a path, files against their
// fingerprint, and nothing is written before the user has said yes. What a plugin is
// and needs is then told from its code, not from what the list of the repository
// says about it. For that its manifest() is run, in an empty folder with no network, no
// secrets and no commands; see tryOut.
package shelf

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// Kind is what an item is.
type Kind string

const (
	Plugin  Kind = "plugin"
	Library Kind = "library"
)

// folder is where a repository has items of this kind.
func (k Kind) folder() string {
	if k == Library {
		return config.LibrariesFolder
	}
	return config.PluginsFolder
}

func kindIn(folder string) Kind {
	if folder == config.LibrariesFolder {
		return Library
	}
	return Plugin
}

// IndexFile is the name of the list at the top of a repository, and IndexFormat the
// version of its format that this igor writes. docs/publishing.md describes it.
const (
	IndexFile   = "index.json"
	IndexFormat = 1

	readmeFile = "README.md"
	// flagNotifier is in the flags of a notification plugin, and flagReplier in those of a
	// reply plugin. The plugin of a thread has no mark in its manifest, and so no flag.
	flagNotifier = "notifier"
	flagReplier  = "replier"
	maxItems     = 5000
)

// Index lists what a repository has.
type Index struct {
	Format int     `json:"format"`
	Items  []Entry `json:"items"`
}

// Entry is one item in it.
type Entry struct {
	Kind        Kind              `json:"kind"`
	Name        string            `json:"name"`
	Version     string            `json:"version,omitempty"` // a plugin need not have one
	Description string            `json:"description"`
	Flags       []string          `json:"flags,omitempty"`
	Requires    map[string]string `json:"requires,omitempty"`
	// Uses are the secrets and commands of the user's that the code names.
	Uses Uses `json:"uses,omitzero"`
	// Needs is what a library says that it needs, as in its manifest.
	Needs  plugin.Needs `json:"needs,omitzero"`
	Readme bool         `json:"readme"`
	// Files are those of the item, by their name in its folder, each with the SHA-256
	// of what is in it. There are no paths here, so there is none to check.
	Files map[string]string `json:"files"`
}

// what says what it is, in words. Flags that it does not know are ignored, for lists from a
// later igor.
func (e *Entry) what() string {
	switch {
	case slices.Contains(e.Flags, flagNotifier):
		return "notification plugin"
	case slices.Contains(e.Flags, flagReplier):
		return "reply plugin"
	}
	return string(e.Kind)
}

// Uses is what the code of an item names.
type Uses struct {
	Secrets  []string `json:"secrets,omitempty"`
	Commands []string `json:"commands,omitempty"`
}

func sum(text string) string {
	hash := sha256.Sum256([]byte(text))
	return hex.EncodeToString(hash[:])
}

// filesOf lists the files that an item has to have. It can have a README as well, and
// anything else in its folder is of no interest.
func filesOf(kind Kind, name string) []string {
	if kind == Library {
		return []string{name + ".bas", name + ".json"}
	}
	return []string{name + ".bas"}
}

// target is where a file of an item goes in the workspace.
func target(kind Kind, name, file string) string {
	switch {
	case kind == Plugin:
		return plugin.FileOf(name)
	case strings.HasSuffix(file, ".json"):
		return plugin.ManifestFile(name)
	}
	return plugin.LibraryFile(name)
}

func validName(kind Kind, name string) bool {
	if kind == Library {
		return plugin.ValidLibraryName(name)
	}
	return plugin.ValidName(name)
}

var sumRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// ReadIndex reads a list that somebody else wrote, and refuses one with anything in it
// that the layout does not allow. Fields that it does not know are ignored, for
// lists from a later igor.
func ReadIndex(data []byte) (*Index, error) {
	var x Index
	if err := json.Unmarshal(data, &x); err != nil {
		return nil, fmt.Errorf("%s is not a list of plugins that igor can read: %w", IndexFile, err)
	}
	if x.Format > IndexFormat {
		return nil, fmt.Errorf("%s has format %d, and this igor knows only %d. A newer igor is needed", IndexFile, x.Format, IndexFormat)
	}
	if x.Format != IndexFormat {
		return nil, fmt.Errorf(`%s has no "format": %d, so it is not a list of plugins`, IndexFile, IndexFormat)
	}
	if len(x.Items) > maxItems {
		return nil, fmt.Errorf("%s has %d items, and igor reads %d at most", IndexFile, len(x.Items), maxItems)
	}
	seen := map[string]bool{}
	for i := range x.Items {
		e := &x.Items[i]
		wrong := func(format string, args ...any) error {
			return fmt.Errorf("%s: the item %q %s", IndexFile, tasks.OneLine(e.Name, 80), fmt.Sprintf(format, args...))
		}
		if e.Kind != Plugin && e.Kind != Library {
			return nil, wrong(`has the kind %q, which has to be "plugin" or "library"`, tasks.OneLine(string(e.Kind), 40))
		}
		if !validName(e.Kind, e.Name) {
			return nil, wrong("has a name that a %s cannot have", e.Kind)
		}
		// Some file systems do not tell upper case from lower.
		if key := string(e.Kind) + strings.ToLower(e.Name); seen[key] {
			return nil, wrong("is there twice")
		} else {
			seen[key] = true
		}
		if !plugin.ValidVersion(e.Version) && (e.Version != "" || e.Kind == Library) {
			return nil, wrong("has %q as its version, which is not one", tasks.OneLine(e.Version, 40))
		}
		for name, want := range e.Requires {
			if !plugin.ValidName(name) || !plugin.ValidVersion(want) && want != "" && want != "*" {
				return nil, wrong("has a mistake in what it requires")
			}
		}
		_, e.Readme = e.Files[readmeFile]
		allowed := filesOf(e.Kind, e.Name)
		for _, file := range allowed {
			if e.Files[file] == "" {
				return nil, wrong("does not list its file %s", file)
			}
		}
		for _, file := range slices.Sorted(maps.Keys(e.Files)) {
			if file != readmeFile && !slices.Contains(allowed, file) {
				return nil, wrong("lists the file %q, and it can only have %s and %s", tasks.OneLine(file, 100), strings.Join(allowed, ", "), readmeFile)
			}
			if !sumRE.MatchString(e.Files[file]) {
				return nil, wrong("has no proper fingerprint for %s", file)
			}
		}
	}
	return &x, nil
}

func (x *Index) find(kind Kind, name string) *Entry {
	for i := range x.Items {
		if x.Items[i].Kind == kind && x.Items[i].Name == name {
			return &x.Items[i]
		}
	}
	return nil
}

// Text is the file, always the same for the same items.
func (x *Index) Text() []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	_ = enc.Encode(x) // nothing in it can fail
	return b.Bytes()
}

// -----------------------------------------------------------------------------
// Trying out
// -----------------------------------------------------------------------------

// tryOut loads files as igor loads a workspace, given by their paths there. It has to
// run the code outside functions and manifest() for that, so it does it where there is
// nothing to reach: a folder of its own that is deleted again, no host that a request
// may go to, no secrets, no commands and little time.
func tryOut(files map[string]string, maxFile int64) (*plugin.Registry, error) {
	home, err := os.MkdirTemp("", "igor-shelf-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(home)
	cfg := config.Default()
	cfg.Home, cfg.Workspace, cfg.LogDir = home, filepath.Join(home, "workspace"), ""
	cfg.HTTP.AllowHosts = []string{"nowhere.invalid"}
	cfg.Limits.MaxFileBytes = maxFile
	cfg.Limits.ToolTimeoutSeconds = 5
	cfg.Limits.MaxIterations = 100_000
	sb, err := sandbox.New(cfg)
	if err != nil {
		return nil, err
	}
	defer sb.Close()
	reg, err := plugin.NewRegistry(sb, cfg.Limits)
	if err != nil {
		return nil, err
	}
	for _, name := range config.HostTools() {
		reg.Reserve(name)
	}
	for _, path := range slices.Sorted(maps.Keys(files)) {
		if err := sb.WriteFile(path, files[path]); err != nil {
			return nil, err
		}
	}
	reg.Reload()
	return reg, nil
}

// facts reads off an item what there is to say about it, once it has been loaded. files
// are its own, by name.
func facts(reg *plugin.Registry, kind Kind, name string, files map[string]string) (e Entry, warnings []string, err error) {
	e = Entry{Kind: kind, Name: name, Files: map[string]string{}}
	for file, text := range files {
		e.Files[file] = sum(text)
	}
	_, e.Readme = files[readmeFile]

	path := target(kind, name, name+".bas")
	read := func(p string) (string, error) {
		if p == path {
			return files[name+".bas"], nil
		}
		return "", fmt.Errorf("not looked at: %w", fs.ErrNotExist)
	}
	if kind == Library {
		lib, ok := reg.Library(name)
		switch {
		case !ok:
			return e, nil, fmt.Errorf("it has no manifest, %s", plugin.ManifestFile(name))
		case lib.Manifest == nil:
			return e, nil, errors.New(lib.Problem)
		}
		e.Version, e.Description = lib.Manifest.Version, lib.Manifest.Description
		e.Requires, e.Needs = lib.Manifest.Requires, lib.Manifest.Needs
		// Only what the library names itself: what others it imports name is theirs.
		if v, err := plugin.ReadFrom(path, read); err == nil {
			e.Uses.Secrets, e.Uses.Commands = plugin.NamedIn(v)
		}
		return e, lib.Warnings, nil
	}
	for _, t := range reg.Plugins() {
		if t.File != path {
			continue
		}
		if t.Name != name {
			return e, nil, fmt.Errorf(`its manifest() calls it %q, but the file is called %s.bas. In a repository they have to be the same`, t.Name, name)
		}
		e.Version, e.Description, e.Requires = t.Release, t.Description, t.Requires
		if t.Notifier {
			e.Flags = append(e.Flags, flagNotifier)
		}
		if t.Replier {
			e.Flags = append(e.Flags, flagReplier)
		}
		e.Uses = Uses{t.Secrets().Names, t.Commands()}
		return e, t.Warnings, nil
	}
	if problem := reg.Errors()[name+".bas"]; problem != "" {
		return e, nil, errors.New(problem)
	}
	return e, nil, errors.New("it does not load")
}

// -----------------------------------------------------------------------------
// Writing the list
// -----------------------------------------------------------------------------

var (
	libraryPathRE = regexp.MustCompile(`plugins/lib/([A-Za-z0-9_-]+)\.(bas|json)\b`)
	pluginPathRE  = regexp.MustCompile(`\bplugins/([A-Za-z0-9_-]+)\.bas\b`)
)

// inRepository turns the paths of a workspace in a message into those of a repository.
func inRepository(text string) string {
	text = libraryPathRE.ReplaceAllString(text, "libs/$1/$1.$2")
	return pluginPathRE.ReplaceAllString(text, "plugins/$1/$1.bas")
}

// BuildIndex makes the list for the repository in a folder. The error has all that is
// wrong, a line for each.
func BuildIndex(folder string) (x *Index, warnings []string, err error) {
	root, err := os.OpenRoot(folder)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()

	var problems []string
	bad := func(where, format string, args ...any) {
		problems = append(problems, where+": "+inRepository(fmt.Sprintf(format, args...)))
	}
	type item struct {
		kind  Kind
		name  string
		where string
		files map[string]string
	}
	var items []item
	staged := map[string]string{}
	seen, folders := map[string]string{}, 0
	maxFile := config.Default().Limits.MaxFileBytes

	for _, kind := range []Kind{Library, Plugin} {
		entries, err := fs.ReadDir(root.FS(), kind.folder())
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		folders++
		for _, entry := range entries {
			name, where := entry.Name(), kind.folder()+"/"+entry.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			if !entry.IsDir() {
				if strings.HasSuffix(name, ".bas") {
					warnings = append(warnings, fmt.Sprintf("%s is left out, as it is not in a folder of its own: %s/%s", where, strings.TrimSuffix(where, ".bas"), name))
				}
				continue
			}
			if !validName(kind, name) {
				rule := "letters, digits, _ and -, 64 at most"
				if kind == Library {
					rule = "small letters, digits and _, beginning with a letter, 40 at most"
				}
				bad(where, "a %s cannot have this name: use %s", kind, rule)
				continue
			}
			key := string(kind) + strings.ToLower(name)
			if other := seen[key]; other != "" {
				bad(where, "it differs from %s only in capitals, and some computers cannot tell them apart", other)
				continue
			}
			seen[key] = where
			it := item{kind, name, where, map[string]string{}}
			complete := true
			for _, file := range append(filesOf(kind, name), readmeFile) {
				text, err := readLocal(root, where+"/"+file, maxFile)
				switch {
				case errors.Is(err, errNotThere) && file == readmeFile:
				case errors.Is(err, errNotThere) && strings.HasSuffix(file, ".json"):
					bad(where, "there is no %s, and a library in a repository needs a manifest", file)
					complete = false
				case errors.Is(err, errNotThere):
					found := ""
					if others, _ := fs.Glob(root.FS(), where+"/*.bas"); len(others) > 0 {
						found = ", only " + filepath.Base(others[0]) + ". The folder and the file have to have the same name"
					}
					bad(where, "there is no %s in it%s", file, found)
					complete = false
				case err != nil:
					bad(where, "%s: %v", file, err)
					complete = false
				default:
					it.files[file] = text
				}
			}
			if !complete {
				continue
			}
			for _, file := range filesOf(kind, name) {
				staged[target(kind, name, file)] = it.files[file]
			}
			items = append(items, it)
		}
	}
	if folders == 0 {
		return nil, nil, fmt.Errorf("there is neither a plugins nor a libs folder in %s, so it is not a repository of plugins", folder)
	}

	reg, err := tryOut(staged, maxFile)
	if err != nil {
		return nil, nil, err
	}
	x = &Index{Format: IndexFormat, Items: []Entry{}}
	for _, it := range items {
		e, warned, err := facts(reg, it.kind, it.name, it.files)
		if err != nil {
			bad(it.where, "%v", err)
			continue
		}
		code := it.files[it.name+".bas"]
		if it.kind == Library {
			for _, f := range plugin.LooseFunctions(it.name, code) {
				bad(it.where, "the function %s has to begin with %s_, because all that a plugin imports shares one set of names", f, it.name)
			}
		} else if e.Version == "" && strings.Contains(strings.Join(warned, "\n"), `"version" in manifest()`) {
			bad(it.where, `"version" in manifest() has to be two or three numbers in quotes, such as "1.0" or "1.0.2"`)
		}
		for _, lib := range plugin.Imports(code) {
			if _, ok := e.Requires[lib]; !ok {
				bad(it.where, `it imports the library %s, but does not say so. Add it to "requires" in its manifest, or it is not installed with this`, lib)
			}
		}
		for _, w := range warned {
			warnings = append(warnings, it.where+": "+inRepository(w))
		}
		x.Items = append(x.Items, e)
	}
	if len(problems) > 0 {
		return nil, warnings, errors.New(strings.Join(problems, "\n"))
	}
	slices.SortFunc(x.Items, func(a, b Entry) int {
		return strings.Compare(string(a.Kind)+" "+a.Name, string(b.Kind)+" "+b.Name)
	})
	return x, warnings, nil
}

// WriteIndex writes the list of the repository in a folder, or with check only compares
// it with the one there. It says what it did.
func WriteIndex(folder string, check bool) (said string, warnings []string, err error) {
	x, warnings, err := BuildIndex(folder)
	if err != nil {
		return "", warnings, err
	}
	file := filepath.Join(folder, IndexFile)
	text := x.Text()
	old, err := os.ReadFile(file)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return "", warnings, err
	}
	same := err == nil && bytes.Equal(old, text)
	switch {
	case same:
		return fmt.Sprintf("%s fits the %s.", file, count(len(x.Items), "item")), warnings, nil
	case check && err != nil:
		return "", warnings, fmt.Errorf("there is no %s. To write it, run: igor -index", file)
	case check:
		return "", warnings, fmt.Errorf("%s does not fit the files. To write it again, run: igor -index\n%s", file, differences(old, x))
	}
	tmp, err := os.CreateTemp(folder, ".index-*")
	if err != nil {
		return "", warnings, err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(text)
	if err == nil {
		err = tmp.Chmod(0o644)
	}
	if closed := tmp.Close(); err == nil {
		err = closed
	}
	if err == nil {
		err = os.Rename(tmp.Name(), file)
	}
	if err != nil {
		return "", warnings, err
	}
	return fmt.Sprintf("Wrote %s with %s.", file, count(len(x.Items), "item")), warnings, nil
}

// differences names the items that are not as an old list has them.
func differences(old []byte, x *Index) string {
	before, err := ReadIndex(old)
	if err != nil {
		return "  " + err.Error()
	}
	var out []string
	for _, e := range x.Items {
		was := before.find(e.Kind, e.Name)
		a, _ := json.Marshal(was)
		b, _ := json.Marshal(e)
		if was == nil {
			out = append(out, fmt.Sprintf("  %s/%s is missing in it", e.Kind.folder(), e.Name))
		} else if !bytes.Equal(a, b) {
			out = append(out, fmt.Sprintf("  %s/%s was changed", e.Kind.folder(), e.Name))
		}
	}
	for _, e := range before.Items {
		if x.find(e.Kind, e.Name) == nil {
			out = append(out, fmt.Sprintf("  %s/%s is no longer there", e.Kind.folder(), e.Name))
		}
	}
	if len(out) == 0 {
		return "  Only how it is written is different"
	}
	return strings.Join(out, "\n")
}

func count(n int, what string) string {
	if n != 1 {
		if s, ok := strings.CutSuffix(what, "y"); ok {
			what = s + "ie"
		}
		what += "s"
	}
	return fmt.Sprintf("%d %s", n, what)
}
