package shelf

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// Shelf installs, updates and removes. It holds nothing open, and is for one config.
type Shelf struct {
	cfg   config.Config
	store *tasks.Store
	now   func() time.Time
}

// Open returns the shelf for a config. store is asked about schedules.
func Open(cfg config.Config, store *tasks.Store) *Shelf { return &Shelf{cfg, store, time.Now} }

// Question is what the user is asked before anything is changed.
type Question struct {
	Text string
	// More is what there is to read first: a README and the code. Without it there is
	// nothing that Text does not show.
	More func() string
}

// Ask puts one to the user, and reports whether they said yes.
type Ask func(ctx context.Context, q Question) (bool, error)

// Errors of an Ask, and of what depends on one.
var (
	ErrNobodyToAsk = errors.New("there is nobody to ask")
	ErrDeclined    = errors.New("the user was asked and did not agree, so nothing was changed")
)

// Options are for all that changes something.
type Options struct {
	// Name says which item, if the address is that of a repository with several.
	Name string
	// Replace allows writing over what is there.
	Replace bool
	// Yes goes ahead without asking. It is refused for a third-party source on the
	// network: a script would then run whatever its owner puts there next.
	Yes bool
	// WithLibraries has Uninstall remove libraries that nothing else needs.
	WithLibraries bool
	Ask           Ask
}

func (o Options) settle(ctx context.Context, q Question) error {
	if o.Yes {
		return nil
	}
	if o.Ask == nil {
		return ErrNobodyToAsk
	}
	yes, err := o.Ask(ctx, q)
	switch {
	case err != nil:
		return err
	case ctx.Err() != nil:
		return ctx.Err()
	case !yes:
		return ErrDeclined
	}
	return nil
}

// nameRE is [source/][plugins/ or libs/]name[@version].
var nameRE = regexp.MustCompile(`^(?:([a-z0-9][a-z0-9_-]*)/)??(?:(plugins|libs)/)?([A-Za-z0-9_-]+)(?:@([0-9.]+))?$`)

// find works out what is meant by a name or an address.
func (s *Shelf) find(ctx context.Context, f *fetcher, what, name string) (want, error) {
	if config.IsAddress(what) {
		return s.findAt(ctx, f, what, name)
	}
	m := nameRE.FindStringSubmatch(what)
	if m == nil || name != "" {
		return want{}, fmt.Errorf("%q is not the name of a plugin or library, such as discord or official/discord, nor an address. A folder has to begin with ./ or /", strings.TrimSpace(what+" "+name))
	}
	source, folder, item, version := m[1], m[2], m[3], m[4]
	if version != "" && !plugin.ValidVersion(version) {
		return want{}, fmt.Errorf(`%q is not a version, such as "1.2" or "1.2.3"`, version)
	}
	all := s.cfg.AllSources()
	if len(all) == 0 {
		return want{}, errors.New("there is no source to install from. The official one is turned off in the config, and there are no others. To add one: igor -add-source <name> <address>")
	}
	var looked []string
	for _, src := range all {
		if source != "" && src.Name != source {
			continue
		}
		p, err := locate(src.Place, src.Name)
		if err != nil {
			return want{}, err
		}
		x, err := s.fresh(ctx, f, p)
		if err != nil {
			if source == "" {
				// Not on to the next: that could have something else of this name.
				err = fmt.Errorf("%w\nigor cannot tell whether %s has a %s, so it does not look any further. To take it from another source, name that: <source>/%s", err, src.Name, item, item)
			}
			return want{}, err
		}
		looked = append(looked, src.Name)
		kind, err := x.pick(folder, item, src.Name+"/")
		if err != nil {
			return want{}, err
		}
		if kind != "" {
			return want{place: p, kind: kind, name: item, version: version, index: x}, nil
		}
	}
	if len(looked) == 0 {
		var names []string
		for _, src := range all {
			names = append(names, src.Name)
		}
		return want{}, fmt.Errorf("there is no source called %q. The ones there are: %s", source, strings.Join(names, ", "))
	}
	return want{}, fmt.Errorf("there is nothing called %s in %s. To see what there is: igor -sources", item, strings.Join(looked, " or "))
}

