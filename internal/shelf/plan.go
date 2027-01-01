package shelf

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/review"
	"github.com/mechanical-lich/igor/internal/tasks"
)

// planned is one item that is to be written into the workspace.
type planned struct {
	*fetched
	about    Entry // as its code has it, not the list
	warnings []string
	version  plugin.Version // for a plugin: the code with its libraries, as it will be
	leaks    []string       // places where a secret could be read
	main     bool           // it was asked for, and is not only required
	before   map[string]string
	record   *Record
	edited   bool // it was installed, and has been changed since
}

func (p *planned) there() bool { return len(p.before) > 0 }

// same reports whether the workspace has exactly this.
func (p *planned) same() bool { return maps.Equal(p.before, p.texts()) }

func (p *planned) title() string { return p.name + " " + versionText(p.about.Version) }

// plan is everything that one command would do, worked out before anything is asked
// or written.
type plan struct {
	items []*planned // the libraries first
	uses  []string   // libraries of the workspace that are good enough, in words
	// affected are plugins that stay but run other code than before, because of a library.
	affected []string
	update   bool
}

func (p *plan) main() *planned { return p.items[len(p.items)-1] }

func (p *plan) replaces() bool { return slices.ContainsFunc(p.items, (*planned).there) }

// want is what somebody asked for.
type want struct {
	place   place
	kind    Kind
	name    string
	version string // exactly this one, or ""
	replace bool   // -replace
	update  bool
	index   *Index // if it has been read already
}

func libraryRequires(manifest string) (map[string]string, error) {
	var m struct {
		Requires any `json:"requires"`
	}
	if err := json.Unmarshal([]byte(manifest), &m); err != nil {
		return nil, fmt.Errorf("it is not a library's manifest: %w", err)
	}
	return plugin.ReadRequires(m.Requires)
}

// work makes the plan. It only reads, and what it runs of the new code it runs in
// tryOut.
func (s *Shelf) work(ctx context.Context, reg *plugin.Registry, f *fetcher, w want) (*plan, error) {
	sb := reg.Sandbox()
	index := w.index
	if index == nil && w.place.indexed {
		var err error
		if index, err = f.index(ctx, w.place); errors.Is(err, errNotThere) {
			return nil, fmt.Errorf("%s has no %s, so igor cannot tell what is in it. The folder of a plugin in it can be given instead", w.place.short(), IndexFile)
		} else if err != nil {
			return nil, err
		}
	}
	main, err := f.item(ctx, w.place, index, w.kind, w.name)
	if err != nil {
		return nil, err
	}

	// The libraries it needs come from the same repository, unless the workspace has one
	// that will do. They are not looked for elsewhere: somebody else's library of the
	// same name need not be the same library.
	got := map[string]*fetched{}
	if main.kind == Library {
		got[main.name] = main
	}
	order := []*fetched{}
	p := &plan{update: w.update}
	var follow func(it *fetched) error
	follow = func(it *fetched) error {
		requires, err := it.requires()
		if err != nil {
			return err
		}
		for _, name := range slices.Sorted(maps.Keys(requires)) {
			needed := requires[name]
			if got[name] != nil {
				continue // whether its version will do is looked at below, for all together
			}
			have, why := "", ""
			if lib, ok := reg.Library(name); ok && lib.Manifest != nil {
				have = lib.Manifest.Version
			}
			_, missing := sb.ReadFile(plugin.LibraryFile(name))
			if missing == nil && plugin.Meets(have, needed) {
				line := name + " " + versionText(have)
				if !slices.Contains(p.uses, line) {
					p.uses = append(p.uses, line)
				}
				continue
			}
			switch {
			case missing == nil && have == "":
				why = ", and the one in the workspace has no version"
			case missing == nil:
				why = ", and the workspace has " + have
			}
			lack := fmt.Sprintf("%s needs the library %s", it.name, name)
			if needed != "" && needed != "*" {
				lack += " " + plugin.InWords(needed)
			}
			if !plugin.ValidLibraryName(name) {
				return errors.New(lack + ", which is not in the workspace and cannot be in a repository, because of its name")
			}
			if w.place.lone {
				return errors.New(lack + why + ". The folder is in no repository that it could come from, so install that library first")
			}
			lib, err := f.item(ctx, w.place, index, Library, name)
			if err != nil {
				return fmt.Errorf("%s%s: %w", lack, why, err)
			}
			got[name] = lib
			if err := follow(lib); err != nil {
				return err
			}
			order = append(order, lib)
		}
		return nil
	}
	if err := follow(main); err != nil {
		return nil, err
	}
	order = append(order, main)

	// The workspace as it would be.
	after := map[string]string{}
	for _, it := range order {
		maps.Copy(after, it.texts())
	}
	read := func(path string) (string, error) {
		if text, ok := after[path]; ok {
			return text, nil
		}
		return sb.ReadFile(path)
	}

	rec, err := s.records()
	if err != nil {
		return nil, err
	}
	for _, it := range order {
		item := &planned{fetched: it, main: it == main, record: rec.find(it.kind, it.name)}
		if item.before, err = s.existing(reg, it); err != nil {
			return nil, err
		}
		if item.record != nil && item.there() {
			edited, gone := item.record.changedFiles(sb)
			item.edited = len(edited)+len(gone) > 0
		}
		p.items = append(p.items, item)
	}
	if err := s.heldBack(reg, order, read, p); err != nil {
		return nil, err
	}
	if err := mayReplace(p, w); err != nil {
		return nil, err
	}
	if err := s.look(p, read); err != nil {
		return nil, err
	}

	if m := p.main(); w.version != "" {
		if order, ok := plugin.CompareVersions(m.about.Version, w.version); !ok || order != 0 {
			return nil, fmt.Errorf("%s has %s in version %s, not %s. A repository has one version of each item; an earlier one can be there under a tag or commit, in the address", w.place.short(), m.name, versionText(m.about.Version), w.version)
		}
	}
	return p, nil
}

