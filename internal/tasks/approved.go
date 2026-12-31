package tasks

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/mechanical-lich/igor/internal/config"
	"github.com/mechanical-lich/igor/internal/plugin"
)

// The code a user approved is kept so that they can later see what changed, and
// put it back. There is one file for each fingerprint, named after it, in the
// approved folder beside the records: outside the workspace, where no plugin or
// tool of the model can read or change it.
//
// The record of a schedule or task holds only the fingerprint. The copy is
// written first and the record second, with the store locked, and what is read
// back is checked against the fingerprint. So whatever is interrupted, a record
// has the right copy or none.

// maxCopy is how much code is kept for one version. A plugin is rarely more
// than a few thousand characters. Of a larger one no copy is kept.
const maxCopy = 1 << 20

type savedScript struct {
	Path string `json:"path"`
	Text []byte `json:"text"` // bytes, as a script need not be valid text
}

type savedVersion struct {
	Scripts []savedScript `json:"scripts"`
}

var fingerprintRE = regexp.MustCompile(`^[0-9a-f]{16}$`)

func (s *Store) approvedDir() string { return filepath.Join(s.dir, "approved") }

// ApprovedPath is where the copy of a version is, if one was kept.
func (s *Store) ApprovedPath(fingerprint string) string {
	return filepath.Join(s.approvedDir(), fingerprint+".json")
}

// HasApproved reports whether there is a copy, without checking it.
func (s *Store) HasApproved(fingerprint string) bool {
	_, err := os.Stat(s.ApprovedPath(fingerprint))
	return err == nil || !fingerprintRE.MatchString(fingerprint)
}

// Approved returns the code with this fingerprint, if a copy was kept.
func (s *Store) Approved(fingerprint string) (plugin.Version, bool) {
	none := plugin.Version{}
	if !fingerprintRE.MatchString(fingerprint) { // a built-in tool, or edited by hand
		return none, false
	}
	data, err := os.ReadFile(s.ApprovedPath(fingerprint))
	var saved savedVersion
	if err != nil || json.Unmarshal(data, &saved) != nil {
		return none, false
	}
	v := plugin.Version{Fingerprint: fingerprint}
	for _, script := range saved.Scripts {
		v.Scripts = append(v.Scripts, plugin.Script{Path: script.Path, Text: string(script.Text)})
	}
	if !v.Intact() {
		return none, false
	}
	return v, true
}

// KeepApproved saves a copy of a version, unless there is one or it is too
// large. Call it with the store locked, which is to say from a function given to
// UpdateSchedule, before the record that names the version is written.
func (s *Store) KeepApproved(v plugin.Version) error {
	if !fingerprintRE.MatchString(v.Fingerprint) || !v.Intact() {
		return nil
	}
	size := 0
	var saved savedVersion
	for _, script := range v.Scripts {
		size += len(script.Text)
		saved.Scripts = append(saved.Scripts, savedScript{script.Path, []byte(script.Text)})
	}
	if size > maxCopy {
		return nil
	}
	if _, ok := s.Approved(v.Fingerprint); ok {
		return nil
	}
	return writeFile(s.ApprovedPath(v.Fingerprint), saved)
}

// dropCopies deletes the copies that no record needs any more. Call it with the
// store locked. Failing to is not worth reporting: the next call tries again.
func (s *Store) dropCopies() {
	entries, err := os.ReadDir(s.approvedDir())
	if err != nil || len(entries) == 0 {
		return
	}
	needed := map[string]bool{}
	for _, fingerprint := range s.latestSecretUses() {
		needed[fingerprint] = true
	}
	for _, id := range s.ids("schedules") {
		sch, err := s.Schedule(id)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return // damaged, and may be put right by hand
		}
		if err == nil {
			needed[sch.Fingerprint], needed[sch.Yours()] = true, true
		}
	}
	for _, id := range s.ids("queue") {
		t, err := s.Task(id)
		if err != nil && !errors.Is(err, ErrNotFound) {
			return
		}
		// Of a one-off that has run there is nothing left to compare. One that
		// failed may have done so because its plugin had changed.
		if err == nil && (!t.Status.Finished() || t.Status == Failed) {
			needed[t.Fingerprint] = true
		}
		if err == nil && t.Accepted != nil {
			needed[t.Fingerprint], needed[t.Accepted.Yours] = true, true
		}
	}
	for _, e := range entries {
		if fingerprint, ok := strings.CutSuffix(e.Name(), ".json"); ok && !needed[fingerprint] {
			os.Remove(filepath.Join(s.approvedDir(), e.Name()))
		}
	}
}

// Written is a script that a prompt task wrote or deleted.
type Written struct {
	Path string `json:"path"`
	// Sum is that of the text the task left in the file, "deleted" if it left
	// none, and empty while the task may still change it.
	Sum string `json:"sum,omitempty"`
}