// pick finds out whether a name is a plugin or a library. The kind is empty if it is
// neither.
func (x *Index) pick(folder, name, prefix string) (Kind, error) {
	if folder != "" {
		if kind := kindIn(folder); x.find(kind, name) != nil {
			return kind, nil
		}
		return "", nil
	}
	isPlugin, isLibrary := x.find(Plugin, name) != nil, x.find(Library, name) != nil
	switch {
	case isPlugin && isLibrary:
		return "", fmt.Errorf("%s is both a plugin and a library. Say which: %splugins/%s or %slibs/%s", name, prefix, name, prefix, name)
	case isPlugin:
		return Plugin, nil
	case isLibrary:
		return Library, nil
	}
	return "", nil
}

func (s *Shelf) findAt(ctx context.Context, f *fetcher, address, name string) (want, error) {
	a, err := config.ParseAddress("", address)
	if err != nil {
		return want{}, err
	}
	p, err := locate(a, "")
	if err != nil {
		return want{}, err
	}
	if p.Name != "" {
		if name != "" {
			return want{}, fmt.Errorf("%s is the folder of one item, so there is no name to give as well", address)
		}
		if kind := kindIn(p.Folder); !validName(kind, p.Name) {
			return want{}, fmt.Errorf("a %s cannot be called %q", kind, p.Name)
		}
		return want{place: p, kind: kindIn(p.Folder), name: p.Name}, nil
	}
	x, err := f.index(ctx, p)
	if errors.Is(err, errNotThere) {
		return want{}, fmt.Errorf("%s has no %s, so it is not a repository that igor can read. The folder of one item needs none: %s/plugins/<name>", p.Repository, IndexFile, treeOf(p))
	}
	if err != nil {
		return want{}, err
	}
	if name != "" {
		m := nameRE.FindStringSubmatch(name)
		if m == nil || m[1] != "" || m[4] != "" {
			return want{}, fmt.Errorf("%q is not the name of a plugin or library", name)
		}
		kind, err := x.pick(m[2], m[3], "")
		if err != nil {
			return want{}, err
		}
		if kind == "" {
			return want{}, fmt.Errorf("there is nothing called %s in %s", name, p.Repository)
		}
		return want{place: p, kind: kind, name: m[3], index: x}, nil
	}
	// With only one plugin in it there is no doubt, whatever libraries it has as well.
	for _, kind := range []Kind{Plugin, Library} {
		var names []string
		for _, e := range x.Items {
			if e.Kind == kind {
				names = append(names, e.Name)
			}
		}
		if len(names) == 1 {
			return want{place: p, kind: kind, name: names[0], index: x}, nil
		}
		if len(names) > 1 {
			return want{}, fmt.Errorf("%s has %s. Say which, as in: igor -install %s %s\nThere are: %s", p.Repository, count(len(x.Items), "item"), address, names[0], x.names())
		}
	}
	return want{}, fmt.Errorf("the list of %s is empty", p.Repository)
}

func treeOf(p place) string {
	if strings.HasPrefix(p.Repository, "https://github.com/") && !strings.Contains(p.Repository, "/tree/") {
		return p.Repository + "/tree/HEAD"
	}
	return p.Repository
}

func (x *Index) names() string {
	var out []string
	for _, e := range x.Items {
		name := e.Name
		if e.Kind == Library {
			name = "libs/" + name
		}
		out = append(out, name)
	}
	if len(out) > 40 {
		out = append(out[:40], fmt.Sprintf("and %d more", len(out)-40))
	}
	return strings.Join(out, ", ")
}

func (s *Shelf) limited(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeoutCause(ctx, fetchTime, fmt.Errorf("fetching took longer than %s, so it was given up", fetchTime))
}

// why says what stopped the fetching if that was the time limit.
func why(ctx context.Context, err error) error {
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return context.Cause(ctx)
	}
	return err
}

// Install gets something into the workspace and says what came of it. reg has the
// workspace's plugins loaded.
func (s *Shelf) Install(ctx context.Context, reg *plugin.Registry, what string, opts Options) (string, error) {
	return s.install(ctx, reg, what, opts, false)
}