// existing returns the files that are where an item would go, and an error if it can
// never go there.
func (s *Shelf) existing(reg *plugin.Registry, it *fetched) (map[string]string, error) {
	sb := reg.Sandbox()
	if it.kind == Plugin {
		if reg.Taken(it.name) {
			return nil, fmt.Errorf("the name %s belongs to a tool of igor's own, so a plugin of that name cannot be used", it.name)
		}
		if _, ok := s.cfg.Destinations.Find(it.name); ok {
			return nil, fmt.Errorf("the name %s is that of a destination in the config, so a plugin of that name cannot be used. Rename the destination first", it.name)
		}
		if t, ok := reg.Lookup(it.name); ok && t.File != plugin.FileOf(it.name) {
			return nil, fmt.Errorf("there is a tool called %s already, in %s. Rename or delete that first", it.name, t.File)
		}
	}
	folder := plugin.Dir
	if it.kind == Library {
		folder = plugin.LibDir
	}
	names, _ := sb.List(folder) // it need not exist
	out := map[string]string{}
	for path := range it.texts() {
		for _, name := range names {
			if there := folder + "/" + name; there != path && strings.EqualFold(strings.TrimSuffix(there, "/"), path) {
				return nil, fmt.Errorf("there is a %s in the workspace, which is in the way. Rename or delete it first", there)
			}
		}
		text, err := sb.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("what is in the workspace already is in the way: %w", err)
		}
		out[path] = text
	}
	return out, nil
}

// heldBack returns an error if the new files do not fit together or would stop
// something in the workspace from loading, and notes which plugins would run other
// code.
func (s *Shelf) heldBack(reg *plugin.Registry, order []*fetched, read func(string) (string, error), p *plan) error {
	sb := reg.Sandbox()
	ours := map[string]bool{}
	for _, it := range order {
		for path := range it.texts() {
			ours[path] = true
		}
	}
	var stopped []string
	files, _ := sb.List(plugin.Dir)
	for _, name := range files {
		file := plugin.Dir + "/" + name
		if !strings.HasSuffix(name, ".bas") || ours[file] {
			continue
		}
		was, err := plugin.ReadFrom(file, sb.ReadFile)
		if err != nil {
			continue
		}
		if is, err := plugin.ReadFrom(file, read); err == nil && is.Fingerprint != was.Fingerprint {
			p.affected = append(p.affected, strings.TrimSuffix(name, ".bas"))
		}
		if reg.CheckPlugin(file, sb.ReadFile) == nil {
			if err := reg.CheckPlugin(file, read); err != nil {
				stopped = append(stopped, file+": "+trimmed(err))
			}
		}
	}
	for _, lib := range reg.Libraries() {
		if !ours[plugin.LibraryFile(lib.Name)] {
			if err := reg.CheckLibrary(lib.Name, read); err != nil {
				stopped = append(stopped, "the library "+lib.Name+": "+trimmed(err))
			}
		}
	}
	if len(stopped) > 0 {
		what := "this"
		if len(order) > 1 || order[0].kind == Library {
			var libs []string
			for _, it := range order {
				if it.kind == Library {
					libs = append(libs, it.name)
				}
			}
			what = "a new version of " + strings.Join(libs, " and ")
		}
		text := strings.Join(stopped, "\n  ")
		text = strings.ReplaceAll(text, "and the workspace has version", "and it would have version")
		return fmt.Errorf("%s cannot be installed: it needs %s, and a workspace has one version of each library. These hold it back, as they would stop loading:\n  %s", order[len(order)-1].name, what, text)
	}
	for _, it := range order {
		var err error
		if it.kind == Library {
			err = reg.CheckLibrary(it.name, read)
		} else {
			err = reg.CheckPlugin(plugin.FileOf(it.name), read)
		}
		if err != nil {
			return fmt.Errorf("the %s %s cannot be installed, as it would not load: %w", it.kind, it.name, err)
		}
	}
	return nil
}