// Deleted is the Sum of a file that is not there.
const Deleted = "deleted"

// Change is one file in which a plugin differs from the version that was
// approved, and what is known of where that came from.
type Change struct {
	Path string `json:"path"`
	How  How    `json:"how"`
	Sum  string `json:"sum,omitempty"` // of the file as it was then
	// TaskID is the prompt task that left the file like this, if one did.
	TaskID string `json:"task_id,omitempty"`
	Title  string `json:"title,omitempty"`
	// At is when that task ended, or it is zero if it had not. With no task, it
	// is when the file was last changed, or zero if it is gone.
	At time.Time `json:"at,omitzero"`
	// Added and Removed count lines, if there was a copy to compare with.
	Added   int `json:"added,omitempty"`
	Removed int `json:"removed,omitempty"`
}

// Accepted records that a changed plugin was accepted without asking anybody,
// because of tasks.auto_approve. It stays until the user has approved the new
// version themself, or put their own back.
type Accepted struct {
	// Yours is the fingerprint of the version the user approved last. Only the
	// copy of that one is kept, and not of those accepted since, because it is
	// the one they know.
	Yours   string    `json:"yours"`
	At      time.Time `json:"at"`      // when the latest version was accepted
	Changes []Change  `json:"changes"` // from Yours to that
	// Was is set in place of Yours if it was the profile of a prompt that
	// changed, and ProfileChanges says how, from Was to what is used now.
	Was            *config.Target `json:"was,omitempty"`
	ProfileChanges []string       `json:"profile_changes,omitempty"`
}

// Yours is the fingerprint of the version that the user approved, which may not
// be the one the schedule runs.
func (s *Schedule) Yours() string {
	if s.Accepted != nil {
		return s.Accepted.Yours
	}
	return s.Fingerprint
}

// AcceptedText says that a plugin was accepted automatically, and what changed.
func (s *Store) AcceptedText(a *Accepted) string {
	if a.Was != nil {
		return "its model profile was changed, and that was accepted automatically on " + s.Show(a.At) + ". " + OneLine(strings.Join(a.ProfileChanges, "; "), 500) + "."
	}
	return strings.TrimSpace("its plugin was changed, and the new version was accepted automatically on " + s.Show(a.At) + ". " + s.Changes(a.Changes))
}

// How is the way in which a file differs.
type How string

const (
	Changed    How = "changed"
	Gone       How = "deleted"
	Imported   How = "newly imported"
	Unimported How = "no longer imported"
	// Unknown is for when no copy was kept, so any of the files may be the one.
	Unknown How = "unknown"
)

// By says who made the change, as far as is known.
func (s *Store) By(c Change) string {
	switch {
	case c.How == Unimported:
		return ""
	case c.TaskID != "":
		who := "by task " + c.TaskID
		if c.Title != "" {
			who += " (" + OneLine(c.Title, 60) + ")"
		}
		if c.At.IsZero() {
			return who + ", which is still running"
		}
		return who + ", which ended on " + s.Show(c.At)
	case c.At.IsZero():
		return "by a chat or by hand; when is not known"
	}
	return "by a chat or by hand, as far as igor knows; the file was last changed on " + s.Show(c.At)
}

// Changes says in a sentence what differs and who did it. It is empty if there
// is nothing to say.
func (s *Store) Changes(changes []Change) string {
	const most = 2
	var parts []string
	for _, c := range changes {
		if len(parts) == most {
			break
		}
		path := OneLine(c.Path, 100)
		switch by := s.By(c); {
		case c.How == Unknown && c.TaskID == "":
			parts = append(parts, path+" was last changed on "+s.Show(c.At))
		case c.How == Unknown:
			parts = append(parts, path+" was written "+by)
		case c.How == Unimported:
			parts = append(parts, path+" is no longer imported")
		case c.How == Imported:
			parts = append(parts, path+" is newly imported, and was written "+by)
		default:
			parts = append(parts, path+" was "+string(c.How)+" "+by)
		}
	}
	if more := len(changes) - most; more > 0 {
		parts = append(parts, "and there is more")
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, "; ") + "."
}

// Summary lists what differs, a file at a time.
func (s *Store) Summary(changes []Change) string {
	var b strings.Builder
	for _, c := range changes {
		if c.How == Unknown {
			b.WriteString("  " + s.Changes([]Change{c}) + "\n")
			continue
		}
		b.WriteString("  " + OneLine(c.Path, 200) + ": " + string(c.How))
		if c.How != Unimported {
			lines := "lines"
			if c.Added == 1 {
				lines = "line"
			}
			fmt.Fprintf(&b, ", %d %s added and %d removed", c.Added, lines, c.Removed)
		}
		if by := s.By(c); by != "" {
			b.WriteString("\n    " + by)
		}
		b.WriteByte('\n')
	}
	return b.String()
}