func (s *Shelf) install(ctx context.Context, reg *plugin.Registry, what string, opts Options, forModel bool) (string, error) {
	if opts.Ask == nil && !opts.Yes {
		return "", ErrNobodyToAsk
	}
	fetching, stop := s.limited(ctx)
	defer stop()
	f := s.fetcher()
	w, err := s.find(fetching, f, what, opts.Name)
	if err != nil {
		return "", why(fetching, err)
	}
	w.replace = opts.Replace
	p, err := s.work(fetching, reg, f, w)
	if err != nil {
		return "", why(fetching, err)
	}
	if forModel && p.replaces() && !p.unchanged() {
		return "", fmt.Errorf("installing %s would replace something in the workspace, which only the user can do, with: igor -install %s", p.main().name, what)
	}
	if p.unchanged() && p.recorded() {
		return fmt.Sprintf("%s is installed already, and is the same as at %s.", p.main().title(), p.main().place.short()), nil
	}
	return s.carryOut(ctx, reg, p, opts)
}

// unchanged reports whether the workspace has all of it, and recorded whether igor knows
// that it came from there.
func (p *plan) unchanged() bool {
	return !slices.ContainsFunc(p.items, func(it *planned) bool { return !it.same() })
}

func (p *plan) recorded() bool {
	return !slices.ContainsFunc(p.items, func(it *planned) bool { return it.record == nil || it.edited || !it.record.from(it.place) })
}

func (s *Shelf) carryOut(ctx context.Context, reg *plugin.Registry, p *plan, opts Options) (string, error) {
	if opts.Yes {
		for _, it := range p.items {
			if it.place.remoteThirdParty() {
				return "", fmt.Errorf("-yes is not accepted for %s, which is a third-party source: its owner can change what is there at any time, and nobody would have looked at it. Clone the repository, look at it, and install from the folder", it.place.short())
			}
			if it.edited && !opts.Replace {
				return "", fmt.Errorf("%s has been changed here since it was installed. With -yes, add -replace if those changes may be lost", it.name)
			}
		}
	}
	text := s.summary(p, reg)
	if err := opts.settle(ctx, Question{text, p.reading}); err != nil {
		return "", err
	}
	if err := s.write(reg.Sandbox(), p); err != nil {
		return "", fmt.Errorf("nothing was installed: %w", err)
	}
	done := "Installed"
	if p.update {
		done = "Updated to"
	}
	var names []string
	for _, it := range p.items {
		names = append(names, "the "+string(it.kind)+" "+it.title())
	}
	said := done + " " + strings.Join(names, " and ") + "."
	if opts.Yes {
		said = text + "\n\n" + said
	}
	for _, it := range p.items {
		for _, w := range it.warnings {
			said += "\nWarning about " + it.name + ": " + tasks.OneLine(w, 600)
		}
	}
	return said + s.todo(p, reg), nil
}

// write puts all of the files in place and records them, or puts everything back. Only
// igor being killed in the middle can leave a part, and then the libraries are there
// and what needs them is not.
func (s *Shelf) write(sb *sandbox.Sandbox, p *plan) error {
	release, err := s.lock()
	if err != nil {
		return err
	}
	defer release()
	rec, err := s.records()
	if err != nil {
		return err
	}
	// The question may have been open for a while.
	for _, it := range p.items {
		for path := range it.texts() {
			now, err := sb.ReadFile(path)
			was, had := it.before[path]
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			if (err == nil) != had || now != was {
				return fmt.Errorf("%s was changed while you were asked. Try again", path)
			}
		}
	}

	undo := undoing{sb: sb}
	for _, it := range p.items {
		texts := it.texts()
		for _, path := range slices.Sorted(maps.Keys(texts)) {
			if err := undo.write(path, texts[path]); err != nil {
				return undo.all(err)
			}
		}
		files := map[string]string{}
		for path, text := range texts {
			files[path] = sum(text)
		}
		rec.put(Record{
			Kind: it.kind, Name: it.name, Version: it.about.Version, Source: it.place.source, Repository: it.place.Repository,
			Indexed: it.place.indexed, From: strings.TrimSuffix(it.place.Base+"/"+it.place.path(it.kind, it.name, ""), "/"), Files: files, Installed: s.now().UTC().Truncate(time.Second),
		})
	}
	if err := save(s.recordPath(), rec); err != nil {
		return undo.all(err)
	}
	return nil
}