// mayReplace refuses to write over anything that the user has not said yes to. A
// library that igor installed from the same place, and that nobody has changed, may be
// brought up to date for a plugin that needs it: the summary says so.
func mayReplace(p *plan, w want) error {
	for _, it := range p.items {
		if !it.there() || w.replace || it.same() || it.main && w.update {
			continue
		}
		from := "igor did not install it, so it was written here or copied by hand"
		if it.record != nil {
			from = "It was installed from " + it.record.where()
			if it.edited {
				from += ", and has been changed since"
			}
		}
		if it.main {
			advice := "To replace it, add -replace: you are shown what is different first"
			if it.record != nil {
				advice = "To bring it up to date, use igor -update " + it.name + ". " + advice
			}
			return fmt.Errorf("there is a %s called %s in the workspace already. %s. %s", it.kind, it.name, from, advice)
		}
		if it.record != nil && !it.edited && it.record.from(it.place) {
			continue
		}
		return fmt.Errorf("%s needs another version of the library %s than the workspace has. %s. To replace it as well, add -replace: you are shown what is different first", p.main().name, it.name, from)
	}
	return nil
}

// from reports whether something was installed from the same repository.
func (rec *Record) from(p place) bool {
	return rec.Repository == p.Repository && rec.Source == p.source
}

// look loads the new items where they can do no harm, and takes down what they say.
func (s *Shelf) look(p *plan, read func(string) (string, error)) error {
	files := map[string]string{}
	for _, it := range p.items {
		maps.Copy(files, it.texts())
		v, err := plugin.ReadFrom(target(it.kind, it.name, it.name+".bas"), read)
		if err != nil {
			return err
		}
		it.version = v
		for _, script := range v.Scripts {
			files[script.Path] = script.Text
		}
	}
	reg, err := tryOut(files, s.cfg.Limits.MaxFileBytes)
	if err != nil {
		return err
	}
	for _, it := range p.items {
		if it.about, it.warnings, err = facts(reg, it.kind, it.name, it.files); err != nil {
			return fmt.Errorf("the %s %s cannot be installed: %w", it.kind, it.name, err)
		}
		if t, ok := reg.Lookup(it.name); ok && it.kind == Plugin {
			it.leaks = t.Secrets().Warnings
		}
		if it.entry != nil && it.entry.Version != it.about.Version {
			return fmt.Errorf("the list of %s says that %s has version %s, but its code says %s, so it is refused. Its owner has to write the list again",
				it.place.short(), it.name, versionText(it.entry.Version), versionText(it.about.Version))
		}
	}
	return nil
}

// -----------------------------------------------------------------------------
// In words
// -----------------------------------------------------------------------------

func line(b *strings.Builder, format string, args ...any) {
	fmt.Fprintf(b, format+"\n", args...)
}

