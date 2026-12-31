// Package review shows a person how a plugin differs from the version they
// approved. It only reads: no code of either version is run.
package review

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/mechanical-lich/igor/internal/plugin"
	"github.com/mechanical-lich/igor/internal/safetext"
	"github.com/mechanical-lich/igor/internal/sandbox"
	"github.com/mechanical-lich/igor/internal/tasks"
)

const (
	// QuestionLines is how many lines of code are shown in a question, which
	// has to be read to the end before a yes counts.
	QuestionLines = 200
	// AllLines is for when somebody asks to see the differences.
	AllLines = 5000

	around   = 3   // unchanged lines shown before and after a change
	maxWidth = 500 // characters shown of one line of code
)

// Review is a comparison of the approved version of a plugin with its files.
type Review struct {
	Changes []tasks.Change

	store         *tasks.Store
	id            string // of the schedule or task
	approved, now plugin.Version
	kept          bool // whether there is a copy of the approved version
}

// Approved returns the code that was approved, if a copy was kept.
func (r *Review) Approved() (plugin.Version, bool) { return r.approved, r.kept }

// Now returns the plugin as it is, which has no scripts if it is gone.
func (r *Review) Now() plugin.Version { return r.now }

// Same reports whether the plugin is the version that was approved.
func (r *Review) Same(fingerprint string) bool { return r.now.Fingerprint == fingerprint }

// Look compares the plugin called name with the version approved for a schedule
// or task. known is what was recorded about its changes earlier.
func Look(store *tasks.Store, sb *sandbox.Sandbox, id, name, fingerprint string, known []tasks.Change) *Review {
	approved, _ := store.Approved(fingerprint)
	now, _ := plugin.Read(sb, name, approved.File())
	return LookAt(store, sb, id, now, fingerprint, known)
}

// LookAt is Look for a version that has been read already.
func LookAt(store *tasks.Store, sb *sandbox.Sandbox, id string, now plugin.Version, fingerprint string, known []tasks.Change) *Review {
	r := &Review{store: store, id: id, now: now}
	r.approved, r.kept = store.Approved(fingerprint)
	if r.Same(fingerprint) {
		return r
	}

	who := &writers{store: store, sb: sb, known: known}
	add := func(path string, how tasks.How) {
		c := tasks.Change{Path: path, How: how, Sum: SumOf(sb, path)}
		if how != tasks.Unimported {
			who.find(&c)
		}
		if how != tasks.Unimported && how != tasks.Unknown {
			c.Added, c.Removed = count(r.diff(path))
		}
		r.Changes = append(r.Changes, c)
	}
	if !r.kept {
		for _, s := range r.now.Scripts {
			add(s.Path, tasks.Unknown)
		}
		return r
	}
	for _, s := range r.approved.Scripts {
		text, still := r.now.Text(s.Path)
		switch {
		case still && text == s.Text:
		case still:
			add(s.Path, tasks.Changed)
		case SumOf(sb, s.Path) == tasks.Deleted:
			add(s.Path, tasks.Gone)
		default:
			add(s.Path, tasks.Unimported)
		}
	}
	for _, s := range r.now.Scripts {
		if _, before := r.approved.Text(s.Path); !before {
			add(s.Path, tasks.Imported)
		}
	}
	return r
}

func (r *Review) diff(path string) []edit {
	before, _ := r.approved.Text(path)
	after, _ := r.now.Text(path)
	return compare(before, after)
}

// SumOf identifies what is in a file, or that it is not there.
func SumOf(sb *sandbox.Sandbox, path string) string {
	text, err := sb.ReadFile(path)
	if err != nil {
		if _, there := sb.ModTime(path); !there {
			return tasks.Deleted
		}
		return "unreadable"
	}
	return plugin.Sum(text)
}

// writers finds out who left a file as it is.
type writers struct {
	store *tasks.Store
	sb    *sandbox.Sandbox
	known []tasks.Change
	all   []*tasks.Task
}

// find fills in the prompt task that made a change. A task only counts if the
// file still is what it left there: somebody may have edited it since.
func (w *writers) find(c *tasks.Change) {
	if w.all == nil {
		w.all = w.store.Tasks()
	}
	for i := len(w.all) - 1; i >= 0; i-- {
		t := w.all[i]
		for _, wrote := range t.Wrote {
			working := wrote.Sum == "" && t.Status == tasks.Running
			if (working || wrote.Sum == c.Sum) && w.sb.Same(wrote.Path, c.Path) {
				c.TaskID, c.Title, c.At = t.ID, t.Name(), t.Finished
				return
			}
		}
	}
	// The task's record may have been deleted since the schedule was paused.
	for _, k := range w.known {
		if k.Path == c.Path && k.Sum == c.Sum && k.TaskID != "" {
			c.TaskID, c.Title, c.At = k.TaskID, k.Title, k.At
			return
		}
	}
	c.At, _ = w.sb.ModTime(c.Path)
}

