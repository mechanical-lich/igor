package plugin

import (
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"github.com/mechanical-lich/igor/internal/config"
)

// What package shelf needs to know about plugins and libraries that others share.
// Nothing here runs any code of theirs.

// Paths in the workspace.
func FileOf(plugin string) string       { return ownPath(plugin) }
func LibraryFile(library string) string { return libPath(library) }
func ManifestFile(library string) string {
	return manifestPath(library)
}

// ValidName reports whether a plugin can have this name, and ValidLibraryName the
// same for a library with a manifest.
func ValidName(name string) bool        { return nameRE.MatchString(name) }
func ValidLibraryName(name string) bool { return libraryRE.MatchString(name) }

// ValidVersion reports whether a text is a version, such as "1.2" or "1.2.3".
func ValidVersion(text string) bool { _, ok := parseVersion(text); return ok }

// Meets reports whether a version is good enough for what a "requires" asks for.
func Meets(have, want string) bool { return meets(have, want) }

// InWords puts such a requirement into words.
func InWords(want string) string { return inWords(want) }

// CompareVersions is negative if a is lower than b and positive if it is higher. ok is
// false unless both are versions.
func CompareVersions(a, b string) (order int, ok bool) {
	v, one := parseVersion(a)
	w, other := parseVersion(b)
	return slices.Compare(v[:], w[:]), one && other
}

// Imports lists the libraries that a script imports itself.
func Imports(src string) []string { return scan(src).imports }

// RequiresIn is what a plugin says that it requires, as far as that is written out in
// its manifest(). It is nil if that cannot be told by reading.
func RequiresIn(src string) map[string]string { return scan(src).requires }

// LooseFunctions lists the functions of a library that do not begin with its name.
func LooseFunctions(library, src string) []string {
	var out []string
	for _, f := range scan(src).functions {
		if !strings.HasPrefix(f.name, library+"_") {
			out = append(out, f.name)
		}
	}
	return out
}

// NamedIn lists the secrets and commands that a script, or one it imports, names.
func NamedIn(v Version) (secrets, commands []string) {
	if len(v.Scripts) == 0 {
		return nil, nil
	}
	src, libs := v.Scripts[0].Text, v.libraries()
	return secretsNamed(src, libs), commandsNamed(src, libs)
}

// ReadFrom is the version of the plugin in a file, with all it imports, as read finds
// them. That need not be the workspace.
func ReadFrom(file string, read func(path string) (string, error)) (Version, error) {
	src, err := readWith(read, file)
	return src.Version, err
}

// CheckPlugin returns what keeps the plugin in a file from loading because of its
// libraries, if the files are as read finds them. None of it is run.
func (r *Registry) CheckPlugin(file string, read func(path string) (string, error)) error {
	src, err := readWith(read, file)
	if err != nil {
		return err
	}
	b := openBundle(src.Scripts[0].Text, src.libs, r.taken)
	requires := b.own.requires
	for _, t := range r.user {
		// What manifest() returned is better, as long as it is the same code.
		if t.File == file && t.version.Scripts[0].Text == src.Scripts[0].Text {
			requires = t.Requires
		}
	}
	return r.blankError(b.checkAll(requires))
}

// CheckLibrary is CheckPlugin for a library with a manifest.
func (r *Registry) CheckLibrary(name string, read func(path string) (string, error)) error {
	if _, err := read(manifestPath(name)); errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("it has no manifest, %s", manifestPath(name))
	}
	src := `import "` + name + `"`
	_, libs := gather(src, read)
	b := openBundle(src, libs, r.taken)
	if lib := b.libs[name]; lib == nil || lib.err != nil {
		return fmt.Errorf("there is no %s", libPath(name))
	}
	if err := b.libs[name].problem; err != nil {
		return r.blankError(err)
	}
	if err := b.checkAll(nil); err != nil {
		return errors.New(strings.ReplaceAll(r.blankError(err).Error(), "the library "+name+", which it imports, needs", "it needs"))
	}
	return nil
}

// ManifestIn reads the manifest of a library and compares it with its code.
func (r *Registry) ManifestIn(name string, read func(path string) (string, error)) (*Manifest, error) {
	code, err := read(libPath(name))
	if err != nil {
		return nil, err
	}
	text, err := read(manifestPath(name))
	if err != nil {
		return nil, err
	}
	m, _, err := readManifest(name, text, scan(code), r.taken)
	return m, err
}

// Taken reports whether a tool name belongs to igor.
func (r *Registry) Taken(name string) bool {
	return r.builtin[name] != nil || r.reserved[name] || slices.Contains(config.HostTools(), name) || slices.Contains(config.BuiltinTools(), name)
}

// SecretHints says what is known of the secrets that a plugin names, from what the
// libraries it passes them to say that they need.
func SecretHints(v Version) map[string]NeededSecret {
	hints := map[string]NeededSecret{}
	if len(v.Scripts) == 0 {
		return hints
	}
	b := openBundle(v.Scripts[0].Text, v.libraries(), nil)
	scripts := []scanned{b.own}
	for _, name := range b.order {
		scripts = append(scripts, b.libs[name].scanned)
	}
	for _, script := range scripts {
		for _, c := range script.calls {
			for _, name := range b.order {
				about := b.libs[name].about
				f, ok := about.function(c.name)
				if !ok {
					continue
				}
				for n, p := range f.Params {
					secret := c.literal(n)
					if !p.Secret || secret == "" {
						continue
					}
					needs := about.Needs.Secrets
					i := slices.IndexFunc(needs, func(s NeededSecret) bool { return strings.EqualFold(s.Role, p.Name) })
					if i < 0 && len(needs) == 1 {
						i = 0
					}
					if _, known := hints[secret]; i >= 0 && !known {
						hint := needs[i]
						// igor finds the library for a secret by its name in the description.
						hint.Description = strings.TrimRight(oneLine(hint.Description), ".") + ", for " + name
						hints[secret] = hint
					}
				}
			}
		}
	}
	return hints
}

// ReadRequires checks a "requires" as it stands in the manifest of a library.
func ReadRequires(raw any) (map[string]string, error) { return readRequires(raw) }