// summary is what the user is asked about. All that comes from the repository is kept
// to its own line, so that nothing in it can pass for igor's words.
func (s *Shelf) summary(p *plan, reg *plugin.Registry) string {
	var b strings.Builder
	verb := "Install"
	if p.update {
		verb = "Update"
	} else if p.main().there() {
		verb = "Replace"
	}
	names := []string{p.main().title()}
	for _, it := range p.items[:len(p.items)-1] {
		names = append(names, "the library "+it.title())
	}
	line(&b, "%s %s:", verb, strings.Join(names, ", with "))

	for _, it := range p.items {
		what := "a " + it.about.what()
		if !it.main {
			what += " that it needs"
		}
		line(&b, "\n%s, %s", it.title(), what)
		line(&b, "  %s", tasks.OneLine(it.about.Description, 300))
		line(&b, "  From: %s", tasks.OneLine(it.place.String(), 500))
		if len(it.about.Requires) > 0 {
			var all []string
			for _, name := range slices.Sorted(maps.Keys(it.about.Requires)) {
				text := name
				if v := it.about.Requires[name]; plugin.ValidVersion(v) {
					text += " " + v + " or later"
				}
				all = append(all, text)
			}
			line(&b, "  Needs the library: %s", strings.Join(all, ", "))
		}
		for _, use := range s.secretsOf(it, reg) {
			line(&b, "  Uses the secret %s: %s", use.name, use.state)
		}
		for _, name := range it.about.Uses.Commands {
			if c, err := reg.Sandbox().Commands().Get(name); err == nil {
				line(&b, "  Runs your command %s: %s", c.Name, tasks.OneLine(c.RunLine(), 500))
			} else {
				line(&b, "  Runs a command called %s, which is NOT in your config", tasks.OneLine(name, 100))
			}
		}
		if len(it.about.Needs.Secrets) > 0 {
			m := plugin.Manifest{Needs: it.about.Needs}
			line(&b, "  Has to be given a secret by the plugins that use it: %s", tasks.OneLine(m.Ask(), 600))
		}
		if len(it.leaks) > 0 {
			line(&b, "  WARNING: it looks as if this plugin lets a secret, or something worked out from it, be read by the model or by others:")
			for _, w := range it.leaks {
				line(&b, "    - %s", tasks.OneLine(w, 400))
			}
		}
		if it.there() && !it.same() {
			was := "the one in the workspace"
			if it.record != nil {
				was = versionText(it.record.Version) + ", which is in the workspace"
			}
			line(&b, "  Replaces %s", was)
		}
		if it.edited {
			line(&b, "  WARNING: it has been CHANGED here since it was installed. Those changes would be lost")
		} else if it.there() && it.record == nil && !it.same() {
			line(&b, "  WARNING: igor did not install the one that is there. It would be lost")
		}
		for _, path := range slices.Sorted(maps.Keys(it.texts())) {
			text := "  Writes: " + path
			if it.entry == nil { // there was no list to compare it with
				text += "\n    SHA-256 " + sum(it.texts()[path])
			}
			line(&b, "%s", text)
		}
	}

	b.WriteByte('\n')
	if len(p.uses) > 0 {
		line(&b, "Uses what you have: %s.", strings.Join(p.uses, ", "))
	}
	if len(p.affected) > 0 {
		line(&b, "These plugins use a library that changes, and run its new code from then on: %s.", strings.Join(p.affected, ", "))
	}
	jobs, threads := s.jobsOf(p)
	if len(threads) > 0 {
		line(&b, "These threads use something that changes. Each stops until you approve it: %s.", strings.Join(threads, ", "))
	}
	if len(jobs) > 0 {
		line(&b, "These schedules use something that changes. Unless the config accepts that, each is paused at its next run until you approve it: %s.", strings.Join(jobs, ", "))
	}
	if s.cfg.Tasks.AutoApproves(config.SecretUse) && slices.ContainsFunc(p.items, func(it *planned) bool { return len(it.about.Uses.Secrets) > 0 }) {
		line(&b, `NOTE: "secret_use" is in tasks.auto_approve in your config, so it may use the secrets above WITHOUT asking you.`)
	}
	switch {
	case p.main().place.official():
		b.WriteString("It runs in igor's sandbox: it can read and change the files in your workspace, and use the network.")
	default:
		b.WriteString("Nobody at igor has looked at this code. It runs in igor's sandbox, but it can read and change the files in your workspace, and send them anywhere. Install it only if you trust its owner, or have read it.")
	}
	if p.replaces() {
		b.WriteString("\n\nWhat would be different:\n" + strings.TrimRight(review.Files(p.differences(), review.AllLines), "\n"))
	}
	return b.String()
}

func (p *plan) differences() []review.File {
	var out []review.File
	for _, it := range p.items {
		texts := it.texts()
		for _, path := range slices.Sorted(maps.Keys(texts)) {
			before, had := it.before[path]
			out = append(out, review.File{Path: path, Before: before, After: texts[path], New: !had})
		}
	}
	return out
}