// undoing remembers what was in the files that it changes.
type undoing struct {
	sb    *sandbox.Sandbox
	steps []func() error
}

func (u *undoing) remember(path string) error {
	text, err := u.sb.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		u.steps = append(u.steps, func() error {
			if err := u.sb.RemoveFile(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			return nil
		})
	case err != nil:
		return err
	default:
		u.steps = append(u.steps, func() error { return u.sb.WriteFile(path, text) })
	}
	return nil
}

func (u *undoing) write(path, text string) error {
	if err := u.remember(path); err != nil {
		return err
	}
	return u.sb.WriteFile(path, text)
}

func (u *undoing) remove(path string) error {
	if err := u.remember(path); err != nil {
		return err
	}
	if err := u.sb.RemoveFile(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (u *undoing) all(cause error) error {
	for i := len(u.steps) - 1; i >= 0; i-- {
		if err := u.steps[i](); err != nil {
			cause = fmt.Errorf("%w. Putting back what was there failed as well: %w", cause, err)
		}
	}
	return cause
}

// -----------------------------------------------------------------------------
// Updating
// -----------------------------------------------------------------------------

// placeOf is where something that was installed came from.
func (s *Shelf) placeOf(rec *Record) (place, error) {
	if rec.Source != "" {
		for _, src := range s.cfg.AllSources() {
			if src.Name == rec.Source {
				return locate(src.Place, src.Name)
			}
		}
		return place{}, fmt.Errorf("the source %s, which %s came from, is not in the config any more", rec.Source, rec.Name)
	}
	a, err := config.ParseAddress("", rec.Repository)
	if err != nil {
		return place{}, err
	}
	if rec.Indexed {
		return place{Address: a, indexed: true}, nil
	}
	p := place{Address: a}
	if a.Local {
		if p, err = locate(a, ""); err != nil && !strings.Contains(err.Error(), "neither a repository") {
			return p, err
		}
	}
	p.Folder, p.Name, p.indexed = rec.Kind.folder(), rec.Name, false
	return p, nil
}

// newer compares what is installed with what its source has now, in words. It is empty
// if there is nothing to do.
func (rec *Record) newer(version string, files map[string]string) string {
	order, ok := plugin.CompareVersions(version, rec.Version)
	same := true
	for file, text := range files {
		if file != readmeFile && rec.Files[target(rec.Kind, rec.Name, file)] != text {
			same = false
		}
	}
	switch {
	case ok && order > 0, !ok && version != rec.Version:
		return versionText(rec.Version) + " -> " + versionText(version)
	case ok && order < 0:
		return ""
	case !same:
		return versionText(rec.Version) + ", changed at its source without a new version"
	}
	return ""
}

// Updates lists what has a newer version at its source. It changes nothing.
func (s *Shelf) Updates(ctx context.Context, sb *sandbox.Sandbox) (string, error) {
	r, err := s.records()
	if err != nil {
		return "", err
	}
	if len(r.Items) == 0 {
		return "igor has not installed any plugin or library.\n", nil
	}
	ctx, stop := s.limited(ctx)
	defer stop()
	type answer struct {
		x   *Index
		err error
	}
	asked := map[string]answer{}
	var newer, failed []string
	for i := range r.Items {
		rec := &r.Items[i]
		p, err := s.placeOf(rec)
		var version string
		var files map[string]string
		f := s.fetcher()
		if err == nil && p.indexed {
			a, ok := asked[p.Base]
			if !ok {
				if a.x, a.err = f.index(ctx, p); a.err == nil {
					s.keep(p, a.x)
				}
				asked[p.Base] = a
			}
			if err = a.err; err == nil {
				if e := a.x.find(rec.Kind, rec.Name); e != nil {
					version, files = e.Version, e.Files
				} else {
					err = fmt.Errorf("%s does not have it any more", p.short())
				}
			}
		} else if err == nil {
			version, files, err = s.unlisted(ctx, f, p, rec, sb)
		}
		if err != nil {
			failed = append(failed, fmt.Sprintf("%s: %s", rec.Name, trimmed(why(ctx, err))))
			continue
		}
		if text := rec.newer(version, files); text != "" {
			edited, _ := rec.changedFiles(sb)
			if len(edited) > 0 {
				text += " (EDITED here since it was installed)"
			}
			newer = append(newer, fmt.Sprintf("%s: %s, from %s", rec.Name, text, p.short()))
		}
	}
	var b strings.Builder
	if len(newer) > 0 {
		b.WriteString("There is something newer for:\n  " + strings.Join(newer, "\n  ") + "\n\nTo see what is different, and decide: igor -update <name>\n")
	} else if len(failed) < len(r.Items) {
		b.WriteString("Everything that could be looked up is up to date.\n")
	}
	if len(failed) > 0 {
		b.WriteString("Could not be looked up:\n  " + strings.Join(failed, "\n  ") + "\n")
	}
	return b.String(), nil
}

// unlisted looks up something that was installed from its folder, where there is no list
// to ask.
func (s *Shelf) unlisted(ctx context.Context, f *fetcher, p place, rec *Record, sb *sandbox.Sandbox) (string, map[string]string, error) {
	it, err := f.item(ctx, p, nil, rec.Kind, rec.Name)
	if err != nil {
		return "", nil, err
	}
	// It is loaded with the libraries that there are, to read its version.
	texts := it.texts()
	files := maps.Clone(texts)
	v, err := plugin.ReadFrom(target(rec.Kind, rec.Name, rec.Name+".bas"), func(path string) (string, error) {
		if text, ok := texts[path]; ok {
			return text, nil
		}
		return sb.ReadFile(path)
	})
	if err != nil {
		return "", nil, err
	}
	for _, script := range v.Scripts {
		files[script.Path] = script.Text
	}
	reg, err := tryOut(files, s.cfg.Limits.MaxFileBytes)
	if err != nil {
		return "", nil, err
	}
	about, _, err := facts(reg, rec.Kind, rec.Name, it.files)
	if err != nil {
		// Most likely it needs a newer library, which is for the update to see to.
		about.Version = rec.Version
	}
	return about.Version, about.Files, nil
}

// chosen finds what was installed by the name that the user gave.
func (r *records) chosen(what string) (*Record, error) {
	m := nameRE.FindStringSubmatch(what)
	if m == nil || m[1] != "" || m[4] != "" {
		return nil, fmt.Errorf("%q is not the name of a plugin or library", what)
	}
	var found []*Record
	for _, kind := range []Kind{Plugin, Library} {
		if rec := r.find(kind, m[3]); rec != nil && (m[2] == "" || kindIn(m[2]) == kind) {
			found = append(found, rec)
		}
	}
	switch len(found) {
	case 0:
		return nil, fmt.Errorf("igor has not installed anything called %s. To see what it has: igor -installed", what)
	case 1:
		return found[0], nil
	}
	return nil, fmt.Errorf("%s is both a plugin and a library. Say which: plugins/%s or libs/%s", what, what, what)
}

// Update brings one item up to date, after showing what is different.
func (s *Shelf) Update(ctx context.Context, reg *plugin.Registry, what string, opts Options) (string, error) {
	if opts.Ask == nil && !opts.Yes {
		return "", ErrNobodyToAsk
	}
	r, err := s.records()
	if err != nil {
		return "", err
	}
	rec, err := r.chosen(what)
	if err != nil {
		return "", err
	}
	p, err := s.placeOf(rec)
	if err != nil {
		return "", err
	}
	fetching, stop := s.limited(ctx)
	defer stop()
	plan, err := s.work(fetching, reg, s.fetcher(), want{place: p, kind: rec.Kind, name: rec.Name, replace: opts.Replace, update: true})
	if err != nil {
		return "", why(fetching, err)
	}
	if plan.unchanged() && !plan.main().edited {
		return fmt.Sprintf("%s is up to date.", plan.main().title()), nil
	}
	if order, ok := plugin.CompareVersions(plan.main().about.Version, rec.Version); ok && order < 0 {
		return "", fmt.Errorf("%s has version %s of %s, which is older than the %s that you have. To go back to it, use igor -install with -replace", p.short(), plan.main().about.Version, rec.Name, rec.Version)
	}
	if rec.newer(plan.main().about.Version, plan.main().about.Files) == "" && plan.main().there() {
		return fmt.Sprintf("There is nothing newer for %s at %s, but it has been changed here since it was installed. To put the original back, use igor -install with -replace.", plan.main().title(), p.short()), nil
	}
	return s.carryOut(ctx, reg, plan, opts)
}

// -----------------------------------------------------------------------------
// Removing
// -----------------------------------------------------------------------------

// usersOf names what needs a library, apart from those in gone.
func usersOf(reg *plugin.Registry, library string, gone map[string]bool) []string {
	var out []string
	for _, lib := range reg.LibraryReport() {
		if lib.Name != library {
			continue
		}
		for _, use := range lib.UsedBy {
			if !gone[use.By] {
				out = append(out, use.By)
			}
		}
	}
	return out
}

// Uninstall removes an item that igor installed.
func (s *Shelf) Uninstall(ctx context.Context, reg *plugin.Registry, what string, opts Options) (string, error) {
	if opts.Ask == nil && !opts.Yes {
		return "", ErrNobodyToAsk
	}
	sb := reg.Sandbox()
	r, err := s.records()
	if err != nil {
		return "", err
	}
	main, err := r.chosen(what)
	if err != nil {
		return "", fmt.Errorf("%w. Anything else in the workspace is yours to delete", err)
	}
	by := func(rec *Record) string { // as LibraryReport has it
		if rec.Kind == Library {
			return "the library " + rec.Name
		}
		return rec.Name
	}
	gone := map[string]bool{by(main): true, plugin.FileOf(main.Name): main.Kind == Plugin}
	if main.Kind == Library {
		if users := usersOf(reg, main.Name, gone); len(users) > 0 {
			return "", fmt.Errorf("the library %s cannot be removed, because it is needed by: %s", main.Name, tasks.OneLine(strings.Join(users, ", "), 1000))
		}
	}

	// Libraries that only this needed, and then those that only they needed.
	all := []*Record{main}
	for i := 0; i < len(all); i++ {
		v, err := plugin.ReadFrom(target(all[i].Kind, all[i].Name, all[i].Name+".bas"), sb.ReadFile)
		if err != nil {
			continue
		}
		for _, name := range plugin.Imports(v.Scripts[0].Text) {
			lib := r.find(Library, name)
			if lib != nil && !slices.Contains(all, lib) && len(usersOf(reg, name, gone)) == 0 {
				all = append(all, lib)
				gone[by(lib)] = true
			}
		}
	}
	var left []string
	if !opts.WithLibraries {
		for _, lib := range all[1:] {
			left = append(left, lib.Name)
		}
		all = all[:1]
	}

	var b strings.Builder
	line(&b, "Remove from the workspace:")
	edited := false
	for _, rec := range all {
		line(&b, "\n%s %s, a %s from %s", rec.Name, versionText(rec.Version), rec.Kind, rec.where())
		changed, _ := rec.changedFiles(sb)
		for _, path := range slices.Sorted(maps.Keys(rec.Files)) {
			text := "  Deletes: " + path
			if slices.Contains(changed, path) {
				text += ", which has been CHANGED since it was installed. Those changes would be lost"
				edited = true
			}
			line(&b, "%s", text)
		}
	}
	if uses := s.usesOf(main); main.Kind == Plugin && len(uses) > 0 {
		line(&b, "\nWARNING: this plugin is still in use, and that will fail without it:")
		for _, use := range uses {
			line(&b, "  - %s", use)
		}
	}
	if len(left) > 0 {
		line(&b, "\nNothing else needs %s, which stays. To remove that too, add -with-libraries.", strings.Join(left, ", "))
	}
	if opts.Yes && edited && !opts.Replace {
		return "", fmt.Errorf("%s has been changed here since it was installed. With -yes, add -replace if those changes may be lost", main.Name)
	}
	before := map[string]string{}
	for _, rec := range all {
		for path := range rec.Files {
			if text, err := sb.ReadFile(path); err == nil {
				before[path] = text
			}
		}
	}
	if err := opts.settle(ctx, Question{Text: strings.TrimRight(b.String(), "\n")}); err != nil {
		return "", err
	}

	release, err := s.lock()
	if err != nil {
		return "", err
	}
	defer release()
	if r, err = s.records(); err != nil {
		return "", err
	}
	undo := undoing{sb: sb}
	var names []string
	for _, rec := range all {
		for _, path := range slices.Sorted(maps.Keys(rec.Files)) {
			if now, err := sb.ReadFile(path); err == nil && now != before[path] {
				return "", undo.all(fmt.Errorf("%s was changed while you were asked, so nothing was removed. Try again", path))
			}
			if err := undo.remove(path); err != nil {
				return "", fmt.Errorf("nothing was removed: %w", undo.all(err))
			}
		}
		names = append(names, "the "+string(rec.Kind)+" "+rec.Name)
	}
	for _, rec := range slices.Clone(all) {
		r.without(rec.Kind, rec.Name)
	}
	if err := save(s.recordPath(), r); err != nil {
		return "", fmt.Errorf("nothing was removed: %w", undo.all(err))
	}
	if main.Kind == Plugin {
		_ = s.store.StopWaiting(main.Name) // for approval, which would stay in the inbox
	}
	return "Removed " + strings.Join(names, " and ") + ".", nil
}

// usesOf lists what runs a plugin, or sends its results through it.
func (s *Shelf) usesOf(rec *Record) []string {
	var out []string
	check := func(what, id, title string, w tasks.Work) {
		name := what + " " + id + " (" + tasks.OneLine(title, 60) + ")"
		if w.Kind == tasks.KindPlugin && w.Plugin == rec.Name {
			out = append(out, name+" runs it")
		}
		if s.cfg.Destinations.PluginOf(s.cfg.Tasks.NotifyThrough(w.Notify)) == rec.Name {
			out = append(out, name+" sends its results through it")
		}
	}
	for _, sch := range s.store.Schedules() {
		if sch.Thread == "" { // for the others the config counts
			check("the schedule", sch.ID, sch.Name(), sch.Work)
		}
	}
	for _, t := range s.store.Tasks() {
		if t.Waiting() {
			check("the task", t.ID, t.Name(), t.Work)
		}
	}
	for _, th := range s.cfg.Threads {
		if th.Plugin == rec.Name || slices.ContainsFunc(th.Rules, func(r config.EventRule) bool { return r.Plugin == rec.Name }) {
			out = append(out, "the thread "+th.Name+" in the config runs it")
		}
		if slices.ContainsFunc(th.Rules, func(r config.EventRule) bool { return r.Ask != nil && r.Ask.Reply == rec.Name }) {
			out = append(out, "the thread "+th.Name+" in the config sends its answers through it")
		}
		if slices.ContainsFunc(th.Rules, func(r config.EventRule) bool { return r.To != "" && s.cfg.Destinations.PluginOf(r.To) == rec.Name }) {
			out = append(out, "the thread "+th.Name+" in the config sends its events through it")
		}
	}
	for _, d := range s.cfg.Destinations {
		if d.Plugin == rec.Name {
			out = append(out, "the destination "+d.Name+" in the config names it")
		}
	}
	if s.cfg.Tasks.Notify == rec.Name {
		out = append(out, "tasks.notify in the config names it")
	}
	return out
}

// -----------------------------------------------------------------------------
// What the sources have
// -----------------------------------------------------------------------------

// keptFor is how long a list is used before it is fetched again for a search. An install
// always fetches it.
const keptFor = time.Hour

// kept is a list as it was when it was fetched. The base is there because the address of
// a source can be changed in the config.
type kept struct {
	Base    string    `json:"base"`
	Fetched time.Time `json:"fetched"`
	Index   *Index    `json:"index"`
}

func (s *Shelf) keptPath(source string) string {
	return filepath.Join(s.cfg.SourceDir(), "list-"+source+".json")
}

// keep saves the list of a source. Without it a search only takes longer.
func (s *Shelf) keep(p place, x *Index) {
	if p.source != "" {
		_ = save(s.keptPath(p.source), kept{p.Base, s.now().UTC(), x})
	}
}

// fresh fetches the list of a source. One that has none has nothing in it, which is how a
// repository starts.
func (s *Shelf) fresh(ctx context.Context, f *fetcher, p place) (*Index, error) {
	x, err := f.index(ctx, p)
	if errors.Is(err, errNotThere) {
		x, err = &Index{Format: IndexFormat, Items: []Entry{}}, nil
	}
	if err != nil {
		return nil, err
	}
	s.keep(p, x)
	return x, nil
}