// Text describes the differences, showing at most so many lines of code. All of
// it is safe to draw: scripts are written by the model and can hold anything.
func (r *Review) Text(lines int) string {
	var b strings.Builder
	left := lines
	hidden := 0
	show := func(mark, text string) {
		if left == 0 {
			hidden++
			return
		}
		left--
		b.WriteString("  " + mark + " " + codeLine(text) + "\n")
	}

	if !r.kept {
		b.WriteString("igor kept no copy of the version you approved, so it cannot show what changed.\n")
		if len(r.now.Scripts) == 0 {
			b.WriteString("The plugin does not exist now.\n")
			return b.String()
		}
		b.WriteString(r.store.Summary(r.Changes))
		b.WriteString("This is the plugin as it is now:\n")
		for _, s := range r.now.Scripts {
			b.WriteString("\n" + tasks.OneLine(s.Path, 200) + "\n")
			for _, line := range splitLines(s.Text) {
				show("|", line)
			}
		}
		return b.String() + r.rest(hidden)
	}

	b.WriteString("What is different from the version you approved:\n")
	b.WriteString(r.store.Summary(r.Changes))
	for _, c := range r.Changes {
		if c.How == tasks.Unimported {
			continue
		}
		diff := r.diff(c.Path)
		if len(diff) == 0 {
			continue
		}
		if left > 0 {
			b.WriteString("\n" + tasks.OneLine(c.Path, 200) + "\n")
		}
		writeDiff(&b, diff, func() bool { return left > 0 }, show)
	}
	return b.String() + r.rest(hidden)
}

// writeDiff writes the changed lines and those around them.
func writeDiff(b *strings.Builder, diff []edit, room func() bool, show func(mark, text string)) {
	near := nearChanges(diff)
	line := 0 // in the file as it is now
	skipping := true
	for i, e := range diff {
		if e.op != '-' {
			line++
		}
		if !near[i] {
			skipping = true
			continue
		}
		if skipping && room() {
			fmt.Fprintf(b, "  (line %d)\n", max(line, 1))
		}
		skipping = false
		show(string(e.op), e.text)
	}
}

// File is one that is about to be replaced.
type File struct {
	Path          string
	Before, After string
	New, Gone     bool // there is no Before, or no After
}

// Files shows what would be different in files, showing at most so many lines. It is
// safe to draw.
func Files(files []File, lines int) string {
	var b strings.Builder
	left, hidden := lines, 0
	show := func(mark, text string) {
		if left == 0 {
			hidden++
			return
		}
		left--
		b.WriteString("  " + mark + " " + codeLine(text) + "\n")
	}
	for _, f := range files {
		diff := compare(f.Before, f.After)
		added, removed := count(diff)
		switch name := tasks.OneLine(f.Path, 200); {
		case f.New:
			fmt.Fprintf(&b, "%s: new, %s\n", name, plural(added))
			continue // there is nothing to compare it with
		case f.Gone:
			fmt.Fprintf(&b, "%s: deleted\n", name)
			continue
		case added+removed == 0:
			fmt.Fprintf(&b, "%s: no difference\n", name)
			continue
		default:
			fmt.Fprintf(&b, "%s: %s added and %d removed\n", name, plural(added), removed)
		}
		writeDiff(&b, diff, func() bool { return left > 0 }, show)
	}
	if hidden > 0 {
		fmt.Fprintf(&b, "%s not shown here.\n", plural(hidden))
	}
	return b.String()
}

// Lines shows a text that somebody else wrote, indented so that none of it can pass
// for igor's own words.
func Lines(text string) string {
	var b strings.Builder
	for _, line := range splitLines(text) {
		b.WriteString("  | " + codeLine(line) + "\n")
	}
	return b.String()
}

// Code shows a whole plugin, for somebody who is to decide about it. It is safe to
// draw.
func Code(v plugin.Version) string {
	var b strings.Builder
	for i, s := range v.Scripts {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString(tasks.OneLine(s.Path, 200) + "\n")
		for n, line := range splitLines(s.Text) {
			fmt.Fprintf(&b, "  %3d  %s\n", n+1, codeLine(line))
		}
	}
	return b.String()
}

// rest says how much was left out and where it is.
func (r *Review) rest(hidden int) string {
	if hidden == 0 {
		return ""
	}
	where := "To see more, run: igor -task " + r.id
	if hidden > AllLines-QuestionLines {
		where += ", or open the files in the workspace"
		if r.kept {
			where += " (the approved version is kept in " + r.store.ApprovedPath(r.approved.Fingerprint) + ")"
		}
	}
	return fmt.Sprintf("\n%s not shown here. %s\n", plural(hidden), where)
}

func plural(n int) string {
	if n == 1 {
		return "1 line"
	}
	return fmt.Sprintf("%d lines", n)
}

func count(diff []edit) (added, removed int) {
	for _, e := range diff {
		switch e.op {
		case '+':
			added++
		case '-':
			removed++
		}
	}
	return added, removed
}

// nearChanges marks the lines worth showing.
func nearChanges(diff []edit) []bool {
	near := make([]bool, len(diff))
	for i, e := range diff {
		if e.op == ' ' {
			continue
		}
		for j := max(0, i-around); j <= min(len(diff)-1, i+around); j++ {
			near[j] = true
		}
	}
	return near
}

// codeLine makes one line of a script safe to draw. The end of a very long one
// is left out, and that is said, as something could be put there to hide it.
func codeLine(s string) string {
	s = strings.ReplaceAll(s, "\r", "\u240d") // also before a line break, where Clean drops it
	s = safetext.Clean(s)
	if n := utf8.RuneCountInString(s); n > maxWidth {
		return string([]rune(s)[:maxWidth]) + fmt.Sprintf(" ... (THIS LINE GOES ON: %d more characters)", n-maxWidth)
	}
	return s
}