// reading is the READMEs and all of the code.
func (p *plan) reading() string {
	var b strings.Builder
	for i := len(p.items) - 1; i >= 0; i-- { // what was asked for is read first
		it := p.items[i]
		if readme, ok := it.files[readmeFile]; ok {
			b.WriteString("The README of " + it.name + ", in its owner's words:\n\n" + review.Lines(readme) + "\n")
		} else {
			b.WriteString(it.name + " has no README.\n\n")
		}
		var v plugin.Version
		for _, path := range slices.Sorted(maps.Keys(it.texts())) {
			v.Scripts = append(v.Scripts, plugin.Script{Path: path, Text: it.texts()[path]})
		}
		b.WriteString(review.Code(v) + "\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// secretUse is a secret that an item names.
type secretUse struct {
	name, state string
	missing     bool
	hint        plugin.NeededSecret
	hinted      bool
}

// secretsOf looks up the secrets of an item in secrets.json. Their values are not read.
func (s *Shelf) secretsOf(it *planned, reg *plugin.Registry) []secretUse {
	hints := plugin.SecretHints(it.version)
	var out []secretUse
	for _, name := range it.about.Uses.Secrets {
		u := secretUse{name: tasks.OneLine(name, 100), state: "it is in your secrets.json"}
		u.hint, u.hinted = hints[name]
		if have, err := reg.Sandbox().Secrets().Get(name); err != nil {
			u.missing, u.state = true, "it is NOT in your secrets.json yet"
		} else if u.state += ", and may be sent to " + tasks.OneLine(have.SentTo(), 300); u.hinted && have.Address != u.hint.Address {
			u.state += `. NOTE: it does not fit, as "address" has to be ` + fmt.Sprint(u.hint.Address)
		}
		out = append(out, u)
	}
	return out
}

// jobsOf names the schedules whose plugin runs other code after this.
func (s *Shelf) jobsOf(p *plan) (schedules, threads []string) {
	changed := slices.Clone(p.affected)
	if m := p.main(); m.kind == Plugin && m.there() && !m.same() {
		changed = append(changed, m.name)
	}
	for _, sch := range s.store.Schedules() {
		switch {
		case sch.Kind != tasks.KindPlugin || !slices.Contains(changed, sch.Plugin):
		case sch.Thread == "":
			schedules = append(schedules, sch.ID+" ("+tasks.OneLine(sch.Name(), 60)+")")
		case !slices.Contains(threads, sch.Thread):
			threads = append(threads, sch.Thread)
		}
	}
	return schedules, threads
}

var secretNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// todo is what the user has to do before what was installed can be used.
func (s *Shelf) todo(p *plan, reg *plugin.Registry) string {
	var entries []string
	var commands, users []string
	seen := map[string]bool{}
	for _, it := range p.items {
		for _, u := range s.secretsOf(it, reg) {
			if it.kind == Plugin && !slices.Contains(users, it.name) {
				users = append(users, it.name)
			}
			if !u.missing || seen[u.name] || !secretNameRE.MatchString(u.name) {
				continue
			}
			seen[u.name] = true
			entries = append(entries, secretEntry(u))
		}
		for _, name := range it.about.Uses.Commands {
			if _, err := reg.Sandbox().Commands().Get(name); err != nil {
				commands = append(commands, tasks.OneLine(name, 100))
			}
		}
	}
	var steps []string
	if len(entries) > 0 {
		steps = append(steps, "Add this inside the outer { } of secrets.json in igor's home folder, with your own value in place of the dots:\n\n"+strings.Join(entries, ",\n")+"\n")
	}
	if len(commands) > 0 {
		steps = append(steps, "Define "+strings.Join(commands, ", ")+` under "commands" in the config. Look at how the code uses it first`)
	}
	if len(users) > 0 {
		steps = append(steps, "The first time "+strings.Join(users, ", ")+" uses a secret, igor asks for your approval. To give it now: igor -approve "+users[0])
	}
	if len(steps) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\nStill to do for the user:")
	for i, step := range steps {
		fmt.Fprintf(&b, "\n%d. %s", i+1, step)
	}
	return b.String()
}

// secretEntry is what to put in secrets.json.
func secretEntry(u secretUse) string {
	quote := func(v any) string {
		var b strings.Builder
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		_ = enc.Encode(v)
		return strings.TrimSpace(b.String())
	}
	fields := []string{`"description": ` + quote(tasks.OneLine(u.hint.Description, 200))}
	if !u.hinted {
		fields[0] = `"description": "..."`
	}
	switch {
	case u.hint.Address:
		fields = append(fields, `"value": "https://..."`, `"address": true`)
	default:
		fields = append(fields, `"value": "..."`)
		if u.hint.Query != "" {
			fields = append(fields, `"query": `+quote(tasks.OneLine(u.hint.Query, 100)))
		}
		hosts := u.hint.Hosts
		if len(hosts) == 0 {
			hosts = []string{"..."}
		}
		for i := range hosts {
			hosts[i] = tasks.OneLine(hosts[i], 200)
		}
		fields = append(fields, `"hosts": `+quote(hosts))
	}
	return "  " + quote(u.name) + ": {\n    " + strings.Join(fields, ",\n    ") + "\n  }"
}
