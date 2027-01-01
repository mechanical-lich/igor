package plugin

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strings"
)

// Library is a library that has a manifest.
type Library struct {
	Name string
	// Manifest is nil if there is a Problem with it.
	Manifest *Manifest
	// Problem says why the library cannot be used, or is "".
	Problem string
	// Warnings are likely mistakes. The library works.
	Warnings []string

	hash [32]byte
}

// ofIgor collects the names of the functions that igor gives to scripts.
type ofIgor map[string]bool

func (o ofIgor) RegisterFunc(name string, _ func(args ...any) (any, error)) { o[name] = true }

func (r *Registry) ownFunctions() map[string]bool {
	names := ofIgor{}
	none := func() context.Context { return context.Background() }
	r.sb.Register(names, none)
	r.registerNotify(names)
	r.registerEvents(names)
	r.registerSockets(names)
	registerDataLib(names, none)
	return names
}

// reloadLibraries reads the libraries that have a manifest, without running any. One
// that is as it was, with all it imports, is not looked at again.
//
// A library is not loaded until a plugin imports it. This is so that whoever writes
// one hears of a mistake at once, and for the model to know which there are.
func (r *Registry) reloadLibraries() {
	before := r.libraries
	r.libraries, r.freshLibraries = map[string]*Library{}, map[string]bool{}
	scripts, manifests := r.libraryFiles()
	for _, name := range manifests {
		if !slices.Contains(scripts, name) {
			continue // a file of another kind, or the script is still to be written
		}
		src := `import "` + name + `"`
		hash, libs := gather(src, r.sb.ReadFile)
		if known, ok := before[name]; ok && known.hash == hash {
			r.libraries[name] = known
			continue
		}
		b := openBundle(src, libs, r.taken)
		lib := &Library{Name: name, hash: hash, Manifest: b.libs[name].about}
		err := b.libs[name].problem
		if err == nil {
			err = b.checkAll(nil)
		}
		if err != nil {
			lib.Problem, lib.Manifest = strings.ReplaceAll(r.blankError(err).Error(), "the library "+name+", which it imports, needs", "it needs"), nil
		} else {
			lib.Manifest.Description = r.sb.Secrets().Blank(lib.Manifest.Description)
			lib.Warnings = append(slices.Clone(b.libs[name].warnings), b.unlisted(name, lib.Manifest.Requires)...)
			for i, w := range lib.Warnings {
				lib.Warnings[i] = r.sb.Secrets().Blank(w)
			}
		}
		r.libraries[name], r.freshLibraries[name] = lib, true
	}
}

// libraryFiles lists the names of what is in the folder for libraries.
func (r *Registry) libraryFiles() (scripts, manifests []string) {
	files, _ := r.sb.List(LibDir) // it need not exist
	for _, file := range files {
		if name, ok := strings.CutSuffix(file, ".bas"); ok && nameRE.MatchString(name) {
			scripts = append(scripts, name)
		} else if name, ok := strings.CutSuffix(file, ".json"); ok && nameRE.MatchString(name) {
			manifests = append(manifests, name)
		}
	}
	return scripts, manifests
}

// Libraries returns the libraries with a manifest that can be used, sorted by name,
// as they were at the latest Reload.
func (r *Registry) Libraries() []*Library {
	var out []*Library
	for _, name := range slices.Sorted(maps.Keys(r.libraries)) {
		if lib := r.libraries[name]; lib.Manifest != nil {
			out = append(out, lib)
		}
	}
	return out
}

// Library returns the library with a name, if it has a manifest.
func (r *Registry) Library(name string) (*Library, bool) {
	lib, ok := r.libraries[name]
	return lib, ok
}

// LibraryProblems says which libraries with a manifest cannot be used, and why.
func (r *Registry) LibraryProblems() map[string]string {
	out := map[string]string{}
	for name, lib := range r.libraries {
		if lib.Problem != "" {
			out[name] = lib.Problem
		}
	}
	return out
}

// NewLibraryWarnings returns the warnings for the libraries that are new or changed
// since the Reload before.
func (r *Registry) NewLibraryWarnings() map[string][]string {
	out := map[string][]string{}
	for name := range r.freshLibraries {
		if w := r.libraries[name].Warnings; len(w) > 0 {
			out[name] = w
		}
	}
	return out
}

// checkAll is every check of the libraries that can be made by reading.
func (b *bundle) checkAll(requires map[string]string) error {
	if err := b.check(requires); err != nil {
		return err
	}
	if err := b.unmet(b.needs(requires)); err != nil {
		return err
	}
	if _, err := b.clashes(); err != nil {
		return err
	}
	return b.passed()
}

// CheckLibraries returns why a version of a plugin does not load, if that is because
// of the libraries it imports. None of it is run.
func (r *Registry) CheckLibraries(v Version) error {
	if len(v.Scripts) == 0 {
		return nil
	}
	b := openBundle(v.Scripts[0].Text, v.libraries(), r.taken)
	requires := b.own.requires
	for _, want := range requires {
		if _, ok := parseVersion(want); !ok && !anyVersion(want) {
			requires = nil // manifest() is where that is told
			break
		}
	}
	return r.blankError(b.checkAll(requires))
}

// nameRivals adds to the error of a plugin whose need is not met which others need
// the same library in a version that rules this one out. unmet has these errors by
// file.
func (r *Registry) nameRivals(unmet map[string]*needError) {
	for file, e := range unmet {
		all := map[string][]need{}
		for other, t := range r.user {
			all[other] = t.needs
		}
		for other, o := range unmet {
			all[other] = o.all
		}
		delete(all, file)
		var rivals []string
		for _, other := range slices.Sorted(maps.Keys(all)) {
			for _, n := range all[other] {
				if n.lib == e.lib && atOdds(n.want, e.want) {
					rivals = append(rivals, Dir+"/"+other+" needs it "+inWords(n.want))
					break
				}
			}
		}
		if len(rivals) > 0 {
			r.errs[file] += ". A workspace has one version of each library, and none suits everybody here: " + strings.Join(rivals[:min(3, len(rivals))], "; ")
		}
	}
}

// -----------------------------------------------------------------------------
// For the user
// -----------------------------------------------------------------------------

// LibraryStatus is what there is to tell the user about one library.
type LibraryStatus struct {
	Name     string
	Manifest *Manifest // nil if it has none, or if that is wrong
	// Described is set if it has a manifest, right or wrong.
	Described bool
	Problem   string
	Warnings  []string
	UsedBy    []LibraryUse
}

// LibraryUse is a plugin, or another library, that uses a library.
type LibraryUse struct {
	By       string // a plugin's name, or "the library x"
	Imports  bool
	Requires bool
	Version  string // the one it requires, or "" for any
	Problem  string // why it does not load
}

// LibraryReport lists all libraries, sorted by name: those with a manifest, those
// without, and those that something needs and are not there.
func (r *Registry) LibraryReport() []LibraryStatus {
	all := map[string]*LibraryStatus{}
	get := func(name string) *LibraryStatus {
		if all[name] == nil {
			all[name] = &LibraryStatus{Name: name, Problem: "it is not in the workspace"}
		}
		return all[name]
	}
	scripts, manifests := r.libraryFiles()
	for _, name := range scripts {
		get(name).Problem = ""
	}
	for _, name := range manifests {
		s := get(name)
		s.Described = true
		if lib, ok := r.libraries[name]; ok {
			s.Manifest, s.Problem, s.Warnings = lib.Manifest, lib.Problem, lib.Warnings
		} else {
			s.Problem = "there is a " + manifestPath(name) + ", but no " + libPath(name)
		}
	}

	use := func(by, problem string, imports []string, requires map[string]string) {
		names := slices.Concat(imports, slices.Collect(maps.Keys(requires)))
		slices.Sort(names)
		for _, name := range slices.Compact(names) {
			want, listed := requires[name]
			s := get(name)
			s.UsedBy = append(s.UsedBy, LibraryUse{by, slices.Contains(imports, name), listed, want, problem})
		}
	}
	files, _ := r.sb.List(Dir)
	for _, file := range files {
		if !strings.HasSuffix(file, ".bas") {
			continue
		}
		text, err := r.sb.ReadFile(Dir + "/" + file)
		if err != nil {
			continue
		}
		code := scan(text)
		if t := r.user[file]; t != nil {
			use(t.Name, "", code.imports, t.Requires)
		} else {
			use(Dir+"/"+file, r.errs[file], code.imports, code.requires)
		}
	}
	for _, name := range scripts {
		text, _ := r.sb.ReadFile(libPath(name))
		var requires map[string]string
		if lib := r.libraries[name]; lib != nil && lib.Manifest != nil {
			requires = lib.Manifest.Requires
		}
		use("the library "+name, "", scan(text).imports, requires)
	}

	out := make([]LibraryStatus, 0, len(all))
	for _, s := range all {
		out = append(out, *s)
	}
	slices.SortFunc(out, func(a, b LibraryStatus) int { return cmp.Compare(a.Name, b.Name) })
	return out
}
